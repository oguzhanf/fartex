package launcher

import (
	"bytes"
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const approvalKeyFile = "reach_approval_key"

func approvalKeyPath(home string) string {
	return filepath.Join(home, "secrets", approvalKeyFile)
}

func TestReachApprovalKeyInstalledWithProtectedMode(t *testing.T) {
	f := installedFixture(t)
	key := readSecret(t, f.home, approvalKeyFile)
	if decoded, err := hex.DecodeString(key); err != nil || len(decoded) != 32 || key != strings.ToLower(key) {
		t.Fatal("the approval key must be 32 random bytes encoded as lowercase hex")
	}
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses the launcher file ACL instead of Unix modes")
	}
	for path, mode := range map[string]os.FileMode{approvalKeyPath(f.home): 0o440, filepath.Join(f.home, "secrets"): 0o700} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != mode {
			t.Errorf("%s mode %04o, want %04o", filepath.Base(path), got, mode)
		}
		if info.Mode().Perm()&0o007 != 0 {
			t.Errorf("%s permits access to other users", filepath.Base(path))
		}
	}
}

func TestReachApprovalKeyComposeGrantsOnlyAPIAndConnectorsAccess(t *testing.T) {
	for _, engine := range []string{"docker", "podman"} {
		t.Run(engine, func(t *testing.T) {
			app, _, _, home := testLauncher(t)
			app.runtime = containerRuntime{executable: engine}
			if _, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{}); err != nil {
				t.Fatal(err)
			}
			var files, definitions, mounts, settings int
			const option = "FARTEX_REACH_APPROVAL_KEY_FILE"
			const target = "/run/secrets/" + approvalKeyFile
			args := app.composeArgs(home, "config")
			for i, arg := range args[:len(args)-1] {
				if arg != "--file" {
					continue
				}
				path := args[i+1]
				if filepath.Base(path) == "kit.yaml" || filepath.Base(path) == "podman.yaml" {
					files++
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				root := mustParse(t, filepath.Base(path), string(data))
				if entries := root.get("secrets"); entries != nil {
					for _, name := range entries.keys {
						if file := entries.get(name, "file"); file != nil && file.scalar == "./secrets/"+approvalKeyFile {
							definitions++
							if name != approvalKeyFile {
								t.Error("the approval key has a second Compose secret name")
							}
						}
					}
				}
				services := root.get("services")
				for _, name := range services.keys {
					service := services.get(name)
					if secrets := service.get("secrets"); secrets != nil {
						for _, entry := range secrets.list {
							if entry.scalar == approvalKeyFile {
								mounts++ // Compose secret mounts are implicitly read-only.
								if name != "api" && name != "connectors" {
									t.Errorf("service %s has the approval key mount", name)
								}
							}
						}
					}
					for _, m := range serviceMounts(t, service) {
						if m.volume == "." || m.volume == "./secrets" || m.volume == "./secrets/"+approvalKeyFile || m.path == target {
							t.Errorf("service %s has an unexpected volume over the key or its source", name)
						}
					}
					if setting := service.get("environment", option); setting != nil {
						settings++
						if name != "api" || setting.scalar != target {
							t.Errorf("service %s has an unexpected approval key setting", name)
						}
					}
				}
			}
			if wantFiles := map[string]int{"docker": 1, "podman": 2}[engine]; files != wantFiles {
				t.Errorf("Compose uses %d kit and engine overlay files, want %d", files, wantFiles)
			}
			if definitions != 1 || mounts != 2 || settings != 1 {
				t.Errorf("Compose has %d approval key definitions, %d mounts and %d path settings, want one definition, two mounts and one API setting", definitions, mounts, settings)
			}
		})
	}
}

func TestReachApprovalKeySurvivesReinstallAndUpdate(t *testing.T) {
	f := updatedFixture(t)
	want := readSecret(t, f.home, approvalKeyFile)
	f.app.info = f.info
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("second install returned %d", code)
	}
	if readSecret(t, f.home, approvalKeyFile) != want {
		t.Fatal("second install changed the approval key")
	}
	f.app.info = f.newRelease("0.2.0")
	if code := f.run("update", "--yes", "--no-open"); code != 0 {
		t.Fatalf("update returned %d", code)
	}
	if readSecret(t, f.home, approvalKeyFile) != want {
		t.Fatal("update changed the approval key")
	}
}

func TestReachApprovalKeyAddedOnUpdateFromOldInstall(t *testing.T) {
	f := updatedFixture(t)
	path := approvalKeyPath(f.home)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if code := f.run("update", "--yes", "--no-open"); code != 0 {
		t.Fatalf("update returned %d", code)
	}
	readSecret(t, f.home, approvalKeyFile)
}

func TestReachApprovalKeyBackupAndRestore(t *testing.T) {
	f := dataFixture(t)
	want := readSecret(t, f.home, approvalKeyFile)
	dir := t.TempDir()
	archive := filepath.Join(dir, "backup.fxbak")
	pass := filepath.Join(dir, "passphrase")
	if err := os.WriteFile(pass, []byte(strings.Repeat("x", 24)), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := f.run("backup", "--out", archive, "--with-secrets", "--passphrase-file", pass); code != 0 {
		t.Fatalf("backup returned %d", code)
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(want)) {
		t.Fatal("the approval key is in the backup in plain text")
	}
	target := filepath.Join(dir, "recovered")
	if code := f.run("restore", archive, "--secrets-to", target, "--passphrase-file", pass); code != 0 {
		t.Fatalf("secret recovery returned %d", code)
	}
	if readSecret(t, target, approvalKeyFile) != want {
		t.Fatal("the restored approval key differs")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(approvalKeyPath(target))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o440 {
			t.Error("the restored approval key lacks its protected, API-readable mode")
		}
	}
}

func TestReachApprovalKeySurvivesRollback(t *testing.T) {
	f := updatedFixture(t)
	want := readSecret(t, f.home, approvalKeyFile)
	f.engine.unhealthyVersion = "0.2.0"
	if code := f.run("update", "--yes", "--no-open"); code != 1 || f.stateVersion(t) != "0.1.0" || f.engine.runningVersion != "0.1.0" {
		t.Fatal("the test did not roll back to the old version")
	}
	if readSecret(t, f.home, approvalKeyFile) != want {
		t.Fatal("rollback changed the approval key")
	}
}

func TestReachApprovalKeyNeverAppearsInOutputOrJournals(t *testing.T) {
	f := newInstallFixture(t)
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("install returned %d", code)
	}
	key := readSecret(t, f.home, approvalKeyFile)
	checkJournal := func(name string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(f.home, name))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(key)) {
			t.Errorf("the approval key is in %s", name)
		}
	}
	checkJournal(installJournalName)
	f.app.info = f.newRelease("0.2.0")
	f.app.journalAfter = func(_ int, _ string) { checkJournal(updateJournalName) }
	if code := f.run("update", "--yes", "--no-open"); code != 0 {
		t.Fatalf("update returned %d", code)
	}
	if strings.Contains(f.out.String(), key) {
		t.Error("the approval key is in the launcher output")
	}

	app, runner, output, home := testLauncher(t)
	if _, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{}); err != nil {
		t.Fatal(err)
	}
	key = readSecret(t, home, approvalKeyFile)
	runner.upExit = 1
	runner.upError = "fartex-api failed: " + key
	runner.logOutput = "approval key diagnostic: " + key
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 {
		t.Fatalf("failing up returned %d", code)
	}
	if strings.Contains(output.String(), key) {
		t.Error("the approval key is in the startup failure output")
	}
	if !strings.Contains(output.String(), "approval key diagnostic: [redacted]") {
		t.Error("the startup log did not exercise approval key redaction")
	}
}
