package ledger_test

import (
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestM6AuditChain(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := t.Context()
	if count(t, db, "SELECT count(*) WHERE containment_audit_valid()") != 1 {
		t.Fatal("invalid empty chain")
	}
	mustExec(t, db, `BEGIN;
		SET LOCAL TIME ZONE 'Asia/Dubai';
		INSERT INTO containment_audit(source_at,event,actor,actor_role,outcome,cause,evidence_ids)
		SELECT clock_timestamp(),'scope_denied','fixture','operator','refused',n::text,'["fixture"]'
		FROM generate_series(1,3) n;
		COMMIT`)
	// Compute the expected bytes independently of the production digest function.
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET LOCAL TIME ZONE 'UTC'"); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT count(*)=3 AND bool_and(prev_hash=prior AND row_hash=
		sha256(prior || convert_to(body::text,'UTF8'))) AND containment_audit_valid()
		FROM (SELECT prev_hash,row_hash,lag(row_hash,1,decode(repeat('00',32),'hex')) OVER (ORDER BY id) AS prior,
			to_jsonb(a)-'prev_hash'-'row_hash' AS body FROM containment_audit a) links`).Scan(&ok); err != nil || !ok {
		t.Fatalf("invalid links across session time zones: %v", err)
	}
	if _, err := tx.Exec(ctx, "SET LOCAL TIME ZONE 'America/New_York'"); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, "SELECT containment_audit_valid()").Scan(&ok); err != nil || !ok {
		t.Fatalf("chain verification depended on the reader's time zone: %v", err)
	}
	if _, err := tx.Exec(ctx, "ALTER TABLE containment_audit DISABLE TRIGGER USER"); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{
		"UPDATE containment_audit SET evidence_ids='[]' WHERE cause='1'",
		"UPDATE containment_audit SET prev_hash=row_hash WHERE cause='2'",
		"UPDATE containment_audit SET row_hash=prev_hash WHERE cause='3'",
		"DELETE FROM containment_audit WHERE cause='2'",
		"DELETE FROM containment_audit WHERE cause='3'",
		"DELETE FROM containment_audit_head WHERE NOT is_switch",
		"DELETE FROM containment_audit_head WHERE is_switch",
	} {
		if _, err := tx.Exec(ctx, "SAVEPOINT intact"); err != nil {
			t.Fatal(err)
		}
		if tag, err := tx.Exec(ctx, change); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("alter fixture: %s: %v", change, err)
		}
		if err := tx.QueryRow(ctx, "SELECT containment_audit_valid()").Scan(&ok); err != nil || ok {
			t.Errorf("expected broken chain for %s: %v", change, err)
		}
		if _, err := tx.Exec(ctx, "ROLLBACK TO intact"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestM6AuditChainSwitchIndependent(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	const appendReceipt = `INSERT INTO containment_audit(source_at,event,actor,actor_role,outcome,cause)
		VALUES(now(),$1,'fixture','operator','fixture',$1)`
	if _, err := tx.Exec(ctx, appendReceipt, "scope_denied"); err != nil {
		t.Fatal(err)
	}
	// An idle executor can retain the work chain lock until its transaction
	// ends. All switch receipts need to be independent of that transaction.
	switchTx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer switchTx.Rollback(ctx)
	if _, err := switchTx.Exec(ctx, "SET LOCAL lock_timeout='75ms'"); err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"stop", "propose_audit_repair", "audit_repair", "propose_rearm", "rearm"} {
		if _, err := switchTx.Exec(ctx, appendReceipt, phase); err != nil {
			t.Fatalf("%s waited for an unrelated transaction: %v", phase, err)
		}
	}
	if err := switchTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if count(t, db, "SELECT count(*) FROM containment_audit WHERE is_switch AND containment_audit_valid()") != 5 {
		t.Fatal("switch chain depends on an uncommitted work receipt")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, appendReceipt, "claimed")
	if count(t, db, "SELECT count(*) FROM containment_audit WHERE NOT is_switch AND containment_audit_valid()") != 2 {
		t.Fatal("interleaved switch receipts broke work chain")
	}
	mustExec(t, db, "ALTER TABLE containment_audit DISABLE TRIGGER USER; DELETE FROM containment_audit WHERE event='rearm'")
	if count(t, db, "SELECT count(*) WHERE containment_audit_valid()") != 0 {
		t.Fatal("missing switch tail accepted")
	}
}

func TestM6AuditChainLocksBeforeAllocatingIDs(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := t.Context()
	const appendRow = `INSERT INTO containment_audit(source_at,event,actor,actor_role,outcome,cause)
		VALUES(now(),'scope_denied','fixture','operator','refused','fixture')`
	first, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(ctx)
	if _, err := first.Exec(ctx, appendRow); err != nil {
		t.Fatal(err)
	}
	last := count(t, db, "SELECT last_value FROM containment_audit_id_seq")
	other, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(ctx)
	if _, err := other.Exec(ctx, "SET LOCAL lock_timeout='25ms'"); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(ctx, appendRow); err == nil {
		t.Fatal("concurrent insert bypassed chain head")
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if count(t, db, "SELECT last_value FROM containment_audit_id_seq") != last {
		t.Fatal("blocked writer reserved a receipt ID before locking the chain")
	}
	if err := first.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, appendRow)
	if count(t, db, "SELECT count(*) FROM containment_audit WHERE containment_audit_valid()") != 1 {
		t.Fatal("aborted transaction left a dangling link")
	}
}
