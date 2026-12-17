package ledger_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
	"github.com/oguzhanf/fartex/internal/reach"
)

// All changes, including simulated source facts, stay inside a disposable
// ledger. A returned final permit is the only simulated dispatch boundary.
type m6Admission struct {
	*m6Fixture
	executor *ledger.DB
}

func m6Login(t *testing.T, f *m6Fixture, role string) *ledger.DB {
	t.Helper()
	if err := ledger.SetRolePasswords(t.Context(), f.db.Pool, map[string]string{role: ledgertest.TestRolePassword(role)}); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), f.roles.RoleConfig(role))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	return &ledger.DB{Pool: pool}
}

func m6AdmissionNew(t *testing.T) *m6Admission {
	t.Helper()
	f := m6New(t)
	mustExec(t, f.db, `INSERT INTO containment_stop_operators(operator_id,human_id,can_stop,can_rearm,owner_delegate,expires_at)
		SELECT operator_id,human_id,true,true,operator_id=$1,expires_at FROM containment_members WHERE operator_id IN ($1,$2,$3)`,
		f.admin.OperatorID, f.first.OperatorID, f.second.OperatorID)
	return &m6Admission{f, m6Login(t, f, ledger.RoleExecutor)}
}

func (a *m6Admission) approve(t *testing.T) {
	t.Helper()
	a.approveWithParent(t, [32]byte{9})
}

func (a *m6Admission) approveWithParent(t *testing.T, parentEffect [32]byte) {
	t.Helper()
	a.register(t)
	if a.in.Definition.Direction == c.Recover {
		owner := a.right
		owner.Right, owner.OperatorID = "clear", a.second.OperatorID
		if err := a.db.SetContainmentDelegation(a.admin.Context, a.caseID, a.admin.Actor, owner); err != nil {
			t.Fatal(err)
		}
		apply := a.in.Definition
		apply.Direction = c.Apply
		parent := c.ParentOperation{TenantID: a.scope.TenantID, CaseID: a.caseID, OperationID: a.in.ParentOperationID,
			Definition: apply, Target: a.state.Target, Identity: a.state.Identity, EffectDigest: parentEffect, Applied: true}
		clearance := c.RecoveryClearance{OwnerID: owner.OperatorID, ParentOperationID: parent.OperationID, ParentIdentity: parent.Identity,
			ParentEffectDigest: parent.EffectDigest, IssuedAt: a.state.ObservedAt, ExpiresAt: a.scope.IdentityExpiresAt}
		mustExec(t, a.db, "INSERT INTO containment_parents VALUES($1,$2,$3)", a.caseID, parent.OperationID, parent)
		mustExec(t, a.db, "INSERT INTO containment_clearances SELECT $1,$2,$3,id FROM sessions WHERE operator_id=$4",
			a.caseID, parent.OperationID, clearance, owner.OperatorID)
	}
	mustExec(t, a.db, "INSERT INTO containment_admission_profiles(receipt) SELECT DISTINCT receipt FROM containment_inventory ON CONFLICT DO NOTHING")
	if err := a.decide(a.first, a.preview(t), a.sign); err != nil {
		t.Fatal(err)
	}
}

func (a *m6Admission) claim(t *testing.T) c.Execution {
	t.Helper()
	x, ok, err := a.executor.ClaimContainment(t.Context(), "fixture-worker")
	if err != nil || !ok || x.JobID == "" || x.OperationID == "" || x.LeaseGeneration < 1 {
		t.Fatalf("claim = %+v, %v, %v", x, ok, err)
	}
	g, err := a.executor.LoadContainmentGrant(t.Context(), x)
	if err != nil || c.VerifyGrant(a.pub, g) != nil || g.JobID != x.JobID || g.OperationID != x.OperationID {
		t.Fatalf("load exact signed grant: %v", err)
	}
	return x
}

func (a *m6Admission) admit(t *testing.T, x c.Execution) c.Intent {
	t.Helper()
	i, err := ledger.FixtureAdmit(a.executor, t.Context(), x, a.state, ledger.FixtureFacts)
	if err != nil || i.OperationID != x.OperationID || i.Execution != x || i.AdmissionEpoch < 1 || i.SourceDeadline.IsZero() {
		t.Fatalf("admit job %s: epoch=%d deadline=%v err=%v", x.JobID, i.AdmissionEpoch, i.SourceDeadline, err)
	}
	return i
}

func m6Denied(t *testing.T, i c.Intent, err error) {
	t.Helper()
	if !errors.Is(err, reach.ErrContainmentDenied) || !reflect.DeepEqual(i, c.Intent{}) {
		t.Fatalf("wanted denial and zero permit, got operation %q and %v", i.OperationID, err)
	}
}

func (a *m6Admission) effects(t *testing.T, want int) {
	t.Helper()
	if n := count(t, a.db, "SELECT count(*) FROM containment_admissions"); n != want {
		t.Fatalf("got %d debits, want %d", n, want)
	}
	if n := count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE status IN ('admitted','done')"); n != want {
		t.Fatalf("got %d dispatched jobs, want %d", n, want)
	}
	if n := count(t, a.db, "SELECT count(*) FROM audit_log WHERE action='containment.admitted'"); n != want {
		t.Fatalf("got %d admission receipts, want %d", n, want)
	}
}

func (a *m6Admission) stop(p m6Human, generation int64, phase c.StopPhase, proposal string) (c.StopState, error) {
	return a.roles.API.SetContainmentStop(p.Context, p.Actor, c.StopDecision{ExpectedGeneration: generation, Phase: phase, ProposalID: proposal})
}

func TestM6AdmissionStopFencesLateWork(t *testing.T) {
	a := m6AdmissionNew(t)
	a.approve(t)
	x := a.claim(t)
	i := a.admit(t, x)
	a.effects(t, 0)
	if _, err := a.stop(a.requester, 1, c.Stop, ""); err == nil {
		t.Fatal("undesignated stop")
	}
	if _, err := a.roles.API.SetContainmentStop(a.first.Context, a.admin.Actor, c.StopDecision{ExpectedGeneration: 1, Phase: c.Stop}); err == nil {
		t.Fatal("stop accepted another operator's session")
	}
	s, err := a.stop(a.admin, 1, "stop", "")
	if err != nil || !s.Active || s.Generation != 2 {
		t.Fatalf("stop: %+v %v", s, err)
	}
	if count(t, a.db, `SELECT count(*) FROM containment_jobs j JOIN containment_grants g USING(job_id)
		JOIN containment_requests q ON q.id=g.request_id JOIN containment_control k ON k.tenant_id=j.tenant_id
		WHERE j.job_id=$1 AND j.status='cancelled' AND q.status='cancelled' AND k.generation=$2`, x.JobID, x.StopGeneration+1) != 1 ||
		count(t, a.db, "SELECT count(*) FROM containment_stop_state WHERE active AND generation=2") != 1 {
		t.Fatal("stop did not immediately cancel queued work and advance both generations")
	}
	late, err := ledger.FixtureRedeem(a.executor, t.Context(), i, a.state, ledger.FixtureFacts)
	m6Denied(t, late, err)
	a.effects(t, 0)
	if _, err = a.stop(a.first, 2, "propose_rearm", ""); err == nil {
		t.Fatal("rearm without review")
	}
	mustExec(t, a.db, `INSERT INTO containment_reviews(generation,protection_current,uncertain_reviewed,expires_at)
		VALUES(2,true,true,clock_timestamp()+interval '1 minute')`)
	if _, err = a.stop(a.requester, 2, "propose_rearm", ""); err == nil {
		t.Fatal("undesignated rearm")
	}
	p, err := a.stop(a.first, 2, "propose_rearm", "")
	if err != nil || !p.Active || p.ProposalID == "" {
		t.Fatalf("proposal: %+v %v", p, err)
	}
	for _, op := range []m6Human{a.first, a.second} {
		if _, err = a.stop(op, 2, "rearm", p.ProposalID); err == nil {
			t.Fatal("rearmed with one operator or without owner")
		}
	}
	if _, err = a.stop(a.admin, 2, "rearm", ledger.NewID()); err == nil {
		t.Fatal("unrelated rearm proposal")
	}
	r, err := a.stop(a.admin, 2, "rearm", p.ProposalID)
	if err != nil || r.Active || r.Generation != 3 {
		t.Fatalf("rearm: %+v %v", r, err)
	}
	if _, err = a.stop(a.admin, 1, "stop", ""); err == nil {
		t.Fatal("accepted stale control generation")
	}
	got, err := ledger.FixtureRedeem(a.executor, t.Context(), i, a.state, ledger.FixtureFacts)
	m6Denied(t, got, err)
	got, err = ledger.FixtureAdmit(a.executor, t.Context(), x, a.state, ledger.FixtureFacts)
	m6Denied(t, got, err)
	if _, ok, err := a.executor.ClaimContainment(t.Context(), "late-worker"); err != nil || ok {
		t.Fatalf("old work returned after rearm: %v %v", ok, err)
	}
	a.effects(t, 0)
}

func TestM6AdmissionRearmRequiresReconciliation(t *testing.T) {
	a := m6AdmissionNew(t).target(t, true, c.Apply, false, "")
	a.approve(t)
	x := a.claim(t)
	a.admit(t, x)
	a.effects(t, 1)
	s, err := a.stop(a.admin, 1, c.Stop, "")
	if err != nil || !s.Active || s.Generation != 2 {
		t.Fatalf("stop after admission: %+v %v", s, err)
	}
	mustExec(t, a.db, `INSERT INTO containment_reviews(generation,protection_current,uncertain_reviewed,expires_at)
		VALUES($1,true,true,clock_timestamp()+interval '1 minute')`, s.Generation)
	if _, err := a.stop(a.first, s.Generation, c.ProposeRearm, ""); !errors.Is(err, reach.ErrContainmentDenied) ||
		count(t, a.db, "SELECT count(*) FROM containment_rearms") != 0 ||
		count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE job_id=$1 AND status='admitted'", x.JobID) != 1 {
		t.Fatal("a positive review bypassed reconciliation of admitted work")
	}
	// Stand in for the independent reconciler in this disposable database.
	mustExec(t, a.db, "UPDATE containment_jobs SET status='done' WHERE job_id=$1 AND status='admitted'", x.JobID)
	p, err := a.stop(a.first, s.Generation, c.ProposeRearm, "")
	if err != nil || !p.Active || p.ProposalID == "" {
		t.Fatalf("proposal after reconciliation: %+v %v", p, err)
	}
	r, err := a.stop(a.admin, s.Generation, c.Rearm, p.ProposalID)
	if err != nil || r.Active || r.Generation != 3 {
		t.Fatalf("rearm after reconciliation: %+v %v", r, err)
	}
	a.effects(t, 1)
}

func TestM6AdmissionRateAndBlastRadius(t *testing.T) {
	a := m6AdmissionNew(t)
	a.approve(t)
	x := a.claim(t)
	i := a.admit(t, x)
	a.effects(t, 0)
	dup, err := ledger.FixtureAdmit(a.executor, t.Context(), x, a.state, ledger.FixtureFacts)
	m6Denied(t, dup, err)
	for _, change := range []func(*c.Intent){
		func(j *c.Intent) { j.AdmissionEpoch++ },
		func(j *c.Intent) { j.TargetDigest[0]++ },
		func(j *c.Intent) { j.EffectDigest[0]++ },
		func(j *c.Intent) { j.Execution.LeaseGeneration++ },
		func(j *c.Intent) { j.SourceDeadline = j.SourceDeadline.Add(time.Second) },
	} {
		j := i
		change(&j)
		got, err := ledger.FixtureRedeem(a.executor, t.Context(), j, a.state, ledger.FixtureFacts)
		m6Denied(t, got, err)
		a.effects(t, 0)
	}
	got, err := ledger.FixtureRedeem(a.executor, t.Context(), i, a.state, ledger.FixtureFacts)
	if err != nil || got.OperationID != x.OperationID {
		t.Fatalf("redemption: %v", err)
	}
	got, err = ledger.FixtureRedeem(a.executor, t.Context(), i, a.state, ledger.FixtureFacts)
	m6Denied(t, got, err)
	a.effects(t, 1)
}

func TestM6AdmissionRefusesChangedTarget(t *testing.T) {
	for _, phase := range []string{"direct", "admit", "redeem"} {
		t.Run(phase, func(t *testing.T) {
			a := m6AdmissionNew(t).target(t, phase == "direct", c.Apply, false, "")
			a.approve(t)
			x := a.claim(t)
			replaced := a.state
			if phase == "direct" {
				replaced.Identity.Directory.SID = "S-1-5-21-111111111-222222222-333333333-1002"
			} else {
				replaced.Identity.Endpoint.EnrolmentGeneration++
			}
			var got c.Intent
			var err error
			if phase == "redeem" {
				got, err = ledger.FixtureRedeem(a.executor, t.Context(), a.admit(t, x), replaced, ledger.FixtureFacts)
			} else {
				got, err = ledger.FixtureAdmit(a.executor, t.Context(), x, replaced, ledger.FixtureFacts)
			}
			m6Denied(t, got, err)
			// Returning the original observation cannot revive a stale decision.
			got, err = ledger.FixtureAdmit(a.executor, t.Context(), x, a.state, ledger.FixtureFacts)
			m6Denied(t, got, err)
			if count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE status='cancelled'") != 1 {
				t.Fatal("changed target did not require fresh approval")
			}
			a.effects(t, 0)
		})
	}
}

// Add a distinct inventory receipt to the decision fixture. All targets use
// the same tenant and signing key, even when the cases are different.
func (a *m6Admission) target(t *testing.T, direct bool, direction c.Direction, otherCase bool, id string) *m6Admission {
	t.Helper()
	f := *a.m6Fixture
	if otherCase {
		x, err := a.db.CreateCase(t.Context(), a.admin.OperatorID, "example-admin", "Another fixture case")
		if err != nil {
			t.Fatal(err)
		}
		f.caseID, f.scope.CaseID, f.protection.CaseID = x.ID, x.ID, x.ID
		mustExec(t, f.db, "INSERT INTO reach_cases VALUES ($1,'example-tenant',1)", x.ID)
		mustExec(t, f.db, `INSERT INTO containment_members(case_id,operator_id,human_id,named_human,administrator,expires_at)
			SELECT $1,operator_id,human_id,named_human,administrator,expires_at FROM containment_members WHERE case_id=$2`, x.ID, a.caseID)
	}
	if id == "" {
		id = ledger.NewID()
	}
	f.in.Target.ID, f.state.Identity.Endpoint.AssetID = id, id
	f.in.Definition.Direction = direction
	if direct {
		f.in.Definition.Kind, f.in.Definition.Platform, f.in.Target.Kind = c.DisableAccount, c.ADDS, c.Directory
		f.state.Identity.Kind, f.state.Identity.Endpoint = c.Directory, c.EndpointIdentity{}
		f.state.Identity.Directory = c.DirectoryIdentity{ObjectID: id, ScopeID: "example-scope",
			DomainGUID: "22222222-2222-4222-8222-222222222222", SID: "S-1-5-21-111111111-222222222-333333333-1001"}
		// The canonical preview normalizes an unused empty list to null.
		f.state.ExceptionIDs = []string{}
		f.state.ReplicaIDs, f.state.RelyingServiceIDs = []string{"example-replica"}, []string{"example-service"}
		f.protection.Class, f.protection.HostClass = "ordinary_user", ""
	}
	if direction == c.Recover {
		f.in.Reason, f.in.ParentOperationID = c.OwnerClearance, ledger.NewID()
	}
	d, ok := c.Lookup(f.in.Definition)
	if !ok {
		t.Fatal("missing fixture profile")
	}
	f.scope.Definition, f.scope.Target = d.Ref, f.in.Target
	f.reg.Definition, f.reg.Target, f.reg.ReceiptID = d.Ref, f.in.Target, ledger.NewID()
	f.right.Definition, f.right.TargetID, f.right.Class = d.Ref, id, f.protection.Class
	f.protection.Target, f.protection.Identity = f.in.Target, f.state.Identity
	f.state.Target, f.state.Control = f.in.Target, d.Before
	f.state.ProtectionDigest, _ = f.protection.Digest()
	receipt := c.QualificationReceipt{Definition: d.Ref, Profile: d.QualificationProfile, Digest: [32]byte{5}}
	mustExec(t, f.db, `INSERT INTO containment_inventory(id,case_id,scope,observed,protection,receipt,observer)
		VALUES($1,$2,$3,$4,$5,$6,'example-observer')`, f.reg.ReceiptID, f.caseID, f.scope, f.state, f.protection, receipt)
	return &m6Admission{&f, a.executor}
}

func TestM6AdmissionRollingLimits(t *testing.T) {
	a := m6AdmissionNew(t)
	// The owner simulates independent reconciliation between attempts. Each
	// attempt still requires an actual signed approval and a fresh lease.
	dispatch := func(f *m6Admission, allow bool) {
		t.Helper()
		f.approve(t)
		x := f.claim(t)
		before := count(t, f.db, "SELECT count(*) FROM containment_admissions")
		i, err := ledger.FixtureAdmit(f.executor, t.Context(), x, f.state, ledger.FixtureFacts)
		if !allow {
			m6Denied(t, i, err)
			f.effects(t, before)
			if count(t, f.db, `SELECT count(*) FROM containment_jobs j JOIN containment_grants g USING(job_id)
				JOIN containment_requests q ON q.id=g.request_id JOIN audit_log l ON l.object_id=j.job_id::text
				WHERE j.job_id=$1 AND j.status='cancelled' AND q.status='cancelled'
				AND l.object_type='containment_job' AND l.action='containment.budget_denied'`, x.JobID) != 1 {
				t.Fatal("budget denial did not retire the request and job with one receipt")
			}
			return
		}
		if err != nil || i.OperationID != x.OperationID || i.SourceDeadline.IsZero() {
			t.Fatalf("direct dispatch %d: %v", before+1, err)
		}
		f.effects(t, before+1)
		mustExec(t, f.db, "UPDATE containment_jobs SET status='done' WHERE job_id=$1", x.JobID)
	}
	first := a.target(t, true, c.Apply, false, "")
	dispatch(first, true)
	dispatch(a.target(t, true, c.Apply, true, first.in.Target.ID), false) // same direction, another case
	dispatch(a.target(t, true, c.Apply, false, ""), true)
	dispatch(a.target(t, true, c.Apply, false, ""), false) // third apply in the case
	for range 3 {
		dispatch(a.target(t, true, c.Apply, true, ""), true)
	}
	dispatch(a.target(t, true, c.Apply, true, ""), false) // sixth apply in the tenant
	dispatch(a.target(t, true, c.Recover, false, first.in.Target.ID), true)
	dispatch(a.target(t, true, c.Recover, false, ""), false) // second recovery in the case
	dispatch(a.target(t, true, c.Recover, true, ""), true)
	dispatch(a.target(t, true, c.Recover, true, ""), false) // third recovery in the tenant
	a.effects(t, 7)
	mustExec(t, a.db, "ALTER TABLE containment_admissions DISABLE TRIGGER containment_admissions_immutable")
	mustExec(t, a.db, "UPDATE containment_admissions SET admitted_at=clock_timestamp()-interval '15 minutes'")
	mustExec(t, a.db, "ALTER TABLE containment_admissions ENABLE TRIGGER containment_admissions_immutable")
	dispatch(a.target(t, true, c.Apply, true, first.in.Target.ID), true)
	dispatch(a.target(t, true, c.Recover, false, ""), true)
	a.effects(t, 9)
}

// Simulate restored/legacy queue data which missed proactive withdrawal.
// Keep the request approved and the lease current so each final guard has
// to check the actual authority fact, independent of the Task 3 triggers.
func (a *m6Admission) changeFact(t *testing.T, fact, right string) {
	t.Helper()
	a.changeJobFact(t, fact, right, "queued")
}

func (a *m6Admission) changeJobFact(t *testing.T, fact, right, status string) {
	t.Helper()
	withoutTrigger := func(table, trigger, query string, args ...any) {
		t.Helper()
		mustExec(t, a.db, "ALTER TABLE "+table+" DISABLE TRIGGER "+trigger)
		mustExec(t, a.db, query, args...)
		mustExec(t, a.db, "ALTER TABLE "+table+" ENABLE TRIGGER "+trigger)
	}
	switch fact {
	case "disarmed":
		withoutTrigger("containment_control", "containment_stopped", "UPDATE containment_control SET armed=false")
	case "generation":
		withoutTrigger("containment_control", "containment_stopped", "UPDATE containment_control SET generation=generation+1")
	case "incarnation":
		mustExec(t, a.db, "UPDATE containment_control SET incarnation='other-database'")
	case "disabled-approver":
		withoutTrigger("operators", "containment_operator_disabled", "UPDATE operators SET disabled_at=clock_timestamp() WHERE id=$1", a.first.OperatorID)
	case "closed-case":
		withoutTrigger("cases", "containment_case_closed", "UPDATE cases SET status='closed' WHERE id=$1", a.caseID)
	case "signature":
		var g c.Grant
		if err := a.db.QueryRow(t.Context(), "SELECT binding FROM containment_grants").Scan(&g); err != nil || c.VerifyGrant(a.pub, g) != nil {
			t.Fatalf("invalid signature fixture: %v", err)
		}
		g.SignedBinding[0] ^= 1
		withoutTrigger("containment_grants", "containment_grants_immutable", "UPDATE containment_grants SET binding=$1", g)
		// Keep the SQL digest consistent so only signature verification can
		// distinguish this corrupted binding from the approved one.
		withoutTrigger("containment_decisions", "containment_decisions_immutable", `UPDATE containment_decisions d
			SET authority=jsonb_set(d.authority,'{GrantDigest}',to_jsonb(encode(sha256(convert_to(g.binding::text,'UTF8')),'hex')))
			FROM containment_grants g WHERE g.request_id=d.request_id AND d.kind='approve'`)
	case "key":
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, a.db, "UPDATE containment_control SET verification_key=$1", []byte(pub))
	case "protection":
		mustExec(t, a.db, "UPDATE containment_inventory SET protection=jsonb_set(protection,'{ServiceIdentity}','2') WHERE id=$1", a.reg.ReceiptID)
	case "disconnected":
		mustExec(t, a.db, "UPDATE containment_inventory SET scope=jsonb_set(scope,'{Connected}','false') WHERE id=$1", a.reg.ReceiptID)
	case "expired-invitation":
		mustExec(t, a.db, "UPDATE containment_jobs SET invite_until=clock_timestamp()")
	case "audit":
		mustExec(t, a.db, "ALTER TABLE audit_log ADD CONSTRAINT fixture_no_new_audit CHECK(false) NOT VALID")
	case "database":
		a.executor.Close()
	default:
		operator := map[string]string{"request": a.requester.OperatorID, "approve": a.first.OperatorID, "clear": a.second.OperatorID}[right]
		if count(t, a.db, "SELECT count(*) FROM containment_delegations WHERE operator_id=$1 AND permission=$2", operator, right) != 1 {
			t.Fatal("wrong delegation fixture")
		}
		if fact == "missing" {
			withoutTrigger("containment_delegations", "containment_delegation_removed",
				"DELETE FROM containment_delegations WHERE operator_id=$1 AND permission=$2", operator, right)
			break
		}
		change := map[string]string{
			"changed":   "revision=revision+1",
			"expired":   "expires_at=clock_timestamp()",
			"shortened": "expires_at=clock_timestamp()+interval '30 seconds'",
			"revoked":   "expires_at=clock_timestamp(),revision=revision+1",
		}[fact]
		withoutTrigger("containment_delegations", "containment_delegation_changed",
			"UPDATE containment_delegations SET "+change+" WHERE operator_id=$1 AND permission=$2", operator, right)
	}
	if count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE status=$1", status) != 1 ||
		count(t, a.db, "SELECT count(*) FROM containment_requests WHERE status='approved'") != 1 {
		t.Fatal("fixture cancelled early, final admission was not exercised")
	}
}

func TestM6AdmissionFinalAuthority(t *testing.T) {
	for _, phase := range []string{"direct", "deferred"} {
		check := func(fact, right string) {
			t.Run(phase+"/"+fact+"/"+right, func(t *testing.T) {
				a := m6AdmissionNew(t).target(t, phase == "direct", c.Recover, false, "")
				a.approve(t)
				x := a.claim(t)
				var invitation c.Intent
				if phase == "deferred" {
					invitation = a.admit(t, x)
				}
				if fact != "current" {
					a.changeFact(t, fact, right)
				}
				if fact == "expired-invitation" {
					if err := a.db.QueryRow(t.Context(), "SELECT invite_until FROM containment_jobs WHERE job_id=$1", x.JobID).Scan(&invitation.SourceDeadline); err != nil {
						t.Fatal(err)
					}
					invitation.SourceDeadline = invitation.SourceDeadline.UTC()
				}
				var got c.Intent
				var err error
				if phase == "direct" {
					got, err = ledger.FixtureAdmit(a.executor, t.Context(), x, a.state, ledger.FixtureFacts)
				} else {
					got, err = ledger.FixtureRedeem(a.executor, t.Context(), invitation, a.state, ledger.FixtureFacts)
				}
				if fact == "current" {
					if err != nil || got.OperationID != x.OperationID {
						t.Fatalf("control with all recovery facts current: %v", err)
					}
					a.effects(t, 1)
					return
				}
				m6Denied(t, got, err)
				a.effects(t, 0)
				if fact == "expired-invitation" && count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE status='queued' AND worker_id IS NULL AND invite_until IS NULL") != 1 {
					t.Fatal("expired invitation retained the tenant lease")
				}
			})
		}
		for _, fact := range []string{"current", "disarmed", "generation", "incarnation", "disabled-approver", "closed-case",
			"signature", "key", "protection", "disconnected", "audit", "database"} {
			check(fact, "")
		}
		for _, right := range []string{"request", "approve", "clear"} {
			for _, fact := range []string{"changed", "revoked", "shortened", "expired", "missing"} {
				check(fact, right)
			}
		}
		if phase == "deferred" {
			check("expired-invitation", "")
		}
	}
}

func TestM6AdmissionRoleBoundaries(t *testing.T) {
	a := m6AdmissionNew(t)
	a.approve(t)
	observer := m6Login(t, a.m6Fixture, ledger.RoleContainmentObserver)
	for _, db := range []*ledger.DB{observer, a.roles.API, a.roles.Agents, a.roles.Collector, a.roles.Detect} {
		if x, ok, err := db.ClaimContainment(t.Context(), "fixture-worker"); err == nil || ok || x != (c.Execution{}) {
			t.Fatal("non-executor could claim")
		}
	}
	for _, db := range []*ledger.DB{observer, a.executor, a.roles.Agents, a.roles.Collector, a.roles.Detect} {
		if _, err := db.SetContainmentStop(a.admin.Context, a.admin.Actor, c.StopDecision{Phase: "stop", ExpectedGeneration: 1}); err == nil {
			t.Fatal("non-API role changed the stop")
		}
	}
	for _, db := range []*ledger.DB{a.executor, observer} {
		if count(t, db, `SELECT count(*) FROM pg_roles r WHERE rolname=current_user AND rolcanlogin
			AND NOT (rolsuper OR rolcreaterole OR rolcreatedb OR rolreplication OR rolbypassrls)
			AND NOT EXISTS (SELECT FROM pg_auth_members WHERE member=r.oid)`) != 1 ||
			count(t, db, `SELECT count(*) FROM pg_class WHERE relnamespace=current_schema()::regnamespace
				AND relkind IN ('r','p') AND (relowner=current_user::regrole OR has_table_privilege(oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE'))`) != 0 {
			t.Fatal("executor or observer owns tables or has broad access")
		}
	}
	for _, role := range []string{ledger.RoleAPI, ledger.RoleExecutor, ledger.RoleContainmentObserver, ledger.RoleAgents, ledger.RoleCollector, ledger.RoleDetect} {
		if n := count(t, a.db, `SELECT count(*) FROM pg_proc WHERE pronamespace=current_schema()::regnamespace
			AND proname IN ('containment_claim','containment_facts','containment_admit','containment_deny','containment_stop')
			AND has_function_privilege($1::name,oid,'EXECUTE') =
			(CASE WHEN proname='containment_stop' THEN $1::name='fartex_api' ELSE $1::name='fartex_executor' END)`, role); n != 5 {
			t.Fatalf("unexpected admission function grants for %s (%d/5)", role, n)
		}
	}
	x := a.claim(t)
	got, err := a.executor.AdmitContainment(t.Context(), x, a.state)
	m6Denied(t, got, err) // even a registered synthetic profile has no production trust
	x = a.claim(t)
	i := a.admit(t, x)
	got, err = a.executor.RedeemContainment(t.Context(), i, a.state)
	m6Denied(t, got, err)
	a.effects(t, 0)
}

func TestM6AdmissionLeaseFailover(t *testing.T) {
	a := m6AdmissionNew(t)
	a.approve(t)
	old := a.claim(t)
	mustExec(t, a.db, "UPDATE containment_jobs SET lease_until=clock_timestamp() WHERE job_id=$1", old.JobID)
	x, ok, err := a.executor.ClaimContainment(t.Context(), "replacement-worker")
	if err != nil || !ok || x.JobID != old.JobID || x.OperationID != old.OperationID || x.LeaseGeneration <= old.LeaseGeneration {
		t.Fatalf("replacement lease %+v: %v", x, err)
	}
	got, err := ledger.FixtureAdmit(a.executor, t.Context(), old, a.state, ledger.FixtureFacts)
	m6Denied(t, got, err)
	i := a.admit(t, x)
	got, err = ledger.FixtureRedeem(a.executor, t.Context(), i, a.state, ledger.FixtureFacts)
	if err != nil || got.OperationID != old.OperationID {
		t.Fatalf("replacement dispatch: %v", err)
	}
	a.effects(t, 1)
}

func TestM6AdmissionLeaseAndRestore(t *testing.T) {
	for _, phase := range []string{"claimed", "invited", "admitted"} {
		t.Run(phase, func(t *testing.T) {
			a := m6AdmissionNew(t)
			a.approve(t)
			x := a.claim(t)
			for _, change := range []func(*c.Execution){
				func(y *c.Execution) { y.Incarnation = "other" },
				func(y *c.Execution) { y.LeaseGeneration++ },
				func(y *c.Execution) { y.StopGeneration++ },
				func(y *c.Execution) { y.WorkerID = "other" },
				func(y *c.Execution) { y.OperationID = ledger.NewID() },
			} {
				y := x
				change(&y)
				if _, err := a.executor.LoadContainmentGrant(t.Context(), y); err == nil {
					t.Fatalf("invalid lease loaded a grant: %+v", y)
				}
				got, err := ledger.FixtureAdmit(a.executor, t.Context(), y, a.state, ledger.FixtureFacts)
				m6Denied(t, got, err)
			}
			var i c.Intent
			want := 0
			if phase != "claimed" {
				i = a.admit(t, x)
				if phase == "admitted" {
					if _, err := ledger.FixtureRedeem(a.executor, t.Context(), i, a.state, ledger.FixtureFacts); err != nil {
						t.Fatal(err)
					}
					want = 1
				}
			}
			a.preview(t) // pending request in addition to the approved request
			mustExec(t, a.db, `CREATE OR REPLACE FUNCTION credential_broker_incarnation() RETURNS text
				LANGUAGE sql SET search_path=pg_catalog AS $$ SELECT 'fixture-restored'::text $$`)
			mustExec(t, a.db, "SELECT cancel_restored_approvals()")
			if count(t, a.db, "SELECT count(*) FROM containment_stop_state WHERE active AND generation>1") != 1 ||
				count(t, a.db, "SELECT count(*) FROM containment_control WHERE NOT armed AND generation>1") != 1 ||
				count(t, a.db, "SELECT count(*) FROM containment_requests WHERE status='cancelled'") != 2 ||
				count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE status='queued'") != 0 {
				t.Fatal("restore failed to cancel pending/approved work or stop execution")
			}
			got, err := ledger.FixtureAdmit(a.executor, t.Context(), x, a.state, ledger.FixtureFacts)
			m6Denied(t, got, err)
			if phase != "claimed" {
				got, err = ledger.FixtureRedeem(a.executor, t.Context(), i, a.state, ledger.FixtureFacts)
				m6Denied(t, got, err)
			}
			a.effects(t, want)
		})
	}
}

func TestM6AdmissionContendedTenant(t *testing.T) {
	a := m6AdmissionNew(t)
	b := a.target(t, false, c.Apply, true, "")
	a.approve(t)
	b.approve(t)
	type result struct {
		x   c.Execution
		ok  bool
		err error
	}
	start := make(chan struct{})
	done := make(chan result, 8)
	for j := range cap(done) {
		go func() {
			<-start
			x, ok, err := a.executor.ClaimContainment(t.Context(), fmt.Sprintf("worker-%d", j))
			done <- result{x, ok, err}
		}()
	}
	close(start)
	var x c.Execution
	winners := 0
	for range cap(done) {
		r := <-done
		if r.err != nil {
			t.Error(r.err)
		}
		if r.ok {
			x = r.x
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("%d simultaneous leases across cases", winners)
	}
	if count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE job_id=$1 AND target_id=$2", x.JobID, b.state.Target.ID) == 1 {
		a = b
	}
	i := a.admit(t, x)
	a.effects(t, 0)
	redeemed := make(chan bool, 8)
	start = make(chan struct{})
	for range cap(redeemed) {
		go func() {
			<-start
			got, err := ledger.FixtureRedeem(a.executor, t.Context(), i, a.state, ledger.FixtureFacts)
			if err != nil && !reflect.DeepEqual(got, c.Intent{}) {
				t.Error("failed redemption returned authority")
			}
			redeemed <- err == nil && got.OperationID == x.OperationID
		}()
	}
	close(start)
	winners = 0
	for range cap(redeemed) {
		if <-redeemed {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("%d final permits for one invitation", winners)
	}
	if _, ok, err := a.executor.ClaimContainment(t.Context(), "next-worker"); ok || err != nil {
		t.Fatalf("second target while prior outcome unresolved: %v %v", ok, err)
	}
	a.effects(t, 1)
}

// Check PostgreSQL's counter too. An application-level denial may conceal a
// 40P01 raised inside a guarded function, even when the other workers finish.
func TestM6AdmissionDisableRace(t *testing.T) {
	const deadlocks = "SELECT deadlocks FROM pg_stat_database WHERE datname=current_database()"
	parent := ledgertest.Open(t)
	before := count(t, parent, deadlocks)
	for n := range 20 {
		t.Run(fmt.Sprintf("round-%02d", n), func(t *testing.T) {
			a := m6AdmissionNew(t)
			b := a.target(t, false, c.Recover, true, "")
			direct := n%2 == 0
			a = a.target(t, direct, c.Apply, false, "")
			a.approve(t)
			x := a.claim(t)
			var i c.Intent
			if !direct {
				i = a.admit(t, x)
			}
			b.approve(t)
			// Disable locks the operator and a collection case before the
			// containment trigger invalidates its queue.
			mustExec(t, a.db, `INSERT INTO reach_targets(case_id,target_id,profile_id,authority)
				VALUES($1,'fixture','brokered:fixture','{}')`, a.caseID)
			mustExec(t, a.db, `INSERT INTO reach_memberships(case_id,target_id,profile_id,actor_id,revision,can_request,can_approve,operation)
				VALUES($1,'fixture','brokered:fixture',$2,1,false,true,'read')`, a.caseID, a.first.OperatorID)
			ctx, cancel := context.WithTimeout(a.admin.Context, 5*time.Second)
			defer cancel()
			start := make(chan struct{})
			finished := make(chan error, 5)
			go func() {
				<-start
				_, err := a.roles.API.Exec(ctx, "SELECT kit_disable_operator($1,clock_timestamp())", a.first.OperatorID)
				finished <- err
			}()
			go func() {
				<-start
				s, err := a.roles.API.SetContainmentStop(ctx, a.admin.Actor, c.StopDecision{ExpectedGeneration: 1, Phase: "stop"})
				if err == nil && !s.Active {
					err = errors.New("stop returned inactive")
				}
				finished <- err
			}()
			for j := range 2 {
				go func() {
					<-start
					_, ok, err := a.executor.ClaimContainment(ctx, fmt.Sprintf("other-%d", j))
					if ok {
						err = errors.New("another worker claimed the second case")
					}
					finished <- err
				}()
			}
			var dispatched int
			go func() {
				<-start
				var got c.Intent
				var err error
				if direct {
					got, err = ledger.FixtureAdmit(a.executor, ctx, x, a.state, ledger.FixtureFacts)
				} else {
					got, err = ledger.FixtureRedeem(a.executor, ctx, i, a.state, ledger.FixtureFacts)
				}
				if err == nil && got.OperationID == x.OperationID {
					dispatched = 1
				} else if errors.Is(err, reach.ErrContainmentDenied) && reflect.DeepEqual(got, c.Intent{}) {
					err = nil
				} else if err == nil {
					err = errors.New("missing winner identity")
				}
				finished <- err
			}()
			close(start)
			for range cap(finished) {
				if err := <-finished; err != nil {
					t.Errorf("unexpected race failure: %v", err)
				}
			}
			if ctx.Err() != nil || count(t, a.db, "SELECT count(*) FROM containment_stop_state WHERE active") != 1 ||
				count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE status='queued'") != 0 {
				t.Fatal("stop or disable did not finish fencing both cases")
			}
			a.effects(t, dispatched)
			if !direct {
				got, err := ledger.FixtureRedeem(a.executor, t.Context(), i, a.state, ledger.FixtureFacts)
				m6Denied(t, got, err)
				a.effects(t, dispatched)
			}
		})
	}
	if after := count(t, parent, deadlocks); after != before {
		t.Fatalf("PostgreSQL 40P01: deadlocks rose from %d to %d", before, after)
	}
}
