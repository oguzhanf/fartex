package launcher

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	kit "github.com/oguzhanf/fartex/deploy/compose"
)

// Podman refuses the tmpfs options uid and gid (every Podman from 4.9 to 6.2 was tried). The kit file keeps
// them for Docker. For Podman, a separate overlay (deploy/compose/podman.yaml) names the same scratch
// folders with the Podman option U, which makes the tmpfs owned by the user of the container, with the same
// mode. These tests keep the overlay equal to the kit file in everything but that one option.

func tmpfsEntries(t *testing.T, node *yamlNode, service string) map[string]string {
	t.Helper()
	entries := map[string]string{}
	svc := node.get("services", service)
	if svc == nil {
		return entries
	}
	list := svc.get("tmpfs")
	if list == nil {
		return entries
	}
	for _, item := range list.list {
		path, _, _ := strings.Cut(item.scalar, ":")
		entries[path] = item.scalar
	}
	return entries
}

const podmanSecretsTmpfs = "/run/secrets:size=64k,mode=0555,noexec,nosuid,nodev"

func TestPodmanOverlayChangesOnlyTheOwnerOptionAndAddsTheSecretsTmpfs(t *testing.T) {
	podman := mustParse(t, "podman.yaml", kit.Podman)
	base := mustParse(t, "kit.yaml", kit.Kit)
	// The services of the overlay: the ones with a secret (they get the /run/secrets tmpfs) and the three with
	// a private scratch folder (they get the owner option U).
	want := map[string]bool{"detect": true, "gateway": true, "agents": true}
	for _, name := range base.get("services").keys {
		if base.get("services", name, "secrets") != nil {
			want[name] = true
		}
	}
	var wantKeys []string
	for name := range want {
		wantKeys = append(wantKeys, name)
	}
	sort.Strings(wantKeys)
	keys := append([]string(nil), podman.get("services").keys...)
	sort.Strings(keys)
	if strings.Join(keys, ",") != strings.Join(wantKeys, ",") {
		t.Fatalf("the Podman overlay names the services %v, want %v", keys, wantKeys)
	}
	if podman.get("networks") != nil || podman.get("volumes") != nil || podman.get("secrets") != nil {
		t.Error("the Podman overlay must not change networks, volumes or secrets")
	}
	owner := regexp.MustCompile(`uid=65532,gid=65532,`)
	for _, name := range keys {
		svc := podman.get("services", name)
		if len(svc.keys) != 1 || svc.keys[0] != "tmpfs" {
			t.Errorf("%s: the Podman overlay may set tmpfs and nothing else, it sets %v", name, svc.keys)
		}
		kitTmpfs := tmpfsEntries(t, base, name)
		got := tmpfsEntries(t, podman, name)
		hasSecrets := base.get("services", name, "secrets") != nil
		// Every line of the kit file is in the overlay again, with only the owner option changed.
		changed := 0
		for path, kitLine := range kitTmpfs {
			if name != "detect" && name != "gateway" && name != "agents" && name != "connectors" {
				break // the other services keep their kit lines; the overlay adds nothing for them but the secrets tmpfs
			}
			line, ok := got[path]
			if !ok {
				t.Errorf("%s: the overlay lacks the tmpfs %s", name, path)
				continue
			}
			expected := kitLine
			if owner.MatchString(kitLine) {
				expected = owner.ReplaceAllString(kitLine, "U,")
				changed++
			}
			if line != expected {
				t.Errorf("%s: tmpfs %s is %q in the overlay, want %q", name, path, line, expected)
			}
		}
		if name == "detect" || name == "gateway" || name == "agents" || name == "connectors" {
			if changed != 1 {
				t.Errorf("%s: %d scratch folders changed owner option, want exactly 1", name, changed)
			}
		}
		for path, line := range got {
			if strings.Contains(line, "uid=") || strings.Contains(line, "gid=") {
				t.Errorf("%s: the overlay keeps an option that Podman refuses: %q", name, line)
			}
			if _, inKit := kitTmpfs[path]; !inKit {
				if path != "/run/secrets" || line != podmanSecretsTmpfs {
					t.Errorf("%s: the overlay adds the tmpfs %q, which is not the secrets tmpfs", name, line)
				}
			}
		}
		if hasSecrets && got["/run/secrets"] != podmanSecretsTmpfs {
			t.Errorf("%s has secrets and needs the /run/secrets tmpfs, got %q", name, got["/run/secrets"])
		}
		if !hasSecrets && got["/run/secrets"] != "" {
			t.Errorf("%s has no secrets and must not get a /run/secrets tmpfs", name)
		}
	}
}

func TestDockerKitStillGivesTheScratchFoldersToUser65532(t *testing.T) {
	for _, line := range []string{
		"/scratch:size=1152m,uid=65532,gid=65532,mode=0700,noexec,nosuid,nodev",
		"/run/private:size=1m,uid=65532,gid=65532,mode=0700,noexec,nosuid,nodev",
	} {
		if !strings.Contains(kit.Kit, line) {
			t.Errorf("the Docker kit file lost %q", line)
		}
	}
}

func TestComposeUsesThePodmanOverlayOnlyOnPodman(t *testing.T) {
	app, _, _, home := testLauncher(t)
	if err := os.WriteFile(filepath.Join(home, "podman.yaml"), []byte(kit.Podman), 0o644); err != nil {
		t.Fatal(err)
	}
	if args := strings.Join(app.composeArgs(home, "up"), " "); strings.Contains(args, "podman.yaml") {
		t.Fatalf("Docker was given the Podman overlay: %s", args)
	}
	app.runtime = containerRuntime{executable: "podman"}
	args := app.composeArgs(home, "up")
	joined := strings.Join(args, " ")
	kitAt := strings.Index(joined, filepath.Join(home, "kit.yaml"))
	overlayAt := strings.Index(joined, "--file "+filepath.Join(home, "podman.yaml"))
	if overlayAt < 0 || kitAt < 0 || overlayAt < kitAt {
		t.Fatalf("Podman must get the overlay after the kit file: %s", joined)
	}
	// The other overlays still come after it, so that they keep the last word.
	if err := os.WriteFile(filepath.Join(home, endpointFile), []byte(kit.Endpoint), 0o644); err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(app.composeArgs(home, "up"), " ")
	if strings.Index(joined, "podman.yaml") > strings.Index(joined, endpointFile) {
		t.Errorf("the Podman overlay must come before the endpoint overlay: %s", joined)
	}
}

func TestComposeSkipsAMissingPodmanOverlay(t *testing.T) {
	app, _, _, home := testLauncher(t)
	app.runtime = containerRuntime{executable: "podman"}
	if args := strings.Join(app.composeArgs(home, "ps"), " "); strings.Contains(args, "podman.yaml") {
		t.Fatalf("a state folder from before the overlay got a file that does not exist: %s", args)
	}
}

func TestSaveInstallationWritesThePodmanOverlayNextToTheKitFile(t *testing.T) {
	home := t.TempDir()
	if _, err := saveInstallation(home, installation{}, defaultPort, "0.1.0", endpointRequest{}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home, "podman.yaml"))
	if err != nil {
		t.Fatalf("no Podman overlay was written: %v", err)
	}
	if string(data) != kit.Podman {
		t.Error("the written Podman overlay differs from the embedded one")
	}
}

// podman-compose 1.6 prints a plain "1.6.0" for "version --short", so it used to be refused as "too old". It also
// merges tmpfs lists by appending (two mounts at /scratch: "duplicate mount destination"), so the overlay cannot
// work with it. Doctor must say so and name the exact fix.
func TestPodmanComposeIsRefusedWithTheExactFix(t *testing.T) {
	f := newInstallFixture(t)
	podmanOnly(f)
	f.engine.composeVersion = "1.6.0"
	f.engine.composeProvider = "podman-compose"
	code := f.run("doctor")
	text := f.out.String()
	if code == 0 {
		t.Fatalf("doctor passed with podman-compose:\n%s", text)
	}
	for _, want := range []string{"podman-compose", "does not support", "docker-compose"} {
		if !strings.Contains(text, want) {
			t.Errorf("the doctor text lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "is too old") {
		t.Errorf("podman-compose was reported as too old instead of unsupported:\n%s", text)
	}
}

func TestInstallStopsWithAClearMessageOnPodmanCompose(t *testing.T) {
	f := newInstallFixture(t)
	podmanOnly(f)
	f.engine.composeVersion = "1.6.0"
	f.engine.composeProvider = "podman-compose"
	if code := f.run("install", "--yes", "--no-open"); code == 0 {
		t.Fatalf("install passed with podman-compose:\n%s", f.out)
	}
	text := f.out.String()
	if !strings.Contains(text, "podman-compose") || !strings.Contains(text, "docker-compose") {
		t.Errorf("the message does not name the problem and the fix:\n%s", text)
	}
	if f.engine.count("up") != 0 {
		t.Errorf("the stack was started with an unsupported Compose")
	}
}

func TestPodmanWithComposeV2PassesTheProviderCheck(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.have = map[string]bool{"podman": true}
	f.engine.composeProvider = "docker-compose"
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("install returned %d:\n%s", code, f.out)
	}
	if strings.Contains(f.out.String(), "podman-compose") {
		t.Errorf("a supported Compose was refused:\n%s", f.out)
	}
}

func TestPodmanTmpfsRefusalGetsAPlainExplanation(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.have = map[string]bool{"podman": true}
	f.engine.upErr = `Error response from daemon: container create: unknown mount option "U": invalid mount option`
	if code := f.run("install", "--yes", "--no-open"); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	text := f.out.String()
	for _, want := range []string{"does not accept a tmpfs option", "Podman 4.9 or newer", "--host"} {
		if !strings.Contains(text, want) {
			t.Errorf("the message lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Use Docker") {
		t.Errorf("the old advice (Podman is refused) is still given:\n%s", text)
	}
}

func TestPodmanReceivesTheMergedMountConfiguration(t *testing.T) {
	f := newInstallFixture(t)
	podmanOnly(f)
	base := mustParse(t, "kit.yaml", kit.Kit)
	overlay := mustParse(t, "podman.yaml", kit.Podman)
	found := false
	f.engine.hook = func(args []string) (string, string, int, bool) {
		if len(args) == 0 || args[0] != "compose" || !hasSeq(args, []string{"up", "-d"}) {
			return "", "", 0, false
		}
		found = true
		mounts := map[string]map[string]string{}
		secrets := map[string][]string{}
		for i, arg := range args {
			if arg != "--file" {
				continue
			}
			path := args[i+1]
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			config := mustParse(t, filepath.Base(path), string(data))
			for _, service := range config.get("services").keys {
				if mounts[service] == nil {
					mounts[service] = map[string]string{}
				}
				maps.Copy(mounts[service], tmpfsEntries(t, config, service))
				if list := config.get("services", service, "secrets"); list != nil {
					for _, item := range list.list {
						secrets[service] = append(secrets[service], item.scalar)
					}
				}
			}
		}
		for _, service := range base.get("services").keys {
			expected := tmpfsEntries(t, base, service)
			maps.Copy(expected, tmpfsEntries(t, overlay, service))
			if !maps.Equal(mounts[service], expected) {
				t.Errorf("%s: merged tmpfs %v, want %v", service, mounts[service], expected)
			}
			if base.get("services", service, "secrets") != nil &&
				(len(secrets[service]) == 0 || mounts[service]["/run/secrets"] != podmanSecretsTmpfs) {
				t.Errorf("%s: the engine did not receive secrets and their covering tmpfs", service)
			}
		}
		return "", "", 0, false
	}
	if code := f.run("install", "--yes", "--no-open"); code != 0 || !found {
		t.Fatalf("install returned %d, compose up seen = %t", code, found)
	}
}

// podmanOnly makes the fixture a machine that has Podman and no Docker, also for the commands that look for
// the engine in the PATH.
func podmanOnly(f *installFixture) {
	f.engine.have = map[string]bool{"podman": true}
}

func readSavedState(t *testing.T, home string) savedState {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var state savedState
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	return state
}

// After an install with Podman, every other command must use Podman too, also on a machine that has Docker.
func TestInstallWithPodmanIsRememberedByTheOtherCommands(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.have = map[string]bool{"docker": true, "podman": true}
	f.engine.composeProvider = "docker-compose"
	if code := f.run("install", "--yes", "--no-open", "--runtime", "podman"); code != 0 {
		t.Fatalf("install returned %d:\n%s", code, f.out)
	}
	if got := readSavedState(t, f.home).Runtime; got != "podman" {
		t.Fatalf("the state records the runtime %q, want podman", got)
	}
	before := len(f.engine.calls)
	if code := f.run("status"); code != 0 {
		t.Fatalf("status returned %d:\n%s", code, f.out)
	}
	for _, call := range f.engine.calls[before:] {
		if call[0] != "podman" && call[0] != "docker-compose" {
			t.Fatalf("status used %s: %v", call[0], call)
		}
	}
}

func TestInstallWithDockerRecordsItsEngine(t *testing.T) {
	f := newInstallFixture(t)
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("install returned %d:\n%s", code, f.out)
	}
	if readSavedState(t, f.home).Runtime != "docker" {
		t.Error("a Docker install did not record its engine")
	}
}

// With no state and no Docker in the PATH, the plain commands use Podman instead of saying that Docker is missing.
func TestPlainCommandsUsePodmanWhenDockerIsNotInstalled(t *testing.T) {
	f := newInstallFixture(t)
	podmanOnly(f)
	f.run("status")
	for _, call := range f.engine.calls {
		if call[0] == "docker" {
			t.Fatalf("status asked for Docker on a machine that has only Podman: %v", call)
		}
	}
}

// A second install and an uninstall, on a machine that has both engines, must act on the engine that the first
// install used. Docker comes first when nothing says otherwise, and it must not be asked about a Podman install.
func TestInstallAgainAndUninstallUseTheSavedEngine(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.have = map[string]bool{"docker": true, "podman": true}
	f.engine.composeProvider = "docker-compose"
	if code := f.run("install", "--yes", "--no-open", "--runtime", "podman"); code != 0 {
		t.Fatalf("install returned %d:\n%s", code, f.out)
	}
	for _, args := range [][]string{{"install", "--yes", "--no-open"}, {"doctor", "--json"}, {"uninstall", "--yes"}} {
		before := len(f.engine.calls)
		if code := f.run(args...); code != 0 {
			t.Fatalf("%v returned %d:\n%s", args, code, f.out)
		}
		for _, call := range f.engine.calls[before:] {
			if call[0] == "docker" {
				t.Fatalf("%v asked Docker about a Podman install: %v", args, call)
			}
		}
	}
}

// Podman 5.4 gives the labels of `network ls` as a string, so a template that indexes them fails for a network that
// exists. That broke the rerun of an install that was stopped after the services started. Fartex must ask Podman for
// names and filters, never for a label template.
func TestPodmanResourceCheckReadsNoLabelTemplate(t *testing.T) {
	f := newInstallFixture(t)
	podmanOnly(f)
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatal("initial Podman install failed")
	}
	f.engine.stackUp = false
	f.engine.containers = map[string]bool{}
	f.engine.networks["fartex_default"] = "fartex"
	f.engine.volumes["fartex-ledger"] = "fartex"
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("install returned %d:\n%s", code, f.out)
	}
	for _, call := range f.engine.calls {
		for _, arg := range call {
			if strings.Contains(arg, ".Labels") || strings.Contains(arg, ".Label ") {
				t.Fatalf("Fartex sent a label template to Podman: %v", call)
			}
		}
	}
}

func TestPodmanResourceOfAnotherProjectIsRefused(t *testing.T) {
	for _, kind := range []string{"network", "volume"} {
		f := newInstallFixture(t)
		podmanOnly(f)
		if kind == "network" {
			f.engine.networks["fartex_detect"] = "someone-else"
		} else {
			f.engine.volumes["fartex-ledger"] = "someone-else"
		}
		if code := f.run("install", "--yes", "--no-open"); code != 1 {
			t.Fatalf("%s: install returned %d:\n%s", kind, code, f.out)
		}
		if !strings.Contains(f.out.String(), "belongs to another project") {
			t.Fatalf("%s of another project: no explanation:\n%s", kind, f.out)
		}
	}
}
