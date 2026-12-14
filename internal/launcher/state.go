package launcher

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	kit "github.com/oguzhanf/fartex/deploy/compose"
)

const (
	// ledgerImage is the PostgreSQL image of the kit file, pinned to a minor
	// version. Keep it equal to the image line in deploy/compose/kit.yaml.
	ledgerImage = "postgres:17.12"
	// legacyLedgerImage was the floating image of earlier kit files. A saved
	// state that names it still loads, and is saved again with ledgerImage.
	legacyLedgerImage = "postgres:17"
	apiImage          = "fartex-api:"
	collectorImage    = "fartex-collector:"
	detectImage       = "fartex-detect:"
	gatewayImage      = "fartex-gateway:"
	agentsImage       = "fartex-agents:"
	connectorsImage   = "fartex-connectors:"
	connectorsFile    = "connectors.json"
	// endpointFile is the compose overlay that publishes the endpoint port. It
	// exists in the state directory only while an endpoint address is saved.
	endpointFile = "endpoint.yaml"
	// modelFile is the compose overlay of a configured model provider. It exists in
	// the state directory only while a provider is configured.
	modelFile = "model.yaml"
	// podmanFile is the compose overlay for Podman (deploy/compose/podman.yaml). It is written
	// next to kit.yaml for every install, and the Compose command uses it only with Podman.
	podmanFile      = "podman.yaml"
	passwordKey     = "FARTEX_DB_PASSWORD="
	ownershipFile   = "ownership.yaml"
	legacyOwnerFile = "legacy-owner"
)

var validImageTag = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`)

type imageTags struct {
	Ledger string `json:"ledger"`
	API    string `json:"api"`
	// Collector is empty in a state saved before the collection service existed.
	Collector string `json:"collector,omitempty"`
	// Detect is empty in a state saved before the detection service existed.
	Detect string `json:"detect,omitempty"`
	// Gateway and Agents are empty in a state saved before M1d.
	Gateway string `json:"gateway,omitempty"`
	Agents  string `json:"agents,omitempty"`
	// Connectors is empty in a pre-M2 installation.
	Connectors string `json:"connectors,omitempty"`
}

type savedState struct {
	Port      int       `json:"port"`
	CreatedAt time.Time `json:"createdAt"`
	Images    imageTags `json:"images"`
	// EndpointAddress is the IP address that endpoints use to reach Velociraptor.
	// The endpoint port is published on exactly that address. Empty means no
	// endpoint port is published.
	EndpointAddress string `json:"endpointAddress,omitempty"`
	// LocalImages says that the third-party images were loaded from an offline
	// bundle, so the kit file names them by tag and not by digest. Docker before
	// version 29 cannot find a loaded image by its digest.
	LocalImages bool `json:"localImages,omitempty"`
	// Runtime keeps later commands on the same engine. Older Docker installs left it empty.
	Runtime     string `json:"runtime,omitempty"`
	RuntimePath string `json:"runtimePath,omitempty"`
	// Engines can identify a release image by its configuration or manifest.
	ImageConfigs      [6]string `json:"imageConfigs,omitzero"`
	ImageManifests    [6]string `json:"imageManifests,omitzero"`
	Analysis          bool      `json:"analysis,omitempty"`
	AnalysisConfigs   [3]string `json:"analysisConfigs,omitzero"`
	AnalysisManifests [3]string `json:"analysisManifests,omitzero"`
	InstallID         string    `json:"installId,omitempty"`
}

type installation struct {
	state    *savedState
	password string
	// droppedAddress is a saved endpoint address that is a host name. Earlier
	// versions accepted names and published the port on every address. It is not
	// used any more; the user is told, and the next save removes it.
	droppedAddress string
	// useLocalImages, when set, changes the LocalImages choice of the saved state.
	useLocalImages *bool
	useAnalysis    *bool
	// useRuntime is set when saving the engine selected for a start.
	useRuntime containerRuntime
	imagePins  *imagePins
	// roleSecrets holds the passwords of the four service accounts of the ledger (and the key of the gateway),
	// by file name, including the connector secrets. Empty before the first start
	// that has database roles.
	roleSecrets map[string]string
	approvalKey string
	// approvalRootless controls the file group as seen by the container engine.
	approvalRootless bool
}

func stateHomePath() (string, error) {
	home := os.Getenv("FARTEX_HOME")
	if home != "" {
		return filepath.Abs(home)
	}
	// Keep the existing Windows dev stack for the repository launcher.
	if runtime.GOOS == "windows" {
		if wd, err := os.Getwd(); err == nil {
			if exe, err := os.Executable(); err == nil && legacyDevHome(wd, exe) {
				return filepath.Join(wd, ".fartex"), nil
			}
		}
	}
	root, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, ".fartex"), nil
}

func legacyDevHome(wd, exe string) bool {
	if !strings.EqualFold(exe, filepath.Join(wd, "dist", "fartex-windows-amd64.exe")) {
		return false
	}
	home := filepath.Join(wd, ".fartex")
	if err := validateStateHome(home); err != nil {
		// Keep the repository launcher pointed at the dev folder so it can
		// report a permission refusal instead of selecting another install.
		var access *stateAccessError
		return errors.As(err, &access)
	}
	inst, err := loadInstallation(home)
	return err == nil && inst.state != nil && inst.state.Images.API == apiImage+"dev"
}

func stateHome() (string, error) {
	home, err := stateHomePath()
	if err != nil {
		return "", err
	}
	return home, validateStateHome(home)
}

func validateStateHome(home string) error {
	info, err := os.Lstat(home)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("the state folder must be a real directory")
	}
	if err := checkStateOwner(home, info, false); err != nil {
		return err
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if runtime.GOOS == "windows" {
			name = strings.ToLower(name)
		}
		if entry.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 &&
			(slices.Contains(stateNames, name) || slices.Contains(dataFiles, name) ||
				slices.Contains([]string{".lock", "known_hosts", "remote.json", "update-prev", restoreMarkerName, legacyOwnerFile, installJournalName, updateJournalName}, name)) {
			return errors.New("the state folder contains a linked control file")
		}
	}
	return nil
}

func ensureStateHome(home string) error {
	if _, err := os.Lstat(home); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(home), 0o700); err != nil {
			return err
		}
		if err := os.Mkdir(home, 0o700); err == nil {
			if err := protectStateHome(home); err != nil {
				_ = os.Remove(home)
				return err
			}
			if err := recordStateCreation(home); err != nil {
				_ = os.Remove(filepath.Join(home, stateCreationFile))
				_ = os.Remove(home)
				return err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return validateStateHome(home)
}

// journalPath accepts a child of home, including a missing child of an
// existing directory. Existing symlinks are resolved before comparing paths.
func journalPath(home, candidate string) bool {
	rel, err := filepath.Rel(home, candidate)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return false
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil || !filepath.IsAbs(candidate) {
		return false
	}
	candidate = filepath.Clean(candidate)
	for p := candidate; ; p = filepath.Dir(p) {
		resolved, err := filepath.EvalSymlinks(p)
		if err == nil {
			tail, err := filepath.Rel(p, candidate)
			if err != nil {
				return false
			}
			rel, err := filepath.Rel(home, filepath.Join(resolved, tail))
			return err == nil && rel != "." && filepath.IsLocal(rel)
		}
		if !errors.Is(err, os.ErrNotExist) || p == filepath.Dir(p) {
			return false
		}
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			return false // Includes a dangling link.
		}
	}
}

func loadInstallation(home string) (installation, error) {
	var inst installation
	data, err := os.ReadFile(filepath.Join(home, "state.json"))
	switch {
	case err == nil:
		var state savedState
		if err := json.Unmarshal(data, &state); err != nil {
			return inst, err
		}
		release, hasImage := strings.CutPrefix(state.Images.API, apiImage)
		if state.EndpointAddress != "" && !validEndpointAddress(state.EndpointAddress) && legacyHostName(state.EndpointAddress) {
			inst.droppedAddress = state.EndpointAddress
			state.EndpointAddress = ""
		}
		if !validPort(state.Port) || state.CreatedAt.IsZero() || (state.Images.Ledger != ledgerImage && state.Images.Ledger != legacyLedgerImage) ||
			!hasImage || !validImageTag.MatchString(release) || !validCollectorTag(state.Images.Collector) || !validDetectTag(state.Images.Detect) || !validOptionalTag(state.Images.Gateway, gatewayImage) || !validOptionalTag(state.Images.Agents, agentsImage) ||
			(state.Images.Connectors != "" && state.Images.Connectors != connectorsImage+release) ||
			(state.EndpointAddress != "" && !validEndpointAddress(state.EndpointAddress)) || (state.InstallID != "" && !installIDPattern.MatchString(state.InstallID)) {
			return inst, errors.New("invalid installation state")
		}
		inst.state = &state
	case !errors.Is(err, os.ErrNotExist):
		return inst, err
	}

	data, err = os.ReadFile(filepath.Join(home, "secrets.env"))
	if errors.Is(err, os.ErrNotExist) && inst.state == nil {
		return inst, nil
	}
	if err != nil {
		return inst, err
	}
	value, ok := strings.CutPrefix(strings.TrimSpace(string(data)), passwordKey)
	decoded, err := hex.DecodeString(value)
	if !ok || err != nil || len(decoded) != 32 {
		return inst, errors.New("invalid installation password")
	}
	inst.password = value
	if inst.roleSecrets, err = loadRoleSecrets(home); err != nil {
		return inst, err
	}
	// A missing encryption or signing key cannot be repaired with random bytes.
	if inst.state != nil && inst.state.Images.Connectors != "" &&
		(inst.roleSecrets["broker_key"] == "" || inst.roleSecrets["custody_seed"] == "") {
		return inst, errors.New("restore the missing broker or custody key before starting Fartex")
	}
	if inst.approvalKey, err = readReachApprovalKey(filepath.Join(home, secretsDirName, reachApprovalSecret)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return inst, err
	}
	return inst, nil
}

// endpointRequest is what the user asked for on the command line. An empty
// address with clear false keeps the saved address.
type endpointRequest struct {
	address string
	clear   bool
}

func validCollectorTag(tag string) bool {
	if tag == "" {
		return true
	}
	release, ok := strings.CutPrefix(tag, collectorImage)
	return ok && validImageTag.MatchString(release)
}

func validDetectTag(tag string) bool {
	if tag == "" {
		return true
	}
	release, ok := strings.CutPrefix(tag, detectImage)
	return ok && validImageTag.MatchString(release)
}

// validOptionalTag accepts an empty tag (a state saved before the service existed)
// or a tag of the image with the given prefix.
func validOptionalTag(tag, prefix string) bool {
	if tag == "" {
		return true
	}
	release, ok := strings.CutPrefix(tag, prefix)
	return ok && validImageTag.MatchString(release)
}

func saveInstallation(home string, inst installation, port int, release string, endpoint endpointRequest) (installation, error) {
	state := savedState{
		Port:      port,
		CreatedAt: time.Now().UTC(),
		Images: imageTags{Ledger: ledgerImage, API: apiImage + release, Collector: collectorImage + release, Detect: detectImage + release,
			Gateway: gatewayImage + release, Agents: agentsImage + release, Connectors: connectorsImage + release},
	}
	if inst.state != nil {
		state = *inst.state
		state.Images.Ledger = ledgerImage
		state.Port = port
		release = strings.TrimPrefix(state.Images.API, apiImage)
		if state.Images.Collector == "" {
			state.Images.Collector = collectorImage + release
		}
		if state.Images.Detect == "" {
			state.Images.Detect = detectImage + release
		}
		if state.Images.Gateway == "" {
			state.Images.Gateway = gatewayImage + release
		}
		if state.Images.Agents == "" {
			state.Images.Agents = agentsImage + release
		}
		if state.Images.Connectors == "" {
			state.Images.Connectors = connectorsImage + release
		}
	} else {
		state.InstallID = recordedStateCreationID(home)
		if state.InstallID == "" {
			id, err := newInstallID()
			if err != nil {
				return inst, err
			}
			state.InstallID = id
		}
	}
	if inst.useLocalImages != nil {
		state.LocalImages = *inst.useLocalImages
	}
	if inst.useAnalysis != nil {
		state.Analysis = *inst.useAnalysis
	}
	if validRuntime(inst.useRuntime.executable) && filepath.IsAbs(inst.useRuntime.path) {
		state.Runtime = inst.useRuntime.executable
		state.RuntimePath = inst.useRuntime.path
	}
	if inst.imagePins != nil {
		state.ImageConfigs = inst.imagePins.configs
		state.ImageManifests = inst.imagePins.manifests
		state.AnalysisConfigs = inst.imagePins.analysisConfigs
		state.AnalysisManifests = inst.imagePins.analysisManifests
	}
	switch {
	case endpoint.clear:
		state.EndpointAddress = ""
	case endpoint.address != "":
		state.EndpointAddress = canonicalEndpoint(endpoint.address)
	}
	if state.EndpointAddress != "" && !validEndpointAddress(state.EndpointAddress) {
		return inst, errors.New("invalid endpoint address")
	}
	if !validPort(port) || !validImageTag.MatchString(release) {
		return inst, errors.New("invalid portal port or image tag")
	}
	if inst.password == "" {
		var secret [32]byte
		if _, err := rand.Read(secret[:]); err != nil {
			return inst, err
		}
		inst.password = hex.EncodeToString(secret[:])
		if err := writeStateFile(home, "secrets.env", []byte(passwordKey+inst.password+"\n"), true); err != nil {
			return inst, err
		}
	}
	if err := ensureSecretFiles(home, &inst, state.Analysis); err != nil {
		return inst, err
	}
	if err := saveConnectorsConfig(home); err != nil {
		return inst, err
	}
	if err := writeStateFile(home, "kit.yaml", []byte(kitText(state.LocalImages)), false); err != nil {
		return inst, err
	}
	if err := writeStateFile(home, podmanFile, []byte(kit.Podman), false); err != nil {
		return inst, err
	}
	if err := saveAnalysisOverlay(home, state.Analysis, state.InstallID); err != nil {
		return inst, err
	}
	if state.InstallID != "" {
		if err := writeStateFile(home, ownershipFile, []byte(ownershipOverlay(state.InstallID)), false); err != nil {
			return inst, err
		}
	}
	// The folders of the model files exist before Compose starts, so that Docker does
	// not make them as root. They hold no secret.
	for _, dir := range []string{modelDirName, modelStatusDirName} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o755); err != nil {
			return inst, err
		}
	}
	// The model overlay exists only while a model is configured.
	if modelConfigured(home) {
		if err := writeStateFile(home, modelFile, []byte(modelComposeText(state.InstallID)), false); err != nil {
			return inst, err
		}
	} else if err := os.Remove(filepath.Join(home, modelFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return inst, err
	}
	env := fmt.Appendf(nil, "FARTEX_VERSION=%s\nFARTEX_PORT=%d\nFARTEX_DETECT_CPUS=%d\n", release, port, defaultDetectCPUs)
	env = fmt.Appendf(env, "FARTEX_REACH_APPROVAL_GID=%d\n", reachApprovalGroup(inst.approvalRootless))
	if state.EndpointAddress != "" {
		env = fmt.Appendf(env, "FARTEX_ENDPOINT_ADDRESS=%s\nFARTEX_ENDPOINT_BIND=%s\n",
			endpointURLHost(state.EndpointAddress), endpointBind(state.EndpointAddress))
		if err := writeStateFile(home, endpointFile, []byte(kit.Endpoint), false); err != nil {
			return inst, err
		}
	} else if err := os.Remove(filepath.Join(home, endpointFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return inst, err
	}
	if err := writeStateFile(home, "compose.env", env, false); err != nil {
		return inst, err
	}
	if inst.state == nil || *inst.state != state || inst.droppedAddress != "" {
		data, err := json.MarshalIndent(state, "", "  ")
		if err != nil {
			return inst, err
		}
		if err := writeStateFile(home, "state.json", append(data, '\n'), false); err != nil {
			return inst, err
		}
	}
	inst.state = &state
	inst.droppedAddress = ""
	return inst, nil
}

// Preserve only operator registrations. Rebuild all other fields from the kit
// so a stale path cannot cross a storage or database boundary on upgrade.
func saveConnectorsConfig(home string) error {
	path := filepath.Join(home, connectorsFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return writeStateFile(home, connectorsFile, []byte(connectorsConfig), true)
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 || checkStateOwner(path, info, false) != nil {
		return errors.New("invalid connector configuration file")
	}
	file, err := openStateCreationRecord(path)
	if err != nil {
		return err
	}
	defer file.Close()
	if opened, err := file.Stat(); err != nil || !os.SameFile(info, opened) {
		return errors.New("connector configuration changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, 1<<20))
	if err != nil {
		return err
	}
	var old, current map[string]json.RawMessage
	if json.Unmarshal(data, &old) != nil || old == nil || json.Unmarshal([]byte(connectorsConfig), &current) != nil {
		return errors.New("invalid connector configuration")
	}
	for _, name := range []string{"ssh_users", "ssh_ordinary_sha256", "kubernetes"} {
		if value, ok := old[name]; ok {
			current[name] = value
		}
	}
	data, err = json.MarshalIndent(current, "", "  ")
	if err != nil || len(data) >= 1<<20 {
		return errors.New("invalid connector configuration")
	}
	return writeStateFile(home, connectorsFile, append(data, '\n'), true)
}

// kitText is the kit file. With local images the third-party image lines lose
// their digest pins: the bundle checksum and the image ID check pin them instead.
func kitText(local bool) string {
	if !local {
		return kit.Kit
	}
	return digestPin.ReplaceAllString(kit.Kit, "${1}")
}

var digestPin = regexp.MustCompile(`(image:[ \t]*\S+?)@sha256:[0-9a-f]{64}`)

func writeStateFile(home, name string, data []byte, secret bool) error {
	file, err := os.CreateTemp(home, "."+name+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if name == connectorsFile {
		if err := protectReachApprovalKey(file); err != nil {
			return err
		}
	} else if secret {
		if err := protectSecret(file); err != nil {
			return err
		}
	}
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return moveStateFile(file.Name(), filepath.Join(home, name))
}

func lockInstallation(home string) (*os.File, error) {
	return lockState(home, false)
}

func lockState(home string, forUpdate bool) (*os.File, error) {
	if err := validateStateHome(home); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(home, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(file); err != nil {
		file.Close()
		return nil, err
	}
	if !forUpdate && pendingRestore(home) {
		file.Close()
		return nil, errors.New("an update has a pending restore")
	}
	return file, nil
}

// validEndpointAddress accepts a host name or an IP address, and nothing else:
// no scheme, port, path, space or zone. The value goes into a compose file and
// into the address that endpoints connect to.
func validEndpointAddress(address string) bool {
	_, ok := endpointIP(address)
	return ok
}

// endpointIP reads the address and says whether it may be used. Only a literal
// IP address is accepted, because the address is also the address that the
// endpoint port is bound to: a host name would have to be bound to every
// interface. An unspecified address (also in the IPv4-mapped form), a loopback
// address and a multicast address are no use for endpoints, and an address with
// a zone names an interface, not a place on the network.
func endpointIP(address string) (netip.Addr, bool) {
	if address == "" || len(address) > 45 || strings.TrimSpace(address) != address {
		return netip.Addr{}, false
	}
	ip, err := netip.ParseAddr(address)
	if err != nil || ip.Zone() != "" {
		return netip.Addr{}, false
	}
	ip = ip.Unmap()
	if ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() {
		return netip.Addr{}, false
	}
	return ip, true
}

// legacyHostName is true for a saved value that an earlier version accepted: a
// host name made of letters, digits, dots and hyphens.
func legacyHostName(address string) bool {
	if address == "" || len(address) > 253 {
		return false
	}
	for _, r := range address {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-':
		default:
			return false
		}
	}
	for _, label := range strings.Split(address, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
	}
	return true
}

// endpointURLHost is the address as it is written in a URL.
func endpointURLHost(address string) string {
	if ip, ok := endpointIP(address); ok {
		if ip.Is6() {
			return "[" + ip.String() + "]"
		}
		return ip.String()
	}
	return address
}

// canonicalEndpoint is the plain form of a valid address: an IPv4-mapped address
// becomes the IPv4 address. A value that is not valid is returned as it is.
func canonicalEndpoint(address string) string {
	if ip, ok := endpointIP(address); ok {
		return ip.String()
	}
	return address
}

// endpointBind is the host address the endpoint port is published on: exactly
// the given IP address.
func endpointBind(address string) string {
	if ip, ok := endpointIP(address); ok {
		return endpointURLHost(ip.String())
	}
	// Not reachable for a validated address. Bind to nothing that others can reach.
	return "127.0.0.1"
}
