package ledger_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

func m6VisibleEvidence(t *testing.T, f *m6Fixture, id string) {
	t.Helper()
	mustExec(t, f.db, `INSERT INTO evidence(id,case_id,sha256,size_bytes,kind,original_name,source,stored_at,added_by)
		VALUES ($1,$2,$3,12,'file','fixture','{"type":"upload"}','fixture','fixture')`, id, f.caseID, hashOf(id))
}

func m6ReadAccess(t *testing.T, f *m6Fixture) {
	t.Helper()
	mustExec(t, f.db, `INSERT INTO reach_targets(case_id,target_id,profile_id,authority)
 SELECT case_id,'fixture','brokered:fixture',jsonb_build_object('scope',jsonb_build_object(
 'case_id',case_id,'tenant_id',tenant_id,'policy_revision',policy_revision,'target',
 jsonb_build_object('id','fixture','profile_id','brokered:fixture','operation','read'))) FROM reach_cases WHERE case_id=$1`, f.caseID)
	mustExec(t, f.db, `INSERT INTO reach_memberships(case_id,target_id,profile_id,actor_id,revision,can_request,can_approve,operation)
 SELECT case_id,'fixture','brokered:fixture',operator_id,1,true,false,'read' FROM containment_members WHERE case_id=$1`, f.caseID)
}

func TestM6AuditHistoryIsCompleteAndImmutable(t *testing.T) {
	f := newDispatchFixture(t)
	m6ReadAccess(t, f.m6Fixture)
	if err := f.begin(t); err != nil {
		t.Fatal(err)
	}
	if err := f.broker.RecordContainmentDispatch(t.Context(), f.i.Execution, f.receipt(t)); err != nil {
		t.Fatal(err)
	}
	if count(t, f.db, `SELECT count(*) FROM containment_audit h JOIN audit_log l ON
		coalesce(h.source_id::text,h.cause)=l.id::text WHERE h.operation_id=$1
		AND h.event IN ('dispatch_started','session','acknowledged') AND h.actor_role='broker'
		AND h.actor='source-writer' AND l.actor='fixture-worker' AND h.session_id IS NULL`, f.i.OperationID) != 3 {
		t.Fatal("broker writer, executor lineage or session misattributed")
	}
	partial := f.evidence(t)
	m6VisibleEvidence(t, f.m6Fixture, partial.EvidenceIDs[0])
	partial.Controls = nil
	if v := f.record(t, f.signed(t, partial)); v.Contained || len(v.Gaps) == 0 {
		t.Fatal("missing gap")
	}
	if count(t, f.db, `SELECT count(*) FROM containment_audit WHERE event='gap_updated' AND outcome='verification_incomplete' AND evidence_ids=$1::jsonb`, partial.EvidenceIDs) != 1 ||
		count(t, f.db, "SELECT count(*) FROM containment_audit WHERE event='gap_opened'") != 1 ||
		count(t, f.db, "SELECT count(*) FROM containment_audit WHERE event IN ('gap_closed','verified','reconciled')") != 0 {
		t.Fatal("partial report closed the gap or lost its evidence")
	}
	o := f.evidence(t)
	m6VisibleEvidence(t, f.m6Fixture, o.EvidenceIDs[0])
	if !f.record(t, f.signed(t, o)).Contained {
		t.Fatal("gap did not close")
	}
	r := stageRecovery(t, f.observationFixture)
	applyOnly := m6ApplyReader(t, f.m6Fixture)
	root := f.i.Grant.Preview.Input.RequestID
	api := f.roles.API
	parent := func(reader m6Human) c.View {
		t.Helper()
		var after *ledger.ContainmentCursor
		for {
			page, next, err := api.ContainmentViews(reader.Context, f.caseID, reader.OperatorID, after, 1)
			if err != nil || len(page) != 1 {
				t.Fatal("missing parent page", err)
			}
			if reader.OperatorID == applyOnly.OperatorID && (next != nil || page[0].Preview.Input.RequestID != root) {
				t.Fatal("exposed child request")
			}
			if page[0].Preview.Input.RequestID == root {
				return page[0]
			}
			if next == nil {
				t.Fatal("parent unavailable")
			}
			after = next
		}
	}
	if view := parent(f.requester); !view.CanRecover || !view.Verdict.Contained {
		t.Fatal("unused recovery clearance missing", view.State)
	}
	if view := parent(applyOnly); view.CanRecover || !view.Verdict.Contained {
		t.Fatal("wrong initial apply-only state")
	}
	invalidations := func() int {
		t.Helper()
		return count(t, f.db, `SELECT count(*) FROM case_events WHERE case_id=$1 AND type='containment.updated'
			AND payload=jsonb_build_object('request_id',$2::text)`, f.caseID, root)
	}
	checkParent := func(before int, phase string) {
		t.Helper()
		if invalidations() <= before {
			t.Fatal("missing parent invalidation", phase)
		}
		for _, reader := range []m6Human{applyOnly, f.requester} {
			v := parent(reader)
			if v.CanRecover || v.Verdict.Contained || v.State == "verified" || v.Verdict.Effect == c.CheckPass || v.Verdict.VerifiedRecovery {
				t.Fatal("superseded application still current", phase)
			}
			if !api.ContainmentEventVisible(reader.Context, f.caseID, reader.OperatorID, root) {
				t.Fatal("hidden parent invalidation")
			}
		}
	}
	r.approve(t)
	if parent(f.requester).CanRecover {
		t.Fatal("consumed reservation still recoverable")
	}
	before := invalidations()
	ri := r.admit(t, r.claim(t))
	checkParent(before, "admission")
	if api.ContainmentEventVisible(applyOnly.Context, f.caseID, applyOnly.OperatorID, ri.Grant.Preview.Input.RequestID) {
		t.Fatal("exposed recovery event")
	}
	recovery := startObservation(t, r.m6Admission, ri, r.parent)
	recoveryReport := recovery.evidence(t)
	m6VisibleEvidence(t, f.m6Fixture, recoveryReport.EvidenceIDs[0])
	before = invalidations()
	if !recovery.record(t, recovery.signed(t, recoveryReport)).VerifiedRecovery {
		t.Fatal("unverified recovery")
	}
	checkParent(before, "completion")
	q := f.requester
	start := api.Pool.Stat().AcquireCount()
	page, _, err := api.ContainmentViews(q.Context, f.caseID, q.OperatorID, nil, 100)
	if err != nil || len(page) != 2 || page[0].Verdict.VerifiedRecovery == page[1].Verdict.VerifiedRecovery {
		t.Fatal("missing independent page verdicts", err)
	}
	if delta := api.Pool.Stat().AcquireCount() - start; delta > 2 {
		t.Fatalf("page and final scope check took %d database acquisitions", delta)
	}
	for _, i := range []c.Intent{f.i, ri} {
		history, err := f.roles.API.ContainmentHistory(q.Context, f.caseID, i.OperationID, q.OperatorID)
		if err != nil {
			t.Fatal(err)
		}
		public, _ := json.Marshal(history)
		if strings.Contains(string(public), "source-writer") || strings.Contains(string(public), "fixture-worker") {
			t.Fatal("private writer identity exposed")
		}
		digest, _ := i.Grant.Preview.Digest()
		seen := map[string]int{}
		var at time.Time
		var id int64
		for _, row := range history {
			if row.ID <= id || row.At.Before(at) || row.At.Location() != time.UTC || row.Actor == "" || row.Role == "" || row.Outcome == "" || row.RequestID != i.Grant.Preview.Input.RequestID || row.TargetRevision != 1 {
				t.Fatalf("incomplete event %+v", row)
			}
			id, at = row.ID, row.At
			seen[row.Event]++
			if row.Event == "approved" && (row.Actor != f.first.OperatorID || row.Revision != i.Grant.Preview.Input.Revision || row.Digest != hex.EncodeToString(digest[:]) || row.AuthorityRevision != 1 || row.PolicyDigest == "") {
				t.Fatalf("lost approval facts %+v", row)
			}
			if row.Event == "attested" && len(row.EvidenceIDs) == 0 {
				t.Fatal("lost custody reference")
			}
			if row.Reconciliation || row.Event == "reconciled" {
				t.Fatal("false reconciliation", row)
			}
			if row.Event == "done" || row.Event == "gap_closed" || row.Event == "verified" {
				evidence := o.EvidenceIDs[0]
				if i.OperationID == ri.OperationID {
					evidence = recoveryReport.EvidenceIDs[0]
				}
				if len(row.EvidenceIDs) != 1 || row.EvidenceIDs[0] != evidence {
					t.Fatal("wrong verification evidence", row)
				}
			}
		}
		for _, kind := range strings.Fields("proposed preview approved claimed admitted session dispatch_started gap_opened attested verified done gap_closed") {
			if seen[kind] == 0 {
				t.Errorf("missing %s in %v", kind, seen)
			}
		}
		if i.OperationID == f.i.OperationID && (seen["acknowledged"] != 1 || seen["attested"] != 2) {
			t.Fatal(seen)
		}
		if i.OperationID == ri.OperationID && count(t, f.db, "SELECT count(*) FROM containment_audit WHERE parent_operation_id=$1 AND operation_id=$2", f.i.OperationID, ri.OperationID) == 0 {
			t.Fatal("missing parent lineage")
		}
	}
	m6Switch(t, f.m6Admission, 1, c.Stop, "")
	m6Review(t, f.m6Admission, 2)
	p := m6Switch(t, f.m6Admission, 2, c.ProposeRearm, "")
	m6Switch(t, f.m6Admission, 2, c.Rearm, p.ProposalID)
	if count(t, f.db, "SELECT count(*) FROM containment_audit WHERE event IN ('stop','propose_rearm','rearm')") != 3 {
		t.Fatal("switch history incomplete")
	}
	for _, sql := range []string{"UPDATE containment_audit SET event='approved'", "DELETE FROM containment_audit"} {
		if _, err := f.db.Exec(t.Context(), sql); err == nil {
			t.Fatal("mutable history")
		}
	}
	if _, err := f.roles.API.Exec(t.Context(), "SELECT * FROM containment_audit"); err == nil {
		t.Fatal("raw audit exposed")
	}
}

func TestM6AuditAuthorityAndRedaction(t *testing.T) {
	a := m6AdmissionNew(t)
	a.register(t)
	in := a.preview(t)
	a.preview(t)
	api, q := a.roles.API, a.first
	if _, _, err := api.ContainmentViews(q.Context, a.caseID, q.OperatorID, nil, 1); !errors.Is(err, ledger.ErrNotFound) {
		t.Fatal("delegation without case access", err)
	}
	m6ReadAccess(t, a.m6Fixture)
	other := a.target(t, true, c.Apply, true, "")
	other.register(t)
	m6ReadAccess(t, other.m6Fixture)
	views, next, err := api.ContainmentViews(q.Context, a.caseID, q.OperatorID, nil, 1)
	if err != nil || len(views) != 1 || next == nil {
		t.Fatalf("page=%d next=%v err=%v", len(views), next, err)
	}
	if _, _, err = api.ContainmentViews(q.Context, other.caseID, q.OperatorID, next, 1); !errors.Is(err, ledger.ErrContainmentConflict) {
		t.Fatal("cross-case cursor", err)
	}
	if _, _, err = api.ContainmentViews(q.Context, a.caseID, q.OperatorID, next, 1); err != nil {
		t.Fatal(err)
	}
	if _, err = api.ContainmentHistory(q.Context, other.caseID, in.RequestID, q.OperatorID); !errors.Is(err, ledger.ErrNotFound) {
		t.Fatal("cross-case history", err)
	}
	in.Kind = c.Refuse
	if err = a.decide(q, in, nil); err != nil {
		t.Fatal(err)
	}
	rows, err := api.ContainmentHistory(q.Context, a.caseID, in.RequestID, q.OperatorID)
	if err != nil || len(rows) == 0 || rows[len(rows)-1].Event != "refused" {
		t.Fatal("missing refusal", err)
	}
	data, _ := json.Marshal(rows)
	for _, marker := range []string{"example-peer", "example-client", "Credential", "verification_key", "Signature", "example-observer"} {
		if strings.Contains(string(data), marker) {
			t.Fatal("leaked", marker)
		}
	}
	mustExec(t, a.db, "UPDATE containment_delegations SET revision=revision+1 WHERE operator_id=$1", q.OperatorID)
	if _, _, err = api.ContainmentViews(q.Context, a.caseID, q.OperatorID, next, 1); !errors.Is(err, ledger.ErrContainmentConflict) {
		t.Fatal("stale cursor", err)
	}
	mustExec(t, a.db, "UPDATE containment_delegations SET expires_at=clock_timestamp() WHERE operator_id=$1", q.OperatorID)
	if _, err = api.ContainmentHistory(q.Context, a.caseID, in.RequestID, q.OperatorID); !errors.Is(err, ledger.ErrNotFound) {
		t.Fatal("revoked history", err)
	}
	if _, _, err = api.ContainmentChoices(q.Context, a.caseID, q.OperatorID, nil, 10); !errors.Is(err, ledger.ErrNotFound) {
		t.Fatal("revoked choices", err)
	}
}

// An actual qualified fixture is essential here. Production refusal of all
// receipts must not mask a missing revision or digest fence.
func TestM6AuditPreviewFenceAndAdoption(t *testing.T) {
	f := m6New(t)
	f.register(t)
	run := claimRun(t, &agentWorld{roles: f.roles}, f.caseID)
	mustExec(t, f.db, `INSERT INTO containment_members(case_id,operator_id,named_human,can_propose,expires_at)
		SELECT $1,id,false,true,clock_timestamp()+interval '10 minutes' FROM operators WHERE name='operator'`, f.caseID)
	v, err := f.roles.Agents.ProposeContainment(t.Context(), f.caseID, c.Actor{RunID: run.ID, WorkerID: "agents-test", LeaseGeneration: 1}, f.in)
	if err != nil {
		t.Fatal(err)
	}
	q := f.requester
	m6ReadAccess(t, f)
	scope, err := f.roles.API.ContainmentScope(q.Context, f.caseID, q.OperatorID)
	if err != nil {
		t.Fatal(err)
	}
	p := v.Preview.Input
	h, _ := c.ProposalDigest(p)
	if count(t, f.db, `SELECT count(*) FROM containment_audit WHERE event='proposed' AND proposal_id=$1 AND digest=$2 AND revision=1`, run.ID, hex.EncodeToString(h[:])) != 1 {
		t.Fatal("agent proposal digest missing")
	}
	in := c.DecisionInput{Kind: c.Adopt, Revision: p.Revision, Digest: h, RequestID: p.RequestID}
	adopted, err := f.db.AdoptContainment(ledger.WithContainmentAccess(q.Context, scope, nil), f.caseID, q.Actor, in)
	if err != nil {
		t.Fatal(err)
	}
	p = adopted.Preview.Input
	in.Digest, err = c.ProposalDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	in.Revision = p.Revision
	prepare := func(binding c.DecisionInput) error {
		_, err := ledger.FixturePrepare(f.db, ledger.WithContainmentAccess(q.Context, scope, &binding), f.caseID, p.RequestID, q.Actor, f.state, ledger.FixtureFacts)
		return err
	}
	stale := in
	stale.Revision++
	if prepare(stale) == nil {
		t.Fatal("stale preview revision")
	}
	stale = in
	stale.Digest[0]++
	if prepare(stale) == nil {
		t.Fatal("stale preview digest")
	}
	if err := prepare(in); err != nil {
		t.Fatal(err)
	}
	if prepare(in) == nil {
		t.Fatal("stale preview replay")
	}
	rows, err := f.roles.API.ContainmentHistory(q.Context, f.caseID, p.RequestID, q.OperatorID)
	if err != nil || len(rows) < 4 || len(rows) > 5 || rows[0].Role != "agent" || rows[1].Event != "adopted" || rows[1].Actor != q.OperatorID || rows[1].Digest != hex.EncodeToString(in.Digest[:]) {
		t.Fatalf("adoption history %+v %v", rows, err)
	}
	if count(t, f.db, `SELECT count(*) FROM containment_audit WHERE event='preview' AND proposal_id=$1 AND revision=$2 AND session_id IS NOT NULL`, run.ID, p.Revision+1) != 1 {
		t.Fatal("lost adoption lineage")
	}
	f.rows(t, 0, 0, 0)
}

func TestM6AuditExpiry(t *testing.T) {
	f := m6New(t)
	f.register(t)
	m6ReadAccess(t, f)
	var deadline time.Time
	if err := f.db.QueryRow(t.Context(), "SELECT clock_timestamp()+interval '1 second'").Scan(&deadline); err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.db, "UPDATE containment_members SET expires_at=$1 WHERE operator_id=$2", deadline, f.requester.OperatorID)
	old := f.scope.CredentialExpiresAt
	f.scope.CredentialExpiresAt = deadline.UTC()
	in := f.preview(t)
	f.scope.CredentialExpiresAt = old
	if err := f.decide(f.first, in, f.sign); err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.db, "SELECT pg_sleep(greatest(0,extract(epoch FROM $1::timestamptz-clock_timestamp())))", deadline)
	mustExec(t, f.db, "UPDATE containment_members SET expires_at=$1 WHERE operator_id=$2", f.right.ExpiresAt, f.requester.OperatorID)
	if err := f.decide(f.second, f.preview(t), f.sign); err != nil {
		t.Fatal(err)
	}
	rows, err := f.roles.API.ContainmentHistory(f.first.Context, f.caseID, in.RequestID, f.first.OperatorID)
	if err != nil || len(rows) == 0 || rows[len(rows)-1].Event != "expired" || rows[len(rows)-1].Digest != hex.EncodeToString(in.Digest[:]) {
		t.Fatal("missing expiry", err)
	}
}

func TestM6AuditReconciliation(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	m6ReadAccess(t, f.m6Fixture)
	if !f.record(t, f.signed(t, f.evidence(t))).Contained {
		t.Fatal("missing initial verification")
	}
	mustExec(t, f.db, "SELECT cancel_restored_approvals()")
	f.provision(t, "1 hour")
	o := f.evidence(t)
	m6VisibleEvidence(t, f.m6Fixture, o.EvidenceIDs[0])
	v := f.record(t, f.signed(t, o))
	if !v.Reconciliation || !v.Contained {
		t.Fatal("missing independent reconciliation")
	}
	rows, err := f.roles.API.ContainmentHistory(f.requester.Context, f.caseID, f.intent.OperationID, f.requester.OperatorID)
	if err != nil {
		t.Fatal(err)
	}
	var verified, reconciled, done int
	for _, row := range rows {
		if row.Event == "done" {
			done++
		}
		if row.Event == "verified" {
			verified++
		}
		if row.Event == "reconciled" {
			reconciled++
			if !row.Reconciliation || row.Outcome != "verified" || len(row.EvidenceIDs) != 1 || row.EvidenceIDs[0] != o.EvidenceIDs[0] {
				t.Fatal("wrong reconciliation evidence", row)
			}
		}
	}
	if reconciled != 1 || verified != 2 || done != 1 {
		t.Fatalf("missing reconciled receipt, got %d reconciliations %d verifications %d completions", reconciled, verified, done)
	}
	assertGaps := func(want string) {
		t.Helper()
		var got string
		err := f.db.QueryRow(t.Context(), `SELECT coalesce(string_agg(event,',' ORDER BY id),'')
			FROM containment_audit WHERE operation_id=$1 AND event IN ('gap_opened','gap_closed')`, f.intent.OperationID).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("gap transitions %q, want %q (%v)", got, want, err)
		}
	}
	assertGaps("gap_opened,gap_closed")
	for range 2 {
		partial := f.evidence(t)
		partial.Controls = nil
		if report := f.record(t, f.signed(t, partial)); report.Contained || len(report.Gaps) == 0 {
			t.Fatal("missing renewed verification gap")
		}
		assertGaps("gap_opened,gap_closed,gap_opened")
	}
	for range 2 {
		if report := f.record(t, f.signed(t, f.evidence(t))); !report.Contained || !report.Reconciliation {
			t.Fatal("missing fresh verification")
		}
		assertGaps("gap_opened,gap_closed,gap_opened,gap_closed")
	}
}

func TestM6AuditStopJournalOutage(t *testing.T) {
	f := m6AdmissionNew(t)
	mustExec(t, f.db, "ALTER TABLE containment_audit ADD CONSTRAINT fixture_stop_outage CHECK(event<>'stop') NOT VALID")
	s, err := f.stop(f.admin, 1, c.Stop, "")
	if err != nil || !s.Active || s.Generation != 2 {
		t.Fatal("journal outage prevented stop", err)
	}
	if count(t, f.db, `SELECT count(*) FROM containment_stop_state s JOIN containment_stop_events e ON s.stop_event_id=e.id
		WHERE s.audit_pending AND s.active AND e.phase='stop' AND e.actor_id=$1`, f.admin.OperatorID) != 1 {
		t.Fatal("missing independent receipt or pending marker")
	}
	mustExec(t, f.db, "ALTER TABLE containment_audit DROP CONSTRAINT fixture_stop_outage")
	m6Review(t, f, 2)
	if _, err = f.stop(f.first, 2, c.ProposeRearm, ""); err == nil {
		t.Fatal("unreconciled journal outage allowed rearm")
	}
}

func TestM6AuditPublicationOrder(t *testing.T) {
	f := newDispatchFixture(t)
	if err := f.begin(t); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	receipt := f.receipt(t)
	first, err := f.broker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(ctx)
	if _, err = first.Exec(ctx, "SELECT containment_dispatch_record($1,$2)", f.i.Execution, receipt); err != nil {
		t.Fatal(err)
	}
	second, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Rollback(ctx)
	// NO KEY UPDATE conflicts with the case writer, but is compatible with
	// the KEY SHARE lock acquired by the case_events foreign key alone.
	if _, err = second.Exec(ctx, "SELECT FROM cases WHERE id=$1 FOR NO KEY UPDATE NOWAIT", f.caseID); sqlState(err) != "55P03" {
		t.Fatal("later publication overtook the pending receipt", err)
	}
	if err = second.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err = first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.Exec(ctx, "SELECT FROM cases WHERE id=$1 FOR NO KEY UPDATE NOWAIT", f.caseID); err != nil {
		t.Fatal("publication lock outlived commit", err)
	}
}

func m6ApplyReader(t *testing.T, f *m6Fixture) m6Human {
	t.Helper()
	id, token := ledger.NewID(), ledger.NewID()
	mustExec(t, f.db, "INSERT INTO operators(id,name) VALUES($1,'example-apply-reader')", id)
	mustExec(t, f.db, `INSERT INTO sessions(id,operator_id,token_hash,created_at,expires_at)
		VALUES(gen_random_uuid(),$1,$2,now(),now()+interval '10 minutes')`, id, auth.HashToken(token))
	mustExec(t, f.db, `INSERT INTO containment_members(case_id,operator_id,human_id,named_human,expires_at)
		VALUES($1,$2,gen_random_uuid(),true,now()+interval '10 minutes')`, f.caseID, id)
	mustExec(t, f.db, `INSERT INTO reach_memberships(case_id,target_id,profile_id,actor_id,revision,can_request,can_approve,operation)
		VALUES($1,'fixture','brokered:fixture',$2,1,true,false,'read')`, f.caseID, id)
	right := f.right
	right.OperatorID = id
	if err := f.db.SetContainmentDelegation(f.admin.Context, f.caseID, f.admin.Actor, right); err != nil {
		t.Fatal(err)
	}
	return m6Human{ledger.WithContainmentSession(t.Context(), token), c.Actor{OperatorID: id}}
}

func TestM6AuditSupersededPreview(t *testing.T) {
	f := m6New(t)
	f.register(t)
	in := f.preview(t)
	mustExec(t, f.db, "UPDATE containment_inventory SET scope=jsonb_set(scope,'{Connected}','false')")
	if err := f.decide(f.first, in, f.sign); err == nil {
		t.Fatal("accepted drift")
	}
	if count(t, f.db, `SELECT count(*) FROM containment_audit h JOIN containment_requests q ON q.id=h.request_id
		WHERE h.event='preview_retired' AND h.actor=$1 AND h.revision=$2 AND h.digest=$3 AND length(h.policy_digest)=64
		AND h.authority_revision=1 AND q.revision=h.revision+1 AND q.preview IS NULL`, f.first.OperatorID, in.Revision, hex.EncodeToString(in.Digest[:])) != 1 {
		t.Fatal("lost retired preview facts")
	}
}

func TestM6AuditSameCaseTargetIsolation(t *testing.T) {
	f := m6AdmissionNew(t)
	f.register(t)
	m6ReadAccess(t, f.m6Fixture)
	allowed := f.preview(t)
	other := f.target(t, false, c.Apply, false, "")
	other.register(t)
	blocked := other.preview(t)
	q, api := f.first, f.roles.API
	mustExec(t, f.db, "UPDATE containment_delegations SET expires_at=now() WHERE operator_id=$1 AND target_id=$2", q.OperatorID, other.in.Target.ID)
	if _, err := api.ContainmentHistory(q.Context, f.caseID, allowed.RequestID, q.OperatorID); err != nil ||
		!api.ContainmentEventVisible(q.Context, f.caseID, q.OperatorID, allowed.RequestID) {
		t.Fatal("lost the authorized target", err)
	}
	if _, _, _, err := api.ContainmentRequest(q.Context, f.caseID, allowed.RequestID, q.OperatorID); err != nil {
		t.Fatal(err)
	}
	if _, err := api.ContainmentHistory(q.Context, f.caseID, blocked.RequestID, q.OperatorID); !errors.Is(err, ledger.ErrNotFound) {
		t.Error("history crossed targets", err)
	}
	if api.ContainmentEventVisible(q.Context, f.caseID, q.OperatorID, blocked.RequestID) {
		t.Error("event crossed targets")
	}
	if _, _, _, err := api.ContainmentRequest(q.Context, f.caseID, blocked.RequestID, q.OperatorID); !errors.Is(err, ledger.ErrNotFound) {
		t.Error("request crossed targets", err)
	}
}

func TestM6AuditEvidenceVisibility(t *testing.T) {
	f := m6AdmissionNew(t)
	other := f.target(t, false, c.Apply, true, "")
	visible, sealed, foreign := ledger.NewID(), ledger.NewID(), ledger.NewID()
	m6VisibleEvidence(t, f.m6Fixture, visible)
	m6VisibleEvidence(t, f.m6Fixture, sealed)
	m6VisibleEvidence(t, other.m6Fixture, foreign)
	mustExec(t, f.db, "INSERT INTO brokered_artifacts(case_id,sha256,size_bytes,restricted) VALUES($1,$2,12,true)", f.caseID, hashOf(sealed))
	f.state.EvidenceIDs = []string{sealed, foreign, visible, "example-evidence", ledger.NewID()}
	f.in.EvidenceIDs = f.state.EvidenceIDs
	mustExec(t, f.db, "UPDATE containment_inventory SET observed=$1 WHERE id=$2", f.state, f.reg.ReceiptID)
	mustExec(t, f.db, "INSERT INTO containment_admission_profiles(receipt) SELECT receipt FROM containment_inventory WHERE id=$1", f.reg.ReceiptID)
	f.register(t)
	m6ReadAccess(t, f.m6Fixture)
	q, api := f.requester, f.roles.API
	v, err := f.db.ProposeContainment(q.Context, f.caseID, q.Actor, f.in)
	if err != nil {
		t.Fatal(err)
	}
	choices, _, err := api.ContainmentChoices(q.Context, f.caseID, q.OperatorID, nil, 10)
	if err != nil || len(choices) != 1 || !slices.Equal(choices[0].EvidenceIDs, []string{visible}) {
		t.Error("choice ignored evidence visibility", choices, err)
	}
	rows, err := api.ContainmentHistory(q.Context, f.caseID, v.Preview.Input.RequestID, q.OperatorID)
	if err != nil || len(rows) != 1 || !slices.Equal(rows[0].EvidenceIDs, []string{visible}) {
		t.Error("history ignored evidence visibility", rows, err)
	}
	if count(t, f.db, "SELECT count(*) FROM containment_audit WHERE event='proposed' AND evidence_ids=$1::jsonb", v.Preview.Input.Proposal.EvidenceIDs) != 1 {
		t.Fatal("projection altered restricted custody evidence")
	}
}

func TestM6AuditBoundedRefusals(t *testing.T) {
	f := m6New(t)
	f.register(t)
	m6ReadAccess(t, f)
	api, q := f.roles.API, f.first
	refuse := func(id string, who m6Human) {
		t.Helper()
		if err := api.RecordContainmentRefusal(who.Context, id, who.OperatorID); err != nil {
			t.Fatal(err)
		}
	}
	nonmember, err := f.db.CreateCase(t.Context(), f.admin.OperatorID, "example-admin", "nonmember")
	if err != nil {
		t.Fatal(err)
	}
	for range 12 {
		refuse(ledger.NewID(), q)
		refuse(nonmember.ID, q)
	}
	if count(t, f.db, "SELECT count(*) FROM containment_audit WHERE event='scope_denied'") != 0 {
		t.Error("arbitrary URLs grew the journal")
	}
	if count(t, f.db, "SELECT count(*) FROM containment_refusal_counts WHERE operator_id=$1 AND attempts BETWEEN 1 AND 24", q.OperatorID) != 1 {
		t.Fatal("missing bounded operator counter")
	}
	mustExec(t, f.db, "UPDATE containment_refusal_counts SET bucket=bucket-interval '2 minutes'")
	refuse(ledger.NewID(), q)
	if count(t, f.db, "SELECT count(*) FROM containment_refusal_counts WHERE attempts=1") != 1 {
		t.Fatal("counter did not reset")
	}
	refuse(f.caseID, m6Human{f.second.Context, q.Actor})
	if count(t, f.db, "SELECT count(*) FROM containment_audit WHERE event='scope_denied'") != 0 {
		t.Fatal("mismatched session recorded a refusal")
	}
	in := f.preview(t)
	in.Digest[0]++
	for range 12 {
		refuse(f.caseID, q)
		refuse(f.caseID, f.second)
		if f.decide(q, in, f.sign) == nil {
			t.Fatal("accepted stale digest")
		}
	}
	if count(t, f.db, `SELECT count(DISTINCT actor) FROM containment_audit WHERE event='scope_denied' AND case_id=$1 AND session_id IS NOT NULL`, f.caseID) != 2 ||
		count(t, f.db, "SELECT count(*) FROM containment_audit WHERE event='drift' AND actor=$1 AND case_id=$2", q.OperatorID, f.caseID) == 0 {
		t.Fatal("lost per-operator refusal or distinct drift")
	}
	if count(t, f.db, `SELECT count(*) FROM (SELECT FROM containment_audit WHERE event IN ('scope_denied','drift')
		GROUP BY actor,event,case_id,date_trunc('minute',source_at) HAVING count(*)>1) duplicates`) != 0 ||
		count(t, f.db, `SELECT count(*) FROM (SELECT FROM audit_log WHERE action='containment.drift'
		GROUP BY actor,detail->>'case_id',date_trunc('minute',at) HAVING count(*)>1) duplicates`) != 0 {
		t.Fatal("repeated refusal flooded audit storage")
	}
}

func TestM6AuditRepairRequiresTwoOperators(t *testing.T) {
	f := m6AdmissionNew(t)
	mustExec(t, f.db, "ALTER TABLE containment_audit ADD CONSTRAINT fixture_stop_outage CHECK(event<>'stop') NOT VALID")
	m6Switch(t, f, 1, c.Stop, "")
	// Include an earlier retained switch receipt lacking a journal entry.
	mustExec(t, f.db, `INSERT INTO containment_stop_events(at,actor_id,generation,phase,incarnation)
		SELECT at-interval '1 minute',actor_id,1,'stop','fixture-old' FROM containment_stop_events WHERE phase='stop'`)
	mustExec(t, f.db, "ALTER TABLE containment_audit DROP CONSTRAINT fixture_stop_outage")
	m6Review(t, f, 2)
	deny := func(who m6Human, phase c.StopPhase, proposal string) {
		t.Helper()
		if _, err := f.stop(who, 2, phase, proposal); err == nil {
			t.Fatalf("unauthorized %s", phase)
		}
	}
	deny(f.requester, "propose_audit_repair", "")
	p, err := f.stop(f.first, 2, "propose_audit_repair", "")
	if err != nil || !p.Active || p.Generation != 2 || !ledger.ValidID(p.ProposalID) {
		t.Fatal("repair proposal unavailable", err)
	}
	deny(f.first, "audit_repair", p.ProposalID)
	deny(f.second, "audit_repair", p.ProposalID)
	deny(f.admin, c.Rearm, p.ProposalID)
	mustExec(t, f.db, "UPDATE containment_stop_operators SET can_rearm=false WHERE operator_id=$1", f.first.OperatorID)
	deny(f.admin, "audit_repair", p.ProposalID)
	mustExec(t, f.db, "UPDATE containment_stop_operators SET can_rearm=true WHERE operator_id=$1", f.first.OperatorID)
	mustExec(t, f.db, "ALTER TABLE containment_audit ADD CONSTRAINT fixture_backfill_outage CHECK(event<>'stop') NOT VALID")
	deny(f.admin, "audit_repair", p.ProposalID)
	mustExec(t, f.db, "ALTER TABLE containment_audit DROP CONSTRAINT fixture_backfill_outage")
	mustExec(t, f.db, "ALTER TABLE containment_audit ADD CONSTRAINT fixture_repair_outage CHECK(event<>'audit_repair') NOT VALID")
	deny(f.admin, "audit_repair", p.ProposalID)
	mustExec(t, f.db, "ALTER TABLE containment_audit DROP CONSTRAINT fixture_repair_outage")
	if count(t, f.db, "SELECT count(*) FROM containment_stop_state WHERE active AND audit_pending AND generation=2") != 1 {
		t.Fatal("failed repair removed the fence")
	}
	s, err := f.stop(f.admin, 2, "audit_repair", p.ProposalID)
	if err != nil || !s.Active || s.Generation != 2 ||
		count(t, f.db, "SELECT count(*) FROM containment_stop_state WHERE active AND NOT audit_pending AND generation=2") != 1 ||
		count(t, f.db, `SELECT count(*) FROM containment_audit h JOIN containment_stop_events e ON h.cause=e.id::text
			WHERE h.event='stop' AND e.phase='stop' AND h.source_at=e.at AND h.actor=e.actor_id::text AND h.reconciliation`) != 2 ||
		count(t, f.db, `SELECT count(*) FROM containment_audit h JOIN containment_stop_events e ON h.cause=e.id::text
			WHERE e.proposal_id=$1 AND e.phase=h.event AND h.actor=e.actor_id::text AND h.stop_generation=2`, p.ProposalID) != 2 {
		t.Fatal("repair did not preserve the stop and both votes", err)
	}
	deny(f.admin, "audit_repair", p.ProposalID)
	deny(f.admin, c.Rearm, p.ProposalID)
	deny(f.first, "propose_audit_repair", "")
	r := m6Switch(t, f, 2, c.ProposeRearm, "")
	m6Switch(t, f, 2, c.Rearm, r.ProposalID)
}

func TestM6AuditFunctionPrivileges(t *testing.T) {
	f := m6New(t)
	for _, role := range slices.Concat(ledger.ServiceRoles, []string{ledger.RoleConnectors, ledger.RoleCustody,
		ledger.RoleNormalizer, ledger.RoleScanner, ledger.RoleBriefs, ledger.RoleBriefWorker, ledger.RoleScopedWorker,
		ledger.RoleExecutor, ledger.RoleContainmentObserver, ledger.RoleContainmentBroker, ledger.RoleContainmentVerifier}) {
		if n := count(t, f.db, `SELECT count(*) FROM pg_proc p WHERE p.pronamespace=current_schema()::regnamespace
			AND p.proname IN ('containment_capture','containment_rights','containment_read','containment_refusal',
				'containment_visible_evidence','containment_audit_link','containment_audit_digest','containment_audit_valid','containment_stop')
			AND has_function_privilege($1::name,p.oid,'EXECUTE')=($1::name='fartex_api' AND p.proname IN ('containment_read','containment_refusal','containment_stop'))
			AND NOT has_function_privilege($1::name,p.oid,'EXECUTE WITH GRANT OPTION')
			AND format('search_path=pg_catalog, %I, pg_temp',current_schema())=ANY(p.proconfig)
			AND NOT EXISTS (SELECT FROM aclexplode(coalesce(p.proacl,acldefault('f',p.proowner))) acl
				WHERE acl.grantee=0 AND acl.privilege_type='EXECUTE')`, role); n != 9 {
			t.Errorf("%s: %d/9 functions have the expected grants and search path", role, n)
		}
	}
}

func TestM6AuditScopedFailureClassification(t *testing.T) {
	f := m6New(t)
	f.register(t)
	m6ReadAccess(t, f)
	in := f.preview(t)
	q := f.first
	scope, err := f.roles.API.ContainmentScope(q.Context, f.caseID, q.OperatorID)
	if err != nil {
		t.Fatal(err)
	}
	q.Context = ledger.WithContainmentAccess(q.Context, scope, nil)
	check := func(err error) {
		t.Helper()
		if !errors.Is(err, ledger.ErrContainmentUnavailable) || errors.Is(err, reach.ErrContainmentDenied) || strings.Contains(err.Error(), "fixture-private") {
			t.Errorf("operational failure incorrectly classified or leaked: %v", err)
		}
	}
	check(f.decide(q, in, func(context.Context, c.Grant) ([]byte, error) { panic("fixture-private") }))
	check(f.decide(q, in, func(context.Context, c.Grant) ([]byte, error) { return nil, errors.New("fixture-private") }))
	mustExec(t, f.db, `ALTER TABLE containment_audit ADD CONSTRAINT "fixture-private" CHECK(event<>'approved') NOT VALID`)
	check(f.decide(q, in, f.sign))
	cancelled, cancel := context.WithCancel(q.Context)
	cancel()
	q.Context = cancelled
	check(f.decide(q, in, f.sign))
	f.rows(t, 0, 0, 0)
}

func TestM6AuditPageRechecksObservation(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	m6ReadAccess(t, f.m6Fixture)
	if !f.record(t, f.signed(t, f.evidence(t))).Contained {
		t.Fatal("missing initial verification")
	}
	page := func(want bool) {
		t.Helper()
		q := f.first
		views, _, err := f.roles.API.ContainmentViews(q.Context, f.caseID, q.OperatorID, nil, 10)
		if err != nil || len(views) != 1 || views[0].Verdict.Contained != want ||
			(!want && (views[0].CanRecover || views[0].State != "unknown" || !slices.Contains(views[0].Verdict.Gaps, "observation_unavailable"))) {
			t.Fatalf("unexpected page assessment, want contained=%v, err=%v", want, err)
		}
	}
	page(true)
	mustExec(t, f.db, "ALTER TABLE containment_observations DISABLE TRIGGER containment_observations_immutable")
	mustExec(t, f.db, `UPDATE containment_observations SET report=report||'{"unrecognized":1}'::jsonb`)
	page(false)
	mustExec(t, f.db, "UPDATE containment_observations SET report=report-'unrecognized',verdict_digest=sha256('fixture'::bytea)")
	page(false)
}
