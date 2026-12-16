//go:build !windows

package detect_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/detect/chainsaw"
	"github.com/oguzhanf/fartex/internal/ledger"
)

func TestM1cWorkerDamagedLogWithRealEngine(t *testing.T) {
	engine := &chainsaw.Engine{
		Binary:      os.Getenv("FARTEX_CHAINSAW_BIN"),
		MappingFile: os.Getenv("FARTEX_CHAINSAW_MAPPING"),
		RulesDir:    os.Getenv("FARTEX_SIGMA_RULES"),
	}
	samples := os.Getenv("FARTEX_SAMPLES_DIR")
	if engine.Binary == "" || engine.MappingFile == "" || engine.RulesDir == "" || samples == "" {
		t.Skip("requires the pinned detection test environment")
	}
	r := newRig(t)
	ctx := t.Context()
	w := r.worker(engine)
	clean, err := os.ReadFile(filepath.Join(samples, "c_tchopper_service.evtx"))
	if err != nil {
		t.Fatal("cannot read the pinned sample")
	}
	// Damage the same chunk as the engine-only regression. The worker must
	// preserve the original, persist the warning and accept the next job.
	const header, chunk = 4096, 65536
	if len(clean) < header+4*chunk {
		t.Fatal("expected a multi-chunk sample")
	}
	damaged := bytes.Clone(clean)
	damaged[header+2*chunk+chunk/2] ^= 0xff
	process := func(data []byte, want string) int {
		t.Helper()
		blob, err := r.store.PutFile(ctx, bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal("cannot store sample")
		}
		item, _, err := r.db.AddEvidence(ctx, r.caseID, ledger.EvidenceMeta{
			Kind: "file", OriginalName: want + ".evtx", Actor: "operator",
		}, blob.Hash, blob.Size)
		blob.Release()
		if err != nil {
			t.Fatal("cannot register sample")
		}
		if did, err := w.Step(ctx); err != nil || !did || r.jobStatus(item.ID) != "done" {
			t.Fatal("worker did not finish the sample job")
		}
		status, message := r.run(item.ID)
		if status != want {
			t.Fatalf("run status = %q, want %q", status, want)
		}
		if want == "partial" && (!strings.Contains(message, "1 of ") ||
			!strings.Contains(message, "parts of this log could not be read and were skipped")) {
			t.Fatal("missing skipped-part warning in the ledger")
		}
		if want == "done" && message != "" {
			t.Fatal("clean sample retained a warning")
		}
		original, err := r.store.OpenRecorded(ctx, blob.Hash, blob.Size)
		if err != nil {
			t.Fatal("stored sample no longer matches its original hash and size")
		}
		original.Close()
		if entries, err := os.ReadDir(r.scratch); err != nil || len(entries) != 0 {
			t.Fatal("worker scratch was not cleared")
		}
		// finding_occurrences stores only a bounded sample per finding.
		// occurrence_count includes every match even after the sample fills.
		return r.count("SELECT COALESCE(sum(occurrence_count), 0)::int FROM findings WHERE evidence_id = $1", item.ID)
	}
	kept := process(damaged, "partial")
	all := process(clean, "done")
	if kept == 0 || kept >= all {
		t.Fatalf("kept %d occurrences after damage, clean sample had %d", kept, all)
	}
}
