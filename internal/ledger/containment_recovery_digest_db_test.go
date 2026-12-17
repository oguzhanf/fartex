package ledger_test

import (
	"testing"

	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/ledger"
)

func TestM6RecoveryMissingObservedPostState(t *testing.T) {
	p := newObservationFixture(t, c.Apply)
	o := p.evidence(t)
	o.PostStateDigest = [32]byte{}
	if !p.record(t, p.signed(t, o)).Contained {
		t.Fatal("expected verified application before checking recovery")
	}
	stageRecovery(t, p).denied(t)
}

func TestM6RecoveryRequiresObservedPostState(t *testing.T) {
	f := newRecoveryFixture(t)
	// Both inventory and the owner agree on a different state, while the
	// owner's Unchanged assertion and the signed parent proof remain intact.
	f.state.StateDigest[0]++
	mustExec(t, f.db, "UPDATE containment_inventory SET observed=$1 WHERE id=$2", f.state, f.reg.ReceiptID)
	f.clearance.CleanupDigest = f.state.StateDigest
	f.replaceReceipt(t)
	f.denied(t)
	// Exercise the database guard directly, independently of Go planning.
	id := ledger.NewID()
	mustExec(t, f.db, `INSERT INTO containment_requests
		(id,case_id,proposal,requester_id,session_id,status,recovery_receipt_id,recovery_observation_id)
		SELECT $1,$2,$3,s.operator_id,s.id,'proposed',$4,h.id
		FROM sessions s CROSS JOIN containment_observations h
		WHERE s.operator_id=$5 AND h.operation_id=$6 ORDER BY h.ordinal DESC LIMIT 1`,
		id, f.caseID, f.in, f.clearance.OwnerReceiptID, f.requester.OperatorID, f.in.ParentOperationID)
	var allowed bool
	if err := f.db.QueryRow(t.Context(), "SELECT containment_recovery_check($1)", id).Scan(&allowed); err != nil || allowed {
		t.Fatalf("database accepted drifted recovery state: allowed=%t err=%v", allowed, err)
	}
}
