package launcher

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func custodyFixtureKey(body string) string {
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	return "sha256/" + hash[:2] + "/" + hash[2:4] + "/" + hash
}

func TestM2BackupCustodyRoundTrip(t *testing.T) {
	f := dataFixture(t)
	a := custodyFixtureKey("ordinary")
	b := "sealed-originals/" + custodyFixtureKey("sealed")
	f.engine.collected = map[string]string{a: "ordinary"}
	f.engine.restricted = map[string]string{b: "sealed"}
	out := filepath.Join(t.TempDir(), "case.fxbak")
	if f.run("backup", "--out", out) != 0 {
		t.Fatal(f.out)
	}
	f.engine.collected, f.engine.restricted = nil, nil
	if f.run("restore", out, "--yes") != 0 || f.engine.collected[a] != "ordinary" || f.engine.restricted[b] != "sealed" {
		t.Fatalf("custody was not restored to separate stores: %s", f.out)
	}
}

func TestM2BackupRejectsDamagedCustody(t *testing.T) {
	key := custodyFixtureKey("ordinary")
	for _, name := range []string{key, "staging/temporary", "sealed-originals/" + key, "sha256/00/00/" + filepath.Base(key)} {
		file := filepath.Join(t.TempDir(), "collected.tar")
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		body := "ordinary"
		if name == key {
			body = "tampered"
		}
		if err := writeTarBytes(tw, name, []byte(body)); err != nil {
			t.Fatal(err)
		}
		if tw.Close() != nil || os.WriteFile(file, buf.Bytes(), 0600) != nil {
			t.Fatal("fixture archive")
		}
		if validateCustodyFile(file, "") == nil {
			t.Fatalf("accepted damaged or misplaced original %q", name)
		}
	}
}

func TestM2BackupExcludesPrivateKeys(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, secretsDirName)
	if os.Mkdir(dir, 0700) != nil || os.WriteFile(filepath.Join(home, "secrets.env"), nil, 0600) != nil {
		t.Fatal("fixture setup")
	}
	for _, name := range []string{"broker_key", "custody_seed"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("private-key-canary"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if writeSecretsTar(&out, home) != nil || bytes.Contains(out.Bytes(), []byte("private-key-canary")) {
		t.Fatal("private connector keys in recovery bundle")
	}
}
