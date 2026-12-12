package evidence_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/oguzhanf/fartex/internal/evidence"
)

func putBytes(t *testing.T, store *evidence.Store, data []byte) string {
	t.Helper()
	res, err := store.PutFile(context.Background(), bytes.NewReader(data), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Release()
	return res.Hash
}

// The detection service mounts the store read only. It must open it without
// creating or removing anything.
func TestOpenReadOnlyChangesNothing(t *testing.T) {
	store, dir := newStore(t)
	hash := putBytes(t, store, []byte("hello evidence"))
	store.Close()
	// A file that another program is writing in its own temporary folder.
	other := filepath.Join(dir, "tmp", "collector")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	inFlight := filepath.Join(other, "put-1")
	if err := os.WriteFile(inFlight, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		// Make the whole tree read only, like the read-only mount.
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o500)
			}
			return nil
		})
		t.Cleanup(func() {
			_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
				if err == nil && d.IsDir() {
					_ = os.Chmod(p, 0o700)
				}
				return nil
			})
		})
	}
	ro, err := evidence.OpenReadOnly(dir)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer ro.Close()
	if _, err := os.Stat(inFlight); err != nil {
		t.Errorf("a file of another program was removed: %v", err)
	}
	if !ro.HasBlob(hash) {
		t.Error("the stored file is not seen")
	}
	head, err := ro.Head(hash, 5)
	if err != nil || string(head) != "hello" {
		t.Errorf("Head = %q, %v", head, err)
	}
	if head, err := ro.Head(hash, 1000); err != nil || string(head) != "hello evidence" {
		t.Errorf("Head of a short file = %q, %v", head, err)
	}
	if _, err := ro.Head("nothex", 5); !errors.Is(err, evidence.ErrBadHash) {
		t.Errorf("a bad hash: %v", err)
	}
}

func TestOpenReadOnlyFailsOnAMissingDirectory(t *testing.T) {
	if _, err := evidence.OpenReadOnly(filepath.Join(t.TempDir(), "nothing")); err == nil {
		t.Error("a missing store opened")
	}
}

func TestCopyToVerifiesTheHashAndHoldsTheLimit(t *testing.T) {
	store, dir := newStore(t)
	defer store.Close()
	data := bytes.Repeat([]byte("0123456789"), 100)
	hash := putBytes(t, store, data)
	dest := filepath.Join(t.TempDir(), "input.evtx")

	size, err := store.CopyTo(context.Background(), hash, dest, 1<<20)
	if err != nil || size != int64(len(data)) {
		t.Fatalf("CopyTo = %d, %v", size, err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Error("the copy differs")
	}
	if info, _ := os.Stat(dest); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", info.Mode().Perm())
	}
	// Too large for the limit: refused, and nothing is left behind.
	other := filepath.Join(t.TempDir(), "big")
	if _, err := store.CopyTo(context.Background(), hash, other, 100); !errors.Is(err, evidence.ErrTooLarge) {
		t.Errorf("over the limit: %v", err)
	}
	if _, err := os.Stat(other); err == nil {
		t.Error("a file was left after a refused copy")
	}
	// Changed bytes in the store: refused, nothing left.
	stored := filepath.Join(dir, filepath.FromSlash(evidence.StoredPath(hash)))
	if err := os.Chmod(stored, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stored, append(data[:len(data)-1:len(data)-1], 'X'), 0o600); err != nil {
		t.Fatal(err)
	}
	third := filepath.Join(t.TempDir(), "changed")
	if _, err := store.CopyTo(context.Background(), hash, third, 1<<20); !errors.Is(err, evidence.ErrIntegrity) {
		t.Errorf("changed bytes: %v", err)
	}
	if _, err := os.Stat(third); err == nil {
		t.Error("a file was left after a failed check")
	}
	// An existing destination is not overwritten.
	if _, err := store.CopyTo(context.Background(), hash, dest, 1<<20); err == nil {
		t.Error("an existing file was overwritten")
	}
}
