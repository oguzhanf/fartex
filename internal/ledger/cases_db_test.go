package ledger_test

import (
	"context"
	"errors"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestCreateCaseRefsAndRows(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	operator := seedOperator(t, db)

	first, err := db.CreateCase(ctx, operator.ID, operator.Name, "First")
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.CreateCase(ctx, operator.ID, operator.Name, "Second")
	if err != nil {
		t.Fatal(err)
	}
	if first.Ref != "C-0001" || second.Ref != "C-0002" || first.Status != "open" || first.CreatedByName != "operator" {
		t.Fatalf("cases = %+v %+v", first, second)
	}
	if n := count(t, db, `SELECT count(*) FROM audit_log WHERE action = 'case.created'`); n != 2 {
		t.Errorf("audit rows = %d, want 2", n)
	}
	if n := count(t, db, `SELECT count(*) FROM case_events WHERE type = 'case.created'`); n != 2 {
		t.Errorf("case events = %d, want 2", n)
	}
	list, err := db.ListCases(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListCases = %v, %v", list, err)
	}
	got, err := db.GetCase(ctx, second.ID)
	if err != nil || got.ID != second.ID || got.Title != "Second" {
		t.Fatalf("GetCase = %+v, %v", got, err)
	}
	if _, err := db.GetCase(ctx, ledger.NewID()); !errors.Is(err, ledger.ErrNotFound) {
		t.Fatalf("GetCase(unknown) err = %v, want ErrNotFound", err)
	}
	// The sequence formats refs beyond four digits without cutting them.
	mustExec(t, db, `SELECT setval('case_ref_seq', 12344)`)
	big, err := db.CreateCase(ctx, operator.ID, operator.Name, "Big")
	if err != nil || big.Ref != "C-12345" {
		t.Fatalf("ref after 9999 = %q, %v", big.Ref, err)
	}
}

func TestFindingsAreReadable(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	item, _, err := db.AddEvidence(ctx, c.ID, meta("log.evtx"), hashOf("log"), 3)
	if err != nil {
		t.Fatal(err)
	}
	findingID := ledger.NewID()
	mustExec(t, db, `INSERT INTO findings (id, case_id, title, severity, certainty, summary, source, created_by)
		VALUES ($1, $2, 'Suspicious logon', 'high', 'observed', 'Summary', '{"type":"test"}', 'operator')`, findingID, c.ID)
	mustExec(t, db, `INSERT INTO finding_evidence (finding_id, evidence_id, locator) VALUES ($1, $2, '{"record": 5}')`, findingID, item.ID)

	list, err := db.ListFindings(ctx, c.ID)
	if err != nil || len(list) != 1 || list[0].Title != "Suspicious logon" || len(list[0].Evidence) != 1 {
		t.Fatalf("ListFindings = %+v, %v", list, err)
	}
	got, err := db.GetFinding(ctx, findingID)
	if err != nil || got.Severity == nil || *got.Severity != "high" || got.UncertaintyS != 0 || got.OccurredAt != nil {
		t.Fatalf("GetFinding = %+v, %v", got, err)
	}
	if _, err := db.GetFinding(ctx, ledger.NewID()); !errors.Is(err, ledger.ErrNotFound) {
		t.Fatalf("unknown finding: %v", err)
	}
	if _, err := db.ListFindings(ctx, ledger.NewID()); !errors.Is(err, ledger.ErrNotFound) {
		t.Fatalf("findings of an unknown case: %v", err)
	}
}

func TestNewIDIsVersion4UUID(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		id := ledger.NewID()
		if !ledger.ValidID(id) || id[14] != '4' || !(id[19] == '8' || id[19] == '9' || id[19] == 'a' || id[19] == 'b') {
			t.Fatalf("not a v4 UUID: %s", id)
		}
		if seen[id] {
			t.Fatalf("duplicate id %s", id)
		}
		seen[id] = true
	}
	if ledger.ValidID("../../etc/passwd") || ledger.ValidID("") || ledger.ValidID(ledger.NewID()+"x") {
		t.Fatal("ValidID accepts a bad value")
	}
}
