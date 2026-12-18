package ledger

import (
	"bytes"
	"context"
	"encoding/hex"
	"reflect"
	"slices"
	"time"

	data "github.com/oguzhanf/fartex/deploy/containment"
	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/reach"
)

// RequestContainmentRecovery creates only a proposal. No old grant, approval
// or remaining lifetime carries over to the new decision.
func (db *DB) RequestContainmentRecovery(ctx context.Context, caseID, parentOperationID string, actor c.Actor, clearanceID string) (c.View, error) {
	if db == nil || db.Pool == nil || ctx == nil || !ValidID(caseID) ||
		!ValidID(clearanceID) || len(parentOperationID) != 64 {
		return c.View{}, reach.ErrContainmentDenied
	}
	// Resolve only the route needed to authenticate the requester. Reload
	// and verify the signed original under the tenant and case locks.
	var proposal c.ProposalInput
	if err := db.QueryRow(ctx, `SELECT g.binding#>'{Preview,Input,Proposal}'
		FROM containment_admissions a JOIN containment_grants g USING(operation_id,job_id)
		WHERE a.case_id=$1 AND a.operation_id=$2 AND a.direction='apply'`,
		caseID, parentOperationID).Scan(&proposal); err != nil {
		return c.View{}, containmentDecisionFailure(ctx, err)
	}
	if proposal.Definition.Direction != c.Apply {
		return c.View{}, reach.ErrContainmentDenied
	}
	proposal.Definition.Direction = c.Recover
	proposal.ParentOperationID, proposal.Reason = parentOperationID, c.OwnerClearance
	rules, err := reach.ParseContainmentRules(data.Policy())
	if err != nil {
		return c.View{}, reach.ErrContainmentDenied
	}
	var view c.View
	err = db.containmentTx(ctx, caseID, actor, "request", "", proposal, func(x *containmentTx) error {
		var observationID string
		err := x.QueryRow(ctx, `SELECT i.observed->'EvidenceIDs',
			(SELECT id::text FROM containment_observations WHERE operation_id=$4 ORDER BY ordinal DESC LIMIT 1)
			FROM containment_targets t JOIN containment_inventory i ON i.id=t.receipt_id
			WHERE t.case_id=$1 AND t.target_id=$2 AND t.definition=$3 FOR SHARE OF t,i`,
			caseID, proposal.Target.ID, proposal.Definition, parentOperationID).Scan(&proposal.EvidenceIDs, &observationID)
		if err != nil {
			return err
		}
		slices.Sort(proposal.EvidenceIDs)
		x.request = NewID()
		x.input = c.PreviewInput{TenantID: x.tenant, CaseID: caseID, RequestID: x.request, ProposalID: x.request,
			RequesterID: actor.OperatorID, Proposal: proposal, Revision: 1, ProposalRevision: 1}
		if _, err = c.ProposalDigest(x.input); err != nil {
			return reach.ErrContainmentDenied
		}
		if err = x.retireExpiredReservation(proposal.Target.ID); err != nil {
			return err
		}
		// This insertion and the locked checks below share the same savepoint.
		// A failed check cannot leave a reservation behind.
		if _, err = x.Exec(ctx, `INSERT INTO containment_requests
			(id,case_id,proposal,requester_id,session_id,status,recovery_receipt_id,recovery_observation_id)
			VALUES($1,$2,$3,$4,$5,'proposed',$6,$7)`, x.request, caseID, proposal, actor.OperatorID,
			x.session, clearanceID, observationID); err != nil {
			return err
		}
		if err = x.facts(false); err != nil {
			return err
		}
		// Validate current authority, protection and human separation now.
		// No preview is persisted until PrepareContainment checks qualification.
		if err = x.buildContainmentPreview(rules, reach.ValidateContainmentFacts); err != nil {
			return err
		}
		view = c.View{State: "proposed", Preview: c.Preview{Input: x.input}}
		digest, _ := c.ProposalDigest(x.input)
		return writeAudit(ctx, x.Tx, x.policy.Now, actor.OperatorID, "containment.proposed", "containment_request", x.request,
			map[string]string{"case_id": caseID, "session_id": x.session, "digest": hex.EncodeToString(digest[:]), "parent_operation_id": parentOperationID, "clearance_id": clearanceID, "observation_id": observationID})
	})
	if err != nil {
		return c.View{}, err
	}
	return view, nil
}

// Reserve before approval, so apply 0047's expiry rule at request time.
// Lock the prior request before its queued job. Admission takes the tenant
// lock exclusively and an admitted job never loses its fence on expiry.
func (x *containmentTx) retireExpiredReservation(target string) error {
	_, err := x.Exec(x.ctx, `WITH expired AS (
		SELECT q.id,q.case_id,j.job_id FROM containment_requests q
		JOIN containment_grants g ON g.request_id=q.id JOIN containment_jobs j USING(job_id)
		WHERE j.tenant_id=$1 AND j.target_id=$2 AND q.status='approved'
			AND j.status='queued' AND g.expires_at<=clock_timestamp()
		FOR UPDATE OF q,j NOWAIT
	), cancelled AS (
		UPDATE containment_requests q SET status='cancelled' FROM expired e
		WHERE q.id=e.id RETURNING e.id,e.case_id,e.job_id
	), retired AS (
		UPDATE containment_jobs j SET status='cancelled' FROM cancelled c
		WHERE j.job_id=c.job_id RETURNING c.id,c.case_id
	)
	SELECT audit_append(clock_timestamp(),'system','containment.expired','containment_request',
		id::text,jsonb_build_object('case_id',case_id)) FROM retired`, x.tenant, target)
	return err
}

// Reproduce the signed admission and latest observer assessment at request,
// preview and approval. The immutable receipt and observation IDs are also
// checked against current authority by SQL at admission and broker start.
func (x *containmentTx) verifyRecovery() error {
	op := x.input.Proposal.ParentOperationID
	// Serialize with independent observations. Read a new statement snapshot
	// after acquiring the lock, including after a concurrent release.
	var generation string
	if err := x.QueryRow(x.ctx, `SELECT r.generation::text FROM containment_admissions a
		JOIN containment_observations h USING(operation_id)
		JOIN containment_observers r USING(generation)
		JOIN containment_requests q ON q.recovery_observation_id=h.id
		WHERE q.id=$1 AND a.operation_id=$2 AND a.tenant_id=$3 AND a.case_id=$4
		FOR SHARE OF a,r NOWAIT`, x.request, op, x.tenant, x.caseID).Scan(&generation); err != nil {
		return err
	}
	var f observationFacts
	var o c.Observation
	var receipt c.Clearance
	var digest []byte
	var assessed time.Time
	var terminal string
	err := x.QueryRow(x.ctx, `SELECT containment_observation_snapshot(a.operation_id,$2)
		|| jsonb_build_object('PriorUpper',h.prior_upper,'Reconciliation',h.reconciliation),
		h.report,h.assessed_at,h.verdict_digest,r.receipt,j.status
		FROM containment_requests q JOIN containment_recovery_receipts r ON r.id=q.recovery_receipt_id
		JOIN containment_observations h ON h.id=q.recovery_observation_id
		JOIN containment_admissions a ON a.operation_id=h.operation_id JOIN containment_jobs j USING(job_id)
		WHERE q.id=$1 AND containment_recovery_check(q.id)`, x.request, generation).
		Scan(&f, &o, &assessed, &digest, &receipt, &terminal)
	if err != nil {
		return err
	}
	parent, err := f.intent(op)
	if err != nil || receipt.RecoveryClearance != x.policy.CurrentClearance {
		return reach.ErrContainmentDenied
	}
	v, err := f.evaluate(parent, o, assessed)
	h := verdictDigest(v)
	if err != nil || !bytes.Equal(h[:], digest) || v.Effect != c.CheckPass || (terminal == "done" && !v.Contained) {
		return reach.ErrContainmentDenied
	}
	// Reject extra fields or case aliases that could cause SQL and Go to
	// interpret different source times or custody references.
	var stamp time.Time
	if err = x.QueryRow(x.ctx, `SELECT clock_timestamp() FROM containment_observations h
		JOIN containment_requests q ON q.recovery_observation_id=h.id
		WHERE q.id=$1 AND h.report=$2::jsonb`, x.request, o).Scan(&stamp); err != nil {
		return err
	}
	receipt.Now, receipt.ParentState = stamp.UTC(), v.State
	receipt.PostStateDigest = o.PostStateDigest
	receipt.Reconciled = terminal == "unresolved_released"
	planned, err := c.PlanRecovery(parent, x.policy.Current, receipt)
	if err != nil || !reflect.DeepEqual(planned, x.input.Proposal) {
		return reach.ErrContainmentDenied
	}
	return nil
}
