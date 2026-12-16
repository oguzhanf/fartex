package launcher

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func dataFixture(t *testing.T) *installFixture {
	t.Helper()
	f := installedFixture(t)
	f.engine.db = "cases=3"
	f.engine.evidence = map[string]string{"a.bin": "evidence one", "b.bin": "evidence two"}
	return f
}

func TestBackupWritesOneFileWithoutSecrets(t *testing.T) {
	f := dataFixture(t)
	out := filepath.Join(t.TempDir(), "b.fxbak")
	if code := f.run("backup", "--out", out); code != 0 {
		t.Fatalf("backup returned %d:\n%s", code, f.out)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	inst, _ := loadInstallation(f.home)
	for _, secret := range append(inst.secrets(), inst.password) {
		if strings.Contains(string(data), secret) || strings.Contains(f.out.String(), secret) {
			t.Fatal("a secret is in the backup or in the output")
		}
	}
	if !strings.Contains(string(data), "cases=3") || !strings.Contains(string(data), "evidence one") {
		t.Fatal("the backup does not hold the data")
	}
	if info, _ := os.Stat(out); info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("backup file mode %v is not owner-only", info.Mode())
	}
	if code := f.run("restore", out, "--verify-only"); code != 0 || !strings.Contains(f.out.String(), "backup is valid") {
		t.Fatalf("verify returned %d:\n%s", code, f.out)
	}
}

func TestBackupWithSecretsEncryptsThemAndTheyComeBack(t *testing.T) {
	f := dataFixture(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "b.fxbak")
	pass := filepath.Join(dir, "pass")
	_ = os.WriteFile(pass, []byte("correct horse battery staple\n"), 0o600)
	if code := f.run("backup", "--out", out, "--with-secrets", "--passphrase-file", pass); code != 0 {
		t.Fatalf("backup returned %d:\n%s", code, f.out)
	}
	data, _ := os.ReadFile(out)
	inst, _ := loadInstallation(f.home)
	if strings.Contains(string(data), inst.password) {
		t.Fatal("the password is in the backup in plain text")
	}
	target := filepath.Join(dir, "recovered")
	if code := f.run("restore", out, "--secrets-to", target, "--passphrase-file", pass); code != 0 {
		t.Fatalf("secret recovery returned %d:\n%s", code, f.out)
	}
	got, _ := os.ReadFile(filepath.Join(target, "secrets.env"))
	if !strings.Contains(string(got), inst.password) {
		t.Fatal("the recovered secrets do not match")
	}
	wrong := filepath.Join(dir, "wrong")
	_ = os.WriteFile(wrong, []byte("not the right passphrase"), 0o600)
	if code := f.run("restore", out, "--secrets-to", filepath.Join(dir, "r2"), "--passphrase-file", wrong); code != 1 {
		t.Fatalf("a wrong passphrase returned %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "r2")); err == nil {
		t.Fatal("files were written with a wrong passphrase")
	}
}

func TestBackupRefusesAShortPassphrase(t *testing.T) {
	f := dataFixture(t)
	dir := t.TempDir()
	pass := filepath.Join(dir, "pass")
	_ = os.WriteFile(pass, []byte("short"), 0o600)
	if code := f.run("backup", "--out", filepath.Join(dir, "b"), "--with-secrets", "--passphrase-file", pass); code != 1 {
		t.Fatalf("returned %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "b")); err == nil {
		t.Fatal("a backup file was written")
	}
}

func TestBackupFailureLeavesNoFile(t *testing.T) {
	f := dataFixture(t)
	f.engine.daemonUp = true
	f.engine.hook = func(args []string) (string, string, int, bool) {
		return "", "", 0, false
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "b.fxbak")
	f.engine.evidence = nil
	// A dump that cannot run: stop the engine after the info probe by hooking compose exec.
	f.app.runner = &failingStream{f.engine}
	if code := f.run("backup", "--out", out); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("files were left: %v", entries)
	}
}

type failingStream struct{ *fakeEngine }

func (f *failingStream) RunStream(ctx context.Context, in io.Reader, out io.Writer, name string, args ...string) (string, int, error) {
	return "pg_dump: error: connection failed", 1, errors.New("exit status 1")
}

func TestCustodyDumpSignatures(t *testing.T) {
	for _, name := range []string{"custody_json(jsonb)", "custody_append(uuid, timestamp with time zone, text, text, jsonb)", "audit_append(timestamp with time zone, text, text, text, text, jsonb)"} {
		if !allowedDumpObject("FUNCTION public "+name+" fartex") || allowedDumpObject("FUNCTION public "+strings.Replace(name, "jsonb", "text", 1)+" fartex") {
			t.Errorf("wrong restore policy for %s", name)
		}
	}
}

func TestRestoreRoundTripIntoTheSameVersion(t *testing.T) {
	f := dataFixture(t)
	out := filepath.Join(t.TempDir(), "b.fxbak")
	if code := f.run("backup", "--out", out); code != 0 {
		t.Fatalf("backup returned %d:\n%s", code, f.out)
	}
	f.engine.db = "cases=99-corrupt"
	f.engine.evidence = map[string]string{"x": "other"}
	before := len(f.engine.calls)
	f.out.Reset()
	if code := f.run("restore", out, "--yes"); code != 0 {
		t.Fatalf("restore returned %d:\n%s", code, f.out)
	}
	if f.engine.db != "cases=3" || f.engine.evidence["a.bin"] != "evidence one" {
		t.Fatalf("the data was not restored: db=%q evidence=%v", f.engine.db, f.engine.evidence)
	}
	restored, initialized, started := -1, -1, -1
	for i, call := range f.engine.calls[before:] {
		switch {
		case hasSeq(call, []string{"psql", "-X"}) && !hasSeq(call, []string{"-c"}):
			restored = i
		case hasSeq(call, []string{"run", "--rm", "--no-deps", "ledger-init"}):
			initialized = i
		case strings.Join(composeTail(call), " ") == "up -d":
			started = i
		}
	}
	if initialized < 0 || restored <= initialized || started <= restored {
		t.Fatalf("expected shipped migrations, row load and approval cancellation, then startup, got %d, %d, %d", initialized, restored, started)
	}
	entries, _ := os.ReadDir(filepath.Join(f.home, "backups"))
	found := false
	for _, e := range entries {
		found = found || strings.HasPrefix(e.Name(), "pre-restore-")
	}
	if !found || !strings.Contains(f.out.String(), "saved in") {
		t.Fatalf("no safety backup of the current data:\n%s", f.out)
	}
	if left, _ := filepath.Glob(filepath.Join(f.home, "restore-*")); len(left) != 0 {
		t.Fatalf("temporary folders left: %v", left)
	}
}

func TestRestoreRefusesACorruptedBackupBeforeTouchingAnything(t *testing.T) {
	f := dataFixture(t)
	out := filepath.Join(t.TempDir(), "b.fxbak")
	_ = f.run("backup", "--out", out)
	data, _ := os.ReadFile(out)
	data[len(data)/2] ^= 0xff
	_ = os.WriteFile(out, data, 0o600)
	f.engine.db = "precious"
	calls := len(f.engine.calls)
	f.out.Reset()
	if code := f.run("restore", out, "--yes"); code != 1 || !strings.Contains(f.out.String(), "refused") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if f.engine.db != "precious" {
		t.Fatal("the database was changed by a corrupted backup")
	}
	for _, c := range f.engine.calls[calls:] {
		if hasSeq(c, []string{"pg_restore"}) || hasSeq(c, []string{"psql"}) {
			t.Fatal("a restore command ran")
		}
	}
}

func TestRestoreRefusesAnotherVersion(t *testing.T) {
	f := dataFixture(t)
	out := filepath.Join(t.TempDir(), "b.fxbak")
	_ = f.run("backup", "--out", out)
	state, _ := os.ReadFile(filepath.Join(f.home, "state.json"))
	_ = os.WriteFile(filepath.Join(f.home, "state.json"), []byte(strings.ReplaceAll(string(state), "0.1.0", "0.2.0")), 0o600)
	f.out.Reset()
	if code := f.run("restore", out, "--yes"); code != 1 || !strings.Contains(f.out.String(), "same version") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
}

func TestRestoreStopsWhenLedgerInitializationFails(t *testing.T) {
	f := dataFixture(t)
	out := filepath.Join(t.TempDir(), "b.fxbak")
	if f.run("backup", "--out", out) != 0 {
		t.Fatal(f.out)
	}
	f.engine.hook = func(args []string) (string, string, int, bool) {
		if hasSeq(args, []string{"run", "--rm", "--no-deps", "ledger-init"}) {
			return "", "fixture initialization failed", 1, true
		}
		return "", "", 0, false
	}
	before := len(f.engine.calls)
	if f.run("restore", out, "--yes") != 1 || !strings.Contains(f.out.String(), "fixture initialization failed") {
		t.Fatal(f.out)
	}
	for _, call := range f.engine.calls[before:] {
		if strings.Join(composeTail(call), " ") == "up -d" {
			t.Fatal("services started despite failed ledger initialization")
		}
	}
}

func TestRestoreStopsWhenApprovalCancellationFails(t *testing.T) {
	f := dataFixture(t)
	out := filepath.Join(t.TempDir(), "b.fxbak")
	if f.run("backup", "--out", out) != 0 {
		t.Fatal(f.out)
	}
	f.engine.failRestore = true
	before := len(f.engine.calls)
	if f.run("restore", out, "--yes") != 1 || !strings.Contains(f.out.String(), "approval cancellation failed") ||
		!strings.Contains(string(f.engine.restoreScript), "SELECT public.cancel_restored_approvals()") {
		t.Fatal("the owner transaction must run cancellation and propagate its failure")
	}
	for _, call := range f.engine.calls[before:] {
		if strings.Join(composeTail(call), " ") == "up -d" {
			t.Fatal("services started despite failed approval cancellation")
		}
	}
}

func TestRestoreFailureTellsHowToGoBack(t *testing.T) {
	f := dataFixture(t)
	out := filepath.Join(t.TempDir(), "b.fxbak")
	_ = f.run("backup", "--out", out)
	f.engine.failRestore = true
	f.out.Reset()
	if code := f.run("restore", out, "--yes"); code != 1 || !strings.Contains(f.out.String(), "To go back, run: fartex restore") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
}

func TestRestoreNeedsAnInstallation(t *testing.T) {
	f := newInstallFixture(t)
	if code := f.run("restore", "x.fxbak", "--yes"); code != 1 || !strings.Contains(f.out.String(), "fartex install") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
}

func TestRestoreWithoutConfirmationAndWithoutTerminalRefuses(t *testing.T) {
	f := dataFixture(t)
	out := filepath.Join(t.TempDir(), "b.fxbak")
	_ = f.run("backup", "--out", out)
	f.engine.db = "precious"
	if code := f.run("restore", out); code != 1 || f.engine.db != "precious" {
		t.Fatalf("returned %d", code)
	}
}

func TestRestoreUsesShippedGrantsAndNeverConnectsPgRestore(t *testing.T) {
	f := dataFixture(t)
	out := filepath.Join(t.TempDir(), "b.fxbak")
	if code := f.run("backup", "--out", out); code != 0 {
		t.Fatalf("backup returned %d:\n%s", code, f.out)
	}
	if code := f.run("restore", out, "--yes"); code != 0 {
		t.Fatalf("restore returned %d:\n%s", code, f.out)
	}
	f.engine.mu.Lock()
	defer f.engine.mu.Unlock()
	var sawDump, sawExtraction, sawMigrations bool
	for _, call := range f.engine.calls {
		switch {
		case hasSeq(call, []string{"pg_dump"}):
			sawDump = true
		case hasSeq(call, []string{"run", "--rm", "--no-deps", "ledger-init"}):
			sawMigrations = true
		case hasSeq(call, []string{"pg_restore"}):
			if hasSeq(call, []string{"--list"}) {
				continue
			}
			if !hasSeq(call, []string{"--data-only"}) || !hasSeq(call, []string{"--file=-"}) ||
				!hasSeq(call, []string{"--no-privileges"}) || hasSeq(call, []string{"-d"}) {
				t.Fatal("pg_restore was allowed to apply the archive or its privileges")
			}
			sawExtraction = true
		}
	}
	if !sawDump || !sawExtraction || !sawMigrations {
		t.Fatal("missing dump, row extraction or shipped migrations")
	}
}
