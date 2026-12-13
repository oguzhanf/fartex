package launcher

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	kit "github.com/oguzhanf/fartex/deploy/compose"
)

// Security review item 11: only a literal address that is reachable from the
// network. The address is also the address that the port is bound to, so a host
// name or a wildcard address would publish the port on every interface.
func TestEndpointAddressAcceptsOnlyALiteralIPThatIsNotLocalOrWildcard(t *testing.T) {
	good := []string{"192.0.2.10", "10.1.2.3", "192.168.1.20", "2001:db8::10", "fd00::5"}
	for _, address := range good {
		if !validEndpointAddress(address) {
			t.Errorf("%q must be accepted", address)
		}
	}
	bad := []string{
		"edr.example.org", "edr", "Collector-01.lab.example.com", "localhost", "127.0.0.1", "127.1.2.3", "::1",
		"::ffff:0.0.0.0", "::ffff:127.0.0.1", "239.1.1.1", "ff02::1", "fe80::1%eth0", "0.0.0.0", "::", "224.0.0.1",
		"", " ", "https://edr.example.org", "edr.example.org:8000", "edr.example.org/", "edr.example.org/path",
		"192.0.2.10:8000", "192.0.2.10\n", " 192.0.2.10", "192.0.2.10/24",
		"edr example.org", "edr.example.org\n", "-edr.example.org", "edr..example.org", ".edr.example.org",
		"user@edr.example.org", "1.2.3", "01.2.3.4", "[::1]", "[2001:db8::10]", "edr.example.org;rm", "$(id)", "`id`",
		"edr'x", "edr\"x", strings.Repeat("a", 64) + ".example.org", strings.Repeat("a.", 130) + "org",
	}
	for _, address := range bad {
		if validEndpointAddress(address) {
			t.Errorf("%q must be refused", address)
		}
	}
}

func TestEndpointBindAndURLHost(t *testing.T) {
	for address, want := range map[string][2]string{
		"192.0.2.10":        {"192.0.2.10", "192.0.2.10"},
		"2001:db8::10":      {"[2001:db8::10]", "[2001:db8::10]"},
		"::ffff:192.0.2.10": {"192.0.2.10", "192.0.2.10"}, // the mapped form means the IPv4 address
	} {
		if got := endpointURLHost(address); got != want[0] {
			t.Errorf("url host of %s = %s, want %s", address, got, want[0])
		}
		if got := endpointBind(address); got != want[1] {
			t.Errorf("bind of %s = %s, want %s", address, got, want[1])
		}
	}
}

// The saved address, the bind address, the URL host and the warning line agree,
// also for an address that was given in the IPv4-mapped form.
func TestAMappedIPv4AddressIsSavedInItsPlainForm(t *testing.T) {
	app, _, output, home := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up", "--no-open", "--endpoint-address", "::ffff:192.0.2.10"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output)
	}
	env, _ := os.ReadFile(filepath.Join(home, "compose.env"))
	for _, want := range []string{"FARTEX_ENDPOINT_ADDRESS=192.0.2.10\n", "FARTEX_ENDPOINT_BIND=192.0.2.10\n"} {
		if !strings.Contains(string(env), want) {
			t.Errorf("compose.env lacks %q: %s", want, env)
		}
	}
	state, _ := os.ReadFile(filepath.Join(home, "state.json"))
	if strings.Contains(string(state), "ffff") {
		t.Errorf("state.json keeps the mapped form: %s", state)
	}
	if !strings.Contains(output.String(), "192.0.2.10:8000") || strings.Contains(output.String(), "ffff") {
		t.Errorf("the warning names another address:\n%s", output)
	}
}

func TestUpRefusesAnInvalidEndpointAddress(t *testing.T) {
	for _, command := range []string{"up", "preflight"} {
		for _, value := range []string{"https://edr.example.org", "edr.example.org", "edr.example.org:8000", "a b", "0.0.0.0", "127.0.0.1", ""} {
			app, runner, output, _ := testLauncher(t)
			code := app.Execute(context.Background(), []string{command, "--endpoint-address", value})
			if code != 2 || runner.count("up") != 0 {
				t.Fatalf("%s --endpoint-address %q returned %d", command, value, code)
			}
			if !strings.Contains(output.String(), "literal IP address") {
				t.Fatalf("the message must say what is accepted: %s", output)
			}
		}
	}
	app, _, output, _ := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up", "--endpoint-address", "192.0.2.10", "--clear-endpoint-address"}); code != 2 {
		t.Fatalf("both options returned %d: %s", code, output)
	}
}

func TestNothingIsPublishedForEndpointsWithoutAnAddress(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output)
	}
	if _, err := os.Stat(filepath.Join(home, "endpoint.yaml")); err == nil {
		t.Error("endpoint.yaml exists without an endpoint address")
	}
	env, _ := os.ReadFile(filepath.Join(home, "compose.env"))
	if strings.Contains(string(env), "ENDPOINT") {
		t.Errorf("compose.env mentions the endpoint without an address: %s", env)
	}
	for _, call := range runner.calls {
		for _, arg := range call {
			if strings.HasSuffix(arg, "endpoint.yaml") {
				t.Errorf("a compose call uses the endpoint overlay: %v", call)
			}
		}
	}
	// The kit file itself publishes only the portal port, and only on the loopback address.
	ports := regexp.MustCompile(`(?m)^\s+- "([^"]+:\d+)"\s*$`).FindAllStringSubmatch(kit.Kit, -1)
	if len(ports) != 1 || !strings.HasPrefix(ports[0][1], "127.0.0.1:${FARTEX_PORT") {
		t.Errorf("published ports in the kit file = %v, want only the portal on 127.0.0.1", ports)
	}
}

func TestUpWithAnEndpointAddressPublishesOnlyTheEndpointPort(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up", "--no-open", "--endpoint-address", "192.0.2.10"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output)
	}
	overlay, err := os.ReadFile(filepath.Join(home, "endpoint.yaml"))
	if err != nil {
		t.Fatalf("endpoint.yaml was not written: %v", err)
	}
	if !strings.Contains(string(overlay), "${FARTEX_ENDPOINT_BIND") || !strings.Contains(string(overlay), ":8000:8000") {
		t.Errorf("overlay = %s", overlay)
	}
	env, _ := os.ReadFile(filepath.Join(home, "compose.env"))
	for _, want := range []string{"FARTEX_ENDPOINT_ADDRESS=192.0.2.10\n", "FARTEX_ENDPOINT_BIND=192.0.2.10\n"} {
		if !strings.Contains(string(env), want) {
			t.Errorf("compose.env lacks %q: %s", want, env)
		}
	}
	state, _ := os.ReadFile(filepath.Join(home, "state.json"))
	if !strings.Contains(string(state), `"endpointAddress": "192.0.2.10"`) {
		t.Errorf("state.json = %s", state)
	}
	used := false
	for _, call := range runner.calls {
		if composeAction(call[1:]) == "up" {
			used = strings.Contains(strings.Join(call, " "), "--file "+filepath.Join(home, "endpoint.yaml"))
		}
	}
	if !used {
		t.Error("the up call did not use the endpoint overlay")
	}
	// The port is bound to exactly that address, never to every address.
	if strings.Contains(string(env), "0.0.0.0") {
		t.Errorf("compose.env binds every address: %s", env)
	}
	// The warning names the port and says who can enrol.
	text := output.String()
	for _, want := range []string{"Warning", "192.0.2.10:8000", "reachable from the network", "any machine that holds the client configuration can enrol"} {
		if !strings.Contains(strings.ToLower(text), strings.ToLower(want)) {
			t.Errorf("the warning lacks %q:\n%s", want, text)
		}
	}
}

// A saved host name (from a launcher that allowed names) is not used: the port
// would have been published on every interface. It is dropped, and the user is told.
func TestASavedHostNameIsDroppedWithAPlainMessage(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	saved := `{"port": 7780, "createdAt": "2026-01-01T00:00:00Z", "images": {"ledger": "postgres:17.12", "api": "fartex-api:dev", "collector": "fartex-collector:dev"}, "endpointAddress": "edr.example.org"}`
	if err := os.WriteFile(filepath.Join(home, "state.json"), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "secrets.env"), []byte("FARTEX_DB_PASSWORD="+strings.Repeat("ab", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output)
	}
	if !strings.Contains(output.String(), "edr.example.org") || !strings.Contains(output.String(), "not published") {
		t.Errorf("the user is not told that the saved name is dropped:\n%s", output)
	}
	if _, err := os.Stat(filepath.Join(home, "endpoint.yaml")); err == nil {
		t.Error("the endpoint port is still published for a host name")
	}
	state, _ := os.ReadFile(filepath.Join(home, "state.json"))
	if strings.Contains(string(state), "edr.example.org") {
		t.Errorf("the host name is still saved: %s", state)
	}
	_ = runner
}

func TestEndpointAddressIsKeptUntilCleared(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up", "--no-open", "--endpoint-address", "192.0.2.10"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output)
	}
	// A later up without the option keeps the saved address (and restarts nothing: already running).
	runner.services = runner.startServices
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("second up returned %d: %s", code, output)
	}
	if _, err := os.Stat(filepath.Join(home, "endpoint.yaml")); err != nil {
		t.Error("the saved address was lost")
	}
	// Clearing it removes the overlay and the variables, and applies at once.
	ups := runner.count("up")
	if code := app.Execute(context.Background(), []string{"up", "--no-open", "--clear-endpoint-address"}); code != 0 {
		t.Fatalf("clearing returned %d: %s", code, output)
	}
	if runner.count("up") != ups+1 {
		t.Error("clearing the address must apply it, not report 'already running'")
	}
	if _, err := os.Stat(filepath.Join(home, "endpoint.yaml")); err == nil {
		t.Error("endpoint.yaml still exists after clearing the address")
	}
	env, _ := os.ReadFile(filepath.Join(home, "compose.env"))
	if strings.Contains(string(env), "ENDPOINT") {
		t.Errorf("compose.env = %s", env)
	}
}

func TestChangingTheEndpointAddressIsNotSkippedAsAlreadyRunning(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up", "--no-open", "--endpoint-address", "192.0.2.11"}); code != 0 {
		t.Fatal(output)
	}
	ups := runner.count("up")
	if code := app.Execute(context.Background(), []string{"up", "--no-open", "--endpoint-address", "192.0.2.12"}); code != 0 {
		t.Fatal(output)
	}
	if runner.count("up") != ups+1 {
		t.Error("a changed address must be applied")
	}
}

func TestUpRefusesTheCollectionVolumesOfAnotherProject(t *testing.T) {
	for _, name := range []string{"fartex-vr-config", "fartex-vr-data", "fartex-collector-keys", "fartex-vr-client"} {
		app, runner, output, _ := testLauncher(t)
		runner.volumeOut = name + "\tsomeone-else\n"
		if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 || runner.count("up") != 0 {
			t.Fatalf("%s: up returned %d or tried to start the stack: %s", name, code, output)
		}
		if !strings.Contains(output.String(), name) || !strings.Contains(output.String(), "belongs to another project") {
			t.Errorf("%s: missing owner message: %s", name, output)
		}
	}
}

func TestVolumesOfThisProjectDoNotStopUp(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	if _, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{}); err != nil {
		t.Fatal(err)
	}
	runner.volumeOut = "fartex-vr-config\tfartex\nfartex-vr-data\tfartex\nfartex-collector-keys\tfartex\nfartex-vr-client\tfartex\n"
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output)
	}
}

func TestUpChecksTheCollectorImageAndPrintsItsBuildCommand(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.missingImages = []string{"fartex-collector:dev"}
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 || runner.count("up") != 0 {
		t.Fatalf("up returned %d or tried to start the stack: %s", code, output)
	}
	text := output.String()
	if !strings.Contains(text, "fartex-collector:dev") || !strings.Contains(text, "docker build -f build/collector.Dockerfile --target runtime -t fartex-collector:dev .") {
		t.Fatalf("the message must name the image and its build command: %s", text)
	}
	if strings.Contains(text, "fartex-api:dev is not present") {
		t.Errorf("the api image is present: %s", text)
	}
	// Both missing: both are named.
	app2, runner2, output2, _ := testLauncher(t)
	runner2.missingImages = []string{"fartex-collector:dev", "fartex-api:dev"}
	if code := app2.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 {
		t.Fatal(code)
	}
	if !strings.Contains(output2.String(), "build/api.Dockerfile") || !strings.Contains(output2.String(), "build/collector.Dockerfile") {
		t.Errorf("both build commands must be shown: %s", output2)
	}
}

func TestStatusAndDoctorListTheCollectionServices(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatal(output)
	}
	output.Reset()
	runner.services = strings.Replace(healthyServices, `{"Service":"collector","State":"running","Health":"healthy"}`, `{"Service":"collector","State":"running","Health":"unhealthy"}`, 1)
	for _, command := range []string{"status", "doctor"} {
		output.Reset()
		app.Execute(context.Background(), []string{command})
		text := output.String()
		for _, want := range []string{"ledger is healthy.", "api is healthy.", "velociraptor is healthy.", "collector is unhealthy."} {
			if !strings.Contains(text, want) {
				t.Errorf("%s output lacks %q:\n%s", command, want, text)
			}
		}
	}
}

func TestUpWaitsForTheCollectionServicesToo(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.startServices = strings.Replace(healthyServices, `"Service":"velociraptor","State":"running","Health":"healthy"`, `"Service":"velociraptor","State":"running","Health":"unhealthy"`, 1)
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 {
		t.Fatalf("up returned %d although velociraptor is unhealthy: %s", code, output)
	}
	if !strings.Contains(output.String(), "velociraptor service did not start") {
		t.Errorf("the failed service must be named: %s", output)
	}
}

func TestDownRemovesOrphans(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatal(output)
	}
	runner.calls = nil
	if code := app.Execute(context.Background(), []string{"down"}); code != 0 {
		t.Fatal(output)
	}
	found := false
	for _, call := range runner.calls {
		if composeAction(call[1:]) == "down" && strings.Contains(strings.Join(call, " "), "down --remove-orphans") {
			found = true
		}
	}
	if !found {
		t.Errorf("down did not use --remove-orphans: %v", runner.calls)
	}
}

func TestAnOlderStateWithoutACollectorImageLoadsAndIsUpgraded(t *testing.T) {
	home := t.TempDir()
	inst, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{})
	if err != nil {
		t.Fatal(err)
	}
	// An earlier state.json has no collector image and no endpoint address.
	old := `{"port": 7780, "createdAt": "2026-01-01T00:00:00Z", "images": {"ledger": "postgres:17.12", "api": "fartex-api:dev"}}`
	if err := os.WriteFile(filepath.Join(home, "state.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadInstallation(home)
	if err != nil || loaded.state == nil || loaded.state.Images.Collector != "" {
		t.Fatalf("an older state must load: %+v %v", loaded.state, err)
	}
	saved, err := saveInstallation(home, loaded, defaultPort, "dev", endpointRequest{})
	if err != nil || saved.state.Images.Collector != "fartex-collector:dev" {
		t.Fatalf("saved = %+v %v", saved.state, err)
	}
	_ = inst
	// A damaged collector tag or address is refused.
	for _, text := range []string{
		`{"port": 7780, "createdAt": "2026-01-01T00:00:00Z", "images": {"ledger": "postgres:17.12", "api": "fartex-api:dev", "collector": "evil:dev"}}`,
		`{"port": 7780, "createdAt": "2026-01-01T00:00:00Z", "images": {"ledger": "postgres:17.12", "api": "fartex-api:dev"}, "endpointAddress": "a b"}`,
	} {
		if err := os.WriteFile(filepath.Join(home, "state.json"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadInstallation(home); err == nil {
			t.Errorf("a damaged state was accepted: %s", text)
		}
	}
}

func TestKitCollectionServicesAreWiredSafely(t *testing.T) {
	velociraptor := kitService(t, "velociraptor")
	collector := kitService(t, "collector")
	if !regexp.MustCompile(`image: ghcr\.io/velocidex/velociraptor-server:0\.77\.4@sha256:[0-9a-f]{64}`).MatchString(velociraptor) {
		t.Errorf("the Velociraptor image must be pinned by version and digest:\n%s", velociraptor)
	}
	if !strings.Contains(velociraptor, `entrypoint: ["/bin/velociraptor"]`) || !strings.Contains(velociraptor, "server.config.yaml") {
		t.Errorf("Velociraptor must not use the image's default entrypoint (it creates a known password):\n%s", velociraptor)
	}
	for name, block := range map[string]string{"velociraptor": velociraptor, "collector": collector} {
		if strings.Contains(block, "ports:") || strings.Contains(block, "privileged") || strings.Contains(block, "cap_add") {
			t.Errorf("%s must publish no port and add no capability:\n%s", name, block)
		}
		if !strings.Contains(block, "healthcheck:") {
			t.Errorf("%s has no health check", name)
		}
		if strings.Contains(block, "user: \"0") || strings.Contains(block, "user: root") {
			t.Errorf("%s runs as root", name)
		}
	}
	if !strings.Contains(velociraptor, "fartex-vr-config:/vr-config:ro") {
		t.Errorf("Velociraptor must get its configuration read-only:\n%s", velociraptor)
	}
	if strings.Contains(velociraptor, "fartex-collector-keys") {
		t.Errorf("Velociraptor must not see the API key volume:\n%s", velociraptor)
	}
	if !strings.Contains(collector, "fartex-collector-keys:/vr-keys") {
		t.Errorf("the collector holds the keys:\n%s", collector)
	}
	for _, name := range []string{"fartex-vr-config", "fartex-vr-data", "fartex-collector-keys"} {
		if !strings.Contains(kit.Kit, "  "+name+":\n    name: "+name+"\n") {
			t.Errorf("volume %s has no explicit name", name)
		}
	}
	// The development overlay is a file for tests: it is not embedded and not named in the kit.
	if strings.Contains(kit.Kit, "dev-endpoint") || strings.Contains(kit.Endpoint, "dev-endpoint") {
		t.Error("the development endpoint must not be part of the kit")
	}
}

func TestUpChecksTheDetectImageAndPrintsItsBuildCommand(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.missingImages = []string{"fartex-detect:dev"}
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 || runner.count("up") != 0 {
		t.Fatalf("up returned %d or tried to start the stack: %s", code, output)
	}
	text := output.String()
	if !strings.Contains(text, "docker build -f build/detect.Dockerfile --target runtime -t fartex-detect:dev .") {
		t.Fatalf("the message must name the image and its build command: %s", text)
	}
	if strings.Contains(text, "fartex-api:dev is not present") || strings.Contains(text, "fartex-collector:dev is not present") {
		t.Errorf("the other images are present: %s", text)
	}
}

func TestUpRefusesADetectNetworkOfAnotherProject(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.networkOut = "fartex_detect\tsomeone-else\n"
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 || runner.count("up") != 0 {
		t.Fatalf("up returned %d or tried to start the stack: %s", code, output)
	}
	if !strings.Contains(output.String(), "fartex_detect") || !strings.Contains(output.String(), "belongs to another project") {
		t.Errorf("missing owner message: %s", output)
	}
	// The network of this project does not stop up.
	app2, runner2, output2, home2 := testLauncher(t)
	if _, err := saveInstallation(home2, installation{}, defaultPort, "dev", endpointRequest{}); err != nil {
		t.Fatal(err)
	}
	runner2.networkOut = "fartex_detect\tfartex\nfartex_default\tfartex\n"
	if code := app2.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output2)
	}
}

func TestAnOlderStateWithoutADetectImageLoadsAndIsUpgraded(t *testing.T) {
	home := t.TempDir()
	if _, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{}); err != nil {
		t.Fatal(err)
	}
	old := `{"port": 7780, "createdAt": "2026-01-01T00:00:00Z", "images": {"ledger": "postgres:17.12", "api": "fartex-api:dev", "collector": "fartex-collector:dev"}}`
	if err := os.WriteFile(filepath.Join(home, "state.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadInstallation(home)
	if err != nil || loaded.state == nil || loaded.state.Images.Detect != "" {
		t.Fatalf("an older state must load: %+v %v", loaded.state, err)
	}
	saved, err := saveInstallation(home, loaded, defaultPort, "dev", endpointRequest{})
	if err != nil || saved.state.Images.Detect != "fartex-detect:dev" {
		t.Fatalf("saved = %+v %v", saved.state, err)
	}
	// A new installation names it too, and a damaged tag is refused.
	fresh, err := saveInstallation(t.TempDir(), installation{}, defaultPort, "dev", endpointRequest{})
	if err != nil || fresh.state.Images.Detect != "fartex-detect:dev" {
		t.Fatalf("fresh = %+v %v", fresh.state, err)
	}
	bad := `{"port": 7780, "createdAt": "2026-01-01T00:00:00Z", "images": {"ledger": "postgres:17.12", "api": "fartex-api:dev", "detect": "evil:dev"}}`
	if err := os.WriteFile(filepath.Join(home, "state.json"), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadInstallation(home); err == nil {
		t.Error("a damaged detect tag was accepted")
	}
}
