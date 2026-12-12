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

// TestPutExpectingRejectsAHashMismatch: a transfer whose bytes do not match the
// hash the source reported stores nothing and says so with ErrHashMismatch.
func TestPutExpectingRejectsAHashMismatch(t *testing.T) {
	store, dir := newStore(t)
	data := []byte("collected bytes")
	wrong := sha([]byte("something else"))
	if _, err := store.PutFileExpecting(context.Background(), bytes.NewReader(data), 1<<20, wrong); !errors.Is(err, evidence.ErrHashMismatch) {
		t.Fatalf("err = %v, want ErrHashMismatch", err)
	}
	if files := regularFiles(t, dir); len(files) != 0 {
		t.Fatalf("a mismatch left files behind: %v", files)
	}
	if _, err := store.Open(context.Background(), sha(data)); err == nil {
		t.Fatal("the mismatched bytes can be opened under their own hash")
	}

	result, err := store.PutFileExpecting(context.Background(), bytes.NewReader(data), 1<<20, sha(data))
	if err != nil {
		t.Fatal(err)
	}
	defer result.Release()
	if result.Hash != sha(data) || result.Size != int64(len(data)) || !result.Created {
		t.Errorf("result = %+v", result)
	}
	// An empty expectation means "no expectation", as in PutFile.
	other, err := store.PutFileExpecting(context.Background(), bytes.NewReader([]byte("x")), 1<<20, "")
	if err != nil {
		t.Fatal(err)
	}
	other.Release()
	if _, err := store.PutFileExpecting(context.Background(), bytes.NewReader(data), 1<<20, "not a hash"); !errors.Is(err, evidence.ErrBadHash) {
		t.Errorf("a malformed expectation: err = %v, want ErrBadHash", err)
	}
}

// TestSharedStoreKeepsTheOtherUsersTemporaryFiles: the API and the collector use
// one evidence volume. Opening the store from the collector must not remove an
// upload that the API is writing.
func TestSecondOwnerKeepsTheOtherOwnersTemporaryFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "evidence")
	first, err := evidence.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	inFlight := filepath.Join(dir, "tmp", "api", "put-inflight")
	if err := os.WriteFile(inFlight, []byte("half an upload"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := evidence.OpenStore(dir, "collector")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	defer first.Close()
	if _, err := os.Stat(inFlight); err != nil {
		t.Fatalf("the shared store removed another user's temporary file: %v", err)
	}
	data := []byte("through the shared store")
	hash, size, err := second.Put(context.Background(), bytes.NewReader(data), 1<<20)
	if err != nil || hash != sha(data) || size != int64(len(data)) {
		t.Fatalf("Put = %q %d %v", hash, size, err)
	}
	if got, err := readAll(t, first, hash); err != nil || !bytes.Equal(got, data) {
		t.Errorf("the first store cannot read what the shared store wrote: %v", err)
	}
}
