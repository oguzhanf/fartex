package ledger_test

import (
	"reflect"
	"testing"

	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/ledger"
)

func (f *observationFixture) jobStatus(t *testing.T, want string) {
	t.Helper()
	var status string
	if err := f.db.QueryRow(t.Context(), "SELECT status FROM containment_jobs WHERE job_id=$1",
		f.intent.Execution.JobID).Scan(&status); err != nil || status != want {
		t.Fatalf("job status %q, want %q (%v)", status, want, err)
	}
}

func TestM6DispatchReleaseAfterLostStart(t *testing.T) {
	f := newDispatchFixture(t)
	if err := f.begin(t); err != nil {
		t.Fatal(err)
	}
	f.expireLease(t)
	// A committed start whose reply was lost is still ambiguous. Both
	// reservations must hold even when there is no receipt.
	f.jobStatus(t, "admitted")
	other := f.target(t, true, c.Apply, true, "")
	other.approve(t)
	if _, ok, err := f.executor.ClaimContainment(t.Context(), "next"); ok || err != nil {
		t.Fatalf("lost start unblocked tenant: %v", err)
	}
	same := f.target(t, true, c.Apply, true, f.in.Target.ID)
	same.register(t)
	if err := same.decide(same.first, same.preview(t), same.sign); err == nil {
		t.Fatal("lost start unblocked same target across cases")
	}
	o := f.signed(t, f.evidence(t))
	if !f.record(t, o).Contained {
		t.Fatal("independent evidence did not establish effect")
	}
	f.jobStatus(t, "done")
	other.admit(t, other.claim(t))
	f.effects(t, 2)
}

func TestM6DispatchReleaseRequiresVerifiedObservation(t *testing.T) {
	f := newDispatchFixture(t)
	ctx := t.Context()
	if err := f.begin(t); err != nil {
		t.Fatal(err)
	}
	if err := f.broker.RecordContainmentDispatch(ctx, f.i.Execution, f.receipt(t)); err != nil {
		t.Fatal(err)
	}
	f.jobStatus(t, "admitted")
	forged := f.signed(t, f.evidence(t))
	forged.Signature[0] ^= 1
	mustExec(t, f.observer, rawAttest, forged)
	if _, err := f.observer.Exec(ctx, "SELECT containment_release_verified($1,$2,'done')", f.i.OperationID, make([]byte, 32)); err == nil {
		t.Fatal("raw candidate released an admission")
	}
	f.jobStatus(t, "admitted")
	partial := f.evidence(t)
	partial.Controls = nil
	f.record(t, f.signed(t, partial))
	f.jobStatus(t, "admitted")
	negative := f.evidence(t)
	negative.Effects[0].Result = c.CheckFail
	negative.Controls[0].Result = c.CheckUnknown
	f.record(t, f.signed(t, negative))
	f.jobStatus(t, "admitted")
	overlap := f.evidenceAt(t, negative.SourceTime)
	f.record(t, f.signed(t, overlap))
	f.jobStatus(t, "admitted")
	o := f.signed(t, f.evidence(t))
	mustExec(t, f.db, "ALTER TABLE audit_log ADD CONSTRAINT deny_release CHECK(action<>'containment.done')")
	if _, err := f.observer.RecordContainmentObservation(ctx, o); err == nil ||
		count(t, f.db, "SELECT count(*) FROM containment_observations") != 4 {
		t.Fatal("terminal audit failure did not roll back the observation")
	}
	f.jobStatus(t, "admitted")
	mustExec(t, f.db, "ALTER TABLE audit_log DROP CONSTRAINT deny_release")
	for range 2 {
		if !f.record(t, o).Contained {
			t.Fatal("missing verified application")
		}
		f.jobStatus(t, "done")
	}
	if count(t, f.db, "SELECT count(*) FROM audit_log WHERE action='containment.done'") != 1 {
		t.Fatal("missing or duplicated release audit")
	}
	// No predicate exception for pending recovery. Completion releases
	// both live indexes, while the original admission still debits apply.
	recovery := f.target(t, true, c.Recover, false, f.in.Target.ID)
	recovery.in.ParentOperationID = f.i.OperationID
	recovery.approveWithParent(t, f.i.EffectDigest)
	i := recovery.admit(t, recovery.claim(t))
	if i.Grant.Preview.Input.Proposal.ParentOperationID != f.i.OperationID ||
		i.Grant.Preview.Input.Clearance.ParentEffectDigest != f.i.EffectDigest || i.OperationID == f.i.OperationID {
		t.Fatal("recovery did not receive a separate decision for this parent")
	}
	f.effects(t, 2)
}

func TestM6DispatchReleaseVerifiedOutcomes(t *testing.T) {
	t.Run("missing independent feed commitment", func(t *testing.T) {
		f := newObservationFixture(t, c.Apply)
		o, err := c.SignObservation(f.evidence(t), f.key)
		if err != nil {
			t.Fatal(err)
		}
		f.denied(t, f.observer, t.Context(), o)
		if count(t, f.db, "SELECT count(*) FROM containment_observations") != 0 {
			t.Fatal("missing custody proof left a terminal candidate")
		}
		f.jobStatus(t, "admitted")
	})
	t.Run("recovered", func(t *testing.T) {
		f := newObservationFixture(t, c.Recover)
		if !f.record(t, f.signed(t, f.evidence(t))).VerifiedRecovery {
			t.Fatal("missing verified recovery")
		}
		f.jobStatus(t, "done")
	})
	t.Run("verified no effect", func(t *testing.T) {
		f := newObservationFixture(t, c.Apply)
		o := f.evidence(t)
		o.Effects[0].Result = c.CheckFail
		if v := f.record(t, f.signed(t, o)); v.Contained || v.State != "failed" {
			t.Fatal("negative verdict claimed success")
		}
		f.jobStatus(t, "failed")
		if count(t, f.db, "SELECT count(*) FROM audit_log WHERE action='containment.failed'") != 1 ||
			count(t, f.db, "SELECT count(*) FROM containment_admissions") != 1 {
			t.Fatal("verified failure lost its audit or rate debit")
		}
	})
	t.Run("probe failure alone", func(t *testing.T) {
		f := newObservationFixture(t, c.Apply)
		o := f.evidence(t)
		o.Effects[len(o.Effects)-1].Result = c.CheckFail
		f.record(t, f.signed(t, o))
		f.jobStatus(t, "admitted")
	})
}

func TestM6DispatchReleaseSignedReplay(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	stageCandidate := func() c.Observation {
		t.Helper()
		o := f.signed(t, f.evidence(t))
		var digest []byte
		if err := f.db.QueryRow(t.Context(), `SELECT verdict_digest FROM containment_release_proofs
			WHERE operation_id=$1 AND report_digest=sha256(convert_to($2::jsonb::text,'UTF8'))`,
			o.OperationID, o).Scan(&digest); err != nil {
			t.Fatal(err)
		}
		// Simulate a raw submission with the authentic report and assessment.
		// It cannot release the job by inserting the candidate alone.
		mustExec(t, f.observer, `SELECT containment_attest($1,jsonb_build_object('At',clock_timestamp(),
			'Digest',encode($2::bytea,'hex')))`, o, digest)
		f.jobStatus(t, "admitted")
		return o
	}
	old := stageCandidate()
	gap := f.evidence(t)
	gap.Controls = nil
	f.record(t, f.signed(t, gap))
	f.record(t, old)
	f.jobStatus(t, "admitted")
	current := stageCandidate()
	for range 2 {
		if !f.record(t, current).Contained {
			t.Fatal("signed retry lost the current assessment")
		}
		f.jobStatus(t, "done")
	}
	if count(t, f.db, "SELECT count(*) FROM containment_observations") != 3 ||
		count(t, f.db, "SELECT count(*) FROM audit_log WHERE action='containment.done'") != 1 {
		t.Fatal("retry duplicated observation or completion")
	}
}

func TestM6DispatchReleaseUnresolved(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	o := f.evidence(t)
	o.Effects = nil
	gap := f.record(t, f.signed(t, o))
	m6Switch(t, f.m6Admission, 1, c.Stop, "")
	m6Review(t, f.m6Admission, 2)
	resolve := func(p m6Human, proposal string) (string, error) {
		return f.roles.API.ResolveContainmentAdmission(p.Context, p.Actor, o.OperationID, 2, proposal)
	}
	if _, err := resolve(f.first, ""); err == nil {
		t.Fatal("released a call still inside its completion window")
	}
	// Simulate elapsed time on the disposable fixture. Restore the original
	// admission before checking the signed historical verdict.
	mustExec(t, f.db, `ALTER TABLE containment_admissions DISABLE TRIGGER containment_admissions_immutable;
		UPDATE containment_admissions SET admitted_at=admitted_at-interval '2 minutes', deadline=deadline-interval '2 minutes';
		ALTER TABLE containment_admissions ENABLE TRIGGER containment_admissions_immutable`)
	for _, actor := range []m6Human{f.requester, {f.first.Context, f.admin.Actor}} {
		if _, err := resolve(actor, ""); err == nil {
			t.Fatal("undesignated actor or borrowed session proposed release")
		}
	}
	proposal, err := resolve(f.first, "")
	if err != nil || !ledger.ValidID(proposal) {
		t.Fatalf("propose resolution: %v", err)
	}
	f.jobStatus(t, "admitted")
	for _, p := range []m6Human{f.first, f.second, f.requester} {
		if _, err := resolve(p, proposal); err == nil {
			t.Fatal("one human, no owner or undesignated human released admission")
		}
	}
	mustExec(t, f.db, "UPDATE sessions SET created_at=created_at-interval '6 minutes' WHERE operator_id=$1", f.first.OperatorID)
	if _, err := resolve(f.admin, proposal); err == nil {
		t.Fatal("stale proposer authentication survived approval")
	}
	mustExec(t, f.db, "UPDATE sessions SET created_at=$1 WHERE operator_id=$2", f.first.ReauthenticatedAt, f.first.OperatorID)
	mustExec(t, f.db, "ALTER TABLE audit_log ADD CONSTRAINT deny_release CHECK(action<>'containment.unresolved_released')")
	if _, err := resolve(f.admin, proposal); err == nil {
		t.Fatal("accepted unaudited unresolved release")
	}
	f.jobStatus(t, "admitted")
	mustExec(t, f.db, "ALTER TABLE audit_log DROP CONSTRAINT deny_release")
	if _, err := resolve(f.admin, proposal); err != nil {
		t.Fatal(err)
	}
	f.jobStatus(t, "unresolved_released")
	mustExec(t, f.db, `ALTER TABLE containment_admissions DISABLE TRIGGER containment_admissions_immutable;
		UPDATE containment_admissions SET admitted_at=admitted_at+interval '2 minutes', deadline=deadline+interval '2 minutes';
		ALTER TABLE containment_admissions ENABLE TRIGGER containment_admissions_immutable`)
	if _, err := resolve(f.admin, proposal); err == nil {
		t.Fatal("replayed unresolved release")
	}
	if got, err := f.view(); err != nil || !reflect.DeepEqual(got, gap) || len(got.Gaps) == 0 || got.Contained ||
		count(t, f.db, `SELECT count(*) FROM audit_log WHERE action='containment.unresolved_released'
			AND actor=$1 AND detail->>'proposer'=$2 AND detail->>'operation_id'=$3 AND detail->>'gap'='unresolved'`,
			f.admin.OperatorID, f.first.OperatorID, o.OperationID) != 1 {
		t.Fatal("resolution did not preserve the gap and both humans")
	}
	if _, err := f.db.Exec(t.Context(), "UPDATE containment_jobs SET status='done'"); err == nil {
		t.Fatal("unresolved release could be rewritten as success")
	}
	rearm := m6Switch(t, f.m6Admission, 2, c.ProposeRearm, "")
	m6Switch(t, f.m6Admission, 2, c.Rearm, rearm.ProposalID)
}
