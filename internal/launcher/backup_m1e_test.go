package launcher

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func m1eTarMember(t *testing.T, archive []byte, name string) []byte {
	t.Helper()
	r := tar.NewReader(bytes.NewReader(archive))
	var body []byte
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Name != name {
			continue
		}
		if body != nil || h.Typeflag != tar.TypeReg {
			t.Fatalf("expected one regular file for %s", name)
		}
		body, err = io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(body) == 0 {
		t.Fatalf("missing or empty %s", name)
	}
	return body
}

func TestM1eBackupKitIntegrity(t *testing.T) {
	f := dataFixture(t)
	out := filepath.Join(t.TempDir(), "copy.fxbak")
	if f.run("backup", "--out", out) != 0 {
		t.Fatal("fixture backup failed")
	}
	archive, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	config := m1eTarMember(t, archive, partConfig)
	kit := m1eTarMember(t, config, "kit.yaml")
	if string(kit) != kitText(false) {
		t.Fatal("archived kit differs from the release kit")
	}
	// Change only kit content. Both tar headers, lengths and the signed
	// manifest remain intact, so this must fail the config part checksum.
	if bytes.Count(archive, kit) != 1 {
		t.Fatal("expected a unique kit payload")
	}
	archive[bytes.Index(archive, kit)] ^= 1
	if err := os.WriteFile(out, archive, 0o600); err != nil {
		t.Fatal(err)
	}
	f.engine.db = "current"
	before := f.engine.count("pg_dump")
	for _, flag := range []string{"--verify-only", "--yes"} {
		f.out.Reset()
		if code := f.run("restore", out, flag); code != 1 || !strings.Contains(f.out.String(), partConfig) ||
			!strings.Contains(f.out.String(), "checksum") {
			t.Errorf("%s did not report a config checksum failure (exit %d)", flag, code)
		}
		if f.engine.db != "current" || f.engine.count("pg_dump") != before {
			t.Fatalf("%s started recovery with damaged configuration", flag)
		}
	}
}

func TestM1eRestoreRequiresSafetyBackup(t *testing.T) {
	f := dataFixture(t)
	out := filepath.Join(t.TempDir(), "copy.fxbak")
	if f.run("backup", "--out", out) != 0 {
		t.Fatal("fixture backup failed")
	}
	// A file in place of the backup directory works even under elevated tests.
	if err := os.WriteFile(filepath.Join(f.home, "backups"), []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.engine.db = "current"
	f.engine.evidence = map[string]string{"current.bin": "keep"}
	sql, restore := f.engine.count("psql"), f.engine.count("pg_restore")
	f.out.Reset()
	if code := f.run("restore", out, "--yes"); code != 1 || !strings.Contains(f.out.String(), "could not save the current data") {
		t.Errorf("expected safety backup failure (exit %d)", code)
	}
	if f.engine.count("psql") != sql || f.engine.count("pg_restore") != restore ||
		f.engine.db != "current" || len(f.engine.evidence) != 1 || f.engine.evidence["current.bin"] != "keep" {
		t.Fatal("restore touched live data without a safety backup")
	}
}

func TestM1eBackupPublishFailureCleansPartialFile(t *testing.T) {
	f := dataFixture(t)
	parent := t.TempDir()
	out := filepath.Join(parent, "copy.fxbak")
	// A directory at the final destination prevents the last rename after
	// the complete backup has been streamed to the temporary file.
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	before := f.engine.count("pg_dump")
	if code := f.run("backup", "--out", out); code != 1 || f.engine.count("pg_dump") != before+1 {
		t.Fatalf("expected a failed backup after the dump (exit %d)", code)
	}
	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() || entries[0].Name() != filepath.Base(out) {
		t.Fatal("failed backup changed the destination or left temporary files")
	}
}
