package helm

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

// Fixture digest only. WalkDir supplies lexical ordering and each field is
// length-prefixed. Render exclusively from the bytes copied while hashing.
func chartSnapshot(source fs.FS) (fstest.MapFS, []byte, error) {
	files := fstest.MapFS{}
	h := sha256.New()
	h.Write([]byte("fartex-chart-fixture-v1\x00"))
	field := func(data []byte) {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(data))))
		h.Write(data)
	}
	err := fs.WalkDir(source, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != "." && path != "templates" {
				return fs.ErrInvalid
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return fs.ErrInvalid
		}
		data, err := fs.ReadFile(source, path)
		if err != nil {
			return err
		}
		files[path] = &fstest.MapFile{Data: data}
		field([]byte(path))
		field(data)
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("invalid chart snapshot")
	}
	return files, h.Sum(nil), nil
}

func renderVerified(source fs.FS, root ed25519.PublicKey, signature []byte) (string, error) {
	files, digest, err := chartSnapshot(source)
	if err != nil || len(root) != ed25519.PublicKeySize || !ed25519.Verify(root, digest, signature) {
		return "", fmt.Errorf("unverified chart")
	}
	out, err := renderChart(files)
	if err != nil || checkManifest(out) != nil {
		return "", fmt.Errorf("invalid chart output")
	}
	return out, nil
}

func TestM8ClusterChartSignedRender(t *testing.T) {
	root, signer, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	files, digest, err := chartSnapshot(fixtureFS(t))
	if err != nil {
		t.Fatal(err)
	}
	signature := ed25519.Sign(signer, digest)
	if out, err := renderVerified(files, root, signature); err != nil || checkManifest(out) != nil {
		t.Fatal("signed fixture failed validation")
	}
	reject := func(t *testing.T, key ed25519.PublicKey, sig []byte) {
		t.Helper()
		if out, err := renderVerified(files, key, sig); err == nil || out != "" {
			t.Fatal("expected rejection without rendered output")
		}
	}
	t.Run("missing-signature", func(t *testing.T) { reject(t, root, nil) })
	t.Run("wrong-root", func(t *testing.T) { reject(t, other, signature) })
	t.Run("comment", func(t *testing.T) {
		f := files["values.yaml"]
		original := f.Data
		defer func() { f.Data = original }()
		f.Data = append(f.Data, "\n# harmless\n"...)
		if out, err := renderChart(files); err != nil || checkManifest(out) != nil {
			t.Fatal("comment must preserve manifest")
		}
		reject(t, root, signature)
	})
	t.Run("signed-invalid-manifest", func(t *testing.T) {
		f := files["templates/api.yaml"]
		f.Data = []byte(strings.Replace(string(f.Data), "privileged: false", "privileged: true", 1))
		_, changed, err := chartSnapshot(files)
		if err != nil {
			t.Fatal(err)
		}
		reject(t, root, ed25519.Sign(signer, changed))
	})
}
