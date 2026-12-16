package ledger_test

import (
	"context"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// This tests the M1 ledger boundary. The launcher and original bytes need
// separate installed checks. The detector match and EVTX sniff are synthetic.
func TestM2UpgradePreservesEnrolledFindingAndCustody(t *testing.T) {
	ctx := t.Context()
	db := ledgertest.OpenUnmigrated(t)
	if n, err := ledger.MigrateTo(ctx, db.Pool, 14); err != nil || n != 14 {
		t.Fatalf("M1 migrations = %d, %v", n, err)
	}
	removeWriters := fixtureAppendFunctions(t, db)
	c, _ := seedCase(t, db)
	endpoint := seedEndpoint(t, db, "C.0123456789abcdef", "web-01")
	col := newCollection(t, db, c.ID, endpoint.ID)
	transition := func(from, to string) {
		t.Helper()
		change := ledger.CollectionChange{From: []string{from}, Status: to}
		if _, changed, err := db.UpdateCollection(ctx, col.ID, change); err != nil || !changed {
			t.Fatalf("transition to %s = %v, %v", to, changed, err)
		}
	}
	transition("queued", "transferring")
	digest := hashOf("log")
	db.SetEvtxCheck(func(_ context.Context, sha string) (bool, error) { return sha == digest, nil })
	item, created, err := db.AddCollectedFile(ctx, col.ID, "fixture", collectedMeta("Security.evtx"), digest, 3)
	if err != nil || !created || !item.EventLog {
		t.Fatalf("collected event log = %v, %v", created, err)
	}
	transition("transferring", "done")
	run := begin(t, db, item.ID)
	add(t, db, run.ID, match("fixture", 42, "web-01"))
	if err := db.FinishDetection(ctx, run.ID, "done", "", nil); err != nil {
		t.Fatal(err)
	}
	var finding string
	if err := db.QueryRow(ctx, "SELECT id::text FROM findings WHERE run_id=$1", run.ID).Scan(&finding); err != nil {
		t.Fatal(err)
	}
	receipt := func() string {
		t.Helper()
		entries, valid, err := db.Custody(ctx, item.ID)
		if err != nil || !valid || len(entries) != 1 || entries[0].Action != "received" || entries[0].PrevHash != digest {
			t.Fatalf("custody valid=%v entries=%d err=%v", valid, len(entries), err)
		}
		return entries[0].EntryHash
	}
	before := receipt()
	removeWriters()
	if n, err := ledger.Migrate(ctx, db.Pool); err != nil || n == 0 {
		t.Fatalf("upgrade = %d, %v", n, err)
	}
	if receipt() != before {
		t.Fatal("original receipt changed")
	}
	if n := count(t, db, `SELECT count(*) FROM graph_revisions WHERE case_id=$1 AND revision=1`, c.ID); n != 1 {
		t.Fatalf("upgrade checkpoints = %d, want 1", n)
	}
	if n := count(t, db, `SELECT count(*) FROM collections c
		JOIN collection_files cf ON cf.collection_id=c.id
		JOIN evidence e ON e.id=cf.evidence_id AND e.case_id=c.case_id
		JOIN detection_runs r ON r.evidence_id=e.id AND r.case_id=c.case_id
		JOIN findings f ON f.run_id=r.id AND f.evidence_id=e.id AND f.case_id=c.case_id
		JOIN finding_occurrences o ON o.finding_id=f.id AND o.evidence_id=e.id AND o.case_id=c.case_id
		WHERE c.id=$1 AND c.endpoint_id=$2 AND c.case_id=$3 AND c.status='done'
		AND cf.status='stored' AND cf.key='fixture' AND e.id=$4 AND e.sha256=$5 AND e.event_log
		AND r.id=$6 AND r.status='done' AND f.id=$7 AND f.rule_id='fixture'
		AND o.channel='Security' AND o.record_id=42 AND o.event_id=4688`,
		col.ID, endpoint.ID, c.ID, item.ID, digest, run.ID, finding); n != 1 {
		t.Fatalf("intact enrolled finding paths = %d, want 1", n)
	}
}
