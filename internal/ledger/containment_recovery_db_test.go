package ledger_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/ledger"
)

type recoveryFixture struct {
	*m6Admission
	parent    *observationFixture
	clearance c.Clearance
}

func newRecoveryFixture(t *testing.T) *recoveryFixture {
	t.Helper()
	p := newObservationFixture(t, c.Apply)
	return verifiedRecoveryFixture(t, p)
}

func verifiedRecoveryFixture(t *testing.T, p *observationFixture) *recoveryFixture {
	t.Helper()
	if !p.record(t, p.signed(t, p.evidence(t))).Contained {
		t.Fatal("missing independently verified application")
	}
	p.jobStatus(t, "done")
	return stageRecovery(t, p)
}

func stageRecovery(t *testing.T, p *observationFixture) *recoveryFixture {
	t.Helper()
	a := p.target(t, p.in.Target.Kind == c.Directory, c.Recover, false, p.in.Target.ID)
	a.endpointKey = p.endpointKey
	a.in.ParentOperationID = p.intent.OperationID
	var now time.Time
	if err := a.db.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	a.state.ObservedAt, a.state.StateDigest = now.UTC(), [32]byte{8}
	mustExec(t, a.db, "UPDATE containment_inventory SET observed=$1 WHERE id=$2", a.state, a.reg.ReceiptID)
	a.register(t)
	owner := a.right
	owner.Right, owner.OperatorID = "clear", a.second.OperatorID
	if err := a.db.SetContainmentDelegation(a.admin.Context, a.caseID, a.admin.Actor, owner); err != nil {
		t.Fatal(err)
	}
	parent := c.ParentOperation{TenantID: a.scope.TenantID, CaseID: a.caseID, OperationID: p.intent.OperationID,
		Definition: p.in.Definition, Target: p.state.Target, Identity: p.state.Identity, EffectDigest: p.intent.EffectDigest, Applied: true}
	d, _ := c.Lookup(a.in.Definition)
	clearance := c.Clearance{RecoveryClearance: c.RecoveryClearance{OwnerID: owner.OperatorID, ParentOperationID: parent.OperationID,
		ParentIdentity: parent.Identity, ParentEffectDigest: parent.EffectDigest, IssuedAt: now.UTC(), ExpiresAt: a.scope.IdentityExpiresAt},
		OwnerReceiptID: ledger.NewID(), OwnerRole: "directory", RecoveryProfile: d.QualificationProfile,
		Owned: true, RemoteFenced: true, NoExternalHold: true, Remediated: true, Unchanged: true, CleanupDigest: a.state.StateDigest}
	if a.state.Target.Kind == c.Endpoint {
		clearance.OwnerRole = "asset"
	} else if a.in.Definition.Kind == c.RevokeSessions {
		clearance.OwnerRole = "identity"
	}
	mustExec(t, a.db, "INSERT INTO containment_parents VALUES($1,$2,$3)", a.caseID, parent.OperationID, parent)
	mustExec(t, a.db, "INSERT INTO containment_clearances(case_id,operation_id,clearance,session_id) SELECT $1,$2,$3,id FROM sessions WHERE operator_id=$4",
		a.caseID, parent.OperationID, clearance.RecoveryClearance, owner.OperatorID)
	mustExec(t, a.db, "INSERT INTO containment_recovery_receipts(id,case_id,operation_id,receipt) VALUES($1,$2,$3,$4)",
		clearance.OwnerReceiptID, a.caseID, parent.OperationID, clearance)
	mustExec(t, a.db, "UPDATE containment_clearances SET recovery_receipt_id=$1 WHERE operation_id=$2", clearance.OwnerReceiptID, parent.OperationID)
	mustExec(t, a.db, "INSERT INTO containment_admission_profiles(receipt) SELECT DISTINCT receipt FROM containment_inventory ON CONFLICT DO NOTHING")
	return &recoveryFixture{a, p, clearance}
}

func (f *recoveryFixture) request() (c.View, error) {
	q := f.requester
	return f.db.RequestContainmentRecovery(q.Context, f.caseID, f.in.ParentOperationID, q.Actor, f.clearance.OwnerReceiptID)
}

func (f *recoveryFixture) preview(t *testing.T) c.DecisionInput {
	t.Helper()
	v, err := f.request()
	if err != nil {
		t.Fatal(err)
	}
	return f.refresh(t, v.Preview.Input.RequestID)
}

func (f *recoveryFixture) approve(t *testing.T) {
	t.Helper()
	if err := f.decide(f.first, f.preview(t), f.sign); err != nil {
		t.Fatal(err)
	}
}

func (f *recoveryFixture) replaceReceipt(t *testing.T) {
	t.Helper()
	f.clearance.OwnerReceiptID = ledger.NewID()
	mustExec(t, f.db, "INSERT INTO containment_recovery_receipts(id,case_id,operation_id,receipt) VALUES($1,$2,$3,$4)",
		f.clearance.OwnerReceiptID, f.caseID, f.in.ParentOperationID, f.clearance)
	mustExec(t, f.db, "UPDATE containment_clearances SET clearance=$1,session_id=(SELECT id FROM sessions WHERE operator_id=$2),recovery_receipt_id=$3 WHERE operation_id=$4",
		f.clearance.RecoveryClearance, f.clearance.OwnerID, f.clearance.OwnerReceiptID, f.in.ParentOperationID)
}

func TestM6RecoveryMissingParent(t *testing.T) {
	f := m6New(t)
	q := f.requester
	if _, err := f.db.RequestContainmentRecovery(q.Context, f.caseID, "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff", q.Actor, ledger.NewID()); err == nil {
		t.Fatal("recovery accepted an unverified parent without a dispatch or release proof")
	}
	f.rows(t, 0, 0, 0)
}

func TestM6RecoveryHasOwnApproval(t *testing.T) {
	f := newRecoveryFixture(t)
	q := f.requester
	if _, err := f.db.ProposeContainment(q.Context, f.caseID, q.Actor, f.in); err == nil {
		t.Fatal("ordinary proposal bypassed recovery clearance")
	}
	v, err := f.request()
	if err != nil || v.State != "proposed" || v.Preview.Input.RequestID == "" || v.Verdict.VerifiedRecovery {
		t.Fatalf("expected a new unapproved request, got %q, %v", v.State, err)
	}
	f.rows(t, 1, 1, 1)
	old := f.refresh(t, v.Preview.Input.RequestID)
	in := f.refresh(t, old.RequestID)
	if f.decide(f.first, old, f.sign) == nil || f.decide(q, in, f.sign) == nil || f.decide(f.second, in, f.sign) == nil {
		t.Fatal("stale preview, self-approval or clearance owner authorized recovery")
	}
	parent := f.parent.intent.Grant
	if f.decide(f.first, in, func(context.Context, c.Grant) ([]byte, error) { return parent.SignedBinding, nil }) == nil {
		t.Fatal("application approval reused for recovery")
	}
	f.rows(t, 1, 1, 1)
	if err := f.decide(f.first, in, f.sign); err != nil {
		t.Fatal(err)
	}
	f.rows(t, 2, 2, 2)
	i := f.admit(t, f.claim(t))
	p := i.Grant.Preview.Input
	if p.Proposal.ParentOperationID != parent.OperationID || p.Proposal.Definition != f.in.Definition ||
		p.Clearance != f.clearance.RecoveryClearance || i.OperationID == parent.OperationID || i.Grant.JobID == parent.JobID {
		t.Fatal("recovery failed to bind its own approval to the original effect")
	}
}

func (f *recoveryFixture) denied(t *testing.T) {
	t.Helper()
	if v, err := f.request(); err == nil || v.Preview.Input.RequestID != "" {
		t.Fatalf("accepted unauthorized recovery: %q, %v", v.State, err)
	}
	if count(t, f.db, "SELECT count(*) FROM containment_requests WHERE recovery_receipt_id IS NOT NULL") != 0 {
		t.Fatal("denial left a recovery reservation")
	}
	f.rows(t, 1, 1, 1)
}

func TestM6RecoveryRequiresCurrentClearance(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*c.Clearance)
	}{
		{"outside ownership", func(r *c.Clearance) { r.Owned = false }},
		{"open remote intent", func(r *c.Clearance) { r.RemoteFenced = false }},
		{"conflicting administrator change", func(r *c.Clearance) { r.Unchanged = false }},
		{"external hold", func(r *c.Clearance) { r.NoExternalHold = false }},
		{"unremediated", func(r *c.Clearance) { r.Remediated = false }},
		{"wrong owner", func(r *c.Clearance) { r.OwnerRole = "asset" }},
		{"wrong profile", func(r *c.Clearance) { r.RecoveryProfile = "unapproved" }},
		{"expired", func(r *c.Clearance) { r.ExpiresAt = r.IssuedAt }},
		{"wrong cleanup digest", func(r *c.Clearance) { r.CleanupDigest[0]++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			tc.change(&f.clearance)
			f.replaceReceipt(t)
			f.denied(t)
		})
	}
	t.Run("missing", func(t *testing.T) {
		f := newRecoveryFixture(t)
		f.clearance.OwnerReceiptID = ledger.NewID()
		f.denied(t)
	})
	t.Run("missing owner session", func(t *testing.T) {
		f := newRecoveryFixture(t)
		mustExec(t, f.db, "DELETE FROM containment_clearances")
		f.denied(t)
	})
	t.Run("changed asset", func(t *testing.T) {
		f := newRecoveryFixture(t)
		f.state.Identity.Directory.SID = "S-1-5-21-111111111-222222222-333333333-1002"
		mustExec(t, f.db, "UPDATE containment_inventory SET observed=$1 WHERE id=$2", f.state, f.reg.ReceiptID)
		f.denied(t)
	})
}

func TestM6RecoveryParentBinding(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*c.ParentOperation)
	}{
		{"tenant", func(p *c.ParentOperation) { p.TenantID = "other-tenant" }},
		{"case", func(p *c.ParentOperation) { p.CaseID = ledger.NewID() }},
		{"operation", func(p *c.ParentOperation) { p.OperationID = ledger.NewID() }},
		{"target", func(p *c.ParentOperation) { p.Target.ID = ledger.NewID() }},
		{"revision", func(p *c.ParentOperation) { p.Target.Revision++ }},
		{"definition", func(p *c.ParentOperation) { p.Definition.Version++ }},
		{"direction", func(p *c.ParentOperation) { p.Definition.Direction = c.Recover }},
		{"unapplied", func(p *c.ParentOperation) { p.Applied = false }},
		{"effect", func(p *c.ParentOperation) { p.EffectDigest[0]++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			var p c.ParentOperation
			if err := f.db.QueryRow(t.Context(), "SELECT applied_effect FROM containment_parents").Scan(&p); err != nil {
				t.Fatal(err)
			}
			tc.change(&p)
			mustExec(t, f.db, "UPDATE containment_parents SET applied_effect=$1", p)
			f.denied(t)
		})
	}
	t.Run("different case route", func(t *testing.T) {
		f := newRecoveryFixture(t)
		f.caseID = f.target(t, true, c.Apply, true, "").caseID
		f.denied(t)
	})
	t.Run("undispatched or unobserved", func(t *testing.T) {
		p := newDispatchFixture(t)
		f := stageRecovery(t, p.observationFixture)
		f.denied(t)
		if err := p.begin(t); err != nil {
			t.Fatal(err)
		}
		f.denied(t)
	})
	t.Run("failed parent", func(t *testing.T) {
		p := newObservationFixture(t, c.Apply)
		o := p.evidence(t)
		o.Effects[0].Result = c.CheckFail
		p.record(t, p.signed(t, o))
		p.jobStatus(t, "failed")
		stageRecovery(t, p).denied(t)
	})
}

func TestM6RecoveryConcurrentRequests(t *testing.T) {
	f := newRecoveryFixture(t)
	start, done := make(chan struct{}), make(chan error, 2)
	for range cap(done) {
		go func() {
			<-start
			_, err := f.request()
			done <- err
		}()
	}
	close(start)
	if a, b := <-done, <-done; (a == nil) == (b == nil) {
		t.Fatalf("want one winner: %v, %v", a, b)
	}
	if count(t, f.db, "SELECT count(*) FROM containment_requests WHERE recovery_receipt_id IS NOT NULL") != 1 {
		t.Fatal("wrong number of pending recovery requests")
	}
	// Exercise the database uniqueness barrier independently of Go serialization.
	_, err := f.db.Exec(t.Context(), `INSERT INTO containment_requests
		(id,case_id,proposal,requester_id,session_id,status,recovery_receipt_id,recovery_observation_id)
		SELECT gen_random_uuid(),case_id,proposal,requester_id,session_id,status,recovery_receipt_id,recovery_observation_id
		FROM containment_requests WHERE recovery_receipt_id IS NOT NULL`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "containment_one_recovery" {
		t.Fatalf("missing unique recovery reservation: %v", err)
	}
	f.rows(t, 1, 1, 1)
}

func TestM6RecoverySurvivesOriginalExpiry(t *testing.T) {
	a := m6AdmissionNew(t).target(t, true, c.Apply, false, "")
	fresh := a.scope.CredentialExpiresAt
	var deadline time.Time
	if err := a.db.QueryRow(t.Context(), "SELECT clock_timestamp()+interval '2 seconds'").Scan(&deadline); err != nil {
		t.Fatal(err)
	}
	a.scope.CredentialExpiresAt = deadline.UTC()
	mustExec(t, a.db, "UPDATE containment_inventory SET scope=$1 WHERE id=$2", a.scope, a.reg.ReceiptID)
	p := startApplication(t, a)
	// Only the new registration has current authority. Let the signed original
	// expire on database time without altering the original binding or evidence.
	p.scope.CredentialExpiresAt = fresh
	f := verifiedRecoveryFixture(t, p)
	f.approve(t)
	mustExec(t, f.db, "SELECT pg_sleep(greatest(0,extract(epoch FROM $1::timestamptz-clock_timestamp())))", p.intent.Grant.ExpiresAt)
	if count(t, f.db, "SELECT count(*) FROM containment_grants WHERE expires_at<=clock_timestamp() AND operation_id=$1", p.intent.OperationID) != 1 {
		t.Fatal("original grant did not expire")
	}
	i := f.admit(t, f.claim(t))
	if i.Grant.ExpiresAt != fresh || i.Grant.Preview.Input.Proposal.ParentOperationID != p.intent.OperationID {
		t.Fatal("recovery lifetime inherited from expired application")
	}
	startObservation(t, f.m6Admission, i, p)
}

func TestM6RecoveryRequiresIndependentOutcome(t *testing.T) {
	for _, expected := range []string{"recovered", "recovery_failed"} {
		t.Run(expected, func(t *testing.T) {
			f := newObservationFixture(t, c.Recover)
			if v, err := f.view(); !errors.Is(err, ledger.ErrNoContainmentObservation) || v.VerifiedRecovery {
				t.Fatalf("unobserved recovery: %q, %v", v.State, err)
			}
			o := f.evidence(t)
			success := expected == "recovered"
			if !success {
				o.Effects[0].Result = c.CheckFail
			}
			v := f.record(t, f.signed(t, o))
			if string(v.State) != expected || v.VerifiedRecovery != success || v.Contained {
				t.Fatalf("unexpected recovery assessment: %+v", v)
			}
			if success {
				f.jobStatus(t, "done")
			} else {
				f.jobStatus(t, "failed")
			}
		})
	}
}

func TestM6RecoveryCurrentReceipt(t *testing.T) {
	checkRecoveryDrift(t, func(t *testing.T, f *recoveryFixture) {
		// The base owner, timestamp and original effect are unchanged.
		// Only the new receipt discloses the administrator's hold.
		original := f.clearance
		f.clearance.NoExternalHold = false
		f.replaceReceipt(t)
		f.clearance = original
	})
}

func TestM6RecoveryDispatchGuard(t *testing.T) {
	checkRecoveryDrift(t, func(t *testing.T, f *recoveryFixture) {
		p := f.parent
		o := p.evidence(t)
		o.Controls[0].Result = c.CheckUnknown
		if v := p.record(t, p.signed(t, o)); v.Contained {
			t.Fatal("inconclusive newer evidence still claims containment")
		}
	})
}

func TestM6RecoveryNewPositiveObservation(t *testing.T) {
	// Even another passing report with the same effect is a new review.
	for _, phase := range []string{"admission", "dispatch"} {
		t.Run(phase, func(t *testing.T) {
			f := newRecoveryFixture(t)
			f.approve(t)
			x := f.claim(t)
			var i c.Intent
			if phase == "dispatch" {
				i = f.admit(t, x)
			}
			p := f.parent
			if !p.record(t, p.signed(t, p.evidence(t))).Contained {
				t.Fatal("expected a positive superseding report")
			}
			if phase == "admission" {
				result, err := ledger.FixtureAdmit(f.executor, t.Context(), x, f.state, ledger.FixtureFacts)
				m6Denied(t, result, err)
				f.effects(t, 1)
				return
			}
			broker := m6Login(t, f.m6Fixture, ledger.RoleContainmentBroker)
			if err := ledger.FixtureBeginDispatch(broker, t.Context(), i, dispatchBinding(i), ledger.FixtureFacts); err == nil {
				t.Fatal("dispatch accepted a superseding positive observation")
			}
		})
	}
}

func checkRecoveryDrift(t *testing.T, supersede func(*testing.T, *recoveryFixture)) {
	t.Helper()
	for _, phase := range []string{"request", "preview", "approval", "admission", "dispatch"} {
		t.Run(phase, func(t *testing.T) {
			f := newRecoveryFixture(t)
			if phase == "request" {
				supersede(t, f)
				f.denied(t)
				return
			}
			v, err := f.request()
			if err != nil {
				t.Fatal(err)
			}
			if phase == "preview" {
				supersede(t, f)
				q := f.requester
				if _, err := ledger.FixturePrepare(f.db, q.Context, f.caseID, v.Preview.Input.RequestID, q.Actor, f.state, ledger.FixtureFacts); err == nil {
					t.Fatal("superseded recovery reached preview")
				}
				return
			}
			in := f.refresh(t, v.Preview.Input.RequestID)
			if phase == "approval" {
				supersede(t, f)
				if err := f.decide(f.first, in, f.sign); err == nil {
					t.Fatal("superseded recovery reached approval")
				}
				f.rows(t, 1, 1, 1)
				return
			}
			if err := f.decide(f.first, in, f.sign); err != nil {
				t.Fatal(err)
			}
			x := f.claim(t)
			if phase == "admission" {
				supersede(t, f)
				i, err := ledger.FixtureAdmit(f.executor, t.Context(), x, f.state, ledger.FixtureFacts)
				m6Denied(t, i, err)
				f.effects(t, 1)
				return
			}
			i := f.admit(t, x)
			broker := m6Login(t, f.m6Fixture, ledger.RoleContainmentBroker)
			if _, err := ledger.FixtureDispatchFacts(broker, t.Context(), x, ledger.FixtureFacts); err != nil {
				t.Fatal(err)
			}
			supersede(t, f)
			if _, err := ledger.FixtureDispatchFacts(broker, t.Context(), x, ledger.FixtureFacts); err == nil {
				t.Fatal("broker snapshot ignored superseded recovery evidence")
			}
			if err := ledger.FixtureBeginDispatch(broker, t.Context(), i, dispatchBinding(i), ledger.FixtureFacts); err == nil ||
				count(t, f.db, "SELECT count(*) FROM containment_dispatches WHERE operation_id=$1", x.OperationID) != 0 {
				t.Fatal("broker dispatched an unowned recovery")
			}
		})
	}
}

func (f *recoveryFixture) renew(t *testing.T) {
	t.Helper()
	var now time.Time
	if err := f.db.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	f.state.ObservedAt, f.clearance.IssuedAt = now.UTC(), now.UTC()
	mustExec(t, f.db, "UPDATE containment_inventory SET scope=$1, observed=$2 WHERE id=$3", f.scope, f.state, f.reg.ReceiptID)
	f.replaceReceipt(t)
}

func TestM6RecoveryGlobalStop(t *testing.T) {
	f := newRecoveryFixture(t)
	f.approve(t)
	x := f.claim(t)
	m6Switch(t, f.m6Admission, 1, c.Stop, "")
	i, err := ledger.FixtureAdmit(f.executor, t.Context(), x, f.state, ledger.FixtureFacts)
	m6Denied(t, i, err)
	f.effects(t, 1)
	p := f.parent
	if !p.record(t, p.signed(t, p.evidence(t))).Contained {
		t.Fatal("independent observation unavailable while stopped")
	}
	f.renew(t)
	if _, err := f.request(); err == nil {
		t.Fatal("stop allowed a new recovery request")
	}
	m6Review(t, f.m6Admission, 2)
	proposal := m6Switch(t, f.m6Admission, 2, c.ProposeRearm, "")
	s := m6Switch(t, f.m6Admission, 2, c.Rearm, proposal.ProposalID)
	i, err = ledger.FixtureAdmit(f.executor, t.Context(), x, f.state, ledger.FixtureFacts)
	m6Denied(t, i, err)
	f.scope.StopGeneration = s.Generation
	f.renew(t)
	f.approve(t)
	f.admit(t, f.claim(t))
}

func TestM6RecoveryFencedPartial(t *testing.T) {
	p := newObservationFixture(t, c.Apply)
	partial := func() {
		o := p.evidence(t)
		o.Effects[len(o.Effects)-1].Result = c.CheckUnknown
		if v := p.record(t, p.signed(t, o)); v.State != "partial" || v.Effect != c.CheckPass {
			t.Fatalf("expected proven primary effect with incomplete coverage: %v", v)
		}
	}
	partial()
	p.jobStatus(t, "admitted")
	f := stageRecovery(t, p)
	f.denied(t)
	m6Switch(t, p.m6Admission, 1, c.Stop, "")
	m6Review(t, p.m6Admission, 2)
	// As in TestM6DispatchReleaseUnresolved, advance past the deadline on
	// the disposable ledger only, then restore the original signed timeline.
	mustExec(t, p.db, `ALTER TABLE containment_admissions DISABLE TRIGGER containment_admissions_immutable;
		UPDATE containment_admissions SET admitted_at=admitted_at-interval '2 minutes',deadline=deadline-interval '2 minutes';
		ALTER TABLE containment_admissions ENABLE TRIGGER containment_admissions_immutable`)
	proposal, err := p.roles.API.ResolveContainmentAdmission(p.first.Context, p.first.Actor, p.intent.OperationID, 2, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.roles.API.ResolveContainmentAdmission(p.admin.Context, p.admin.Actor, p.intent.OperationID, 2, proposal); err != nil {
		t.Fatal(err)
	}
	p.jobStatus(t, "unresolved_released")
	mustExec(t, p.db, `ALTER TABLE containment_admissions DISABLE TRIGGER containment_admissions_immutable;
		UPDATE containment_admissions SET admitted_at=admitted_at+interval '2 minutes',deadline=deadline+interval '2 minutes';
		ALTER TABLE containment_admissions ENABLE TRIGGER containment_admissions_immutable`)
	rearm := m6Switch(t, p.m6Admission, 2, c.ProposeRearm, "")
	s := m6Switch(t, p.m6Admission, 2, c.Rearm, rearm.ProposalID)
	f.scope.StopGeneration = s.Generation
	f.renew(t)
	f.denied(t) // Two votes alone cannot prove the effect.
	partial()
	f.clearance.Owned = false
	f.renew(t)
	f.denied(t)
	f.clearance.Owned = true
	f.renew(t)
	f.approve(t)
	f.admit(t, f.claim(t))
	p.jobStatus(t, "unresolved_released")
}

func TestM6RecoveryRequiresCustody(t *testing.T) {
	f := newRecoveryFixture(t)
	mustExec(t, f.db, `ALTER TABLE containment_release_proofs DISABLE TRIGGER containment_release_proofs_immutable;
		DELETE FROM containment_release_proofs;
		ALTER TABLE containment_release_proofs ENABLE TRIGGER containment_release_proofs_immutable`)
	f.denied(t)
}

func TestM6RecoveryCannotRecoverTwice(t *testing.T) {
	f := newRecoveryFixture(t)
	f.approve(t)
	i := f.admit(t, f.claim(t))
	r := startObservation(t, f.m6Admission, i, f.parent)
	if !r.record(t, r.signed(t, r.evidence(t))).VerifiedRecovery {
		t.Fatal("missing confirmed recovery")
	}
	r.jobStatus(t, "done")
	f.renew(t)
	if _, err := f.request(); err == nil {
		t.Fatal("fresh clearance recovered the original effect twice")
	}
	q := f.requester
	if _, err := f.db.RequestContainmentRecovery(q.Context, f.caseID, i.OperationID, q.Actor, f.clearance.OwnerReceiptID); err == nil {
		t.Fatal("a recovery was accepted as an application")
	}
	f.rows(t, 2, 2, 2)
}

func TestM6RecoveryEntraFreshAuthenticationOnly(t *testing.T) {
	a := m6AdmissionNew(t)
	a.in.Definition.Kind = c.RevokeSessions
	p := startApplication(t, a.target(t, true, c.Apply, false, ""))
	f := verifiedRecoveryFixture(t, p)
	f.approve(t)
	i := f.admit(t, f.claim(t))
	d := i.Grant.Preview.Definition
	if d.Ref.Kind != c.RevokeSessions || d.Ref.Direction != c.Recover || d.Effect != "fresh_authentication" ||
		d.After != "new_authentication_only" || i.Grant.Preview.Input.Proposal.ParentOperationID != p.intent.OperationID {
		t.Fatal("recovery granted authority other than fresh authentication")
	}
	r := startObservation(t, f.m6Admission, i, p)
	broker := m6Login(t, f.m6Fixture, ledger.RoleContainmentBroker)
	dispatch := &dispatchFixture{r, broker, i, dispatchBinding(i)}
	ack := dispatch.receipt(t)
	ack.EvidenceRef = i.OperationID
	if _, err := broker.Exec(t.Context(), "SELECT containment_dispatch_record($1,$2)", i.Execution, ack); err == nil {
		t.Fatal("SQL accepted a receipt referring to the recovery instead of the original revocation")
	}
	if err := broker.RecordContainmentDispatch(t.Context(), i.Execution, ack); err == nil {
		t.Fatal("broker accepted unrelated parent")
	}
	ack.EvidenceRef = p.intent.OperationID
	if err := broker.RecordContainmentDispatch(t.Context(), i.Execution, ack); err != nil {
		t.Fatal(err)
	}
	r.jobStatus(t, "admitted")
	o := r.evidence(t)
	for j := range o.Effects {
		if o.Effects[j].EffectID == "new_sign_in_and_old_sessions_rejected" {
			o.Effects[j].Result = c.CheckFail
		}
	}
	if v := r.record(t, r.signed(t, o)); v.VerifiedRecovery || v.State != "recovery_failed" {
		t.Fatal("surviving old sessions treated as recovery")
	}
	if v := r.record(t, r.signed(t, r.evidence(t))); !v.VerifiedRecovery || v.State != "recovered" {
		t.Fatal("clean sign-in with old sessions rejected did not verify")
	}
}

func TestM6RecoveryConflictingJob(t *testing.T) {
	f := newRecoveryFixture(t)
	other := f.parent.target(t, true, c.Apply, true, f.in.Target.ID)
	other.approve(t)
	if _, err := f.request(); err == nil {
		t.Fatal("recovery reserved while another case has a queued operation on the same target")
	}
	f.rows(t, 2, 2, 2)
}

func TestM6RecoveryEntraReceiptParent(t *testing.T) {
	for _, field := range []string{"case", "tenant", "direction", "target"} {
		t.Run(field, func(t *testing.T) {
			a := m6AdmissionNew(t)
			a.in.Definition.Kind = c.RevokeSessions
			p := startApplication(t, a.target(t, true, c.Apply, false, ""))
			f := verifiedRecoveryFixture(t, p)
			f.approve(t)
			i := f.admit(t, f.claim(t))
			r := startObservation(t, f.m6Admission, i, p)
			broker := m6Login(t, f.m6Fixture, ledger.RoleContainmentBroker)
			dispatch := &dispatchFixture{r, broker, i, dispatchBinding(i)}
			ack := dispatch.receipt(t)
			ack.EvidenceRef = p.intent.OperationID
			// Corrupt just the parent admission after dispatch. The receipt
			// still names the exact operation in the signed grant.
			mustExec(t, f.db, "ALTER TABLE containment_admissions DISABLE TRIGGER containment_admissions_immutable")
			switch field {
			case "case":
				other := p.target(t, true, c.Apply, true, "")
				mustExec(t, f.db, "UPDATE containment_admissions SET case_id=$1 WHERE operation_id=$2", other.caseID, ack.EvidenceRef)
			case "tenant":
				mustExec(t, f.db, "UPDATE containment_admissions SET tenant_id='other-example-tenant' WHERE operation_id=$1", ack.EvidenceRef)
			case "direction":
				mustExec(t, f.db, "UPDATE containment_admissions SET direction='recover' WHERE operation_id=$1", ack.EvidenceRef)
			case "target":
				mustExec(t, f.db, "UPDATE containment_admissions SET target_id=$1 WHERE operation_id=$2", ledger.NewID(), ack.EvidenceRef)
			}
			mustExec(t, f.db, "ALTER TABLE containment_admissions ENABLE TRIGGER containment_admissions_immutable")
			if _, err := broker.Exec(t.Context(), "SELECT containment_dispatch_record($1,$2)", i.Execution, ack); sqlState(err) != "42501" {
				t.Fatalf("invalid parent accepted at receipt: %v", err)
			}
		})
	}
}

func TestM6RecoveryInterveningAdmission(t *testing.T) {
	for _, status := range []string{"done", "unresolved_released", "failed"} {
		for _, timing := range []string{"equal", "later"} {
			t.Run(status+"/"+timing, func(t *testing.T) {
				checkInterveningAdmission(t, status, timing)
			})
		}
	}
}

func checkInterveningAdmission(t *testing.T, status, timing string) {
	t.Helper()
	f := newRecoveryFixture(t)
	other := f.parent.target(t, true, c.Apply, true, f.in.Target.ID)
	other.approve(t)
	// Model a second case's admission at or after the boundary
	// without waiting out the independent 15-minute admission budget.
	mustExec(t, f.db, `INSERT INTO containment_admissions
		SELECT g.job_id,g.operation_id,j.tenant_id,q.case_id,j.target_id,'apply',
			CASE WHEN $2='equal' THEN a.admitted_at ELSE clock_timestamp() END,
			a.epoch,a.deadline,a.execution,a.target_digest,a.effect_digest
		FROM containment_jobs j JOIN containment_grants g USING(job_id)
		JOIN containment_requests q ON q.id=g.request_id CROSS JOIN containment_admissions a
		WHERE q.case_id=$1`, other.caseID, timing)
	mustExec(t, f.db, "UPDATE containment_jobs SET status='admitted' WHERE status='queued'")
	mustExec(t, f.db, "UPDATE containment_jobs SET status=$1 WHERE status='admitted'", status)
	if count(t, f.db, "SELECT count(*) FROM containment_admissions") != 2 {
		t.Fatal("missing intervening admission")
	}
	f.renew(t)
	if _, err := f.request(); err == nil {
		t.Fatal("intervening admission allowed recovery")
	}
	f.rows(t, 2, 2, 2)
}

func TestM6RecoveryRetry(t *testing.T) {
	for _, status := range []string{"failed", "unresolved_released", "done"} {
		t.Run(status, func(t *testing.T) {
			f := newRecoveryFixture(t)
			f.approve(t)
			var beforeAdmission time.Time
			if err := f.db.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&beforeAdmission); err != nil {
				t.Fatal(err)
			}
			r := startObservation(t, f.m6Admission, f.admit(t, f.claim(t)), f.parent)
			var beforeRelease time.Time
			if err := f.db.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&beforeRelease); err != nil {
				t.Fatal(err)
			}
			if status == "unresolved_released" {
				// Simulate only the terminal transition. The two votes and
				// source deadline are covered by TestM6RecoveryFencedPartial.
				mustExec(t, f.db, "UPDATE containment_jobs SET status='unresolved_released' WHERE status='admitted'")
			} else {
				o := r.evidence(t)
				if status == "failed" {
					o.Effects[0].Result = c.CheckFail
				}
				r.record(t, r.signed(t, o))
			}
			r.jobStatus(t, status)
			if _, err := f.request(); err == nil {
				t.Fatal("retry reused owner clearance")
			}
			for _, stale := range []time.Time{beforeAdmission, beforeRelease} {
				f.clearance.IssuedAt = stale.UTC()
				f.replaceReceipt(t)
				if _, err := f.request(); err == nil {
					t.Fatal("retry accepted clearance issued before terminal release")
				}
			}
			f.renew(t)
			if status == "done" {
				if count(t, f.db, "SELECT count(*) FROM containment_requests WHERE recovery_retired_at IS NOT NULL") != 0 {
					t.Fatal("completed recovery lost its reservation")
				}
				// Exercise the history guard independently of the reservation.
				mustExec(t, f.db, "UPDATE containment_requests SET status='cancelled' WHERE recovery_receipt_id IS NOT NULL")
				if _, err := f.request(); err == nil {
					t.Fatal("completed recovery allowed a second recovery")
				}
				return
			}
			// A fresh approval must be possible even though the previous
			// admission still counts against the rolling budget.
			f.approve(t)
			f.rows(t, 3, 3, 3)
		})
	}
}

func cancelledRecovery(t *testing.T) *recoveryFixture {
	t.Helper()
	f := newRecoveryFixture(t)
	in := f.preview(t)
	if err := f.decide(f.first, in, f.sign); err != nil {
		t.Fatal(err)
	}
	in.Kind = c.Cancel
	if err := f.decide(f.requester, in, nil); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestM6RecoveryRetryDifferentParent(t *testing.T) {
	f := newRecoveryFixture(t)
	f.approve(t)
	r := startObservation(t, f.m6Admission, f.admit(t, f.claim(t)), f.parent)
	o := r.evidence(t)
	o.Effects[0].Result = c.CheckFail
	r.record(t, r.signed(t, o))
	r.jobStatus(t, "failed")
	f.renew(t)
	// Keep the failed attempt's case, target, release time and direction.
	// Model a grant for another original effect on that same asset.
	mustExec(t, f.db, `ALTER TABLE containment_grants DISABLE TRIGGER containment_grants_immutable;
		UPDATE containment_grants SET binding=jsonb_set(binding,'{Preview,Input,Proposal,parent_operation_id}',
			to_jsonb(repeat('f',64))) WHERE binding#>>'{Preview,Input,Proposal,definition,direction}'='recover';
		ALTER TABLE containment_grants ENABLE TRIGGER containment_grants_immutable`)
	if _, err := f.request(); err == nil {
		t.Fatal("retry ignored a different parent")
	}
}

func TestM6RecoveryConsumedClearance(t *testing.T) {
	for _, format := range []string{"same", "offset"} {
		t.Run(format, func(t *testing.T) {
			f := cancelledRecovery(t)
			if format == "offset" {
				// Simulate a historical grant serialized with +00:00 instead
				// of Z. The current owner receipt remains canonical.
				mustExec(t, f.db, `ALTER TABLE containment_grants DISABLE TRIGGER containment_grants_immutable;
					UPDATE containment_grants SET binding=jsonb_set(binding,'{Preview,Input,Clearance,IssuedAt}',
						to_jsonb(replace(binding#>>'{Preview,Input,Clearance,IssuedAt}','Z','+00:00')))
					WHERE binding#>>'{Preview,Input,Proposal,definition,direction}'='recover';
					ALTER TABLE containment_grants ENABLE TRIGGER containment_grants_immutable`)
			}
			// Refuse the proposal itself, before the grant unique index.
			if _, err := f.request(); err == nil {
				t.Fatal("consumed clearance accepted at request")
			}
			f.renew(t)
			f.approve(t)
		})
	}
}

func TestM6RecoveryGrantUniqueness(t *testing.T) {
	f := cancelledRecovery(t)
	id := ledger.NewID()
	mustExec(t, f.db, `INSERT INTO containment_requests(id,case_id,proposal,requester_id,session_id,status)
		SELECT $1,case_id,proposal,requester_id,session_id,'proposed' FROM containment_requests WHERE recovery_receipt_id IS NOT NULL`, id)
	mustExec(t, f.db, `INSERT INTO containment_decisions(request_id,kind,actor_id,at,revision,digest,session_id,authority)
		SELECT $1,d.kind,d.actor_id,d.at,d.revision,d.digest,d.session_id,d.authority FROM containment_decisions d
		JOIN containment_requests q ON q.id=d.request_id WHERE q.recovery_receipt_id IS NOT NULL AND d.kind='approve'`, id)
	_, err := f.db.Exec(t.Context(), `INSERT INTO containment_grants(request_id,operation_id,job_id,binding,expires_at)
		SELECT $1,gen_random_uuid()::text,gen_random_uuid(),binding,expires_at FROM containment_grants
		WHERE binding#>>'{Preview,Input,Proposal,definition,direction}'='recover'`, id)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "containment_one_clearance" {
		t.Fatalf("missing grant clearance uniqueness: %v", err)
	}
}

func TestM6RecoveryParentLockConflict(t *testing.T) {
	for _, phase := range []string{"proposal", "preview", "approval"} {
		t.Run(phase, func(t *testing.T) {
			checkRecoveryParentLock(t, phase)
		})
	}
}

func checkRecoveryParentLock(t *testing.T, phase string) {
	t.Helper()
	f := newRecoveryFixture(t)
	var in c.DecisionInput
	if phase != "proposal" {
		in = f.preview(t)
	}
	tx, err := f.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), "SELECT FROM containment_admissions FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	human := f.requester
	if phase == "approval" {
		human = f.first
	}
	ctx, cancel := context.WithTimeout(human.Context, 3*time.Second)
	defer cancel()
	switch phase {
	case "proposal":
		_, err = f.db.RequestContainmentRecovery(ctx, f.caseID, f.in.ParentOperationID, human.Actor, f.clearance.OwnerReceiptID)
	case "preview":
		_, err = ledger.FixturePrepare(f.db, ctx, f.caseID, in.RequestID, human.Actor, f.state, ledger.FixtureFacts)
	case "approval":
		human.Context = ctx
		err = f.decide(human, in, f.sign)
	}
	if err != ledger.ErrContainmentConflict {
		t.Fatalf("parent NOWAIT should return a sanitized conflict, got %v", err)
	}
	f.rows(t, 1, 1, 1)
}

func TestM6RecoveryRequester(t *testing.T) {
	t.Run("run", func(t *testing.T) {
		f := newRecoveryFixture(t)
		f.requester.Actor.RunID = ledger.NewID()
		f.denied(t)
	})
	t.Run("clearance owner", func(t *testing.T) {
		f := newRecoveryFixture(t)
		owner := f.right
		owner.Right, owner.OperatorID = "clear", f.requester.OperatorID
		if err := f.db.SetContainmentDelegation(f.admin.Context, f.caseID, f.admin.Actor, owner); err != nil {
			t.Fatal(err)
		}
		f.clearance.OwnerID = owner.OperatorID
		f.replaceReceipt(t)
		f.denied(t)
	})
	t.Run("owner alias", func(t *testing.T) {
		f := newRecoveryFixture(t)
		// SQL trims ASCII spacing. Nonbreaking spaces isolate the additional
		// Go TrimSpace check even when the two operator IDs differ.
		mustExec(t, f.db, "UPDATE operators SET name=$1 WHERE id=$2", "\u00a0EXAMPLE-REQUESTER\u00a0", f.clearance.OwnerID)
		f.denied(t)
	})
	t.Run("adopt", func(t *testing.T) {
		f := newRecoveryFixture(t)
		run := claimRun(t, &agentWorld{roles: f.roles}, f.caseID)
		// Model a legacy agent proposal without using the now closed
		// proposal path. Supply its correct digest and revision.
		p := c.PreviewInput{TenantID: f.scope.TenantID, CaseID: f.caseID, ProposalID: run.ID,
			RequestID: ledger.NewID(), Revision: 1, ProposalRevision: 1, Proposal: f.in}
		digest, err := c.ProposalDigest(p)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, f.db, `INSERT INTO containment_requests(id,case_id,proposal,run_id,lease_generation,status)
			VALUES($1,$2,$3,$4,1,'proposed')`, p.RequestID, f.caseID, p.Proposal, run.ID)
		in := c.DecisionInput{RequestID: p.RequestID, Revision: p.Revision, Digest: digest, Kind: c.Adopt}
		q := f.requester
		if _, err := f.db.AdoptContainment(q.Context, f.caseID, q.Actor, in); err == nil {
			t.Fatal("adopted an agent recovery")
		}
	})
}

func TestM6RecoveryRoleBoundaries(t *testing.T) {
	f := newRecoveryFixture(t)
	ctx := t.Context()
	for _, role := range append([]string{ledger.RoleExecutor, ledger.RoleContainmentBroker,
		ledger.RoleContainmentObserver, ledger.RoleContainmentVerifier, ledger.RoleScopedWorker,
		ledger.RoleConnectors, ledger.RoleCustody, ledger.RoleScanner, ledger.RoleNormalizer,
		ledger.RoleBriefs, ledger.RoleBriefWorker}, ledger.ServiceRoles...) {
		if count(t, f.db, `SELECT count(*) FROM pg_roles WHERE rolname=$1 AND
			(has_function_privilege(oid,'containment_recovery_check(uuid)','EXECUTE') OR
			has_table_privilege(oid,'containment_recovery_receipts','SELECT,INSERT,UPDATE,DELETE,TRUNCATE'))`, role) != 0 {
			t.Errorf("runtime role %s can directly access recovery evidence", role)
		}
	}
	if _, err := f.db.Exec(ctx, "UPDATE containment_recovery_receipts SET receipt='{}'"); sqlState(err) != "42501" {
		t.Fatalf("mutable receipt: %v", err)
	}
	run := claimRun(t, &agentWorld{roles: f.roles}, f.caseID)
	mustExec(t, f.db, `INSERT INTO containment_members(case_id,operator_id,can_propose,expires_at)
		SELECT $1,id,true,clock_timestamp()+interval '10 minutes' FROM operators WHERE name='operator'`, f.caseID)
	_, err := f.roles.Agents.Exec(ctx, "SELECT containment_propose($1,$2,$3,'agents-test',1,$4)", f.caseID, ledger.NewID(), run.ID, f.in)
	if sqlState(err) != "42501" {
		t.Fatalf("agent recovery proposal: %v", err)
	}
	// The same lease and registered application may still submit a proposal.
	agent := c.Actor{RunID: run.ID, WorkerID: "agents-test", LeaseGeneration: 1}
	if _, err := f.roles.Agents.ProposeContainment(ctx, f.caseID, agent, f.parent.in); err != nil {
		t.Fatal(err)
	}
}

func TestM6AuditFreshReceiptBeforeExpiry(t *testing.T) {
	f := newRecoveryFixture(t)
	m6ReadAccess(t, f.m6Fixture)
	f.approve(t)
	f.renew(t)
	if count(t, f.db, `SELECT count(*) FROM containment_requests q JOIN containment_grants g ON q.id=g.request_id
		JOIN containment_jobs j USING(job_id) WHERE q.case_id=$1 AND q.status='approved' AND j.status='queued'
		AND q.recovery_receipt_id<>$2 AND g.expires_at>clock_timestamp()`, f.caseID, f.clearance.OwnerReceiptID) != 1 {
		t.Fatal("missing unexpired queued recovery with a prior receipt")
	}
	q, api := f.requester, f.roles.API
	root := f.parent.intent.Grant.Preview.Input.RequestID
	_, op, rights, err := api.ContainmentRequest(q.Context, f.caseID, root, q.OperatorID)
	if err != nil || op != f.in.ParentOperationID {
		t.Fatal("missing parent request", err)
	}
	if slices.Contains(rights, "recover") {
		t.Error("fresh receipt bypassed unexpired reservation in route permissions")
	}
	views, _, err := api.ContainmentViews(q.Context, f.caseID, q.OperatorID, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range views {
		if v.Preview.Input.RequestID == root {
			if v.CanRecover {
				t.Error("fresh receipt bypassed unexpired reservation in parent view")
			}
			return
		}
	}
	t.Fatal("missing parent view")
}

func TestM6RecoveryExpiredReservation(t *testing.T) {
	for _, status := range []string{"queued", "admitted"} {
		t.Run(status, func(t *testing.T) {
			f := newRecoveryFixture(t)
			m6ReadAccess(t, f.m6Fixture)
			checkRecovery := func(want bool) {
				t.Helper()
				q, api := f.requester, f.roles.API
				root := f.parent.intent.Grant.Preview.Input.RequestID
				_, op, rights, err := api.ContainmentRequest(q.Context, f.caseID, root, q.OperatorID)
				if err != nil || op != f.in.ParentOperationID || slices.Contains(rights, "recover") != want {
					t.Fatalf("expired reservation route permission, want recover=%v: %v, %v", want, rights, err)
				}
				views, _, err := api.ContainmentViews(q.Context, f.caseID, q.OperatorID, nil, 10)
				if err != nil {
					t.Fatal(err)
				}
				for _, v := range views {
					if v.Preview.Input.RequestID == root {
						if v.CanRecover != want {
							t.Fatalf("expired reservation view, want recover=%v", want)
						}
						return
					}
				}
				t.Fatal("missing parent of expired reservation")
			}
			fresh := f.scope.CredentialExpiresAt
			var until time.Time
			if err := f.db.QueryRow(t.Context(), "SELECT clock_timestamp()+interval '2 seconds'").Scan(&until); err != nil {
				t.Fatal(err)
			}
			f.scope.CredentialExpiresAt = until.UTC()
			mustExec(t, f.db, "UPDATE containment_inventory SET scope=$1 WHERE id=$2", f.scope, f.reg.ReceiptID)
			decision := f.preview(t)
			if err := f.decide(f.first, decision, f.sign); err != nil {
				t.Fatal(err)
			}
			if status == "admitted" {
				f.admit(t, f.claim(t))
			}
			mustExec(t, f.db, "SELECT pg_sleep(greatest(0,extract(epoch FROM $1::timestamptz-clock_timestamp())))", until)
			checkRecovery(false) // The original receipt has already been consumed.
			f.scope.CredentialExpiresAt = fresh
			f.renew(t)
			checkRecovery(status == "queued")
			if status == "admitted" {
				if _, err := f.request(); err == nil || count(t, f.db, "SELECT count(*) FROM containment_jobs WHERE status='admitted'") != 1 {
					t.Fatal("expired admitted recovery lost its reservation")
				}
				return
			}
			f.approve(t)
			if count(t, f.db, `SELECT count(*) FROM containment_requests q JOIN containment_grants g ON q.id=g.request_id
				JOIN containment_jobs j USING(job_id) WHERE q.id=$1 AND q.status='cancelled' AND j.status='cancelled'`, decision.RequestID) != 1 ||
				count(t, f.db, "SELECT count(*) FROM audit_log WHERE object_id=$1 AND action='containment.expired'", decision.RequestID) != 1 {
				t.Fatal("fresh recovery did not retire and audit expired queued work")
			}
			f.rows(t, 3, 3, 3)
		})
	}
}
