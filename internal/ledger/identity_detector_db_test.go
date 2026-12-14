package ledger_test

import (
	"context"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/detect/normalize"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestM4IdentityDetectorAliases(t *testing.T) {
	ctx := context.Background()
	r := ledgertest.OpenRoles(t)
	c, item := seedLog(t, r.Owner)
	mustExec(t, r.Owner, `INSERT INTO analysis_sources(case_id,evidence_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, c.ID, item.ID)
	mustExec(t, r.Owner, `INSERT INTO analysis_readers(case_id,evidence_id,actor_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, c.ID, item.ID, c.CreatedBy)
	run := begin(t, r.Detect, item.ID)
	observe := func(record int64, stableID, name string) string {
		t.Helper()
		m := match("logon", record, "ws.example")
		m.EventID = 4624
		m.Fields = map[string]string{"TargetUserName": name}
		ev := normalize.Event{Channel: m.Channel, EventID: m.EventID, RecordID: m.RecordID, Computer: "ws.example",
			DirectoryAuthority: "verified-directory", DirectoryID: stableID, Fields: m.Fields}
		extracted := normalize.ExtractWithScope(ev, ledger.IdentityScope{ObservationScope: item.ID})
		m.Host, m.Edges, m.Links = extracted.Host, extracted.Edges, extracted.Links
		add(t, r.Detect, run.ID, m)
		if retry := add(t, r.Detect, run.ID, m); retry.NewMatches != 0 {
			t.Fatal("duplicate observation")
		}
		var entity string
		if err := r.Owner.QueryRow(ctx, `SELECT 'entity:'||id FROM entities WHERE case_id=$1 AND kind='account' AND key=$2`,
			c.ID, m.Links[0].Entity.Key).Scan(&entity); err != nil {
			t.Fatal(err)
		}
		return entity
	}
	left := observe(1, "id-1", "alice")
	if renamed := observe(2, "id-1", "renamed"); renamed != left {
		t.Fatal("rename split a verified account")
	}
	right := observe(3, "id-2", "alice")
	if left == right {
		t.Fatal("same alias collapsed distinct directory IDs")
	}
	if n := count(t, r.Owner, `SELECT count(*) FROM identity_claims k JOIN finding_occurrences o
		ON o.id::text=k.body#>>'{Evidence,ObjectID}' AND o.evidence_id::text=k.body#>>'{Evidence,EvidenceID}'
		WHERE k.case_id=$1 AND k.body->>'EntityID'=$2 AND k.body->>'Kind'='account'
		AND k.body->>'Value'=o.fields->>'TargetUserName' AND k.body#>>'{Evidence,Locator}'='Security:'||o.record_id
		AND graph_reference(k.case_id,k.body->'Evidence')`, c.ID, left); n != 2 {
		t.Fatalf("got %d evidence-linked aliases, want both names across batches", n)
	}
	snapshot, err := r.API.GraphAt(ctx, c.ID, c.CreatedBy, 0)
	if err != nil {
		t.Fatal(err)
	}
	input := ledger.MergeInput{LeftID: left, RightID: right, Reason: "Matching account names", IdempotencyKey: ledger.NewID(),
		Expected: snapshot.Revision, Evidence: []ledger.SupportRef{{Kind: "evidence", ObjectID: item.ID, EvidenceID: item.ID, Locator: "sha256:" + item.SHA256}}}
	if _, err := r.API.MergeEntities(ctx, c.ID, c.CreatedBy, input); err == nil || !strings.Contains(err.Error(), "conflicting identity claims") {
		t.Fatalf("expected conflicting directory IDs, got %v", err)
	}
}
