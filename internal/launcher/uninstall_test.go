package launcher

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func installedFixture(t *testing.T) *installFixture {
	t.Helper()
	f := newInstallFixture(t)
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("install returned %d:\n%s", code, f.out)
	}
	f.out.Reset()
	return f
}

func (f *installFixture) fakeLauncherFile(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), ".local", "bin")
	_ = os.MkdirAll(dir, 0o755)
	path := filepath.Join(dir, "fartex")
	_ = os.WriteFile(path, []byte("x"), 0o755)
	f.app.selfPath = func() (string, error) { return path, nil }
	t.Setenv("HOME", filepath.Dir(filepath.Dir(dir)))
	return path
}

func TestUninstallKeepsDataAndSaysExactlyWhatRemains(t *testing.T) {
	f := installedFixture(t)
	self := f.fakeLauncherFile(t)
	other := "someone-elses-volume"
	f.engine.volumes[other] = "other-project"
	f.engine.images["postgres:15"] = "sha256:" + strings.Repeat("7", 64)
	if code := f.run("uninstall", "--yes"); code != 0 {
		t.Fatalf("uninstall returned %d:\n%s", code, f.out)
	}
	if len(f.engine.containers) != 0 {
		t.Fatal("containers remain")
	}
	for _, v := range fartexVolumes {
		if f.engine.volumes[v] != "fartex" {
			t.Fatalf("data volume %s was removed without --remove-data", v)
		}
	}
	if f.engine.volumes[other] != "other-project" || f.engine.images["postgres:15"] == "" {
		t.Fatal("uninstall touched something that is not Fartex's")
	}
	for ref := range f.engine.images {
		if strings.HasPrefix(ref, "fartex-") || strings.Contains(ref, "registry.test") || strings.Contains(ref, "@sha256") && ref != "postgres:15" {
			t.Fatalf("image %s remains", ref)
		}
	}
	for _, name := range []string{"secrets.env", "state.json"} {
		if _, err := os.Stat(filepath.Join(f.home, name)); err != nil {
			t.Fatalf("%s must remain with the data: %v", name, err)
		}
	}
	for _, name := range []string{"kit.yaml", "compose.env", installJournalName, "answers.json"} {
		if _, err := os.Stat(filepath.Join(f.home, name)); err == nil {
			t.Fatalf("%s remains", name)
		}
	}
	if _, err := os.Stat(self); err == nil {
		t.Fatal("the launcher file was not removed")
	}
	text := f.out.String()
	for _, want := range []string{"What remains", "fartex-ledger", "secrets.env", "--remove-data"} {
		if !strings.Contains(text, want) {
			t.Errorf("output misses %q:\n%s", want, text)
		}
	}
}

func TestUninstallRemoveDataNeedsTheDeploymentName(t *testing.T) {
	f := installedFixture(t)
	f.fakeLauncherFile(t)
	if code := f.run("uninstall", "--yes", "--remove-data"); code != 1 || !strings.Contains(f.out.String(), "--confirm-name") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if code := f.run("uninstall", "--yes", "--remove-data", "--confirm-name", "nope"); code != 1 {
		t.Fatalf("a wrong name was accepted: %d", code)
	}
	if f.engine.volumes["fartex-ledger"] != "fartex" {
		t.Fatal("data was removed after a refusal")
	}
	if _, err := os.Stat(filepath.Join(f.home, "secrets.env")); err != nil {
		t.Fatal("state was removed after a refusal")
	}
}

func TestUninstallRemoveDataWithTheNameRemovesEverythingOfFartex(t *testing.T) {
	f := installedFixture(t)
	f.fakeLauncherFile(t)
	f.engine.volumes["keepme"] = "other"
	if code := f.run("uninstall", "--yes", "--remove-data", "--confirm-name", "fartex"); code != 0 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if left := f.engine.fartexResources(); len(left) != 0 {
		t.Fatalf("resources remain: %v", left)
	}
	if f.engine.volumes["keepme"] != "other" {
		t.Fatal("a volume of another project was removed")
	}
	if _, err := os.Stat(f.home); err == nil {
		t.Fatal("the state folder remains")
	}
}

func TestUninstallTypedNameAtThePrompt(t *testing.T) {
	f := installedFixture(t)
	f.fakeLauncherFile(t)
	f.app.stdinTTY = func() bool { return true }
	f.app.in = strings.NewReader("y\nfartex\n")
	if code := f.run("uninstall", "--remove-data"); code != 0 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if len(f.engine.fartexResources()) != 0 {
		t.Fatal("data remains after the name was typed")
	}
}

func TestUninstallKeepsAnImageThatWasThereBeforeTheInstall(t *testing.T) {
	f := newInstallFixture(t)
	pg := thirdPartyRefs()[0]
	f.engine.images[pg] = "sha256:" + strings.Repeat("e", 64)
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("install returned %d", code)
	}
	f.fakeLauncherFile(t)
	if code := f.run("uninstall", "--yes"); code != 0 {
		t.Fatalf("uninstall returned %d:\n%s", code, f.out)
	}
	if _, ok := f.engine.images[pg]; !ok {
		t.Fatal("an image that was there before the install was removed")
	}
}

func TestUninstallTwiceIsSafeAndNothingInstalledIsSaid(t *testing.T) {
	f := installedFixture(t)
	f.fakeLauncherFile(t)
	_ = f.run("uninstall", "--yes", "--remove-data", "--confirm-name", "fartex")
	f.out.Reset()
	if code := f.run("uninstall", "--yes"); code != 0 || !strings.Contains(f.out.String(), "Nothing to uninstall") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
}

func TestUninstallRefusesWithoutConfirmationAndWithoutATerminal(t *testing.T) {
	f := installedFixture(t)
	f.fakeLauncherFile(t)
	if code := f.run("uninstall"); code != 1 || !strings.Contains(f.out.String(), "--yes") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if len(f.engine.containers) == 0 {
		t.Fatal("uninstall acted without consent")
	}
}

func TestUninstallRemovesOnlyTheProfileLineThatTheBootstrapAdded(t *testing.T) {
	f := installedFixture(t)
	self := f.fakeLauncherFile(t)
	home := filepath.Dir(filepath.Dir(filepath.Dir(self)))
	profile := filepath.Join(home, ".profile")
	_ = os.WriteFile(profile, []byte("export A=1\ncase \":$PATH:\" in *\":/x:\"*) ;; esac # fartex installer\nexport B=2\n"), 0o644)
	if code := f.run("uninstall", "--yes"); code != 0 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	data, _ := os.ReadFile(profile)
	if strings.Contains(string(data), "fartex installer") || !strings.Contains(string(data), "export A=1") || !strings.Contains(string(data), "export B=2") {
		t.Fatalf("profile after uninstall:\n%s", data)
	}
}

// After an update, the images of the new version were added by the update, not by
// the install. Uninstall removes them too, and counts each image once.
func TestUninstallRemovesTheImagesOfAnUpdatedVersionAndCountsThemOnce(t *testing.T) {
	f := updatedFixture(t)
	if f.run("update", "--yes", "--no-open") != 0 {
		t.Fatal("fixture update failed")
	}
	f.out.Reset()
	if code := f.run("uninstall", "--yes"); code != 0 {
		t.Fatalf("uninstall returned %d:\n%s", code, f.out)
	}
	for ref := range f.engine.images {
		if strings.HasPrefix(ref, "fartex-") {
			t.Fatalf("image %s remains:\n%s", ref, f.out)
		}
	}
	if f.engine.count("image", "rm", "fartex-api:0.2.0") != 1 {
		t.Fatal("uninstall did not remove the updated image exactly once")
	}
}
