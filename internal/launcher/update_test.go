package launcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/release"
)

func TestCompareVersionsMultiDigit(t *testing.T) {
	for _, pair := range [][2]string{
		{"1.9.0", "1.10.0"},
		{"9.99.99", "10.0.0"},
		{"12.34.99", "12.34.100"},
		{"1.10.10-rc.9", "1.10.10-rc.10"},
		{"1.10.99999999999999999999", "1.10.100000000000000000000"},
	} {
		lo, hi := pair[0], pair[1]
		if compareVersions(lo, hi) >= 0 || compareVersions(hi, lo) <= 0 {
			t.Errorf("expected %s before %s in both comparison directions", lo, hi)
		}
	}
	if compareVersions("v10.20.30+9", "10.20.30+10") != 0 {
		t.Error("build metadata changed numeric version equality")
	}
}

// release2 is the next release: other image digests, other version.
func (f *installFixture) newRelease(version string) release.Info {
	images := ""
	for i, s := range release.Services {
		if images != "" {
			images += ","
		}
		images += fmt.Sprintf("%s=sha256:%064x/sha256:%064x", s, i+501, i+601)
	}
	info, err := release.ParseInfo(version, "registry.test/fartex", images, "")
	if err != nil {
		panic(err)
	}
	for _, s := range release.Services {
		img, _ := info.Image(s)
		f.engine.registry[info.Ref(s)] = img.Config
	}
	return info
}

func (f *installFixture) stateVersion(t *testing.T) string {
	t.Helper()
	inst, err := loadInstallation(f.home)
	if err != nil || inst.state == nil {
		t.Fatalf("state: %v", err)
	}
	return strings.TrimPrefix(inst.state.Images.API, apiImage)
}

func updatedFixture(t *testing.T) *installFixture {
	f := dataFixture(t)
	f.app.info = f.newRelease("0.2.0")
	f.out.Reset()
	return f
}

func TestUpdateKeepsTheDataAndTakesABackupFirst(t *testing.T) {
	f := updatedFixture(t)
	if code := f.run("update", "--yes", "--no-open"); code != 0 {
		t.Fatalf("update returned %d:\n%s", code, f.out)
	}
	if f.stateVersion(t) != "0.2.0" {
		t.Fatal("the state still names the old version")
	}
	if f.engine.runningVersion != "0.2.0" || f.engine.db != "cases=3" {
		t.Fatalf("running %q db %q", f.engine.runningVersion, f.engine.db)
	}
	if _, ok := f.engine.images["fartex-api:0.2.0"]; !ok {
		t.Fatal("new image missing")
	}
	if _, ok := f.engine.images["fartex-api:0.1.0"]; ok {
		t.Fatal("the old image was not removed after a good update")
	}
	backups, _ := filepath.Glob(filepath.Join(f.home, "backups", "pre-update-0.1.0-*"))
	if len(backups) != 1 || !strings.Contains(f.out.String(), backups[0]) {
		t.Fatalf("backup: %v\n%s", backups, f.out)
	}
	if _, err := os.Stat(filepath.Join(f.home, "update-prev")); err == nil {
		t.Fatal("update-prev was left")
	}
}

func TestUpdateGoesBackWhenTheNewVersionIsNotHealthy(t *testing.T) {
	f := updatedFixture(t)
	f.engine.migrateOn = "0.2.0"
	f.engine.unhealthyVersion = "0.2.0"
	if code := f.run("update", "--yes", "--no-open"); code != 1 {
		t.Fatalf("update returned %d:\n%s", code, f.out)
	}
	if f.stateVersion(t) != "0.1.0" {
		t.Fatal("the state was not put back")
	}
	if f.engine.db != "cases=3" {
		t.Fatalf("the migrated database was not restored from the backup: %q", f.engine.db)
	}
	if f.engine.runningVersion != "0.1.0" || len(f.engine.containers) == 0 {
		t.Fatalf("the old version is not running again (version %q)", f.engine.runningVersion)
	}
	if _, ok := f.engine.images["fartex-api:0.2.0"]; ok {
		t.Fatal("the new image was not removed")
	}
	if _, ok := f.engine.images["fartex-api:0.1.0"]; !ok {
		t.Fatal("the old image is gone")
	}
	text := f.out.String()
	for _, want := range []string{"goes back to version 0.1.0", "is running again"} {
		if !strings.Contains(text, want) {
			t.Errorf("misses %q:\n%s", want, text)
		}
	}
	if f.engine.evidence["a.bin"] != "evidence one" {
		t.Fatal("the evidence changed")
	}
	if _, err := os.Stat(filepath.Join(f.home, updateJournalName)); err == nil {
		t.Fatal("the journal was left after a clean rollback")
	}
}

func TestUpdateWhenThePullFailsNeverStopsTheOldVersion(t *testing.T) {
	f := updatedFixture(t)
	f.engine.pullFailRef = "fartex-gateway"
	if code := f.run("update", "--yes", "--no-open"); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if f.engine.count("compose", "--project-name", "fartex") > 0 && f.engine.count("down", "--remove-orphans") > 0 {
		t.Fatal("the old version was stopped before the images were ready")
	}
	if f.stateVersion(t) != "0.1.0" || f.engine.runningVersion == "0.2.0" {
		t.Fatal("the installation changed")
	}
	if _, ok := f.engine.images["fartex-api:0.2.0"]; ok {
		t.Fatal("pulled images were left")
	}
}

func TestUpdateStopsWhenTheBackupFails(t *testing.T) {
	f := updatedFixture(t)
	f.app.runner = &failingStream{f.engine}
	pulls := f.engine.count("pull")
	if code := f.run("update", "--yes", "--no-open"); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if f.stateVersion(t) != "0.1.0" || f.engine.count("pull") != pulls {
		t.Fatal("the update went on without a backup")
	}
	if !strings.Contains(f.out.String(), "backup before the update failed") {
		t.Fatalf("no explanation:\n%s", f.out)
	}
}

func TestUpdateToTheSameVersionDoesNothing(t *testing.T) {
	f := dataFixture(t)
	if code := f.run("update", "--yes"); code != 1 || !strings.Contains(f.out.String(), "--allow-downgrade") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
}

func TestUpdateRefusesAnOlderLauncher(t *testing.T) {
	f := dataFixture(t)
	f.app.info = f.newRelease("0.0.9")
	if code := f.run("update", "--yes"); code != 1 || !strings.Contains(f.out.String(), "older") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
}

func TestUpdateWithoutConfirmationDoesNothing(t *testing.T) {
	f := updatedFixture(t)
	pulls := f.engine.count("pull")
	if code := f.run("update"); code != 1 || f.stateVersion(t) != "0.1.0" || f.engine.count("pull") != pulls {
		t.Fatalf("returned %d", code)
	}
}

func TestUpdateFromABundle(t *testing.T) {
	f := updatedFixture(t)
	f.engine.registryUp = false
	f.app.probeHost = func(context.Context, string) (bool, time.Time) { return false, time.Time{} }
	bundle, sum := f.makeBundle(t, "amd64", "0.2.0")
	pullsBefore := f.engine.count("pull")
	if code := f.run("update", "--yes", "--no-open", "--bundle", bundle, "--sha256", sum); code != 0 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if f.stateVersion(t) != "0.2.0" || f.engine.count("pull") != pullsBefore {
		t.Fatal("the bundle was not used")
	}
}

func TestUpdateAfterACrashAtEveryJournalRecordEndsUpdatedOrBack(t *testing.T) {
	probe := updatedFixture(t)
	if code := probe.run("update", "--yes", "--no-open"); code != 0 {
		t.Fatalf("probe update returned %d", code)
	}
	j, _ := openJournal(probe.home, updateJournalName)
	total := len(j.records)
	if total < 8 {
		t.Fatalf("only %d records", total)
	}
	for n := 1; n < total; n++ {
		f := updatedFixture(t)
		f.engine.migrateOn = "0.2.0"
		f.crashAt(n)
		if _, crashed := f.runCatching("update", "--yes", "--no-open"); !crashed {
			t.Fatalf("n=%d: no crash", n)
		}
		f.app.journalAfter = nil
		f.out.Reset()
		if code := f.run("update", "--yes", "--no-open"); code != 0 {
			t.Fatalf("n=%d: the rerun returned %d:\n%s", n, code, f.out)
		}
		if f.stateVersion(t) != "0.2.0" || f.engine.runningVersion != "0.2.0" {
			t.Fatalf("n=%d: version %s running %s", n, f.stateVersion(t), f.engine.runningVersion)
		}
		if !strings.HasPrefix(f.engine.db, "cases=3") || f.engine.evidence["a.bin"] != "evidence one" {
			t.Fatalf("n=%d: data lost: %q", n, f.engine.db)
		}
	}
}

// Docker removes an image with its last tag. Podman keeps the name that a pull by digest gave it, so removing
// the tag alone leaves the old image on the disk. After a good update, none of the names of the old images may remain.
func TestUpdateRemovesTheNamesThatThePullGaveTheOldImages(t *testing.T) {
	f := updatedFixture(t)
	var before []string
	for ref := range f.engine.images {
		if strings.Contains(ref, "@sha256:") && strings.HasPrefix(ref, "registry.test/fartex/") {
			before = append(before, ref)
		}
	}
	if len(before) == 0 {
		t.Fatal("the fixture has no image that was pulled by digest")
	}
	if code := f.run("update", "--yes", "--no-open"); code != 0 {
		t.Fatalf("update returned %d:\n%s", code, f.out)
	}
	for _, ref := range before {
		if _, ok := f.engine.images[ref]; ok {
			t.Errorf("the old image name %s is still on the machine after the update", ref)
		}
	}
}
