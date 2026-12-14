package launcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (f *installFixture) installed(t *testing.T) {
	t.Helper()
	for _, s := range []string{"api", "collector", "detect", "gateway", "agents", "connectors"} {
		if _, ok := f.engine.images["fartex-"+s+":0.1.0"]; !ok {
			t.Errorf("image fartex-%s:0.1.0 is not on the machine", s)
		}
	}
	for _, name := range []string{"state.json", "kit.yaml", "compose.env", "secrets.env"} {
		if _, err := os.Stat(filepath.Join(f.home, name)); err != nil {
			t.Errorf("%s missing: %v", name, err)
		}
	}
	j, _ := openJournal(f.home, installJournalName)
	if j.incomplete() || len(j.records) == 0 {
		t.Error("the journal must end with a complete record")
	}
}

func TestInstallHappyPath(t *testing.T) {
	f := newInstallFixture(t)
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("install returned %d:\n%s", code, f.out)
	}
	f.installed(t)
	if !strings.Contains(f.out.String(), "Sign in: http://127.0.0.1:7780/login#token=") {
		t.Fatalf("no sign-in link:\n%s", f.out)
	}
	if f.engine.count("compose", "version") == 0 || f.engine.count("pull", "--quiet", f.info.Ref("api")) != 1 {
		t.Fatal("the api image was not pulled by digest exactly once")
	}
	// Images are pulled by digest and tagged with the local name that the kit file uses.
	api, _ := f.info.Image("api")
	if f.engine.images["fartex-api:0.1.0"] != api.Config {
		t.Fatal("the local tag does not point at the verified image")
	}
}

func TestInstallJournalAndOutputNeverHoldASecret(t *testing.T) {
	f := newInstallFixture(t)
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("install returned %d:\n%s", code, f.out)
	}
	inst, err := loadInstallation(f.home)
	if err != nil || inst.password == "" {
		t.Fatal("no password")
	}
	journal, _ := os.ReadFile(filepath.Join(f.home, installJournalName))
	secrets := append(inst.secrets(), inst.password)
	for _, secret := range secrets {
		if strings.Contains(string(journal), secret) || strings.Contains(f.out.String(), secret) {
			t.Fatal("a secret is in the journal or in the output")
		}
	}
}

func TestInstallRetriesTransientPullFailures(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.pullTransient = 2
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("install returned %d:\n%s", code, f.out)
	}
	if !strings.Contains(f.out.String(), "Trying again") {
		t.Fatalf("the retry was not shown:\n%s", f.out)
	}
	f.installed(t)
}

func TestInstallGivesUpAfterTheRetriesAndLeavesNothing(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.pullTransient = 1000
	before := f.imagesNow()
	if code := f.run("install", "--yes", "--no-open"); code != 1 {
		t.Fatalf("install returned %d, want 1:\n%s", code, f.out)
	}
	f.assertClean(t, before)
	text := f.out.String()
	for _, want := range []string{"could not download", "left as it was", "--bundle"} {
		if !strings.Contains(text, want) {
			t.Errorf("message misses %q:\n%s", want, text)
		}
	}
}

func TestInstallPermanentPullFailureRollsBackThePulledImages(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.pullFailRef = "fartex-gateway"
	before := f.imagesNow()
	if code := f.run("install", "--yes", "--no-open"); code != 1 {
		t.Fatalf("install returned %d:\n%s", code, f.out)
	}
	f.assertClean(t, before)
	if !strings.Contains(f.out.String(), "pull access denied") && !strings.Contains(f.out.String(), "not allowed to download") {
		t.Fatalf("the cause was not explained:\n%s", f.out)
	}
}

func TestInstallKeepsAnImageThatWasThereBefore(t *testing.T) {
	f := newInstallFixture(t)
	pg := thirdPartyRefs()[0]
	f.engine.images[pg] = "sha256:" + strings.Repeat("e", 64)
	f.engine.upErr = "service ledger failed to start"
	before := f.imagesNow()
	if code := f.run("install", "--yes", "--no-open"); code != 1 {
		t.Fatalf("install returned %d:\n%s", code, f.out)
	}
	f.assertClean(t, before)
	if _, ok := f.engine.images[pg]; !ok {
		t.Fatal("rollback removed an image that existed before the install")
	}
	if f.engine.count("pull", "--quiet", pg) != 0 {
		t.Fatal("an image that is already present was pulled again")
	}
}

func TestInstallRollsBackWhenTheStackDoesNotBecomeHealthy(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.unhealthy = true
	before := f.imagesNow()
	if code := f.run("install", "--yes", "--no-open"); code != 1 {
		t.Fatalf("install returned %d:\n%s", code, f.out)
	}
	f.assertClean(t, before)
	if !strings.Contains(f.out.String(), "did not start or become ready") {
		t.Fatalf("no explanation:\n%s", f.out)
	}
}

func TestInstallTwiceIsSafe(t *testing.T) {
	f := newInstallFixture(t)
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("first install returned %d:\n%s", code, f.out)
	}
	secrets, _ := os.ReadFile(filepath.Join(f.home, "secrets.env"))
	pulls := f.engine.count("pull")
	f.out.Reset()
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("second install returned %d:\n%s", code, f.out)
	}
	again, _ := os.ReadFile(filepath.Join(f.home, "secrets.env"))
	if string(again) != string(secrets) || f.engine.count("pull") != pulls {
		t.Fatal("the second install changed secrets or pulled again")
	}
	if !strings.Contains(f.out.String(), "already installed") {
		t.Fatalf("the second run did not say so:\n%s", f.out)
	}
}

func TestInstallFailureOnASecondRunDoesNotUndoTheFirstInstall(t *testing.T) {
	f := newInstallFixture(t)
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("install returned %d", code)
	}
	f.engine.unhealthy = true
	f.engine.stackUp = false // the stack is stopped, so the second run must start it, and the start fails
	f.engine.containers = map[string]bool{}
	f.app.ready = func(context.Context, string) bool { return false }
	if code := f.run("install", "--yes", "--no-open"); code != 1 {
		t.Fatalf("second install returned %d, want 1", code)
	}
	if _, ok := f.engine.images["fartex-api:0.1.0"]; !ok {
		t.Fatal("a failed second run removed images of the first install")
	}
	if _, err := os.Stat(filepath.Join(f.home, "secrets.env")); err != nil {
		t.Fatal("a failed second run removed the state of the first install")
	}
	if f.engine.volumes["fartex-ledger"] != "fartex" {
		t.Fatal("a failed second run removed the data volume")
	}
}

func TestInstallDryRunChangesNothing(t *testing.T) {
	f := newInstallFixture(t)
	before := f.imagesNow()
	if code := f.run("install", "--dry-run"); code != 0 {
		t.Fatalf("dry run returned %d:\n%s", code, f.out)
	}
	f.assertClean(t, before)
	for _, want := range []string{"will install", "7780", "registry.test", "does not change"} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("plan misses %q:\n%s", want, f.out)
		}
	}
	if f.engine.count("pull") != 0 || f.engine.count("up") != 0 {
		t.Fatal("a dry run changed the engine")
	}
}

func TestInstallWithoutYesAndWithoutATerminalRefuses(t *testing.T) {
	f := newInstallFixture(t)
	if code := f.run("install"); code != 1 || !strings.Contains(f.out.String(), "--yes") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
}

func TestInstallAsksBeforeStarting(t *testing.T) {
	f := newInstallFixture(t)
	f.app.stdinTTY = func() bool { return true }
	f.app.in = strings.NewReader("n\n")
	before := f.imagesNow()
	if code := f.run("install", "--no-open"); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	f.assertClean(t, before)
}

func TestInstallPortTakenUsesAnotherPortWithYes(t *testing.T) {
	f := newInstallFixture(t)
	f.app.portFree = func(p int) bool { return p != 7780 }
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if !strings.Contains(f.out.String(), "Port 7780 is in use") || !strings.Contains(f.out.String(), "http://127.0.0.1:7781") {
		t.Fatalf("the alternative port was not announced:\n%s", f.out)
	}
	state, _ := os.ReadFile(filepath.Join(f.home, "state.json"))
	if !strings.Contains(string(state), `"port": 7781`) {
		t.Fatalf("state: %s", state)
	}
}

func TestInstallPortTakenAsksWithoutYes(t *testing.T) {
	f := newInstallFixture(t)
	f.app.portFree = func(p int) bool { return p != 7780 }
	f.app.stdinTTY = func() bool { return true }
	f.app.in = strings.NewReader("y\ny\n")
	if code := f.run("install", "--no-open"); code != 0 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if !strings.Contains(f.out.String(), "Use port 7781 instead?") {
		t.Fatalf("no question:\n%s", f.out)
	}
}

func TestInstallExplicitPortTakenDoesNotPickAnother(t *testing.T) {
	f := newInstallFixture(t)
	f.app.portFree = func(p int) bool { return p != 7790 }
	if code := f.run("install", "--yes", "--port", "7790", "--no-open"); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if !strings.Contains(f.out.String(), "Port 7790 is already in use") {
		t.Fatalf("no explanation:\n%s", f.out)
	}
}

func TestInstallWithoutRegistryAccessOffersTheOtherWays(t *testing.T) {
	f := newInstallFixture(t)
	f.app.probeHost = func(context.Context, string) (bool, time.Time) { return false, time.Time{} }
	before := f.imagesNow()
	if code := f.run("install", "--yes", "--no-open"); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	f.assertClean(t, before)
	for _, want := range []string{"--bundle", "--host", "could not be reached"} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("misses %q:\n%s", want, f.out)
		}
	}
	if f.engine.count("pull") != 0 {
		t.Fatal("the installer tried to pull with no registry access")
	}
}

func TestInstallWithTooLittleDiskChangesNothing(t *testing.T) {
	f := newInstallFixture(t)
	f.app.diskFree = func(string) (uint64, error) { return 3 * gibibyte, nil }
	before := f.imagesNow()
	if code := f.run("install", "--yes", "--no-open"); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	f.assertClean(t, before)
	if !strings.Contains(f.out.String(), "3 GB free") || !strings.Contains(f.out.String(), "FARTEX_HOME") {
		t.Fatalf("no explanation:\n%s", f.out)
	}
}

func TestInstallWithAStoppedEngineChangesNothing(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.daemonUp = false
	before := f.imagesNow()
	if code := f.run("install", "--yes", "--no-open"); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	f.assertClean(t, before)
	if !strings.Contains(f.out.String(), "Start the Docker service") {
		t.Fatalf("no fix:\n%s", f.out)
	}
}

func TestInstallWithNoEngineShowsHowToGetPodman(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.have = map[string]bool{}
	f.app.readFile = func(string) ([]byte, error) { return []byte("ID=debian\nVERSION_ID=\"12\"\n"), nil }
	before := f.imagesNow()
	if code := f.run("install", "--yes", "--no-open"); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	f.assertClean(t, before)
	for _, want := range []string{"apt-get install", "podman", "--host", "--install-podman"} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("misses %q:\n%s", want, f.out)
		}
	}
}

func TestInstallUsesPodmanWhenDockerIsMissing(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.have = map[string]bool{"podman": true}
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if f.app.runtime.executable != "podman" || f.engine.count("compose") == 0 {
		t.Fatal("the install did not use podman")
	}
	if !strings.Contains(f.out.String(), "Podman") {
		t.Fatalf("the plan does not say Podman:\n%s", f.out)
	}
}

func TestInstallRefusesAMemoryStarvedEngine(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.memory = "2147483648"
	if code := f.run("install", "--yes"); code != 1 || !strings.Contains(f.out.String(), "8 GB") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
}

// crashAt makes the journal stop the run after record n.
type crashPanic struct{ at int }

func (f *installFixture) crashAt(n int) {
	f.app.journalAfter = func(seq int, _ string) {
		if seq == n {
			panic(crashPanic{n})
		}
	}
}

func (f *installFixture) runCatching(args ...string) (code int, crashed bool) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(crashPanic); !ok {
				panic(r)
			}
			crashed = true
		}
	}()
	return f.run(args...), false
}

func TestInstallResumesAfterACrashAtEveryJournalRecord(t *testing.T) {
	// Find how many records a full run writes.
	full := newInstallFixture(t)
	if code := full.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("full run returned %d", code)
	}
	j, _ := openJournal(full.home, installJournalName)
	total := len(j.records)
	if total < 10 {
		t.Fatalf("only %d journal records", total)
	}
	for n := 1; n < total; n++ {
		f := newInstallFixture(t)
		f.crashAt(n)
		if _, crashed := f.runCatching("install", "--yes", "--no-open"); !crashed {
			t.Fatalf("n=%d: the run did not reach record %d", n, n)
		}
		f.app.journalAfter = nil
		f.out.Reset()
		if code := f.run("install", "--yes", "--no-open"); code != 0 {
			t.Fatalf("n=%d: the rerun returned %d:\n%s", n, code, f.out)
		}
		f.installed(t)
		if f.engine.volumes["fartex-ledger"] != "fartex" {
			t.Fatalf("n=%d: the stack is not running after the rerun", n)
		}
	}
}

func TestInstallRollbackAfterACrashAtEveryJournalRecordLeavesNothing(t *testing.T) {
	full := newInstallFixture(t)
	_ = full.run("install", "--yes", "--no-open")
	j, _ := openJournal(full.home, installJournalName)
	total := len(j.records)
	for n := 1; n < total; n++ {
		f := newInstallFixture(t)
		before := f.imagesNow()
		f.crashAt(n)
		if _, crashed := f.runCatching("install", "--yes", "--no-open"); !crashed {
			t.Fatalf("n=%d: no crash", n)
		}
		f.app.journalAfter = nil
		f.out.Reset()
		if code := f.run("install", "--rollback"); code != 0 {
			t.Fatalf("n=%d: rollback returned %d:\n%s", n, code, f.out)
		}
		f.assertClean(t, before)
	}
}

func TestInstallRollbackWithNothingToUndo(t *testing.T) {
	f := newInstallFixture(t)
	if code := f.run("install", "--rollback"); code != 0 || !strings.Contains(f.out.String(), "Nothing to undo") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
}

func TestInstallRefusesToRollBackACompletedInstall(t *testing.T) {
	f := newInstallFixture(t)
	_ = f.run("install", "--yes", "--no-open")
	f.out.Reset()
	if code := f.run("install", "--rollback"); code != 1 || !strings.Contains(f.out.String(), "fartex uninstall") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if _, ok := f.engine.images["fartex-api:0.1.0"]; !ok {
		t.Fatal("the completed install was undone")
	}
}

func TestInstallRefusesAnEngineResourceOfAnotherProject(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.volumes["fartex-ledger"] = "someone-else"
	before := f.imagesNow()
	if code := f.run("install", "--yes", "--no-open"); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if f.engine.volumes["fartex-ledger"] != "someone-else" {
		t.Fatal("a volume of another project was changed")
	}
	_ = before
	if !strings.Contains(f.out.String(), "belongs to another project") {
		t.Fatalf("no explanation:\n%s", f.out)
	}
}

// Docker 26 answers "info --format" with the error text and exit code 0 when
// its engine is down. Found by the real-engine lane: the install said "Docker
// has 0.0 GB of memory" instead of "start Docker".
func TestStoppedEngineIsFoundEvenWhenInfoExitsZero(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.daemonUp = false
	f.engine.infoExitsZero = true
	if code := f.run("install", "--yes", "--no-open"); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	text := f.out.String()
	if !strings.Contains(text, "engine could not be reached") && !strings.Contains(text, "Start") && !strings.Contains(text, "start") {
		t.Fatalf("the message does not say that the engine is stopped:\n%s", text)
	}
	if strings.Contains(text, "0.0 GB") {
		t.Fatalf("the message blames memory:\n%s", text)
	}
}

// Podman on a machine without unqualified-search registries (Debian) cannot pull
// the short name of the database image. Fartex names Docker Hub in full.
func TestPodmanPullsDockerHubImagesByTheirFullName(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.have = map[string]bool{"podman": true}
	f.engine.podmanStrict = true
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	pulled := false
	for _, args := range f.engine.calls {
		call := strings.Join(args, " ")
		if strings.Contains(call, "pull") && strings.Contains(call, "docker.io/library/postgres") {
			pulled = true
		}
		if strings.Contains(call, "pull") && strings.Contains(call, " postgres:") {
			t.Fatalf("a short name was pulled: %s", call)
		}
	}
	if !pulled {
		t.Fatal("the database image was not pulled by its full name")
	}
}

func TestDockerKeepsPullingShortNames(t *testing.T) {
	f := newInstallFixture(t)
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	for _, args := range f.engine.calls {
		call := strings.Join(args, " ")
		if strings.Contains(call, "docker.io/library/") {
			t.Fatalf("Docker was given a rewritten name: %s", call)
		}
	}
}

func TestOtherComposeErrorsGetNoPodmanHint(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.upErr = "some other failure"
	if code := f.run("install", "--yes", "--no-open"); code != 1 {
		t.Fatalf("returned %d", code)
	}
	if strings.Contains(f.out.String(), "does not accept a tmpfs option") {
		t.Fatalf("an unrelated error was explained as a Podman problem:\n%s", f.out)
	}
}
