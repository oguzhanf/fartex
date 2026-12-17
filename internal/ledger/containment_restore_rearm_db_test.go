package ledger_test

import (
	"errors"
	"testing"

	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

func m6Review(t *testing.T, a *m6Admission, generation int64) {
	t.Helper()
	mustExec(t, a.db, `INSERT INTO containment_reviews(generation,protection_current,uncertain_reviewed,expires_at)
		VALUES($1,true,true,clock_timestamp()+interval '1 minute')`, generation)
}

func TestM6AdmissionRearmRechecksAuthority(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"review expired", "UPDATE containment_reviews SET expires_at=clock_timestamp()"},
		{"protection", "UPDATE containment_reviews SET protection_current=false"},
		{"uncertainty", "UPDATE containment_reviews SET uncertain_reviewed=false"},
		{"proposal expired", `ALTER TABLE containment_rearms DISABLE TRIGGER containment_rearms_immutable;
			UPDATE containment_rearms SET expires_at=clock_timestamp();
			ALTER TABLE containment_rearms ENABLE TRIGGER containment_rearms_immutable`},
		{"session revoked", "UPDATE sessions SET revoked_at=clock_timestamp() WHERE id IN (SELECT session_id FROM containment_rearms)"},
		// Simulate duplicate designations in addition to the unique constraint.
		{"same human", `ALTER TABLE containment_stop_operators DROP CONSTRAINT containment_stop_operators_human_id_key;
			UPDATE containment_stop_operators SET human_id=(SELECT human_id FROM containment_rearms) WHERE owner_delegate`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := m6AdmissionNew(t)
			m6Switch(t, a, 1, c.Stop, "")
			m6Review(t, a, 2)
			p := m6Switch(t, a, 2, c.ProposeRearm, "")
			mustExec(t, a.db, tc.change)
			if _, err := a.stop(a.admin, 2, c.Rearm, p.ProposalID); !errors.Is(err, reach.ErrContainmentDenied) ||
				count(t, a.db, "SELECT count(*) FROM containment_stop_state WHERE active AND generation=2") != 1 ||
				count(t, a.db, "SELECT count(*) FROM containment_stop_events WHERE phase='rearm'") != 0 {
				t.Fatal("invalid authority allowed rearm or changed state")
			}
		})
	}
}

func TestM6AdmissionRearmPreservesDisarm(t *testing.T) {
	a := m6AdmissionNew(t)
	mustExec(t, a.db, "UPDATE containment_control SET armed=false")
	m6Switch(t, a, 1, c.Stop, "")
	m6Review(t, a, 2)
	p := m6Switch(t, a, 2, c.ProposeRearm, "")
	m6Switch(t, a, 2, c.Rearm, p.ProposalID)
	if count(t, a.db, "SELECT count(*) FROM containment_control WHERE NOT armed AND generation=3") != 1 {
		t.Fatal("deployment rearm lost tenant disarm or generation")
	}
	m6Switch(t, a, 3, c.Stop, "")
	m6Review(t, a, 4)
	if _, err := a.stop(a.admin, 4, c.Rearm, p.ProposalID); !errors.Is(err, reach.ErrContainmentDenied) ||
		count(t, a.db, "SELECT count(*) FROM containment_stop_state WHERE active AND generation=4") != 1 {
		t.Fatal("prior rearm proposal survived a new stop")
	}
}

func TestM6AdmissionExecutorExecute(t *testing.T) {
	a := m6AdmissionNew(t)
	// Effective privileges include implicit PUBLIC grants even for NULL ACLs.
	var unexpected string
	err := a.executor.QueryRow(t.Context(), `WITH allowed(oid) AS (VALUES
		('containment_claim(text)'::regprocedure), ('containment_facts(jsonb)'::regprocedure),
		('containment_admit(jsonb,jsonb,jsonb,jsonb,jsonb)'::regprocedure),
		('containment_deny(jsonb,boolean)'::regprocedure),
		('containment_dispatch_facts(jsonb)'::regprocedure),
		('containment_intent(jsonb)'::regprocedure))
		SELECT coalesce(string_agg(p.oid::regprocedure::text,', '),'') FROM pg_proc p
		WHERE p.pronamespace=current_schema()::regnamespace AND (
			has_function_privilege(p.oid,'EXECUTE')<>(p.oid IN (SELECT oid FROM allowed))
			OR has_function_privilege(p.oid,'EXECUTE WITH GRANT OPTION')
			OR EXISTS (SELECT FROM aclexplode(coalesce(p.proacl,acldefault('f',p.proowner))) acl
				WHERE acl.grantee=0 AND acl.privilege_type='EXECUTE'))`).Scan(&unexpected)
	if err != nil || unexpected != "" {
		t.Fatalf("executor EXECUTE mismatch %s (%v)", unexpected, err)
	}
}

func TestM6AdmissionRequiresTrustedEvaluator(t *testing.T) {
	a := m6AdmissionNew(t)
	a.approve(t)
	for _, redeem := range []bool{false, true} {
		for _, production := range []bool{true, false} {
			x := a.claim(t)
			eval := reach.EvaluateContainment
			if !production {
				eval = nil
			}
			var got c.Intent
			var err error
			if redeem {
				i := a.admit(t, x)
				got, err = ledger.FixtureRedeem(a.verifier, t.Context(), i, a.state, endpointSignature(a.endpointKey, i, a.state), eval)
			} else {
				got, err = ledger.FixtureAdmit(a.executor, t.Context(), x, a.state, eval)
			}
			m6Denied(t, got, err)
			a.effects(t, 0)
			if count(t, a.db, `SELECT count(*) FROM containment_jobs WHERE job_id=$1 AND status='queued'
				AND lease_until IS NULL AND worker_id IS NULL AND invite_until IS NULL`, x.JobID) != 1 {
				t.Fatalf("refusal retained lease or invitation (redeem=%t production=%t)", redeem, production)
			}
		}
	}
}

func m6Switch(t *testing.T, a *m6Admission, generation int64, phase c.StopPhase, proposal string) c.StopState {
	t.Helper()
	who := a.admin
	if phase == c.ProposeRearm {
		who = a.first
	}
	s, err := a.stop(who, generation, phase, proposal)
	if err != nil || s.Active != (phase != c.Rearm) || (phase == c.ProposeRearm && s.ProposalID == "") {
		t.Fatalf("%s returned %+v, %v", phase, s, err)
	}
	return s
}

func TestM6AdmissionRestoreMatchingIncarnation(t *testing.T) {
	for _, missing := range []bool{false, true} {
		name := "running"
		if missing {
			name = "missing singleton"
		}
		t.Run(name, func(t *testing.T) {
			a := m6AdmissionNew(t)
			a.approve(t)
			a.preview(t)
			// An ordinary restart must preserve live work.
			if _, err := ledger.Migrate(t.Context(), a.db.Pool); err != nil {
				t.Fatal(err)
			}
			a.claim(t)
			// Simulate archive rows that already name this database, including
			// a proposal and review for the next generation.
			m6Review(t, a, 2)
			mustExec(t, a.db, `INSERT INTO containment_rearms
				SELECT gen_random_uuid(),2,d.operator_id,human_id,s.id,d.incarnation,d.expires_at
				FROM containment_stop_operators d JOIN sessions s USING(operator_id) WHERE d.operator_id=$1`, a.first.OperatorID)
			mustExec(t, a.db, "ALTER TABLE containment_stop_events DISABLE TRIGGER USER")
			mustExec(t, a.db, `INSERT INTO containment_stop_events(at,actor_id,generation,phase,proposal_id,incarnation)
				SELECT now(),operator_id,2,'propose_rearm',id,incarnation FROM containment_rearms`)
			mustExec(t, a.db, "ALTER TABLE containment_stop_events ENABLE TRIGGER USER")
			if missing {
				mustExec(t, a.db, "DELETE FROM containment_stop_state")
			}
			if count(t, a.db, "SELECT cancel_restored_approvals()") != 2 {
				t.Error("restore skipped matching approvals")
			}
			if count(t, a.db, `SELECT count(*) FROM containment_stop_state
				WHERE active AND incarnation=credential_broker_incarnation() AND (generation=2 OR $1)`, missing) != 1 {
				t.Error("restore did not establish a stopped singleton")
			}
			if count(t, a.db, "SELECT count(*) FROM containment_control WHERE NOT armed AND generation=2") != 1 ||
				count(t, a.db, "SELECT count(*) FROM containment_requests WHERE status='cancelled'") != 2 ||
				count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE status='cancelled'") != 1 ||
				count(t, a.db, "SELECT count(*) FROM audit_log WHERE action='containment.cancelled_after_restore'") != 2 {
				t.Error("restore retained tenant authority or failed to audit retirement")
			}
			for _, table := range []string{"containment_stop_operators", "containment_reviews", "containment_rearms", "containment_admission_profiles"} {
				if count(t, a.db, "SELECT count(*) FROM "+table+" WHERE incarnation=credential_broker_incarnation()") != 0 {
					t.Errorf("restore retained current authority in %s", table)
				}
			}
			if count(t, a.db, "SELECT count(*) FROM containment_stop_events e JOIN containment_rearms p ON p.id=e.proposal_id") != 1 {
				t.Error("restore lost proposal history")
			}
		})
	}
}

func TestM6AdmissionRestoreStartup(t *testing.T) {
	for _, change := range []string{"DELETE FROM containment_stop_state", "UPDATE containment_stop_state SET incarnation='old'"} {
		a := m6AdmissionNew(t)
		a.approve(t)
		mustExec(t, a.db, change)
		for range 2 {
			if _, err := ledger.Migrate(t.Context(), a.db.Pool); err != nil {
				t.Fatal(err)
			}
			if count(t, a.db, "SELECT count(*) FROM containment_stop_state WHERE active AND incarnation=credential_broker_incarnation()") != 1 ||
				count(t, a.db, "SELECT count(*) FROM containment_control WHERE NOT armed AND generation=2") != 1 ||
				count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE status='cancelled'") != 1 {
				t.Fatalf("startup failed to reconcile once after %s", change)
			}
		}
	}
}
