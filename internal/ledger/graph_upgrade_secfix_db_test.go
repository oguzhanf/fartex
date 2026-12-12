package ledger_test

import (
	"context"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// An existing ledger with M1c data, including rows that the new constraints would
// refuse, upgrades without failing and without losing a row. New rows are held to
// the new rules.
func TestVersion7UpgradesExistingDetectionDataAndKeepsIt(t *testing.T) {
	db := ledgertest.OpenUnmigrated(t)
	ctx := context.Background()
	if applied, err := ledger.MigrateTo(ctx, db.Pool, 6); err != nil || applied != 6 {
		t.Fatalf("MigrateTo(6) = %d, %v", applied, err)
	}
	const (
		operator = "11111111-1111-4111-8111-111111111111"
		caseID   = "22222222-2222-4222-8222-222222222222"
		evidence = "33333333-3333-4333-8333-333333333333"
		run      = "66666666-6666-4666-8666-666666666666"
		finding  = "44444444-4444-4444-8444-444444444444"
		orphan   = "77777777-7777-4777-8777-777777777777"
	)
	mustExec(t, db, `INSERT INTO operators (id, name) VALUES ($1, 'operator')`, operator)
	mustExec(t, db, `INSERT INTO cases (id, ref, title, created_by) VALUES ($1, 'C-0001', 'Old case', $2)`, caseID, operator)
	mustExec(t, db, `INSERT INTO evidence (id, case_id, sha256, size_bytes, kind, original_name, source, stored_at, added_by, custody_format)
		VALUES ($1, $2, $3, 12, 'file', 'old.evtx', '{"type":"upload"}', 'x/y', 'operator', 2)`, evidence, caseID, hashOf("old"))
	mustExec(t, db, `INSERT INTO detection_runs (id, case_id, evidence_id, engine, engine_version, ruleset_version, status)
		VALUES ($1, $2, $3, 'chainsaw', '2.0', 'r1', 'done')`, run, caseID, evidence)
	mustExec(t, db, `INSERT INTO findings (id, case_id, ref, kind, title, summary, source, created_by, rule_id, run_id, evidence_id)
		VALUES ($1, $2, 'F-0001', 'rule_match', 'Old', 's', '{}', 'detect', 'r', $3, $4)`, finding, caseID, run, evidence)
	// A rule match with no run: the new rule would refuse it, the old data holds it.
	mustExec(t, db, `INSERT INTO findings (id, case_id, ref, kind, title, summary, source, created_by, rule_id)
		VALUES ($1, $2, 'F-0002', 'rule_match', 'Orphan', 's', '{}', 'detect', 'r')`, orphan, caseID)
	mustExec(t, db, `INSERT INTO detection_match_keys (run_id, rule_id, channel, record_id) VALUES ($1, 'r', 'Security', 9007199254740991)`, run)
	mustExec(t, db, `INSERT INTO finding_occurrences (finding_id, case_id, evidence_id, channel, event_id, record_id, happened_at, fields)
		VALUES ($1, $2, $3, 'Security', 4688, 9007199254740991, now(), '{}'), ($1, $2, $3, 'Security', 70000, 5, now(), '{}')`, finding, caseID, evidence)

	if _, err := ledger.Migrate(ctx, db.Pool); err != nil {
		t.Fatalf("the upgrade failed on existing data: %v", err)
	}
	if n := count(t, db, `SELECT count(*) FROM finding_occurrences`); n != 2 {
		t.Errorf("occurrences = %d, want 2", n)
	}
	var big string
	if err := db.QueryRow(ctx, `SELECT record_id::text FROM detection_match_keys`).Scan(&big); err != nil || big != "9007199254740991" {
		t.Errorf("record id after the upgrade = %q %v", big, err)
	}
	if n := count(t, db, `SELECT count(*) FROM findings`); n != 2 {
		t.Errorf("findings = %d, want 2", n)
	}
	// New rows are held to the new rules.
	if _, err := db.Exec(ctx, `INSERT INTO finding_occurrences (finding_id, case_id, evidence_id, channel, event_id, record_id, happened_at, fields)
		VALUES ($1, $2, $3, 'Security', 70000, 6, now(), '{}')`, finding, caseID, evidence); err == nil || !strings.Contains(err.Error(), "finding_occurrences_event_id_ck") {
		t.Errorf("an event id of 70000 was accepted: %v", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO findings (id, case_id, ref, kind, title, summary, source, created_by, rule_id)
		VALUES ($1, $2, 'F-0003', 'rule_match', 'No run', 's', '{}', 'detect', 'r')`, "88888888-8888-4888-8888-888888888888", caseID); err == nil ||
		!strings.Contains(err.Error(), "findings_run_kind_ck") {
		t.Errorf("a rule match without a run was accepted: %v", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO detection_match_keys (run_id, rule_id, channel, record_id) VALUES ($1, 'r', 'Security', 18446744073709551616)`, run); err == nil ||
		!strings.Contains(err.Error(), "detection_match_keys_record_id_ck") && !strings.Contains(err.Error(), "numeric field overflow") {
		t.Errorf("a record id over 64 bits was accepted: %v", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO detection_match_keys (run_id, rule_id, channel, record_id) VALUES ($1, 'r', 'Security', 18446744073709551615)`, run); err != nil {
		t.Errorf("the largest record id was refused: %v", err)
	}
}
