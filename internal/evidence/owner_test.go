package evidence_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/evidence"
)

// Security review item 9: the API and the collector share one evidence volume.
// Each keeps its temporary files in its own folder and removes only its own
// stale files when it starts.
func TestEachOwnerCleansOnlyItsOwnTemporaryFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "evidence")
	api, err := evidence.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	collector, err := evidence.OpenStore(dir, "collector")
	if err != nil {
		t.Fatal(err)
	}
	apiTmp := filepath.Join(dir, "tmp", "api", "put-inflight-api")
	collectorTmp := filepath.Join(dir, "tmp", "collector", "put-inflight-collector")
	for _, p := range []string{apiTmp, collectorTmp} {
		if err := os.WriteFile(p, []byte("half a file"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	api.Close()
	collector.Close()

	// The API starts again: its own stale file goes, the collector's file stays.
	api, err = evidence.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	if _, err := os.Stat(apiTmp); err == nil {
		t.Error("the API did not remove its own stale temporary file")
	}
	if _, err := os.Stat(collectorTmp); err != nil {
		t.Fatalf("the API removed a temporary file of the collector: %v", err)
	}
	// The collector starts again and cleans its own folder.
	collector, err = evidence.OpenStore(dir, "collector")
	if err != nil {
		t.Fatal(err)
	}
	defer collector.Close()
	if _, err := os.Stat(collectorTmp); err == nil {
		t.Error("the collector did not remove its own stale temporary file")
	}
}

func TestInFlightPutUsesTheOwnersFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "evidence")
	store, err := evidence.OpenStore(dir, "collector")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { _, err := store.PutFile(context.Background(), pr, 1<<20); done <- err }()
	if _, err := pw.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	var found []string
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline) && len(found) == 0; time.Sleep(5 * time.Millisecond) {
		found, _ = filepath.Glob(filepath.Join(dir, "tmp", "collector", "put-*"))
	}
	if len(found) != 1 {
		t.Fatalf("temporary files in the collector folder = %v, want one", found)
	}
	if flat, _ := filepath.Glob(filepath.Join(dir, "tmp", "put-*")); len(flat) != 0 {
		t.Errorf("a temporary file is in the shared folder: %v", flat)
	}
	pw.CloseWithError(io.ErrUnexpectedEOF)
	<-done
}

func TestOpenStoreRefusesAnOwnerNameThatCouldEscape(t *testing.T) {
	for _, owner := range []string{"", "..", "a/b", `a\b`, ".hidden", "UPPER", "x y", "a\x00b", "averyveryveryverylongownername"} {
		if store, err := evidence.OpenStore(filepath.Join(t.TempDir(), "e"), owner); err == nil {
			store.Close()
			t.Errorf("owner %q was accepted", owner)
		}
	}
}

// A temporary file that an older layout left directly in tmp is removed once it
// is old; a young one may still be in use by a process of the older version.
func TestLegacyFlatTemporaryFilesAreRemovedWhenOld(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "evidence")
	if err := os.MkdirAll(filepath.Join(dir, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	old, young := filepath.Join(dir, "tmp", "put-old"), filepath.Join(dir, "tmp", "put-young")
	for _, p := range []string{old, young} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	store, err := evidence.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := os.Stat(old); err == nil {
		t.Error("an old legacy temporary file was kept")
	}
	if _, err := os.Stat(young); err != nil {
		t.Errorf("a young legacy temporary file was removed: %v", err)
	}
	_ = bytes.NewReader
}
