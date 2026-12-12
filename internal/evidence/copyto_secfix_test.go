package evidence_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/oguzhanf/fartex/internal/evidence"
)

// The size of the stored file is checked before one byte is hashed. A file that
// is too large, or whose size is not the recorded size, is refused at once. The
// proof is the order of the errors: the bytes below were changed (a hash check
// would say ErrIntegrity), but the size check comes first.
func TestCopyToChecksTheSizeBeforeHashing(t *testing.T) {
	store, dir := newStore(t)
	defer store.Close()
	data := bytes.Repeat([]byte("0123456789"), 100)
	hash := putBytes(t, store, data)
	stored := filepath.Join(dir, filepath.FromSlash(evidence.StoredPath(hash)))
	if err := os.Chmod(stored, 0o600); err != nil {
		t.Fatal(err)
	}
	// Same size, wrong bytes: only the hash check can see this.
	changed := append(append([]byte{}, data[:len(data)-1]...), 'X')
	if err := os.WriteFile(stored, changed, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("too large is refused before hashing", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "big")
		if _, err := store.CopyTo(context.Background(), hash, dest, 100); !errors.Is(err, evidence.ErrTooLarge) {
			t.Fatalf("an oversize file with changed bytes: %v, want ErrTooLarge (size first)", err)
		}
		if _, err := os.Stat(dest); err == nil {
			t.Error("a file was left behind")
		}
	})
	t.Run("a size other than the recorded size is refused before hashing", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "wrongsize")
		_, err := store.CopyToExpect(context.Background(), hash, dest, 1<<20, int64(len(data))+1)
		if !errors.Is(err, evidence.ErrIntegrity) {
			t.Fatalf("size differs from the record: %v, want ErrIntegrity", err)
		}
		if _, err := os.Stat(dest); err == nil {
			t.Error("a file was left behind")
		}
	})
	t.Run("the right size still gets the hash check", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "hashcheck")
		_, err := store.CopyToExpect(context.Background(), hash, dest, 1<<20, int64(len(data)))
		if !errors.Is(err, evidence.ErrIntegrity) {
			t.Fatalf("changed bytes of the right size: %v, want ErrIntegrity", err)
		}
	})
}
