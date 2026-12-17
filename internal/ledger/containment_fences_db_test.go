package ledger_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestM6AdmissionStopWithIdleExecutor(t *testing.T) {
	for _, phase := range []string{"claim", "facts", "redeem", "uncommitted", "immediate"} {
		t.Run(phase, func(t *testing.T) {
			a := m6AdmissionNew(t)
			a.approve(t)
			ctx := t.Context()
			db := a.executor
			if phase == "uncommitted" || phase == "immediate" {
				db = a.verifier
			}
			tx, err := db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			var x c.Execution
			var i c.Intent
			var n int
			if phase == "claim" {
				if err := tx.QueryRow(ctx, "SELECT containment_claim('idle-worker')").Scan(&x); err != nil || x.JobID == "" {
					t.Fatalf("idle claim: %v", err)
				}
			} else {
				x = a.claim(t)
				if phase != "facts" {
					i = a.admit(t, x)
				}
				if err := tx.QueryRow(ctx, "SELECT count(*) FROM containment_facts($1)", x).Scan(&n); err != nil || n != 1 {
					t.Fatalf("idle facts: %v, %d", err, n)
				}
				if phase == "uncommitted" || phase == "immediate" {
					if err := tx.QueryRow(ctx, "SELECT count(*) FROM containment_admit($1,$2,$3,$4,$5)",
						x, a.state, i, i.TargetDigest, i.EffectDigest).Scan(&n); err != nil || n != 1 {
						t.Fatalf("uncommitted admission: %v, %d", err, n)
					}
					if phase == "immediate" {
						if _, err := tx.Exec(ctx, "SET CONSTRAINTS ALL IMMEDIATE"); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			bounded, cancel := context.WithTimeout(a.admin.Context, time.Second)
			defer cancel()
			s, err := a.roles.API.SetContainmentStop(bounded, a.admin.Actor, c.StopDecision{ExpectedGeneration: 1, Phase: c.Stop})
			if err != nil || !s.Active || s.Generation != 2 {
				t.Fatalf("idle %s blocked stop: %+v %v", phase, s, err)
			}
			if count(t, a.db, `SELECT count(*) FROM containment_stop_state s JOIN audit_log l
				ON l.object_id=s.stop_event_id::text AND l.action='containment.stop'
				WHERE s.active AND s.cleanup_pending AND NOT s.audit_pending`) != 1 {
				t.Fatal("stop did not record deferred cleanup and a healthy audit receipt")
			}
			if phase == "immediate" {
				// The forced final check already preceded stop. Retain its
				// reservation for reconciliation, without granting another permit.
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				a.effects(t, 1)
				mustExec(t, a.db, "INSERT INTO containment_reviews(generation,protection_current,uncertain_reviewed,expires_at) VALUES(2,true,true,clock_timestamp()+interval '1 minute')")
				if _, err := a.stop(a.first, 2, c.ProposeRearm, ""); err == nil {
					t.Fatal("rearmed with a previously admitted operation")
				}
				return
			}
			if phase == "uncommitted" {
				if err := tx.Commit(ctx); err == nil {
					t.Fatal("uncommitted admission crossed the stop")
				}
			} else {
				if err := tx.QueryRow(ctx, "SELECT count(*) FROM containment_facts($1)", x).Scan(&n); err != nil || n != 0 {
					t.Fatalf("held work still authorized or executor was killed: %v, %d", err, n)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			got, err := ledger.FixtureAdmit(a.executor, ctx, x, a.state, ledger.FixtureFacts)
			m6Denied(t, got, err)
			if phase == "redeem" {
				got, err = a.redeem(ctx, i, a.state)
				m6Denied(t, got, err)
			}
			a.effects(t, 0)
			mustExec(t, a.db, "INSERT INTO containment_reviews(generation,protection_current,uncertain_reviewed,expires_at) VALUES(2,true,true,clock_timestamp()+interval '1 minute')")
			p, err := a.stop(a.first, 2, c.ProposeRearm, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.stop(a.admin, 2, c.Rearm, p.ProposalID); err != nil ||
				count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE status='cancelled'") != 1 ||
				count(t, a.db, "SELECT count(*) FROM containment_control WHERE generation=3") != 1 ||
				count(t, a.db, "SELECT count(*) FROM containment_stop_state WHERE cleanup_pending") != 0 {
				t.Fatalf("rearm left old work: %v", err)
			}
		})
	}
}

func TestM6AdmissionStopAuditOutage(t *testing.T) {
	a := m6AdmissionNew(t)
	a.approve(t)
	x := a.claim(t)
	i := a.admit(t, x)
	a.preview(t)
	mustExec(t, a.db, "ALTER TABLE audit_log ADD CONSTRAINT fixture_no_new_audit CHECK(false) NOT VALID")
	got, err := a.redeem(t.Context(), i, a.state)
	m6Denied(t, got, err)
	s, err := a.stop(a.admin, 1, c.Stop, "")
	if err != nil || !s.Active || s.Generation != 2 {
		t.Fatalf("audit outage prevented emergency stop: %+v %v", s, err)
	}
	if count(t, a.db, `SELECT count(*) FROM containment_stop_events e JOIN containment_stop_state s USING(generation,incarnation)
		WHERE s.active AND e.phase='stop' AND e.actor_id=$1 AND s.audit_pending
		AND s.stop_event_id=e.id AND s.stopped_by=e.actor_id AND s.stopped_at=e.at`, a.admin.OperatorID) != 1 {
		t.Fatal("missing durable stop receipt or audit reconciliation marker")
	}
	mustExec(t, a.db, "ALTER TABLE audit_log DROP CONSTRAINT fixture_no_new_audit")
	got, err = a.redeem(t.Context(), i, a.state)
	m6Denied(t, got, err)
	a.effects(t, 0)
}

func TestM6AdmissionRecoveryFirst(t *testing.T) {
	a := m6AdmissionNew(t)
	recovery := verifiedRecoveryFixture(t, startApplication(t, a.target(t, true, c.Apply, true, "")))
	a.approve(t)
	x := a.claim(t)
	for range 2 {
		got, err := ledger.FixtureAdmit(a.executor, t.Context(), x, a.state, nil)
		m6Denied(t, got, err)
		if count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE status='queued' AND worker_id IS NULL AND lease_until IS NULL") != 1 {
			t.Fatal("policy denial retained the tenant lease")
		}
		x = a.claim(t)
	}
	recovery.scope.CredentialExpiresAt = a.scope.CredentialExpiresAt.Add(time.Minute)
	mustExec(t, a.db, "UPDATE containment_inventory SET scope=$1 WHERE id=$2", recovery.scope, recovery.reg.ReceiptID)
	recovery.approve(t)
	got, err := ledger.FixtureAdmit(a.executor, t.Context(), x, a.state, nil)
	m6Denied(t, got, err)
	next := recovery.claim(t)
	if next.JobID == x.JobID {
		t.Fatal("repeated application refusal starved a waiting recovery")
	}
	recovery.admit(t, next)
	recovery.effects(t, 2)
}

func TestM6AdmissionClaimReleasesSkippedLocks(t *testing.T) {
	a := m6AdmissionNew(t)
	a.approve(t)
	a.changeFact(t, "closed-case", "")
	ctx := t.Context()
	tx, err := a.executor.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var x *c.Execution
	if err := tx.QueryRow(ctx, "SELECT containment_claim('skip-worker')").Scan(&x); err != nil || x != nil {
		t.Fatalf("closed case claim: %+v %v", x, err)
	}
	if _, err := a.db.Exec(ctx, "SELECT FROM operators WHERE id=$1 FOR UPDATE NOWAIT", a.first.OperatorID); err != nil {
		t.Fatalf("skipped candidate retained operator locks: %v", err)
	}
}

func TestM6AdmissionRecoveryAcrossTenants(t *testing.T) {
	a := m6AdmissionNew(t)
	parent := a.target(t, true, c.Apply, true, "")
	const tenant = "later-tenant"
	parent.scope.TenantID, parent.protection.TenantID = tenant, tenant
	parent.state.ProtectionDigest, _ = parent.protection.Digest()
	mustExec(t, a.db, "INSERT INTO containment_control(tenant_id,armed,generation,verification_key) VALUES ($1,true,1,$2)", tenant, []byte(a.pub))
	mustExec(t, a.db, "UPDATE reach_cases SET tenant_id=$1 WHERE case_id=$2", tenant, parent.caseID)
	mustExec(t, a.db, "UPDATE containment_inventory SET scope=$1,protection=$2,observed=$3 WHERE id=$4",
		parent.scope, parent.protection, parent.state, parent.reg.ReceiptID)
	recovery := verifiedRecoveryFixture(t, startApplication(t, parent))
	a.approve(t)
	recovery.approve(t)
	next := recovery.claim(t)
	if count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE job_id=$1 AND tenant_id=$2", next.JobID, tenant) != 1 {
		t.Fatal("earlier tenant application displaced a waiting recovery")
	}
	recovery.admit(t, next)
	recovery.effects(t, 2)
}

func TestM6AdmissionDirectSQL(t *testing.T) {
	for _, fault := range []string{"timestamp", "replay", "evidence", "null", "null-observed", "null-execution", "forged", "deny", "null-deny", "null-drift"} {
		t.Run(fault, func(t *testing.T) {
			a := m6AdmissionNew(t)
			a.approve(t)
			x := a.claim(t)
			i := a.admit(t, x)
			state := a.state
			var invitation any = i
			var observation, execution any = &state, x
			switch fault {
			case "timestamp":
				state.ObservedAt = state.ObservedAt.Add(time.Microsecond)
			case "replay":
				updated := state
				updated.ObservedAt = updated.ObservedAt.Add(time.Microsecond)
				mustExec(t, a.db, "UPDATE containment_inventory SET observed=$1 WHERE id=$2", updated, a.reg.ReceiptID)
			case "evidence":
				state.EvidenceIDs = []string{"invented"}
			case "null":
				invitation = []byte("null")
			case "null-observed":
				observation = []byte("null")
			case "null-execution":
				execution = []byte("null")
			case "forged":
				i.AdmissionEpoch++
				invitation = i
			case "deny", "null-deny", "null-drift":
				var drift any = true
				switch fault {
				case "deny":
					x.LeaseGeneration++
					execution = x
				case "null-deny":
					execution = []byte("null")
				case "null-drift":
					drift = nil
				}
				mustExec(t, a.executor, "SELECT containment_deny($1,$2)", execution, drift)
				if count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE job_id=$1 AND status='queued' AND worker_id IS NOT NULL", x.JobID) != 1 {
					t.Fatal("foreign denial consumed a lease")
				}
				if count(t, a.db, `SELECT count(*) FROM audit_log WHERE object_type='containment_job'
					AND object_id=$1 AND action IN ('containment.denied','containment.drift')`, x.JobID) != 0 {
					t.Fatal("foreign denial wrote a receipt")
				}
				return
			}
			var epoch int
			err := a.verifier.QueryRow(t.Context(), "SELECT epoch FROM containment_admit($1,$2,$3,$4,$5)",
				execution, observation, invitation, i.TargetDigest, i.EffectDigest).Scan(&epoch)
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("SQL accepted invalid admission or raised unexpectedly: epoch=%d err=%v", epoch, err)
			}
			a.effects(t, 0)
		})
	}
}

func TestM6AdmissionRoleSettings(t *testing.T) {
	a := m6AdmissionNew(t)
	for _, db := range []*ledger.DB{a.executor, m6Login(t, a.m6Fixture, ledger.RoleContainmentObserver)} {
		if count(t, db, `SELECT count(*) FROM pg_settings
			WHERE name IN ('lock_timeout','statement_timeout','idle_in_transaction_session_timeout')
			AND unit='ms' AND setting::int BETWEEN 1 AND 3000`) != 3 {
			t.Error("missing bounded containment login timeouts")
		}
	}
}

func TestM6AdmissionTunedRoles(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// Roll back all cluster-wide changes even on baseline failure.
	sql, err := os.ReadFile("migrations/0048_containment_admission.sql")
	if err != nil {
		t.Fatal(err)
	}
	prefix, _, ok := strings.Cut(string(sql), "$roles$;")
	if !ok {
		t.Fatal("missing role setup")
	}
	if _, err := tx.Exec(ctx, "ALTER ROLE fartex_executor CONNECTION LIMIT 25; ALTER ROLE fartex_containment_observer CONNECTION LIMIT 25"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, prefix+"$roles$;"); err != nil {
		t.Fatalf("otherwise safe tuned roles blocked migration: %v", err)
	}
	var n int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM pg_roles WHERE rolname IN ('fartex_executor','fartex_containment_observer') AND rolconnlimit=16").Scan(&n); err != nil || n != 2 {
		t.Fatalf("role limits were not applied: %d, %v", n, err)
	}
}

func TestM6AdmissionCatalogueTiming(t *testing.T) {
	a := m6AdmissionNew(t)
	if count(t, a.db, `SELECT count(*) FROM pg_proc WHERE pronamespace=current_schema()::regnamespace AND proname='containment_admit'
		AND prosrc LIKE '%MaxAdmission%' AND prosrc LIKE '%MaxCompletion%'`) != 1 {
		t.Fatal("SQL does not derive deadlines from the signed catalogue")
	}
	a.approve(t)
	x := a.claim(t)
	i := a.admit(t, x)
	d := i.Grant.Preview.Definition
	if count(t, a.db, `SELECT count(*) FROM audit_log WHERE action='containment.invited'
		AND object_id=$1 AND (detail->>'deadline')::timestamptz-at=$2*interval '1 microsecond'`, x.JobID, d.MaxAdmission.Microseconds()) != 1 {
		t.Fatal("SQL invitation differs from signed catalogue")
	}
	if _, err := a.redeem(t.Context(), i, a.state); err != nil {
		t.Fatal(err)
	}
	if count(t, a.db, "SELECT count(*) FROM containment_admissions WHERE deadline-admitted_at=$1*interval '1 microsecond'", d.MaxCompletion.Microseconds()) != 1 {
		t.Fatal("SQL completion differs from signed catalogue")
	}
}
