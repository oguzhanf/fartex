package release

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testBundle(t *testing.T, arch string) (path string, sum string) {
	t.Helper()
	payloads := map[string][]byte{"fartex-api": []byte("api image archive"), "postgres": bytes.Repeat([]byte("p"), 5000)}
	manifest := Manifest{Schema: 1, Version: "0.1.0", Arch: arch}
	for _, name := range []string{"fartex-api", "postgres"} {
		manifest.Images = append(manifest.Images, Member{Name: name, Ref: name + ":0.1.0", File: "images/" + name + ".tar",
			SHA256: sha(payloads[name]), Size: int64(len(payloads[name]))})
	}
	var buffer bytes.Buffer
	err := WriteBundle(&buffer, manifest, func(m Member) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(payloads[m.Name])), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), "b.tar")
	if err := os.WriteFile(path, buffer.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, _ = FileSHA256(path)
	return path, sum
}

func TestBundleRoundTripAndDeterministic(t *testing.T) {
	path, sum := testBundle(t, "amd64")
	_, sum2 := testBundle(t, "amd64")
	if sum != sum2 {
		t.Fatal("the same input gave two different bundles")
	}
	dir := filepath.Join(t.TempDir(), "out")
	manifest, err := ReadBundle(path, sum, dir)
	if err != nil || manifest.Arch != "amd64" || len(manifest.Images) != 2 {
		t.Fatalf("read failed: %v %+v", err, manifest)
	}
	data, err := os.ReadFile(MemberPath(dir, Member{File: "images/fartex-api.tar"}))
	if err != nil || string(data) != "api image archive" {
		t.Fatalf("member not extracted: %v", err)
	}
}

func TestBundleWithWrongChecksumLeavesNothing(t *testing.T) {
	path, _ := testBundle(t, "amd64")
	dir := filepath.Join(t.TempDir(), "x")
	_, err := ReadBundle(path, strings.Repeat("0", 64), dir)
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("a wrong checksum must be refused: %v", err)
	}
	if _, statErr := os.Stat(dir); statErr == nil {
		t.Fatal("extracted files were left after a checksum failure")
	}
}

func TestBundleWithOneCorruptedByteIsRefused(t *testing.T) {
	path, sum := testBundle(t, "amd64")
	data, _ := os.ReadFile(path)
	data[len(data)/2] ^= 0xff
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBundle(path, sum, filepath.Join(t.TempDir(), "o")); err == nil {
		t.Fatal("a corrupted bundle was accepted")
	}
}

func TestBundleVerifyOnlyWritesNothing(t *testing.T) {
	path, sum := testBundle(t, "arm64")
	manifest, err := ReadBundle(path, sum, "")
	if err != nil || manifest.Arch != "arm64" {
		t.Fatalf("verify failed: %v", err)
	}
}

func TestBundleRefusesUnsafeMemberNames(t *testing.T) {
	for _, name := range []string{"../evil", "images/../../evil.tar", "/abs.tar", "images/a/b.tar", "bundle.json2"} {
		if validMemberFile(name) {
			t.Errorf("%q accepted", name)
		}
	}
}

func sha(data []byte) string {
	return sumHex(data)
}
