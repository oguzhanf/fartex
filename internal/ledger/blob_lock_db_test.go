package ledger_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// Security review item 9: two programs share the evidence volume. One program
// discards a file after a failed ledger write while the other has just put the
// same bytes and is adding its row. The decision is made in the database under
// a lock for the hash, and adding evidence checks under the same lock that the
// file is still there. No row may ever name a file that is gone.
func TestDiscardCannotRemoveAFileThatAnotherProgramJustReferenced(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "evidence")
	apiStore, err := evidence.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer apiStore.Close()
	collectorStore, err := evidence.OpenStore(dir, evidence.OwnerCollector)
	if err != nil {
		t.Fatal(err)
	}
	defer collectorStore.Close()
	db.SetBlobCheck(func(_ context.Context, hash string) (bool, error) { return apiStore.HasBlob(hash), nil })

	c, _ := seedCase(t, db)
	data := []byte("shared bytes of one hash")

	// The API stored the file and then its ledger write failed.
	first, err := apiStore.PutFile(ctx, bytes.NewReader(data), 1<<20)
	if err != nil || !first.Created {
		t.Fatalf("first put: %+v %v", first, err)
	}
	defer first.Release()

	var wg sync.WaitGroup
	var addErr error
	var addDone = make(chan struct{})
	removed, err := first.DiscardIfUnreferenced(ctx, func(ctx context.Context, hash string, remove func() error) (bool, error) {
		return db.RemoveBlobIfUnreferenced(ctx, hash, func() error {
			// The decision has been made: nothing names the file. At this moment the
			// collector puts the same bytes (it finds the file and keeps it) and adds
			// its row. The row must wait for this transaction.
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer close(addDone)
				second, err := collectorStore.PutFile(ctx, bytes.NewReader(data), 1<<20)
				if err != nil {
					addErr = err
					return
				}
				defer second.Release()
				_, _, addErr = db.AddEvidence(ctx, c.ID, ledger.EvidenceMeta{Kind: "collected_file", OriginalName: "x", Actor: "collector"}, second.Hash, second.Size)
			}()
			select {
			case <-addDone:
				// The row was added while this transaction still held the decision.
			case <-time.After(300 * time.Millisecond):
			}
			return remove()
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	rows := count(t, db, `SELECT count(*) FROM evidence WHERE sha256 = $1`, sum256(data))
	if rows > 0 && !apiStore.HasBlob(sum256(data)) {
		t.Fatalf("an evidence row names a file that is gone (removed=%v, add error=%v): the discard and the add were not serialised", removed, addErr)
	}
	if removed && !errors.Is(addErr, ledger.ErrBlobMissing) {
		t.Errorf("the file was removed, so the add must fail with ErrBlobMissing, got %v", addErr)
	}
}

func TestDiscardKeepsAFileThatARowNames(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	store, err := evidence.NewStore(filepath.Join(t.TempDir(), "evidence"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	db.SetBlobCheck(func(_ context.Context, hash string) (bool, error) { return store.HasBlob(hash), nil })
	c, _ := seedCase(t, db)
	data := []byte("kept bytes")
	put, err := store.PutFile(ctx, bytes.NewReader(data), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer put.Release()
	if _, _, err := db.AddEvidence(ctx, c.ID, ledger.EvidenceMeta{Kind: "upload", OriginalName: "x", Actor: "operator"}, put.Hash, put.Size); err != nil {
		t.Fatal(err)
	}
	removed, err := put.DiscardIfUnreferenced(ctx, db.RemoveBlobIfUnreferenced)
	if err != nil || removed || !store.HasBlob(put.Hash) {
		t.Fatalf("removed=%v err=%v: a file that a row names must stay", removed, err)
	}
}

func TestAddEvidenceFailsWhenTheFileIsGone(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	db.SetBlobCheck(func(context.Context, string) (bool, error) { return false, nil })
	c, _ := seedCase(t, db)
	_, _, err := db.AddEvidence(ctx, c.ID, ledger.EvidenceMeta{Kind: "upload", OriginalName: "x", Actor: "operator"}, sum256([]byte("gone")), 4)
	if !errors.Is(err, ledger.ErrBlobMissing) {
		t.Fatalf("err = %v, want ErrBlobMissing", err)
	}
	if n := count(t, db, `SELECT count(*) FROM evidence`); n != 0 {
		t.Errorf("evidence rows = %d, want none", n)
	}
}

func sum256(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}
