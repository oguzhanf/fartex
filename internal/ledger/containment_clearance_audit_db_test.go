package ledger_test

import "testing"

func TestM6RecoveryClearanceAudit(t *testing.T) {
	f := newRecoveryFixture(t)
	first := f.clearance.OwnerReceiptID
	mustExec(t, f.db, "UPDATE containment_clearances SET recovery_receipt_id=recovery_receipt_id")
	f.replaceReceipt(t)
	second := f.clearance.OwnerReceiptID
	mustExec(t, f.db, "UPDATE containment_clearances SET recovery_receipt_id=NULL")
	mustExec(t, f.db, "UPDATE containment_clearances SET recovery_receipt_id=$1", second)
	mustExec(t, f.db, "DELETE FROM containment_clearances")
	mustExec(t, f.db, `INSERT INTO containment_clearances(case_id,operation_id,clearance,session_id,recovery_receipt_id)
		SELECT case_id,operation_id,'{}',gen_random_uuid(),id FROM containment_recovery_receipts WHERE id=$1`, first)
	if count(t, f.db, `SELECT count(*) FROM containment_clearance_audit`) != 6 ||
		count(t, f.db, `WITH history AS (
			SELECT *,row_number() OVER (ORDER BY id) AS ordinal FROM containment_clearance_audit
		) SELECT count(*) FROM history JOIN (VALUES
			(1,NULL::uuid,$3::uuid),(2,$3,$4::uuid),(3,$4,NULL),(4,NULL,$4),(5,$4,NULL),(6,NULL,$3)
		) expected(n,previous,selected) ON ordinal=n
		WHERE case_id=$1 AND operation_id=$2 AND recorded_at<=clock_timestamp()
			AND old_receipt_id IS NOT DISTINCT FROM previous
			AND new_receipt_id IS NOT DISTINCT FROM selected`,
			f.caseID, f.in.ParentOperationID, first, second) != 6 {
		t.Fatal("clearance history lost a selection, supersession or withdrawal")
	}
	for _, stmt := range []string{
		"UPDATE containment_clearance_audit SET recorded_at=now()",
		"DELETE FROM containment_clearance_audit",
		"TRUNCATE containment_clearance_audit",
		"TRUNCATE containment_clearances",
		"DELETE FROM containment_recovery_receipts",
	} {
		if _, err := f.db.Exec(t.Context(), stmt); sqlState(err) != "42501" {
			t.Errorf("%s must be refused by the immutable record guard: %v", stmt, err)
		}
	}
	if count(t, f.db, `SELECT count(*) FROM pg_roles WHERE rolname LIKE 'fartex\_%' AND rolname<>current_user
		AND has_function_privilege(oid,'containment_record_clearance()','EXECUTE')`) != 0 {
		t.Fatal("runtime role has access to the private clearance trigger")
	}
}
