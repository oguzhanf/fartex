package detect_test

import (
	"context"
	"testing"

	"github.com/oguzhanf/fartex/internal/detect"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// A log that was collected from the endpoint WS-ALPHA carries events that name
// two computers. The flow runs from the collection row, through the worker (as
// the fartex_detect role), to the finding: the finding of the other computer has
// host_mismatch, the finding of the endpoint itself has not. An uploaded log has
// no source endpoint, so none of its findings is flagged.
func TestHostMismatchEndToEndFromACollectedLog(t *testing.T) {
	checkCollectedHosts(t, "WS-ALPHA.corp.example", "ws-alpha.corp.example.", "OTHERPC.corp.example", "same")
}

func TestM4HostMismatchEndToEnd(t *testing.T) {
	checkCollectedHosts(t, "WS-ALPHA.corp.example", "WS-ALPHA", "WS-ALPHA.branch.example", "unknown")
}

func checkCollectedHosts(t *testing.T, sender, unflagged, other, comparison string) {
	t.Helper()
	r := newRig(t)
	ctx := context.Background()
	item := r.addLog("collected.evtx", logBytes("collected"))
	endpoint, coll := ledger.NewID(), ledger.NewID()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := r.db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO endpoints (id, collector_client_id, hostname, os, first_seen_at, last_seen_at) VALUES ($1, 'C.1', $2, 'windows', now(), now())`, endpoint, sender)
	exec(`INSERT INTO collections (id, case_id, endpoint_id, profile, status, limits, requested_by, requested_at) VALUES ($1, $2, $3, 'triage', 'done', '{}', 'op', now())`, coll, r.caseID, endpoint)
	exec(`INSERT INTO collection_files (collection_id, key, original_path, status, evidence_id, at) VALUES ($1, 'k', 'p', 'stored', $2, now())`, coll, item.ID)

	engine := &fakeEngine{run: func(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
		var stats detect.Stats
		for i, computer := range []string{unflagged, other} {
			m := ev([]string{"same", "other"}[i], int64(i+1))
			m.Computer = computer
			if err := emit(m); err != nil {
				return stats, err
			}
			stats.Detections++
			stats.MatchedEvents++
		}
		return stats, nil
	}}
	if did, err := r.worker(engine).Step(ctx); err != nil || !did {
		t.Fatalf("Step = %v %v", did, err)
	}
	if status, message := r.run(item.ID); status != "done" {
		t.Fatalf("run = %q %q", status, message)
	}
	flag := func(rule string) bool {
		t.Helper()
		var mismatch bool
		if err := r.db.QueryRow(ctx, `SELECT host_mismatch FROM findings WHERE rule_id = $1`, rule).Scan(&mismatch); err != nil {
			t.Fatal(err)
		}
		return mismatch
	}
	if flag("same") {
		t.Error("a matching or incomparable host was flagged")
	}
	if !flag("other") {
		t.Error("the finding of another computer is not flagged")
	}

	// The same events in an uploaded log: nothing to compare with, so no flag.
	upload := r.addLog("uploaded.evtx", logBytes("uploaded"))
	engine2 := &fakeEngine{run: func(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
		m := ev("uploaded-rule", 1)
		m.Computer = "ANYTHING.corp.example"
		return detect.Stats{Detections: 1, MatchedEvents: 1}, emit(m)
	}}
	if did, err := r.worker(engine2).Step(ctx); err != nil || !did {
		t.Fatalf("Step 2 = %v %v", did, err)
	}
	if status, _ := r.run(upload.ID); status != "done" {
		t.Fatalf("upload run = %q", status)
	}
	if flag("uploaded-rule") {
		t.Error("a finding of an uploaded log is flagged")
	}
	for _, tc := range []struct{ rule, sender, event, comparison string }{
		{"same", sender, unflagged, comparison},
		{"other", sender, other, "different"},
		{"uploaded-rule", "", "ANYTHING.corp.example", "unknown"},
	} {
		if n := r.count(`SELECT count(*) FROM findings WHERE rule_id=$1 AND source->>'sender_host'=$2
			AND source->>'event_host'=$3 AND source->>'host_comparison'=$4`, tc.rule, tc.sender, tc.event, tc.comparison); n != 1 {
			t.Errorf("missing host provenance %+v", tc)
		}
	}
}
