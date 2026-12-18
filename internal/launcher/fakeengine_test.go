package launcher

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/release"
)

// fakeEngine is a Docker or Podman engine that keeps state: images, volumes,
// networks, containers. It answers the commands that the installer sends and
// lets a test inject the failures that real engines give.
type fakeEngine struct {
	mu   sync.Mutex
	have map[string]bool // executables that exist: docker, podman
	// podmanStrict makes Podman refuse short image names, as Podman does when the machine
	// defines no unqualified-search registries (Debian).
	podmanStrict bool
	// daemonUp says whether the engine answers.
	daemonUp bool
	// infoExitsZero makes "info --format" print the connection error and still
	// exit 0 when the engine is down. Docker 26 does this.
	infoExitsZero  bool
	infoStderr     string
	version        map[string]string
	composeVersion string
	// composeProvider names the program behind "compose": "" or "docker-compose" (Compose v2) or "podman-compose".
	composeProvider string
	memory          string
	arch            string
	images          map[string]string // reference -> ID
	registry        map[string]string // reference -> ID that a pull gives
	registryUp      bool
	pullTransient   int
	pullErr         string
	pullFailRef     string // fail permanently for this reference (substring)
	volumes         map[string]string
	networks        map[string]string
	containers      map[string]bool
	stackUp         bool
	upErr           string
	unhealthy       bool
	calls           [][]string
	// hook may handle any command first.
	hook func(args []string) (stdout, stderr string, code int, handled bool)
	// db and evidence are the data of the installation.
	db         string
	evidence   map[string]string
	collected  map[string]string
	restricted map[string]string
	// The offline archive listing and text extraction can be varied independently.
	failRestore   bool
	dumpListing   string
	dumpRows      string
	restoreScript []byte
	// runningVersion is the version that the last "up" started. migrateOn is a
	// version whose first start changes the database. unhealthyVersion never
	// becomes healthy.
	runningVersion, migrateOn, unhealthyVersion string
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{
		have: map[string]bool{"docker": true}, daemonUp: true,
		version:        map[string]string{"docker": "Docker version 28.0.0, build abc", "podman": "podman version 5.4.0"},
		composeVersion: "2.40.0", memory: "17179869184", arch: "x86_64",
		images: map[string]string{}, registry: map[string]string{}, registryUp: true,
		volumes: map[string]string{}, networks: map[string]string{}, containers: map[string]bool{},
	}
}

var errNotFound = errors.New("executable file not found")

func (e *fakeEngine) count(sub ...string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, call := range e.calls {
		if hasSeq(call, sub) {
			n++
		}
	}
	return n
}

func hasSeq(call, sub []string) bool {
	for i := 0; i+len(sub) <= len(call); i++ {
		if strings.Join(call[i:i+len(sub)], "\x00") == strings.Join(sub, "\x00") {
			return true
		}
	}
	return false
}

func (e *fakeEngine) fartexResources() []string {
	var out []string
	for name, project := range e.volumes {
		if project == "fartex" {
			out = append(out, "volume:"+name)
		}
	}
	for name, project := range e.networks {
		if project == "fartex" {
			out = append(out, "network:"+name)
		}
	}
	for id := range e.containers {
		out = append(out, "container:"+id)
	}
	sort.Strings(out)
	return out
}

func (e *fakeEngine) Run(_ context.Context, name string, args ...string) (string, string, int, error) {
	name = filepath.Base(name)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, append([]string{name}, args...))
	if name == "docker-compose" && len(args) == 1 && args[0] == "version" {
		if e.composeProvider == "podman-compose" {
			return "podman-compose version 1.6.0", "", 0, nil
		}
		return "Docker Compose version v2.26.1", "", 0, nil
	}
	if !e.have[name] {
		return "", "", -1, errNotFound
	}
	if e.hook != nil {
		if out, errText, code, handled := e.hook(args); handled {
			var err error
			if code != 0 {
				err = errors.New("exit status")
			}
			return out, errText, code, err
		}
	}
	fail := func(text string) (string, string, int, error) { return "", text, 1, errors.New("exit status 1") }
	if len(args) == 0 {
		return fail("no command")
	}
	if args[0] == "--version" {
		return e.version[name] + "\n", "", 0, nil
	}
	if !e.daemonUp && e.infoExitsZero && args[0] == "info" {
		return "0\n", "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?", 0, nil
	}
	if !e.daemonUp && args[0] != "compose" || (args[0] == "compose" && !e.daemonUp && !hasSeq(args, []string{"version", "--short"})) {
		text := e.infoStderr
		if text == "" {
			text = "Cannot connect to the Docker daemon"
		}
		return fail(text)
	}
	switch args[0] {
	case "info":
		format := strings.Join(args[1:], " ")
		if strings.Contains(format, "Arch") {
			return e.arch + "\n", "", 0, nil
		}
		return e.memory + "\n", "", 0, nil
	case "image":
		switch args[1] {
		case "inspect":
			ref := args[len(args)-1]
			id, ok := e.images[ref]
			if !ok {
				return fail("Error: No such image: " + ref)
			}
			if name == "podman" {
				id = strings.TrimPrefix(id, "sha256:")
			}
			return id + "\n", "", 0, nil
		case "ls":
			var lines []string
			for ref, id := range e.images {
				if !strings.Contains(ref, "@") {
					lines = append(lines, ref+" "+id)
				}
			}
			sort.Strings(lines)
			return strings.Join(lines, "\n") + "\n", "", 0, nil
		case "rm":
			ref := args[2]
			if _, ok := e.images[ref]; !ok {
				return fail("Error: No such image: " + ref)
			}
			delete(e.images, ref)
			return "", "", 0, nil
		}
	case "pull":
		ref := args[len(args)-1]
		if e.pullErr != "" {
			return fail(e.pullErr)
		}
		if e.pullFailRef != "" && strings.Contains(ref, e.pullFailRef) {
			return fail("Error response from daemon: pull access denied for " + ref + ", repository does not exist or may require authorization")
		}
		if !e.registryUp {
			return fail("Error response from daemon: Get \"https://registry.test/v2/\": dial tcp: lookup registry.test: no such host")
		}
		if e.pullTransient > 0 {
			e.pullTransient--
			return fail("error pulling image configuration: unexpected EOF")
		}
		if name == "podman" && e.podmanStrict && isShortName(ref) {
			return fail(`Error: short-name "` + ref + `" did not resolve to an alias and no unqualified-search registries are defined in "/etc/containers/registries.conf"`)
		}
		// A reference that names Docker Hub in full is the same image as the short name.
		ref = strings.TrimPrefix(strings.TrimPrefix(ref, "docker.io/library/"), "docker.io/")
		id, ok := e.registry[ref]
		if !ok {
			return fail("Error response from daemon: manifest unknown")
		}
		e.images[ref] = id
		return "", "", 0, nil
	case "tag":
		src, dst := args[1], args[2]
		if strings.Contains(dst, "@") {
			return fail("Error response from daemon: invalid reference format")
		}
		id, ok := e.images[src]
		if !ok {
			for ref, have := range e.images {
				if have == src || strings.TrimPrefix(have, "sha256:") == strings.TrimPrefix(src, "sha256:") {
					id, ok = have, true
					_ = ref
				}
			}
		}
		if !ok {
			return fail("Error: No such image: " + src)
		}
		e.images[dst] = id
		return "", "", 0, nil
	case "save":
		ref := args[len(args)-1]
		id, ok := e.images[ref]
		if !ok {
			return fail("Error: No such image: " + ref)
		}
		if err := os.WriteFile(args[2], fakeSavedArchive(ref, id), 0o600); err != nil {
			return fail(err.Error())
		}
		return "", "", 0, nil
	case "load":
		loaded := ""
		data, err := os.ReadFile(args[2])
		if err != nil {
			return fail("open " + args[2] + ": no such file")
		}
		for _, line := range strings.Split(fakeArchiveText(data), "\n") {
			if ref, id, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
				if ref == "-" {
					// An image saved without a name loads without one.
					e.images[id] = id
					loaded += "Loaded image ID: " + id + "\n"
					continue
				}
				e.images[ref] = id
				loaded += "Loaded image: " + ref + "\n"
			}
		}
		return loaded, "", 0, nil
	case "ps":
		var ids []string
		for id := range e.containers {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		return strings.Join(ids, "\n") + "\n", "", 0, nil
	case "rm":
		delete(e.containers, args[len(args)-1])
		return "", "", 0, nil
	case "volume", "network":
		table := e.volumes
		if args[0] == "network" {
			table = e.networks
		}
		switch args[1] {
		case "rm":
			delete(table, args[2])
			return "", "", 0, nil
		case "ls":
			var lines []string
			filterName := ""
			byLabel := false
			for i, a := range args {
				if a == "--filter" && i+1 < len(args) {
					if v, ok := strings.CutPrefix(args[i+1], "name="); ok {
						filterName = v
					}
					byLabel = byLabel || strings.HasPrefix(args[i+1], "label=")
				}
			}
			var names []string
			for n := range table {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				if filterName != "" && !strings.Contains(n, filterName) {
					continue
				}
				if byLabel && table[n] != "fartex" {
					continue
				}
				if byLabel {
					lines = append(lines, n)
				} else {
					lines = append(lines, n+"\t"+table[n])
				}
			}
			return strings.Join(lines, "\n") + "\n", "", 0, nil
		}
	case "compose":
		return e.compose(name, args)
	}
	return fail("unexpected command " + strings.Join(args, " "))
}

func (e *fakeEngine) compose(name string, args []string) (string, string, int, error) {
	fail := func(text string) (string, string, int, error) { return "", text, 1, errors.New("exit status 1") }
	if hasSeq(args, []string{"version", "--short"}) {
		return e.composeVersion + "\n", "", 0, nil
	}
	if hasSeq(args, []string{"version"}) {
		if e.composeProvider == "podman-compose" {
			return "podman-compose version " + e.composeVersion + "\npodman version 5.4.0\n", "", 0, nil
		}
		return "Docker Compose version v" + e.composeVersion + "\n", "", 0, nil
	}
	switch composeAction(args) {
	case "up":
		if e.upErr != "" {
			return fail(e.upErr)
		}
		if v := composeVersionOf(args); v != "" {
			if v == e.migrateOn && e.runningVersion != v {
				e.db += "+migrated"
			}
			e.runningVersion = v
		}
		for _, v := range fartexVolumes {
			e.volumes[v] = "fartex"
		}
		for _, n := range []string{"fartex_default", "fartex_detect", "fartex_agents", "fartex_gateway", "fartex_connectors"} {
			e.networks[n] = "fartex"
		}
		for _, c := range []string{"c-ledger", "c-api", "c-collector"} {
			e.containers[c] = true
		}
		e.stackUp = true
		return "", "", 0, nil
	case "run":
		if strings.Contains(strings.Join(args, " "), "ledger-init") {
			return "", "", 0, nil
		}
		return fail("unexpected compose run")
	case "down":
		e.containers = map[string]bool{}
		for n, p := range e.networks {
			if p == "fartex" {
				delete(e.networks, n)
			}
		}
		e.stackUp = false
		return "", "", 0, nil
	case "ps":
		if !e.stackUp {
			return "", "", 0, nil
		}
		services := healthyServices
		if port := composePort(args); port != "" {
			services = strings.ReplaceAll(services, "\"PublishedPort\":7780", "\"PublishedPort\":"+port)
		}
		if e.unhealthy || (e.unhealthyVersion != "" && e.runningVersion == e.unhealthyVersion) {
			services = strings.Replace(services, "\"healthy\"", "\"unhealthy\"", 1)
		}
		return services, "", 0, nil
	case "stop":
		return "", "", 0, nil
	case "logs":
		return "service log line\n", "", 0, nil
	case "exec":
		if hasSeq(args, []string{"-c", restoreColumnsQuery}) {
			var catalog strings.Builder
			for _, line := range strings.Split(fakeDumpRows(""), "\n") {
				if strings.HasPrefix(line, "COPY ") {
					catalog.WriteString(line + "\n")
				}
			}
			return catalog.String(), "", 0, nil
		}
		return testToken + "\n", "", 0, nil
	}
	return fail("unexpected compose " + strings.Join(args, " "))
}

// releaseFixture makes the Info that the fake registry serves.
func releaseFixture() release.Info {
	images := ""
	for i, s := range release.Services {
		if images != "" {
			images += ","
		}
		images += fmt.Sprintf("%s=sha256:%064x/sha256:%064x", s, i+1, i+101)
	}
	info, err := release.ParseInfo("0.1.0", "registry.test/fartex", images, "")
	if err != nil {
		panic(err)
	}
	return info
}

func thirdPartyRefs() []string { return kitImages() }

// installFixture is a launcher on a Linux amd64 machine with a working engine,
// a registry that has every image, and a free port.
type installFixture struct {
	// badThirdParty makes the third-party images of a test bundle load as other images.
	badThirdParty bool
	app           *Launcher
	engine        *fakeEngine
	out           *bytes.Buffer
	home          string
	info          release.Info
}

func newInstallFixture(t *testing.T) *installFixture {
	t.Helper()
	parent := t.TempDir()
	home := filepath.Join(parent, "state")
	t.Setenv("FARTEX_HOME", home)
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("https_proxy", "")
	engine := newFakeEngine()
	var out bytes.Buffer
	app := New(engine, &out)
	app.verifySignature = verifySignedFixture
	app.lookPath = func(name string) (string, error) {
		if !filepath.IsAbs(name) && (engine.have[name] || name == "docker-compose") {
			return filepath.Join(parent, name), nil
		}
		return "", errNotFound
	}
	info := releaseFixture()
	app.info = info
	app.goos, app.goarch = "linux", "amd64"
	app.portFree = func(int) bool { return true }
	app.diskFree = func(string) (uint64, error) { return 100 * gibibyte, nil }
	app.internet = func(context.Context) bool { return true }
	app.ready = func(context.Context, string) bool { return true }
	app.sleep = func(time.Duration) {}
	app.now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	app.probeHost = func(context.Context, string) (bool, time.Time) { return true, time.Unix(1_800_000_000, 0) }
	app.getenv = func(string) string { return "" }
	app.stdinTTY = func() bool { return false }
	oldPoll := pollInterval
	pollInterval = time.Millisecond
	t.Cleanup(func() { pollInterval = oldPoll })
	for _, s := range release.Services {
		img, _ := info.Image(s)
		engine.registry[info.Ref(s)] = img.Config
	}
	for _, ref := range thirdPartyRefs() {
		engine.registry[ref] = "sha256:" + sha256hex([]byte(ref+"\n"))
	}
	return &installFixture{app: app, engine: engine, out: &out, home: home, info: info}
}

func (f *installFixture) run(args ...string) int {
	return f.app.Execute(context.Background(), append([]string{}, args...))
}

// assertClean checks that the machine is as it was: no Fartex resources, no
// Fartex images that the engine did not have before, and no state folder.
func (f *installFixture) assertClean(t *testing.T, imagesBefore map[string]string) {
	t.Helper()
	if left := f.engine.fartexResources(); len(left) != 0 {
		t.Errorf("resources left in the engine: %v", left)
	}
	for ref, id := range f.engine.images {
		if before, ok := imagesBefore[ref]; !ok || before != id {
			t.Errorf("image left behind: %s", ref)
		}
	}
	if entries, err := os.ReadDir(f.home); err == nil {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("state folder left behind with %v", names)
	}
}

func (f *installFixture) imagesNow() map[string]string {
	out := map[string]string{}
	for k, v := range f.engine.images {
		out[k] = v
	}
	return out
}

// composePort reads FARTEX_PORT from the compose.env file named in the arguments.
func composePort(args []string) string {
	for i, a := range args {
		if a == "--env-file" && i+1 < len(args) && strings.HasSuffix(args[i+1], "compose.env") {
			data, _ := os.ReadFile(args[i+1])
			for _, line := range strings.Split(string(data), "\n") {
				if v, ok := strings.CutPrefix(line, "FARTEX_PORT="); ok {
					return strings.TrimSpace(v)
				}
			}
		}
	}
	return ""
}

// composeVersionOf reads FARTEX_VERSION from the compose.env file in the arguments.
func composeVersionOf(args []string) string {
	for i, a := range args {
		if a == "--env-file" && i+1 < len(args) && strings.HasSuffix(args[i+1], "compose.env") {
			data, _ := os.ReadFile(args[i+1])
			for _, line := range strings.Split(string(data), "\n") {
				if v, ok := strings.CutPrefix(line, "FARTEX_VERSION="); ok {
					return strings.TrimSpace(v)
				}
			}
		}
	}
	return ""
}

// fakeSavedArchive is what the fake engine writes for save: a Docker-format
// archive that has a manifest.json and a config file, plus one entry that the
// fake engine reads back on load. The config is the text "ref" and a new line,
// so the config digest of a third-party image is the digest of that text.
func fakeSavedArchive(ref, id string) []byte {
	return fakeBundleArchive(ref, ref, id)
}

func fakeBundleArchive(configRef, ref, id string) []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(name, body string) {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	config := configRef + "\n"
	configName := sha256hex([]byte(config)) + ".json"
	add("manifest.json", `[{"Config":"`+configName+`","RepoTags":null,"Layers":[]}]`)
	add(configName, config)
	add("fake-image", ref+" "+id+"\n")
	_ = tw.Close()
	return buf.Bytes()
}

// fakeArchiveText returns the text that the fake engine loads: the fake-image
// entry of an archive, or the file itself when it is a plain text file.
func fakeArchiveText(data []byte) string {
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		header, err := tr.Next()
		if err != nil {
			return string(data)
		}
		if header.Name == "fake-image" {
			body, _ := io.ReadAll(tr)
			return string(body)
		}
	}
}

// isShortName says whether an image reference has no registry host in it.
func isShortName(ref string) bool {
	first, rest, found := strings.Cut(ref, "/")
	if !found {
		return true
	}
	_ = rest
	return !strings.ContainsAny(first, ".:") && first != "localhost"
}
