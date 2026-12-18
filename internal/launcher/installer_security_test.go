package launcher

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRestoreRefusesABackupWithoutTheInstallationMACKey(t *testing.T) {
	f := dataFixture(t)
	backup := filepath.Join(t.TempDir(), "copy.fxbak")
	if f.run("backup", "--out", backup) != 0 {
		t.Fatal("fixture backup failed")
	}
	_ = os.Remove(filepath.Join(f.home, secretsDirName, "backup-mac"))
	f.engine.db = "keep current data"
	if code := f.run("restore", backup, "--yes"); code == 0 || f.engine.db != "keep current data" {
		t.Fatal("restore accepted a backup without a valid MAC")
	}
}

func TestLegacyRestoreRequiresTypedConfirmationAndNeverConnectsPgRestore(t *testing.T) {
	f := dataFixture(t)
	backup := filepath.Join(t.TempDir(), "copy.fxbak")
	if f.run("backup", "--out", backup) != 0 {
		t.Fatal("fixture backup failed")
	}
	_ = os.Remove(filepath.Join(f.home, secretsDirName, backupMACKeyFile))
	args := []string{"restore", backup, "--yes", "--allow-unauthenticated"}
	if f.run(args...) == 0 {
		t.Fatal("the override flag bypassed typed confirmation")
	}
	f.app.stdinTTY = func() bool { return true }
	f.app.in = strings.NewReader("restore unauthenticated backup\n")
	if f.run(args...) != 0 {
		t.Fatal("a typed legacy restore did not complete")
	}
	var extracted bool
	for _, call := range f.engine.calls {
		if hasSeq(call, []string{"pg_restore"}) && !hasSeq(call, []string{"--list"}) {
			if hasSeq(call, []string{"-U"}) || hasSeq(call, []string{"-d"}) ||
				!hasSeq(call, []string{"--data-only"}) || !hasSeq(call, []string{"--file=-"}) {
				t.Fatal("an unauthenticated dump was passed to a restore session")
			}
			extracted = true
		}
	}
	if !extracted {
		t.Fatal("the backup was not restored")
	}
}

func TestRestoreValidatesEvidenceBeforeDroppingDatabase(t *testing.T) {
	f := dataFixture(t)
	inst, err := loadInstallation(f.home)
	if err != nil {
		t.Fatal(err)
	}
	parts := t.TempDir()
	if err := os.WriteFile(filepath.Join(parts, partLedger), []byte("DUMP:old data"), 0o600); err != nil {
		t.Fatal(err)
	}
	var content bytes.Buffer
	tw := tar.NewWriter(&content)
	if err := tw.WriteHeader(&tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "other"}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parts, partEvidence), content.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	before := f.engine.count("psql")
	err = f.app.restoreData(context.Background(), f.home, inst, parts, false)
	if err == nil || f.engine.count("psql") != before {
		t.Fatal("restore did not reject an evidence link before accessing the database")
	}
}

func TestRestoreRefusesAnUnexpectedDumpObjectBeforeDroppingDatabase(t *testing.T) {
	f := dataFixture(t)
	file := filepath.Join(t.TempDir(), "backup.fxbak")
	if f.run("backup", "--out", file) != 0 {
		t.Fatal("fixture backup failed")
	}
	f.engine.dumpListing = "1; 3079 100 EXTENSION - unexpected fartex\n"
	before := f.engine.count("psql")
	if f.run("restore", file, "--yes") == 0 || f.engine.count("psql") != before {
		t.Fatal("restore accepted a dump with an unexpected object")
	}
}

func TestAnInterruptedUpdateRollbackBlocksOtherCommands(t *testing.T) {
	f := updatedFixture(t)
	f.engine.unhealthyVersion = "0.2.0"
	f.app.journalAfter = func(seq int, event string) {
		if event == "undone" {
			panic(crashPanic{seq})
		}
	}
	if _, crashed := f.runCatching("update", "--yes", "--no-open"); !crashed {
		t.Fatal("fixture did not crash during rollback")
	}
	f.app.journalAfter = nil
	f.out.Reset()
	if code := f.run("status"); code == 0 || !strings.Contains(f.out.String(), "restore") {
		t.Fatal("status proceeded during an unfinished database recovery")
	}
}

func TestRollbackRestoresDataAfterACrashAtEveryUndoRecord(t *testing.T) {
	probe := updatedFixture(t)
	probe.engine.unhealthyVersion = "0.2.0"
	var points []int
	probe.app.journalAfter = func(seq int, event string) {
		if event == "undone" || event == "rolledback" {
			points = append(points, seq)
		}
	}
	if probe.run("update", "--yes", "--no-open") != 1 || len(points) < 3 {
		t.Fatal("the failed update did not exercise rollback")
	}
	for _, seq := range points {
		t.Run(fmt.Sprint(seq), func(t *testing.T) {
			f := updatedFixture(t)
			f.engine.migrateOn, f.engine.unhealthyVersion = "0.2.0", "0.2.0"
			f.crashAt(seq)
			if _, crashed := f.runCatching("update", "--yes", "--no-open"); !crashed {
				t.Fatal("rollback did not reach the crash point")
			}
			f.app.journalAfter = nil
			f.app.info = f.info
			// Recovery completes first. The original launcher must then refuse
			// the new request to update the recovered installation to itself.
			f.out.Reset()
			if f.run("update", "--yes", "--no-open") != 1 || !strings.Contains(f.out.String(), "older or equal") ||
				f.stateVersion(t) != "0.1.0" || f.engine.db != "cases=3" ||
				f.engine.runningVersion != "0.1.0" || pendingRestore(f.home) {
				t.Fatal("the previous version and data were not recovered before refusal", f.out)
			}
		})
	}
}

func TestRollbackRefusesAnOutsideTemporaryPath(t *testing.T) {
	f := newInstallFixture(t)
	outside := t.TempDir()
	marker := filepath.Join(outside, "keep")
	if err := os.WriteFile(marker, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	step := journalStep{Op: "tmp", Key: outside}
	ok, _ := f.app.undoStep(context.Background(), f.home, step, nil)
	if _, err := os.Stat(marker); ok || err != nil {
		t.Fatal("rollback accepted a temporary path outside the state folder")
	}
}

func TestRollbackRefusesAnUnrelatedImage(t *testing.T) {
	f := newInstallFixture(t)
	const ref = "other-tool:stable"
	f.engine.images[ref] = "sha256:" + strings.Repeat("5", 64)
	step := journalStep{Op: "loaded", Key: ref}
	ok, _ := f.app.undoStep(context.Background(), f.home, step, nil)
	if _, exists := f.engine.images[ref]; ok || !exists {
		t.Fatal("rollback accepted an unrelated image from the journal")
	}
}

func TestRollbackRefusesAnUnexpectedJournalRuntime(t *testing.T) {
	f := newInstallFixture(t)
	j, err := openJournal(f.home, installJournalName)
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	if _, err := j.begin("home", f.home, map[string]string{"runtime": "unexpected-runtime"}); err != nil {
		t.Fatal(err)
	}
	if left := rollbackJournal(context.Background(), f.app, j, f.home, f.out); len(left) == 0 || f.app.runtime.executable == "unexpected-runtime" {
		t.Fatal("the journal selected an unexpected executable")
	}
}

func TestStateHomeRefusesAGroupWritableDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix mode test")
	}
	home := t.TempDir()
	t.Setenv("FARTEX_HOME", home)
	if err := os.Chmod(home, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, err := stateHome(); err == nil {
		t.Fatal("a group-writable state folder was accepted")
	}
}

func TestDefaultHomeIsIndependentOfTheWorkingDirectory(t *testing.T) {
	t.Setenv("FARTEX_HOME", "")
	t.Chdir(t.TempDir())
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	home, err := stateHome()
	if err != nil || home != filepath.Join(userHome, ".fartex") {
		t.Fatal("state discovery did not use the per-user directory")
	}
}

func TestUninstallPreservesForeignFilesBackupsAndPreexistingTags(t *testing.T) {
	f := newInstallFixture(t)
	image, _ := f.info.Image("api")
	f.engine.images["fartex-api:0.1.0"] = image.Config
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatal("fixture install failed")
	}
	for _, name := range []string{"other.txt", "backups/export.fxbak"} {
		dst := filepath.Join(f.home, name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if code := f.run("uninstall", "--yes", "--keep-launcher"); code != 0 {
		t.Fatal("uninstall failed")
	}
	for _, name := range []string{"other.txt", "backups/export.fxbak"} {
		if _, err := os.Stat(filepath.Join(f.home, name)); err != nil {
			t.Errorf("uninstall removed %s", name)
		}
	}
	if _, present := f.engine.images["fartex-api:0.1.0"]; !present {
		t.Error("uninstall removed a preexisting image tag")
	}
	f.out.Reset()
	if code := f.run("uninstall", "--yes", "--keep-launcher", "--remove-data", "--confirm-name", "fartex"); code != 0 {
		t.Fatal("uninstall with data removal failed")
	}
	if _, err := os.Stat(filepath.Join(f.home, "other.txt")); err != nil || !strings.Contains(f.out.String(), "other.txt") {
		t.Error("uninstall failed to preserve and report a foreign file")
	}
	if _, err := os.Stat(filepath.Join(f.home, "backups")); !os.IsNotExist(err) {
		t.Error("uninstall with data removal kept the backups")
	}
}

func TestUpRefusesAnImageWithTheWrongConfigDigest(t *testing.T) {
	f := newInstallFixture(t)
	if code := f.run("install", "--yes", "--no-open"); code != 0 || f.run("down") != 0 {
		t.Fatal("fixture install or stop failed")
	}
	f.engine.images["fartex-api:0.1.0"] = "sha256:" + strings.Repeat("9", 64)
	before := f.engine.count("up", "-d")
	if code := f.run("up", "--no-open"); code == 0 || f.engine.count("up", "-d") != before {
		t.Fatal("up started an image with the wrong config digest")
	}
}

func TestOfflineBackupUsesTheLocalToolImage(t *testing.T) {
	f := newInstallFixture(t)
	bundle, sum := f.makeBundle(t, "amd64", "0.1.0")
	if code := f.run("install", "--yes", "--no-open", "--bundle", bundle, "--sha256", sum); code != 0 {
		t.Fatal("fixture bundle install failed")
	}
	if code := f.run("backup"); code != 0 {
		t.Fatal("backup failed")
	}
	for _, store := range []string{"evidence", "collected", "restricted"} {
		if f.engine.count("--pull=never", "-v", "fartex-"+store+":/data/"+store+":ro", "--entrypoint", "bash", ledgerImage) != 1 {
			t.Errorf("backup did not use the recorded local tool image for %s", store)
		}
	}
}

func TestInstallRefusesUnexpectedLoadedImageNames(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.hook = func(args []string) (string, string, int, bool) {
		if args[0] != "load" {
			return "", "", 0, false
		}
		image, _ := f.info.Image("api")
		f.engine.images["unexpected-name:latest"] = image.Config
		return "Loaded image: unexpected-name:latest\n", "", 0, true
	}
	bundle, sum := f.makeBundle(t, "amd64", "0.1.0")
	code := f.run("install", "--yes", "--no-open", "--bundle", bundle, "--sha256", sum)
	_, present := f.engine.images["unexpected-name:latest"]
	if code == 0 || present || !strings.Contains(f.out.String(), "unexpected image name") {
		t.Fatal("install did not explicitly reject and clean up unexpected loaded tags")
	}
}

func TestUninstallRefusesAProjectContainerWithoutTheInstallID(t *testing.T) {
	f := installedFixture(t)
	f.engine.hook = func(args []string) (string, string, int, bool) {
		if len(args) > 1 && args[0] == "ps" && args[1] == "-a" {
			if strings.Contains(strings.Join(args, " "), "label=io.fartex.install-id=") {
				return "", "", 0, true
			}
			return "other-project-container\n", "", 0, true
		}
		return "", "", 0, false
	}
	before := f.engine.count("rm", "-f", "-v")
	if f.run("uninstall", "--yes", "--keep-launcher") == 0 || f.engine.count("rm", "-f", "-v") != before {
		t.Fatal("uninstall acted on a project carrying only the Compose project label")
	}
}

func TestReleaseBundleChecksumCannotBeOverridden(t *testing.T) {
	f := newInstallFixture(t)
	bundle, sum := f.makeBundle(t, "amd64", "0.1.0")
	f.app.info.Bundles = map[string]string{"amd64": strings.Repeat("0", 64)}
	if code := f.run("install", "--yes", "--bundle", bundle, "--sha256", sum); code == 0 || f.engine.count("load") != 0 {
		t.Fatal("install accepted a checksum that conflicts with the release")
	}
}

func TestChangedHostKeyNeverEntersFirstUse(t *testing.T) {
	app, ssh, _, home, _ := remoteFixture(t)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	known := filepath.Join(home, "known_hosts")
	old := "server.example ssh-rsa previous-key\n"
	if err := os.WriteFile(known, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	ssh.known = func() bool { return false }
	target, _ := parseSSHHost("admin@server.example")
	err := app.verifyHostKey(context.Background(), home, target, installOptions{yes: true, hostKey: testFingerprint})
	data, _ := os.ReadFile(known)
	if err == nil || string(data) != old || ssh.find("ssh-keyscan") >= 0 {
		t.Fatal("verification treated an existing host as a first connection")
	}
}

func TestReleaseRegistryGrammarUsedForInstall(t *testing.T) {
	for _, path := range []string{"registry.example:5000/a-b", "registry.example/fartex"} {
		if !validRegistryPath(path) {
			t.Errorf("rejected valid registry %q", path)
		}
	}
	for _, path := range []string{"registry.example/a;", "registry.example/a$", "registry.example//fartex", "registry.example:abc/a"} {
		if validRegistryPath(path) {
			t.Errorf("accepted invalid registry %q", path)
		}
	}
}

func TestConnectRejectsInvalidRecordedPathsBeforeSSH(t *testing.T) {
	app, ssh, _, home, _ := remoteFixture(t)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, rec := range []remoteRecord{
		{Host: "server.example", Port: 7781, RemoteHome: "invalid home", Launcher: "~/.fartex-remote/fartex-123"},
		{Host: "server.example", Port: 7781, RemoteHome: "~/.fartex", Launcher: "invalid launcher"},
	} {
		data, _ := json.Marshal(rec)
		if err := os.WriteFile(filepath.Join(home, "remote.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if code := app.Execute(context.Background(), []string{"connect"}); code != 1 || len(ssh.calls) != 0 {
			t.Fatal("connect used an invalid path from disk")
		}
	}
}

func TestRemoteLauncherNeedsSignedChecksum(t *testing.T) {
	app, ssh, _, _, launcher := remoteFixture(t)
	if err := os.Remove(filepath.Join(filepath.Dir(launcher), "SHA256SUMS.minisig")); err != nil {
		t.Fatal(err)
	}
	code := app.Execute(context.Background(), []string{"install", "--host", "admin@server.example", "--yes", "--host-key-fingerprint", testFingerprint, "--remote-launcher", launcher})
	if code == 0 || ssh.find("scp") >= 0 {
		t.Fatal("remote launcher was uploaded on the strength of an adjacent checksum file")
	}
}

func TestJournalRejectsOverlongRecord(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, installJournalName), []byte(strings.Repeat(" ", 1<<20)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openJournal(home, installJournalName); err == nil {
		t.Fatal("overlong journal record was ignored")
	}
}

func TestPrereleaseVersionOrdering(t *testing.T) {
	versions := []string{"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.2", "1.0.0-alpha.10", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0"}
	for i := 1; i < len(versions); i++ {
		if compareVersions(versions[i-1], versions[i]) >= 0 || compareVersions(versions[i], versions[i-1]) <= 0 {
			t.Errorf("wrong ordering for %s and %s", versions[i-1], versions[i])
		}
	}
	if compareVersions("v1.0.0+first", "1.0.0+second") != 0 {
		t.Error("build metadata affected version precedence")
	}
}
