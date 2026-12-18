package launcher

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/release"
	"github.com/oguzhanf/fartex/internal/safetext"
	"github.com/oguzhanf/fartex/internal/version"
)

const startupTimeout = 180 * time.Second

// pollInterval is a variable so tests can shorten it.
var pollInterval = time.Second

type Launcher struct {
	custody  CaseCustody
	runner   Runner
	out      io.Writer
	runtime  containerRuntime
	portFree func(int) bool
	diskFree func(string) (uint64, error)
	internet func(context.Context) bool
	ready    func(context.Context, string) bool
	// in is standard input. stdinTTY says whether it is a terminal, and hiddenPrompt
	// asks for a line with the echo turned off (used for the model credential).
	in           io.Reader
	stdinTTY     func() bool
	hiddenPrompt func(out io.Writer, prompt string) (string, error)

	// The fields below belong to the installer (install.go, doctor.go).
	goos, goarch    string
	sleep           func(time.Duration)
	probeHost       func(ctx context.Context, base string) (reachable bool, serverDate time.Time)
	now             func() time.Time
	lookPath        func(name string) (string, error)
	getenv          func(string) string
	readFile        func(string) ([]byte, error)
	info            release.Info
	verifySignature func([]byte, []byte, string, string) error
	inReader        *bufio.Reader
	// journalAfter, when set, runs after each journal record (tests only).
	journalAfter func(seq int, event string)
	// selfPath names the running launcher file (os.Executable).
	selfPath func() (string, error)
}

func New(runner Runner, out io.Writer) *Launcher {
	l := &Launcher{
		runner: runner, out: out, runtime: dockerRuntime, portFree: canBind,
		diskFree: freeAtStateHome, internet: registryReachable, ready: portalReady,
		in: os.Stdin, stdinTTY: stdinIsTerminal, hiddenPrompt: hiddenPromptTTY,
		sleep: time.Sleep, probeHost: probeRegistryHost, now: time.Now, lookPath: exec.LookPath,
		getenv: os.Getenv, readFile: os.ReadFile, selfPath: os.Executable, verifySignature: release.VerifySignature,
	}
	l.info, _ = release.ParseInfo(version.Version, version.Registry, version.ImageDigests, version.BundleSums)
	return l
}

func (l *Launcher) Execute(ctx context.Context, args []string) int {
	if len(args) > 0 {
		switch args[0] {
		case "evidence":
			// Independent restore has no source installation or runtime.
			return l.evidenceCommand(ctx, args[1:])
		case "install", "up", "down", "status", "doctor", "login-link", "preflight", "update", "backup", "restore", "model", "uninstall", "connect", "operator", "analysis":
			home, err := stateHome()
			var access *stateAccessError
			if args[0] != "doctor" && errors.As(err, &access) {
				return l.statePermissionError(err)
			}
			if args[0] != "update" && err == nil && pendingRestore(home) {
				fmt.Fprintln(l.out, "An update has a pending restore. Run fartex update to put the previous data back first.")
				return 1
			}
		}
		switch args[0] {
		case "up", "down", "status", "login-link", "preflight", "update", "backup", "restore", "model", "operator", "analysis":
			if home, err := stateHome(); err == nil {
				if inst, err := loadInstallation(home); err == nil {
					if err := l.chooseRuntime(ctx, home, inst); err != nil {
						return l.runtimeError(err)
					}
				}
			}
		}
	}
	if len(args) > 0 && args[0] == "model" {
		return l.modelCommand(ctx, args[1:])
	}
	if len(args) > 0 && args[0] == "operator" {
		return l.operatorCommand(ctx, args[1:])
	}
	if len(args) > 0 && args[0] == "analysis" {
		return l.analysisCommand(ctx, args[1:])
	}
	if code, handled := l.installerCommand(ctx, args); handled {
		return code
	}
	if len(args) == 0 || (args[0] != "up" && args[0] != "preflight" && len(args) != 1) {
		return l.usage()
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(l.out, version.Version)
		return 0
	case "preflight", "up", "down", "status", "login-link":
	default:
		return l.usage()
	}

	var options upOptions
	if args[0] == "up" || args[0] == "preflight" {
		var ok bool
		var message string
		options, ok, message = parseUpOptions(args[1:])
		if !ok {
			if message != "" {
				fmt.Fprintln(l.out, message)
				return 2
			}
			return l.usage()
		}
	}
	home, err := stateHome()
	if err != nil {
		fmt.Fprintln(l.out, "The Fartex state directory could not be located. Set FARTEX_HOME to a valid directory.")
		return 1
	}
	removeStaleSignInPages(home)
	inst, err := loadInstallation(home)
	if err != nil {
		return l.stateError()
	}
	switch args[0] {
	case "up":
		return l.up(ctx, home, inst, options)
	case "down":
		return l.down(ctx, home, inst)
	case "status":
		return l.status(ctx, home, inst)
	case "preflight":
		result := l.preflight(ctx, home, options.portFor(inst), inst.state != nil)
		if !l.showChecks(result) {
			return 1
		}
		fmt.Fprintln(l.out, "Preflight passed.")
		return 0
	case "login-link":
		return l.loginLink(ctx, home, inst)
	}
	return l.usage()
}

func (l *Launcher) usage() int {
	fmt.Fprintln(l.out, "Usage: fartex <command>\n\n"+
		"Install and run:\n"+
		"  install [--yes] [--bundle FILE] [--host USER@SERVER]                install Fartex (guided, undoable)\n"+
		"  doctor [--json] [--fix]                                             check this machine\n"+
		"  up | down | status | login-link | connect                            start, stop, look at, sign in\n"+
		"  analysis start|stop                                                control the enabled analysis fleet\n"+
		"Look after it:\n"+
		"  operator add|list|disable|link                                      manage local operator identities\n"+
		"  update [--check] [--allow-downgrade]   backup   restore FILE   uninstall [--remove-data]\n"+
		"  evidence export --out PATH | evidence verify-restore --input PATH --target EMPTY-DIR\n"+
		"  bundle create|verify   model set|status|check|remove   preflight   version")
	return 2
}

type upOptions struct {
	port   int
	noOpen bool
	// endpoint is the IP address that endpoints connect to. The Velociraptor
	// frontend port is published on exactly that address. clearEndpoint removes it.
	endpoint      string
	clearEndpoint bool
}

const invalidEndpointMessage = "The endpoint address is not valid. Give a literal IP address that other machines can reach, for example fartex up --endpoint-address 192.0.2.10. A host name, 0.0.0.0, a loopback address and a multicast address are not accepted."

const invalidPortMessage = "The port is not valid. Use a whole number from 1 to 65535, for example fartex up --port 7781."

// parseUpOptions returns the options, whether they are valid, and a plain
// message to show instead of the usage line when one applies.
func parseUpOptions(args []string) (upOptions, bool, string) {
	var options upOptions
	var portText string
	flags := flag.NewFlagSet("up", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&portText, "port", "", "portal port")
	flags.BoolVar(&options.noOpen, "no-open", false, "skip opening the browser")
	flags.StringVar(&options.endpoint, "endpoint-address", "", "IP address of endpoints")
	flags.BoolVar(&options.clearEndpoint, "clear-endpoint-address", false, "stop publishing the endpoint port")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return options, false, ""
	}
	endpointGiven := false
	flags.Visit(func(f *flag.Flag) { endpointGiven = endpointGiven || f.Name == "endpoint-address" })
	if endpointGiven {
		if options.clearEndpoint {
			return options, false, ""
		}
		if !validEndpointAddress(options.endpoint) {
			return options, false, invalidEndpointMessage
		}
		options.endpoint = canonicalEndpoint(options.endpoint)
	}
	given := false
	flags.Visit(func(f *flag.Flag) { given = given || f.Name == "port" })
	if given {
		port, err := strconv.Atoi(portText)
		if err != nil || !validPort(port) {
			return options, false, invalidPortMessage
		}
		options.port = port
	}
	return options, true, ""
}

func (inst installation) port() int {
	if inst.state != nil {
		return inst.state.Port
	}
	return defaultPort
}

func (options upOptions) portFor(inst installation) int {
	if options.port != 0 {
		return options.port
	}
	return inst.port()
}

func (l *Launcher) showChecks(result preflightResult) bool {
	for _, check := range result.checks {
		if check.OK {
			continue
		}
		if check.ID == "internet" {
			fmt.Fprint(l.out, "Warning. ")
		}
		fmt.Fprintln(l.out, check.Problem, check.Fix)
	}
	return result.passes()
}

func (l *Launcher) stateError() int {
	fmt.Fprintln(l.out, "The Fartex installation files could not be read. Check access to the state directory and restore any missing or damaged files from backup.")
	return 1
}

func (l *Launcher) up(ctx context.Context, home string, inst installation, options upOptions) int {
	started := time.Now()
	if !l.showChecks(l.preflight(ctx, home, options.portFor(inst), inst.state != nil)) {
		return 1
	}
	if err := ensureStateHome(home); err != nil {
		fmt.Fprintln(l.out, "The Fartex state directory could not be created. Check write access or set FARTEX_HOME to a writable directory.")
		return 1
	}
	lock, err := lockInstallation(home)
	if err != nil {
		return l.lockError()
	}
	defer lock.Close()

	inst, err = loadInstallation(home)
	if err != nil {
		return l.stateError()
	}
	analysis, err := l.analysisSelection(ctx, inst)
	if err != nil {
		fmt.Fprintln(l.out, err.Error())
		return 1
	}
	inst.useAnalysis = &analysis
	port := options.portFor(inst)
	url := portalURL(port)
	if inst.droppedAddress != "" {
		fmt.Fprintf(l.out, "The saved endpoint address %s is a host name. Fartex accepts only an IP address now, so the endpoint port is not published. To publish it, run fartex up --endpoint-address with the IP address of this machine.\n", inst.droppedAddress)
	}
	var services map[string]serviceStatus
	if inst.state != nil {
		if err := l.projectOwner(ctx, home, inst, false); err != nil {
			fmt.Fprintln(l.out, "The existing Fartex project does not belong to this state folder.")
			return 1
		}
		var ok bool
		services, ok = l.services(ctx, home)
		if !ok {
			return l.statusError()
		}
	}
	apiPort := services["api"].publishedPort()
	if apiPort != 0 && apiPort != port {
		fmt.Fprintf(l.out, "Fartex is using port %d. Run fartex down, then run fartex up --port %d.\n", apiPort, port)
		return 1
	}
	if check := l.checkPort(port, apiPort); !check.OK {
		fmt.Fprintln(l.out, check.Problem, check.Fix)
		return 1
	}
	if allHealthy(services) && apiPort == port && inst.state != nil && inst.state.Analysis == analysis && !options.changesEndpoint(inst) && secretsComplete(home) && l.ready(ctx, url) {
		if analysis {
			l.startAnalysis(ctx, home)
		}
		fmt.Fprintf(l.out, "Fartex is already running at %s.\n", url)
		l.signIn(ctx, home, url, options.noOpen)
		return 0
	}
	if !l.checkResources(ctx, home, inst) {
		return 1
	}
	if err := l.projectOwner(ctx, home, inst, false); err != nil {
		fmt.Fprintln(l.out, "The existing Fartex project does not belong to this state folder.")
		return 1
	}
	if !l.checkImage(ctx, inst) {
		return 1
	}
	if !analysis && inst.state != nil && inst.state.Analysis {
		if err := l.stopAnalysis(ctx, home); err != nil {
			fmt.Fprintln(l.out, err.Error())
			return 1
		}
	}
	if inst.state == nil || inst.state.Images.API == apiImage+l.info.Version {
		inst.imagePins = l.releaseImagePins()
	}
	inst.useRuntime = l.runtime
	inst, err = l.saveInstallation(ctx, home, inst, port, version.Version, endpointRequest{address: options.endpoint, clear: options.clearEndpoint})
	if err != nil {
		fmt.Fprintln(l.out, "The Fartex installation files could not be saved. Check that you have write access to the state directory and can protect its files.")
		return 1
	}

	startup, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	result := l.compose(startup, home, "up", "-d")
	if !result.ok() {
		l.showComposeError(result.stderr, inst.secrets())
		return l.rollback(ctx, home, inst.secrets(), "", result)
	}
	ready, failed := l.waitReady(startup, home, url, port)
	if !ready {
		return l.rollback(ctx, home, inst.secrets(), failed, result)
	}
	fmt.Fprintf(l.out, "Fartex started in %s. Open %s.\n", time.Since(started).Round(time.Second), url)
	if inst.state != nil && inst.state.EndpointAddress != "" {
		fmt.Fprintf(l.out, "Warning: port 8000 at %s is now reachable from the network. Any machine that holds the client configuration can enrol as an endpoint.\n",
			net.JoinHostPort(inst.state.EndpointAddress, "8000"))
	}
	l.signIn(ctx, home, url, options.noOpen)
	return 0
}

// changesEndpoint reports whether the options change the saved endpoint
// address. Such a start must not be skipped as "already running".
func (options upOptions) changesEndpoint(inst installation) bool {
	saved := ""
	if inst.state != nil {
		saved = inst.state.EndpointAddress
	}
	switch {
	case options.clearEndpoint:
		return saved != ""
	case options.endpoint != "":
		return options.endpoint != saved
	}
	return false
}

func allHealthy(services map[string]serviceStatus) bool {
	return kitHealthy(services, serviceNames[:])
}

func kitHealthy(services map[string]serviceStatus, required []string) bool {
	for _, name := range initServices {
		if init, present := services[name]; present && !init.finished() {
			return false
		}
	}
	for _, service := range required {
		if !services[service].healthy() {
			return false
		}
	}
	return true
}

func (l *Launcher) checkImage(ctx context.Context, inst installation) bool {
	return l.checkKitImages(ctx, inst, true)
}

func (l *Launcher) checkKitImages(ctx context.Context, inst installation, withConnectors bool) bool {
	api := apiImage + version.Version
	collector := collectorImage + version.Version
	detect := detectImage + version.Version
	gateway := gatewayImage + version.Version
	agents := agentsImage + version.Version
	if inst.state != nil {
		api = inst.state.Images.API
		collector = inst.state.Images.Collector
		if collector == "" {
			collector = collectorImage + strings.TrimPrefix(api, apiImage)
		}
		detect = inst.state.Images.Detect
		if detect == "" {
			detect = detectImage + strings.TrimPrefix(api, apiImage)
		}
		gateway = inst.state.Images.Gateway
		if gateway == "" {
			gateway = gatewayImage + strings.TrimPrefix(api, apiImage)
		}
		agents = inst.state.Images.Agents
		if agents == "" {
			agents = agentsImage + strings.TrimPrefix(api, apiImage)
		}
	}
	images := []struct{ tag, dockerfile string }{
		{api, "api"},
		{collector, "collector"},
		{detect, "detect"},
		{gateway, "gateway"},
		{agents, "agents"},
		{connectorsImage + strings.TrimPrefix(api, apiImage), "connectors"},
	}
	ok := true
	for i, image := range images {
		if image.dockerfile == "connectors" && !withConnectors {
			continue
		}
		var expected, manifest string
		if inst.state != nil {
			expected = inst.state.ImageConfigs[i]
			manifest = inst.state.ImageManifests[i]
		}
		if image.tag == "fartex-"+image.dockerfile+":"+l.info.Version {
			if pin, exists := l.info.Image(image.dockerfile); exists {
				expected = pin.Config
				manifest = pin.Manifest
			}
		}
		var id string
		var present bool
		pinned := expected != "" || manifest != ""
		if !pinned {
			inspect, cancel := context.WithTimeout(ctx, commandTimeout)
			present = l.containerCommand(inspect, "image", "inspect", image.tag).ok()
			cancel()
		} else {
			id, present = l.imageID(ctx, image.tag)
		}
		if !present {
			fmt.Fprintf(l.out, "The Fartex image %s is not present on this machine. Build it with: docker build -f build/%s.Dockerfile --target runtime -t %s .\n", image.tag, image.dockerfile, image.tag)
			ok = false
			continue
		}
		// A pinned OCI manifest also pins its configuration by digest.
		if pinned && id != expected && id != manifest {
			fmt.Fprintf(l.out, "The Fartex image %s does not match the expected configuration digest.\n", image.tag)
			ok = false
		}
	}
	return ok
}

type imagePins struct {
	configs           [6]string
	manifests         [6]string
	analysisConfigs   [3]string
	analysisManifests [3]string
}

func (l *Launcher) releaseImagePins() *imagePins {
	if !l.info.HasDigests() {
		return nil
	}
	var pins imagePins
	for i, service := range release.Services {
		pin, _ := l.info.Image(service)
		pins.configs[i] = pin.Config
		pins.manifests[i] = pin.Manifest
	}
	for i, service := range analysisServices {
		pin, _ := l.info.Image(service)
		pins.analysisConfigs[i] = pin.Config
		pins.analysisManifests[i] = pin.Manifest
	}
	return &pins
}

func (l *Launcher) checkAnalysisImages(ctx context.Context, inst installation) bool {
	version := strings.TrimPrefix(inst.state.Images.API, apiImage)
	for i, service := range analysisServices {
		tag := "fartex-" + service + ":" + version
		id, present := l.imageID(ctx, tag)
		if !present {
			fmt.Fprintf(l.out, "The optional image %s is missing. Install an amd64 release that includes analysis.\n", tag)
			return false
		}
		config, manifest := inst.state.AnalysisConfigs[i], inst.state.AnalysisManifests[i]
		if version != "dev" && (config == "" || manifest == "" || (id != config && id != manifest)) {
			fmt.Fprintf(l.out, "The optional image %s does not match a pinned release digest.\n", tag)
			return false
		}
	}
	return true
}

func (l *Launcher) checkResources(ctx context.Context, home string, inst installation) bool {
	resources := []struct{ kind, name string }{
		{"volume", "fartex-ledger"},
		{"volume", "fartex-evidence"},
		{"volume", "fartex-vr-config"},
		{"volume", "fartex-vr-data"},
		{"volume", "fartex-collector-keys"},
		{"volume", "fartex-vr-client"},
		{"volume", "fartex-broker"},
		{"volume", "fartex-collected"},
		{"volume", "fartex-restricted"},
		{"volume", "fartex-import"},
		{"network", "fartex_connectors"},
		{"network", "fartex_default"},
		{"network", "fartex_detect"},
		{"network", "fartex_agents"},
		{"network", "fartex_gateway"},
	}
	// The network with a route out exists only with a model.
	if modelConfigured(home) {
		resources = append(resources, struct{ kind, name string }{"network", "fartex_egress"})
	}
	for _, resource := range resources {
		exists, err := l.checkResource(ctx, resource.kind, resource.name)
		switch {
		case errors.Is(err, errResourceOwner):
			fmt.Fprintf(l.out, "The Docker %s %s belongs to another project or has no project label. Choose a Docker engine where the name is available.\n", resource.kind, resource.name)
			return false
		case err != nil:
			fmt.Fprintf(l.out, "Fartex could not check its Docker %s. Check that Docker is running and try again.\n", resource.kind)
			return false
		case exists && resource.name == "fartex-ledger" && inst.password == "":
			fmt.Fprintln(l.out, "Fartex found an existing database volume without its password file. Set FARTEX_HOME to the original state directory or restore its secrets.env from backup.")
			return false
		}
	}
	return true
}

// showComposeError prints the last lines of the Compose error output, with
// the generated password removed.
func (l *Launcher) showComposeError(stderr string, secrets []string) {
	text := strings.Trim(strings.ReplaceAll(redact(stderr, secrets...), "\r\n", "\n"), " \n")
	if text == "" {
		return
	}
	fmt.Fprintln(l.out, "Docker Compose reported this error:")
	writeDiagnosticTail(l.out, text)
	if l.isPodman() && strings.Contains(text, "unknown mount option") {
		fmt.Fprintln(l.out, "This Podman does not accept a tmpfs option that Fartex uses for the private scratch folders of its services (Fartex gives them to the service user with the option U). Fartex needs Podman 4.9 or newer: update Podman with your package manager and run Fartex again. Another way: use Docker, or install on another machine with: fartex install --host user@server")
	}
}

func (l *Launcher) waitReady(ctx context.Context, home, url string, port int) (bool, string) {
	required := installedServices(home)
	stopProbes := l.watchPodmanHealth(ctx, home)
	defer stopProbes()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	var latest map[string]serviceStatus
	waiting := map[string]bool{}
	announced := map[string]bool{}
	for ctx.Err() == nil {
		if services, ok := l.services(ctx, home); ok {
			latest = services
			for _, name := range initServices {
				init, present := services[name]
				if !present {
					continue
				}
				switch {
				case init.initFailed():
					return false, name
				case init.finished():
					if !announced[name] {
						announced[name] = true
						fmt.Fprintf(l.out, "The %s service finished.\n", name)
					}
				case !waiting[name]:
					waiting[name] = true
					fmt.Fprintf(l.out, "Waiting for the %s service to finish.\n", name)
				}
			}
			for _, service := range required {
				if services[service].failed() {
					return false, service
				}
				switch {
				case services[service].healthy() && !announced[service]:
					announced[service] = true
					fmt.Fprintf(l.out, "The %s service is healthy.\n", service)
				case !services[service].healthy() && !waiting[service]:
					waiting[service] = true
					fmt.Fprintf(l.out, "Waiting for the %s service to become healthy.\n", service)
				}
			}
			if kitHealthy(services, required) && services["api"].publishedPort() == port && l.ready(ctx, url) {
				return true, ""
			}
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	// Name the first service in start order that is not healthy.
	if latest != nil {
		for _, name := range initServices {
			if init, present := latest[name]; present && !init.finished() {
				return false, name
			}
		}
		for _, service := range required {
			if !latest[service].healthy() {
				return false, service
			}
		}
	}
	return false, "api"
}

func (l *Launcher) rollback(ctx context.Context, home string, secrets []string, failed string, result commandResult) int {
	cleanup := context.WithoutCancel(ctx)
	diagnostics, cancel := context.WithTimeout(cleanup, commandTimeout)
	if failed == "" {
		services, _ := l.services(diagnostics, home)
		failed = failedService(services, result.stdout+"\n"+result.stderr)
	}
	switch failed {
	case "":
		fmt.Fprintln(l.out, "Fartex could not start. Review the service logs below.")
	case "ledger-init":
		fmt.Fprintln(l.out, "The database setup step (ledger-init) failed, so Fartex did not start. Review its logs below.")
	case "collector-init":
		fmt.Fprintln(l.out, "The Velociraptor setup step (collector-init) failed, so Fartex did not start. Review its logs below.")
	default:
		fmt.Fprintf(l.out, "The %s service did not start or become ready. Review its logs below.\n", failed)
	}
	for _, service := range append(slices.Clone(initServices[:]), serviceNames[:]...) {
		if failed == "" || service == failed {
			l.showLogs(diagnostics, home, service, secrets)
		}
	}
	cancel()

	down, stop := context.WithTimeout(cleanup, 30*time.Second)
	defer stop()
	if l.compose(down, home, "down").ok() {
		fmt.Fprintln(l.out, "Fartex stopped its containers and kept the database data. Fix the service problem, then run fartex up again.")
	} else {
		fmt.Fprintln(l.out, "Fartex could not stop all its containers. Start Docker if needed, then run fartex down.")
	}
	return 1
}

func failedService(services map[string]serviceStatus, output string) string {
	for _, name := range initServices {
		if services[name].initFailed() {
			return name
		}
	}
	for _, service := range serviceNames {
		if services[service].failed() {
			return service
		}
	}
	lines := strings.Split(strings.ToLower(output), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.Contains(line, "error") && !strings.Contains(line, "failed") &&
			!strings.Contains(line, "unhealthy") && !strings.Contains(line, "denied") && !strings.Contains(line, "didn't complete") {
			continue
		}
		// The init step is checked first: "fartex-collector" is also the start of
		// "fartex-collector-init".
		for _, service := range append(slices.Clone(initServices[:]), serviceNames[:]...) {
			if strings.Contains(line, "fartex-"+service+"-") || strings.HasPrefix(line, service+" ") ||
				strings.Contains(line, "service \""+service+"\"") || strings.Contains(line, "fartex-"+service+" ") {
				return service
			}
		}
	}
	return ""
}

func (l *Launcher) showLogs(ctx context.Context, home, service string, secrets []string) {
	logs := l.compose(ctx, home, "logs", "--no-color", "--tail", "20", service)
	output := strings.TrimRight(strings.ReplaceAll(redact(logs.stdout, secrets...), "\r\n", "\n"), "\n")
	if output == "" {
		fmt.Fprintf(l.out, "No logs are available for the %s service.\n", service)
		return
	}
	fmt.Fprintf(l.out, "Recent logs for the %s service\n", service)
	writeDiagnosticTail(l.out, output)
}

func writeDiagnosticTail(out io.Writer, text string) {
	const maxLineBytes = 2048
	lines := strings.Split(text, "\n")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	for _, line := range lines {
		fmt.Fprintln(out, safetext.Terminal(line, maxLineBytes))
	}
}

func redact(text string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	return text
}

func (l *Launcher) down(ctx context.Context, home string, inst installation) int {
	if inst.state == nil {
		fmt.Fprintln(l.out, "Fartex has no saved installation to stop.")
		return 0
	}
	lock, err := lockInstallation(home)
	if err != nil {
		return l.lockError()
	}
	defer lock.Close()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// --remove-orphans also removes a development endpoint container that was
	// added from outside the kit file, so the project network can be removed.
	if !l.compose(ctx, home, "down", "--remove-orphans").ok() {
		fmt.Fprintln(l.out, "Fartex could not stop its containers. Check that Docker is running, then run fartex down again.")
		return 1
	}
	fmt.Fprintln(l.out, "Fartex stopped. The database data is kept.")
	return 0
}

func (l *Launcher) lockError() int {
	fmt.Fprintln(l.out, "The Fartex state directory could not be locked. Wait for any other Fartex command to finish and check that the directory is writable.")
	return 1
}

func (l *Launcher) status(ctx context.Context, home string, inst installation) int {
	var services map[string]serviceStatus
	if inst.state != nil {
		var ok bool
		services, ok = l.services(ctx, home)
		if !ok {
			return l.statusError()
		}
	}
	for _, service := range serviceNames {
		fmt.Fprintf(l.out, "%s is %s.\n", service, services[service].description())
	}
	if inst.state != nil && inst.state.Analysis {
		for _, service := range analysisServices {
			fmt.Fprintf(l.out, "%s is %s.\n", service, services[service].description())
		}
	}
	return 0
}

func (l *Launcher) statusError() int {
	fmt.Fprintln(l.out, "Fartex could not get its service status. Check that Docker is running and the Fartex state directory contains its Compose files.")
	return 1
}

func (l *Launcher) doctor(ctx context.Context, home string, inst installation, stateErr error) int {
	result := l.preflight(ctx, home, inst.port(), stateErr == nil && inst.state != nil)
	passed := l.showChecks(result)
	var status int
	if stateErr != nil {
		status = l.stateError()
	} else {
		status = l.status(ctx, home, inst)
	}
	fmt.Fprintf(l.out, "Fartex version %s\n", version.Version)
	if result.dockerVersion != "" {
		fmt.Fprintln(l.out, redact(result.dockerVersion, inst.secrets()...))
	}
	if result.composeVersion != "" {
		fmt.Fprintf(l.out, "Docker Compose version %s\n", redact(result.composeVersion, inst.secrets()...))
	}
	if !passed || status != 0 {
		return 1
	}
	return 0
}

func portalURL(port int) string {
	return fmt.Sprintf("http://127.0.0.1:%d", port)
}

// maybeOpen opens a plain portal address, one that holds no token, in the browser.
func (l *Launcher) maybeOpen(ctx context.Context, url string, skip bool) {
	if skip {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	if !openBrowser(ctx, l.runner, url) {
		fmt.Fprintf(l.out, "Fartex could not open your browser. Open %s in a browser.\n", url)
	}
}

// Older launchers used a temporary redirect page. Allow an old process to
// finish before removing any page it left behind.
const signInPageAge = 30 * time.Second

const signInPagePattern = "signin-*.html"

// removeStaleSignInPages removes redirect pages that an earlier run left behind.
func removeStaleSignInPages(home string) {
	matches, _ := filepath.Glob(filepath.Join(home, signInPagePattern))
	for _, match := range matches {
		if info, err := os.Lstat(match); err == nil && time.Since(info.ModTime()) > signInPageAge {
			_ = os.Remove(match)
		}
	}
}

var readyClient = &http.Client{
	Transport: &http.Transport{},
	Timeout:   2 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func portalReady(ctx context.Context, url string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/readyz", nil)
	if err != nil {
		return false
	}
	resp, err := readyClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// loginTokenShape is what fartex-api login-link prints: 32 random bytes in
// unpadded base64url. Anything else is an error message, and is never shown.
var loginTokenShape = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

const loginLinkTimeout = 30 * time.Second

// loginURL asks the api container for a sign-in link and builds the URL. The
// token goes in the fragment, so no request line or proxy log holds it. The
// token is not written to any file. When the command fails, none of its output
// is printed.
func (l *Launcher) loginURL(ctx context.Context, home string, port int) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, loginLinkTimeout)
	defer cancel()
	result := l.compose(ctx, home, "exec", "-T", "api", "/app/fartex-api", "login-link")
	if !result.ok() {
		return "", false
	}
	return signInURL(port, result.stdout)
}

func signInURL(port int, output string) (string, bool) {
	token := strings.TrimSpace(output)
	if !loginTokenShape.MatchString(token) {
		return "", false
	}
	return fmt.Sprintf("%s/login#token=%s", portalURL(port), token), true
}

// signIn prints the one-time link and opens the plain portal address.
func (l *Launcher) signIn(ctx context.Context, home, url string, skipOpen bool) {
	if link, ok := l.loginURL(ctx, home, portFromURL(url)); ok {
		l.printLoginLink(link)
	} else {
		fmt.Fprintln(l.out, "Fartex is running, but it could not create a sign-in link. Run: fartex login-link")
	}
	l.maybeOpen(ctx, url, skipOpen)
}

func portFromURL(url string) int {
	_, text, _ := strings.Cut(strings.TrimPrefix(url, "http://"), ":")
	port, _ := strconv.Atoi(text)
	return port
}

func (l *Launcher) loginLink(ctx context.Context, home string, inst installation) int {
	port, ok := l.runningAPIPort(ctx, home, inst)
	if !ok {
		return 1
	}
	link, ok := l.loginURL(ctx, home, port)
	if !ok {
		fmt.Fprintln(l.out, "Fartex could not create a sign-in link. Check that Fartex is ready with: fartex status. Then try again.")
		return 1
	}
	l.printLoginLink(link)
	return 0
}

func (l *Launcher) runningAPIPort(ctx context.Context, home string, inst installation) (int, bool) {
	if inst.state == nil {
		fmt.Fprintln(l.out, "Fartex is not set up here yet. Run: fartex up")
		return 0, false
	}
	services, ok := l.services(ctx, home)
	if !ok {
		l.statusError()
		return 0, false
	}
	if !services["api"].healthy() {
		fmt.Fprintln(l.out, "Fartex is not running. Run: fartex up")
		return 0, false
	}
	port := services["api"].publishedPort()
	if port == 0 {
		port = inst.port()
	}
	return port, true
}

func (l *Launcher) printLoginLink(link string) {
	fmt.Fprintf(l.out, "Sign in: %s\nThis link works once and expires in 10 minutes.\n", link)
}
