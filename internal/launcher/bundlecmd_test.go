package launcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBundleCreateThenVerifyThenInstallOnAnotherMachine(t *testing.T) {
	// Machine A has internet: it pulls and saves.
	a := newInstallFixture(t)
	out := filepath.Join(t.TempDir(), "fartex-bundle.tar")
	if code := a.run("bundle", "create", "--out", out); code != 0 {
		t.Fatalf("create returned %d:\n%s", code, a.out)
	}
	var sum string
	for _, line := range strings.Split(a.out.String(), "\n") {
		if v, ok := strings.CutPrefix(line, "SHA-256 "); ok {
			sum = strings.TrimSpace(v)
		}
	}
	if len(sum) != 64 {
		t.Fatalf("no checksum printed:\n%s", a.out)
	}
	writeSignedFixture(t, out, sum, a.app.info.Version)
	if code := a.run("bundle", "verify", out, "--sha256", sum); code != 0 {
		t.Fatalf("verify returned %d:\n%s", code, a.out)
	}
	if code := a.run("bundle", "verify", out, "--sha256", strings.Repeat("1", 64)); code != 1 {
		t.Fatalf("verify accepted a wrong checksum: %d", code)
	}
	// Machine B has no internet.
	b := newInstallFixture(t)
	b.engine.registryUp = false
	b.app.probeHost = func(context.Context, string) (bool, time.Time) { return false, time.Time{} }
	if code := b.run("install", "--yes", "--no-open", "--bundle", out, "--sha256", sum); code != 0 {
		t.Fatalf("offline install returned %d:\n%s", code, b.out)
	}
	b.installed(t)
}

func TestBundlePackIsDeterministic(t *testing.T) {
	f := newInstallFixture(t)
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "fartex-api.tar"), fakeSavedArchive("fartex-api:0.1.0", "sha256:"+strings.Repeat("a", 64)), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "members.json"), []byte(`[{"name":"fartex-api","ref":"fartex-api:0.1.0"}]`), 0o600)
	var sums []string
	for i := 0; i < 2; i++ {
		out := filepath.Join(t.TempDir(), "b.tar")
		f.out.Reset()
		if code := f.run("bundle", "pack", "--from-dir", dir, "--version", "0.1.0", "--arch", "amd64", "--out", out); code != 0 {
			t.Fatalf("pack returned %d:\n%s", code, f.out)
		}
		data, _ := os.ReadFile(out)
		sums = append(sums, sha256hex(data))
	}
	if sums[0] != sums[1] {
		t.Fatal("two packs of the same input differ")
	}
}

func TestBundleCreateNeedsAReleaseBuild(t *testing.T) {
	f := newInstallFixture(t)
	f.app.info.Images = nil
	if code := f.run("bundle", "create", "--out", filepath.Join(t.TempDir(), "x")); code != 1 || !strings.Contains(f.out.String(), "development build") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
}

func TestBundlePackRefusesAnArchiveThatIsNotAnImage(t *testing.T) {
	f := newInstallFixture(t)
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "fartex-api.tar"), []byte("not an archive"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "members.json"), []byte(`[{"name":"fartex-api","ref":"fartex-api:0.1.0"}]`), 0o600)
	out := filepath.Join(t.TempDir(), "b.tar")
	if code := f.run("bundle", "pack", "--from-dir", dir, "--version", "0.1.0", "--arch", "amd64", "--out", out); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a bundle was written")
	}
}

func TestBundlePackRefusesAnArchiveOfAnotherImage(t *testing.T) {
	f := newInstallFixture(t)
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "fartex-api.tar"), fakeSavedArchive("fartex-api:0.1.0", "sha256:"+strings.Repeat("a", 64)), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "members.json"), []byte(`[{"name":"fartex-api","ref":"fartex-api:0.1.0","config":"sha256:`+strings.Repeat("9", 64)+`"}]`), 0o600)
	out := filepath.Join(t.TempDir(), "b.tar")
	if code := f.run("bundle", "pack", "--from-dir", dir, "--version", "0.1.0", "--arch", "amd64", "--out", out); code != 1 || !strings.Contains(f.out.String(), "does not hold the image") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
}
