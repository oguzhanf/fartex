package procsec

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeSource(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "src")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// A bind-mounted secret file is world readable inside the container (Compose
// ignores the mode of a file secret outside swarm). The private copy is what the
// service opens: owner read only.
func TestInstallPrivateCopyMakesAnOwnerOnlyCopy(t *testing.T) {
	src := writeSource(t, "0123456789abcdef0123456789abcdef-key\n", 0o644)
	dst := filepath.Join(t.TempDir(), "gateway_key")
	if err := InstallPrivateCopy(src, dst); err != nil {
		t.Fatalf("InstallPrivateCopy: %v", err)
	}
	data, err := os.ReadFile(dst)
	if err != nil || string(data) != "0123456789abcdef0123456789abcdef-key\n" {
		t.Fatalf("copy = %q, %v", data, err)
	}
	info, err := os.Lstat(dst)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("copy is not a regular file: %v %v", info, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o400 {
		t.Errorf("mode = %o, want 0400", info.Mode().Perm())
	}
}

func TestInstallPrivateCopyReplacesAnEarlierCopy(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "k")
	if err := os.WriteFile(dst, []byte("old"), 0o400); err != nil {
		t.Fatal(err)
	}
	src := writeSource(t, "new-value-123456789012345678901234567890", 0o600)
	if err := InstallPrivateCopy(src, dst); err != nil {
		t.Fatalf("InstallPrivateCopy: %v", err)
	}
	if data, _ := os.ReadFile(dst); string(data) != "new-value-123456789012345678901234567890" {
		t.Errorf("copy = %q", data)
	}
}

func TestInstallPrivateCopyDoesNotFollowALinkAtTheTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need rights on Windows")
	}
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "k")
	if err := os.Symlink(victim, dst); err != nil {
		t.Fatal(err)
	}
	src := writeSource(t, "secret-value-123456789012345678901234", 0o600)
	if err := InstallPrivateCopy(src, dst); err != nil {
		t.Fatalf("InstallPrivateCopy: %v", err)
	}
	if data, _ := os.ReadFile(victim); string(data) != "keep" {
		t.Errorf("the file behind the link was changed: %q", data)
	}
	if info, err := os.Lstat(dst); err != nil || !info.Mode().IsRegular() {
		t.Errorf("the target is not a regular file now: %v %v", info, err)
	}
}

func TestInstallPrivateCopyRefusesBadSourcesWithoutQuotingTheContent(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "k")
	big := writeSource(t, strings.Repeat("x", 5000), 0o600)
	empty := writeSource(t, " \n", 0o600)
	cases := map[string]string{
		"missing": filepath.Join(dir, "none"),
		"empty":   empty,
		"large":   big,
		"dir":     dir,
		"unset":   "",
	}
	for name, src := range cases {
		err := InstallPrivateCopy(src, dst)
		if err == nil {
			t.Errorf("%s: a bad source was accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "xxxx") {
			t.Errorf("%s: the error holds the content: %v", name, err)
		}
		if _, statErr := os.Lstat(dst); statErr == nil {
			t.Errorf("%s: a copy was left behind", name)
		}
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(dir, "link")
		if err := os.Symlink(writeSource(t, "real-secret-1234567890123456789012", 0o600), link); err != nil {
			t.Fatal(err)
		}
		if err := InstallPrivateCopy(link, dst); err == nil {
			t.Error("a link as source was accepted")
		}
	}
	if err := InstallPrivateCopy(writeSource(t, "abcdefgh12345678abcdefgh12345678", 0o600), ""); err == nil {
		t.Error("an empty target was accepted")
	}
}
