package ledger_test

import (
	"context"
	"errors"
	"testing"
	"time"

	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/reach"
)

func TestM6DecisionDisableRace(t *testing.T) {
	f := m6New(t)
	f.register(t)
	in := f.preview(t)
	// kit_disable_operator takes a case lock for collection memberships.
	mustExec(t, f.db, `INSERT INTO reach_targets(case_id,target_id,profile_id,authority)
		VALUES($1,'fixture','brokered:fixture','{}')`, f.caseID)
	mustExec(t, f.db, `INSERT INTO reach_memberships(case_id,target_id,profile_id,actor_id,revision,can_request,can_approve,operation)
		VALUES($1,'fixture','brokered:fixture',$2,1,false,true,'read')`, f.caseID, f.first.OperatorID)
	for i := range 20 {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		tx, err := f.db.Begin(ctx)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		// Pause disable after taking the operator lock. Observe a waiting
		// guard (or immediate clean denial) before letting disable proceed.
		var pid int
		if err = tx.QueryRow(ctx, "SELECT pg_backend_pid() FROM operators WHERE id=$1 FOR UPDATE", f.first.OperatorID).Scan(&pid); err != nil {
			_ = tx.Rollback(t.Context())
			cancel()
			t.Fatal(err)
		}
		done := make(chan error, 1)
		p := f.first
		decisionCtx, stop := context.WithTimeout(p.Context, 5*time.Second)
		p.Context = decisionCtx
		go func() { done <- f.decide(p, in, f.sign) }()
		for len(done) == 0 {
			var blocked bool
			err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM pg_locks WHERE NOT granted AND $1=ANY(pg_blocking_pids(pid)))", pid).Scan(&blocked)
			if err != nil || blocked {
				break
			}
		}
		if err == nil {
			_, err = tx.Exec(ctx, "SELECT kit_disable_operator($1,clock_timestamp())", p.OperatorID)
		}
		commitErr := tx.Commit(ctx)
		decisionErr := <-done
		stop()
		cancel()
		if err != nil || commitErr != nil || !errors.Is(decisionErr, reach.ErrContainmentDenied) {
			t.Fatalf("iteration %d: disable=%v commit=%v decision=%v", i, err, commitErr, decisionErr)
		}
		// Reset only the disposable fixture for the next interleaving.
		if i < 19 {
			mustExec(t, f.db, "UPDATE operators SET disabled_at=NULL WHERE id=$1", p.OperatorID)
			mustExec(t, f.db, "UPDATE sessions SET revoked_at=NULL WHERE operator_id=$1", p.OperatorID)
			mustExec(t, f.db, `INSERT INTO reach_memberships(case_id,target_id,profile_id,actor_id,revision,can_request,can_approve,operation)
				VALUES($1,'fixture','brokered:fixture',$2,1,false,true,'read')`, f.caseID, p.OperatorID)
		}
	}
	f.rows(t, 0, 0, 0)
}

func TestM6DecisionAgentProposalLimit(t *testing.T) {
	f := m6New(t)
	f.register(t)
	run := claimRun(t, &agentWorld{roles: f.roles}, f.caseID)
	mustExec(t, f.db, `INSERT INTO containment_members(case_id,operator_id,can_propose,expires_at)
		SELECT $1,id,true,clock_timestamp()+interval '10 minutes' FROM operators WHERE name='operator'`, f.caseID)
	agent := c.Actor{RunID: run.ID, WorkerID: "agents-test", LeaseGeneration: 1}
	propose := func(actor c.Actor, proposal c.ProposalInput) error {
		_, err := f.roles.Agents.ProposeContainment(t.Context(), f.caseID, actor, proposal)
		return err
	}
	wrong := agent
	wrong.LeaseGeneration++
	other := f.in
	other.Target.ID = "unregistered"
	if !errors.Is(propose(wrong, f.in), reach.ErrContainmentDenied) || !errors.Is(propose(agent, other), reach.ErrContainmentDenied) {
		t.Fatal("accepted wrong generation or unregistered target")
	}
	done := make(chan error, 12)
	for range cap(done) {
		go func() { done <- propose(agent, f.in) }()
	}
	accepted := 0
	for range cap(done) {
		if err := <-done; err == nil {
			accepted++
		} else if !errors.Is(err, reach.ErrContainmentDenied) {
			t.Fatal(err)
		}
	}
	if accepted != 1 || count(t, f.db, "SELECT count(*) FROM containment_requests WHERE run_id=$1 AND status='proposed'", run.ID) != 1 {
		t.Fatalf("agent flood accepted %d proposals", accepted)
	}
	// A later generation cannot add a second pending proposal for the run.
	if _, err := f.db.Exec(t.Context(), `INSERT INTO containment_requests(id,case_id,proposal,run_id,lease_generation,status)
		SELECT gen_random_uuid(),case_id,proposal,run_id,lease_generation+1,'proposed'
		FROM containment_requests WHERE run_id=$1`, run.ID); err == nil {
		t.Fatal("two pending proposals for one run")
	}
	mustExec(t, f.db, "UPDATE containment_requests SET status='cancelled' WHERE run_id=$1", run.ID)
	if !errors.Is(propose(agent, f.in), reach.ErrContainmentDenied) || count(t, f.db, "SELECT count(*) FROM audit_log WHERE action='containment.proposed'") != 1 {
		t.Fatal("cancellation replenished lease proposal budget")
	}
	f.rows(t, 0, 0, 0)
}

func TestM6DecisionLiveGrant(t *testing.T) {
	f := m6New(t)
	f.register(t)
	a, b := f.preview(t), f.preview(t)
	if err := f.decide(f.first, a, f.sign); err != nil {
		t.Fatal(err)
	}
	if err := f.decide(f.second, b, f.sign); !errors.Is(err, reach.ErrContainmentDenied) {
		t.Fatalf("second approval on live target: %v", err)
	}
	f.rows(t, 1, 1, 1)
	a.Kind = c.Cancel
	if err := f.decide(f.requester, a, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.decide(f.second, f.preview(t), f.sign); err != nil {
		t.Fatal("cancelled queue still held target", err)
	}
}

func TestM6DecisionExpiredQueue(t *testing.T) {
	for _, prior := range []string{"queued", "admitted"} {
		t.Run(prior, func(t *testing.T) {
			f := m6New(t)
			f.register(t)
			var until time.Time
			if err := f.db.QueryRow(t.Context(), "SELECT clock_timestamp()+interval '1 second'").Scan(&until); err != nil {
				t.Fatal(err)
			}
			mustExec(t, f.db, "UPDATE containment_members SET expires_at=$1 WHERE operator_id=$2", until, f.requester.OperatorID)
			// Only membership expires early. Leave the inventory credential
			// intact and adjust the expected deadline in the preview helper.
			credential := f.scope.CredentialExpiresAt
			f.scope.CredentialExpiresAt = until.UTC()
			in := f.preview(t)
			f.scope.CredentialExpiresAt = credential
			if err := f.decide(f.first, in, f.sign); err != nil {
				t.Fatal(err)
			}
			if prior == "admitted" {
				mustExec(t, f.db, "UPDATE containment_jobs SET status='admitted'")
			}
			mustExec(t, f.db, "SELECT pg_sleep(greatest(0,extract(epoch FROM $1::timestamptz-clock_timestamp())))", until)
			mustExec(t, f.db, "UPDATE containment_members SET expires_at=$1 WHERE operator_id=$2", f.right.ExpiresAt, f.requester.OperatorID)
			err := f.decide(f.second, f.preview(t), f.sign)
			if prior == "admitted" {
				if !errors.Is(err, reach.ErrContainmentDenied) || count(t, f.db, "SELECT count(*) FROM containment_jobs WHERE status='admitted'") != 1 {
					t.Fatalf("expired admission lost its reservation: %v", err)
				}
				f.rows(t, 1, 1, 1)
				return
			}
			if err != nil {
				t.Fatal("expired queued grant blocked fresh approval", err)
			}
			f.rows(t, 2, 2, 2)
			if count(t, f.db, `SELECT count(*) FROM containment_requests q JOIN containment_grants g ON q.id=g.request_id
				JOIN containment_jobs j USING(job_id) WHERE q.id=$1 AND q.status='cancelled' AND j.status='cancelled'`, in.RequestID) != 1 ||
				count(t, f.db, "SELECT count(*) FROM audit_log WHERE object_id=$1 AND action='containment.expired'", in.RequestID) != 1 {
				t.Fatal("expiry did not retire old grant and queue together")
			}
		})
	}
}

func TestM6DecisionClearanceSingleUse(t *testing.T) {
	f, _, clearance := m6Recovery(t, false)
	a, b := f.preview(t), f.preview(t)
	if err := f.decide(f.first, a, f.sign); err != nil {
		t.Fatal(err)
	}
	a.Kind = c.Cancel
	if err := f.decide(f.requester, a, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.decide(f.first, b, f.sign); !errors.Is(err, reach.ErrContainmentDenied) {
		t.Fatalf("used one clearance twice: %v", err)
	}
	f.rows(t, 2, 1, 1)
	clearance.IssuedAt = clearance.IssuedAt.Add(time.Microsecond)
	mustExec(t, f.db, "UPDATE containment_clearances SET clearance=$1", clearance)
	if err := f.decide(f.first, f.preview(t), f.sign); err != nil {
		t.Fatal("fresh owner clearance failed", err)
	}
	f.rows(t, 3, 2, 2)
}

func TestM6DecisionWithdrawQueued(t *testing.T) {
	for _, rule := range []string{"disarm", "generation", "revoked", "deleted", "shortened", "expired", "removed", "closed", "granter", "approver"} {
		t.Run(rule, func(t *testing.T) {
			f := m6New(t)
			f.register(t)
			in := f.preview(t)
			if err := f.decide(f.first, in, f.sign); err != nil {
				t.Fatal(err)
			}
			mustExec(t, f.db, "DELETE FROM containment_delegations WHERE operator_id=$1", f.second.OperatorID)
			if count(t, f.db, "SELECT count(*) FROM containment_jobs WHERE status='queued'") != 1 {
				t.Fatal("unrelated delegation cancelled this grant")
			}
			switch rule {
			case "disarm":
				mustExec(t, f.db, "UPDATE containment_control SET armed=false")
			case "generation":
				mustExec(t, f.db, "UPDATE containment_control SET generation=generation+1")
			case "revoked":
				d := f.right
				d.OperatorID, d.ExpectedRevision, d.ExpiresAt = f.first.OperatorID, 1, time.Time{}
				if err := f.db.SetContainmentDelegation(f.admin.Context, f.caseID, f.admin.Actor, d); err != nil {
					t.Fatal(err)
				}
			case "deleted":
				mustExec(t, f.db, "DELETE FROM containment_delegations WHERE operator_id=$1", f.first.OperatorID)
			case "shortened":
				mustExec(t, f.db, "UPDATE containment_delegations SET expires_at=clock_timestamp()+interval '30 seconds' WHERE operator_id=$1", f.requester.OperatorID)
			case "expired":
				mustExec(t, f.db, "UPDATE containment_members SET expires_at=clock_timestamp() WHERE operator_id=$1", f.first.OperatorID)
			case "removed":
				mustExec(t, f.db, "DELETE FROM containment_members WHERE operator_id=$1", f.requester.OperatorID)
			case "closed":
				mustExec(t, f.roles.API, "UPDATE cases SET status='closed' WHERE id=$1", f.caseID)
			case "granter":
				mustExec(t, f.roles.API, "SELECT kit_disable_operator($1,clock_timestamp())", f.admin.OperatorID)
			case "approver":
				mustExec(t, f.roles.API, "SELECT kit_disable_operator($1,clock_timestamp())", f.first.OperatorID)
			}
			if count(t, f.db, `SELECT count(*) FROM containment_requests q JOIN containment_grants g ON g.request_id=q.id
				JOIN containment_jobs j USING(job_id) WHERE q.status='cancelled' AND j.status='cancelled'`) != 1 {
				t.Fatal("withdrawal retained queued authority")
			}
			f.rows(t, 1, 1, 1)
			if count(t, f.db, "SELECT count(*) FROM audit_log WHERE object_id=$1 AND action IN ('containment.disabled','containment.withdrawn')", in.RequestID) != 1 {
				t.Fatal("missing cancellation receipt")
			}
		})
	}
}

func TestM6DecisionWithdrawAtomic(t *testing.T) {
	f := m6New(t)
	f.register(t)
	if err := f.decide(f.first, f.preview(t), f.sign); err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.db, "ALTER TABLE audit_log ADD CONSTRAINT fixture_audit_failure CHECK(action<>'containment.withdrawn')")
	if _, err := f.db.Exec(t.Context(), "UPDATE containment_control SET armed=false"); err == nil {
		t.Fatal("committed withdrawal without an audit receipt")
	}
	if count(t, f.db, "SELECT count(*) FROM containment_control WHERE armed") != 1 ||
		count(t, f.db, "SELECT count(*) FROM containment_requests WHERE status='approved'") != 1 ||
		count(t, f.db, "SELECT count(*) FROM containment_jobs WHERE status='queued'") != 1 {
		t.Fatal("partial withdrawal after audit failure")
	}
}

func TestM6DecisionJobTerminal(t *testing.T) {
	for _, terminal := range []string{"cancelled", "failed", "done"} {
		t.Run(terminal, func(t *testing.T) {
			f := m6New(t)
			f.register(t)
			if err := f.decide(f.first, f.preview(t), f.sign); err != nil {
				t.Fatal(err)
			}
			if terminal != "cancelled" {
				mustExec(t, f.db, "UPDATE containment_jobs SET status='admitted'")
			}
			mustExec(t, f.db, "UPDATE containment_jobs SET status=$1", terminal)
			for _, next := range []string{"queued", "admitted"} {
				if _, err := f.db.Exec(t.Context(), "UPDATE containment_jobs SET status=$1", next); err == nil {
					t.Fatalf("resurrected %s as %s", terminal, next)
				}
			}
		})
	}
}

func TestM6DecisionRestoreAdmitted(t *testing.T) {
	f := m6New(t)
	f.register(t)
	in := f.preview(t)
	if err := f.decide(f.first, in, f.sign); err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.db, "UPDATE containment_jobs SET status='admitted'")
	// Simulate the changed physical database identity in this disposable
	// schema. Leave the stored signed grant and its request untouched.
	mustExec(t, f.db, `CREATE OR REPLACE FUNCTION credential_broker_incarnation() RETURNS text
		LANGUAGE sql SET search_path=pg_catalog AS $$ SELECT 'fixture-restored'::text $$`)
	if count(t, f.db, "SELECT cancel_restored_approvals()") != 1 || count(t, f.db, "SELECT cancel_restored_approvals()") != 0 {
		t.Fatal("restore did not retire approval exactly once")
	}
	if count(t, f.db, `SELECT count(*) FROM containment_requests q JOIN containment_grants g ON q.id=g.request_id
		JOIN containment_jobs j USING(job_id) WHERE q.status='cancelled' AND j.status='admitted'
		AND g.binding->>'Incarnation'=q.incarnation AND q.incarnation<>credential_broker_incarnation()`) != 1 {
		t.Fatal("restore lost admission evidence or retained approval")
	}
	mustExec(t, f.db, "UPDATE containment_control SET armed=true,generation=generation+1")
	if _, err := f.db.Exec(t.Context(), "UPDATE containment_jobs SET status='queued'"); err == nil {
		t.Fatal("restored admission returned to runnable queue")
	}
	if !errors.Is(f.decide(f.first, in, f.sign), reach.ErrContainmentDenied) {
		t.Fatal("restored decision was reusable")
	}
	f.rows(t, 1, 1, 1)
}
