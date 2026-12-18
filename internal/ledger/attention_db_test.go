package ledger_test

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestM4AttentionScopeAndRank(t *testing.T) {
	ctx := t.Context()
	roles := ledgertest.OpenRoles(t)
	f := newReachFixture(t, roles)
	caseID, actor := f.scope.CaseID, f.approver.ID
	read := func(actorID, id, cursor string, limit int) ledger.AttentionPage {
		t.Helper()
		page, err := roles.API.ReadAttention(ctx, actorID, id, cursor, limit)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	req := f.request(t, f.scope)
	if p := read(f.requester.ID, "", "", 1); len(p.Items) != 0 || p.NextCursor != "" {
		t.Fatal("requester saw an approval")
	}
	if _, err := roles.API.ReadAttention(ctx, ledger.NewID(), caseID, "", 1); !errors.Is(err, ledger.ErrNotFound) {
		t.Fatalf("foreign case %v", err)
	}
	p := read(actor, caseID, "", 1)
	if len(p.Items) != 1 || p.Items[0].TargetID != req.ID || p.Items[0].Kind != "approval" || p.Items[0].Revision != ledger.GraphRevision(req.Revision) || p.Items[0].DueAt == nil || !p.Items[0].DueAt.Equal(f.scope.ExpiresAt) || !p.Items[0].Interrupt {
		t.Fatal("missing scoped pending approval")
	}
	second := f.request(t, f.scope)
	first := read(actor, "", "", 1)
	if first.NextCursor == "" || first.Items[0].ID != p.Items[0].ID {
		t.Fatal("oldest approval first")
	}
	if next := read(actor, "", first.NextCursor, 1); len(next.Items) != 1 || next.Items[0].TargetID != second.ID || next.NextCursor != "" {
		t.Fatal("bad second page")
	}
	reject := func(actorID, id, cursor string) {
		t.Helper()
		page, err := roles.API.ReadAttention(ctx, actorID, id, cursor, 1)
		if !errors.Is(err, ledger.ErrGraphReset) || len(page.Items) != 0 || page.NextCursor != "" {
			t.Fatalf("cursor escaped scope: %v", err)
		}
	}
	raw, err := base64.RawURLEncoding.DecodeString(first.NextCursor)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 1
	reject(actor, "", base64.RawURLEncoding.EncodeToString(raw))
	reject(actor, caseID, first.NextCursor)
	reject(f.requester.ID, "", first.NextCursor)
	reject(actor, "", first.NextCursor+"x")
	if p, err := roles.API.ReadAttention(ctx, actor, "", first.NextCursor, 2); !errors.Is(err, ledger.ErrGraphReset) || len(p.Items) != 0 || p.NextCursor != "" {
		t.Fatalf("cursor survived limit change: %v", err)
	}
	f.approve(t, req)
	reject(actor, "", first.NextCursor)
	if _, err := f.service.ApproveReach(ctx, caseID, req.ID, req.Revision, f.approver); err == nil {
		t.Fatal("review replayed")
	}
	if p := read(actor, "", "", 5); len(p.Items) != 1 || p.Items[0].TargetID != second.ID {
		t.Fatal("completed action retained")
	}
	mustExec(t, roles.Owner, "UPDATE reach_targets SET authority=jsonb_set(authority,'{scope,target,revision}','2') WHERE case_id=$1", caseID)
	if p := read(actor, "", "", 5); len(p.Items) != 0 {
		t.Fatal("stale target retained")
	}
	mustExec(t, roles.Owner, "DELETE FROM reach_memberships WHERE case_id=$1 AND actor_id=$2", caseID, actor)
	if _, err := roles.API.ReadAttention(ctx, actor, caseID, "", 1); !errors.Is(err, ledger.ErrNotFound) {
		t.Fatalf("revoked case %v", err)
	}
}

func TestM4AttentionDisputes(t *testing.T) {
	r := ledgertest.OpenRoles(t)
	c, a := assertionFixture(t, r.Owner)
	read := func() []ledger.AttentionItem {
		p, err := r.API.ReadAttention(t.Context(), c.CreatedBy, "", "", 10)
		if err != nil {
			t.Fatal(err)
		}
		return p.Items
	}
	a.Review = "disputed"
	recordAssertion(t, r.API, c, a)
	if len(read()) != 0 {
		t.Fatal("bare dispute counted")
	}
	a.Certainty = "inferred"
	a.Reason = &ledger.Reasoning{RuleID: "contradiction", Version: "v1", Explanation: "conflicting observations", Premises: []ledger.SupportRef{assertionSource(t, r.Owner, c)}}
	a.ID, a.IdempotencyKey = ledger.NewID(), ledger.NewID()
	b := a
	b.ID, b.IdempotencyKey = ledger.NewID(), ledger.NewID()
	rev, err := r.API.RecordAssertions(t.Context(), c.ID, c.CreatedBy, []ledger.AssertionInput{a, b})
	if err != nil {
		t.Fatal(err)
	}
	items := read()
	if len(items) != 2 || items[0].Kind != "contradiction" || items[0].Revision != rev || !items[0].OpenedAt.Equal(items[1].OpenedAt) || items[0].ID >= items[1].ID || items[0].DueAt != nil || items[0].Interrupt {
		t.Fatal("dispute rank or tie order")
	}
	a.Expected, a.IdempotencyKey, a.Review = rev, ledger.NewID(), "accepted"
	recordAssertion(t, r.API, c, a)
	if items := read(); len(items) != 1 || items[0].TargetID != b.ID {
		t.Fatal("accepted dispute remained")
	}
	// Withdraw a premise between the snapshot and the final scope check.
	cfg := r.RoleConfig(ledger.RoleAPI)
	acquires := 0
	cfg.PrepareConn = func(ctx context.Context, _ *pgx.Conn) (bool, error) {
		acquires++
		if acquires == 2 {
			_, err := r.Owner.Exec(ctx, "DELETE FROM analysis_readers WHERE evidence_id=$1", b.Reason.Premises[0].EvidenceID)
			return true, err
		}
		return true, nil
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := &ledger.DB{Pool: pool}
	if p, err := db.ReadAttention(t.Context(), c.CreatedBy, "", "", 10); !errors.Is(err, ledger.ErrGraphReset) || len(p.Items) != 0 || p.NextCursor != "" {
		t.Fatalf("premise revoked during read: %v", err)
	}
	if len(read()) != 0 {
		t.Fatal("hidden premise disclosed")
	}
}

func TestM4AttentionClosedAndExpired(t *testing.T) {
	r := ledgertest.OpenRoles(t)
	f := newReachFixture(t, r)
	req := f.request(t, f.scope)
	mustExec(t, r.Owner, `INSERT INTO reach_requests(id,case_id,requester_id,requester_revision,authority_record,authority_digest,source_owner,scope,expires_at,reason,at)
		SELECT $2,case_id,requester_id,requester_revision,authority_record,authority_digest,source_owner,
		    jsonb_set(scope,'{expires_at}',to_jsonb(now()-interval '1 minute')),now()-interval '1 minute',reason,at
		FROM reach_requests WHERE id=$1`, req.ID, ledger.NewID())
	if p, err := r.API.ReadAttention(t.Context(), f.approver.ID, "", "", 10); err != nil || len(p.Items) != 1 || p.Items[0].TargetID != req.ID {
		t.Fatalf("expired approval in list: %v", err)
	}
	c, a := assertionFixture(t, r.Owner)
	a.Review, a.Certainty = "disputed", "inferred"
	a.Reason = &ledger.Reasoning{RuleID: "contradiction", Version: "v1", Explanation: "conflict", Premises: a.Evidence}
	recordAssertion(t, r.API, c, a)
	if p, err := r.API.ReadAttention(t.Context(), c.CreatedBy, "", "", 10); err != nil || len(p.Items) != 1 {
		t.Fatalf("missing open dispute: %v", err)
	}
	mustExec(t, r.Owner, "UPDATE cases SET status='closed'")
	if p, err := r.API.ReadAttention(t.Context(), c.CreatedBy, c.ID, "", 10); err != nil || len(p.Items) != 0 {
		t.Fatalf("closed scoped dispute: %v", err)
	}
	for _, actor := range []string{c.CreatedBy, f.approver.ID} {
		if p, err := r.API.ReadAttention(t.Context(), actor, "", "", 10); err != nil || len(p.Items) != 0 || p.NextCursor != "" {
			t.Fatalf("closed case in list: %v", err)
		}
	}
}

func TestM4AttentionThresholdPaging(t *testing.T) {
	r := ledgertest.OpenRoles(t)
	f := newReachFixture(t, r)
	later := f.scope
	later.ExpiresAt = later.ExpiresAt.Add(10 * time.Minute)
	oldest := f.request(t, later)
	var crossing time.Time
	if err := r.Owner.QueryRow(t.Context(), "SELECT date_trunc('second',clock_timestamp()) + interval '2 seconds'").Scan(&crossing); err != nil {
		t.Fatal(err)
	}
	later.ExpiresAt = crossing.UTC().Add(5 * time.Minute)
	newer := f.request(t, later)
	read := func(cursor string) ledger.AttentionPage {
		t.Helper()
		p, err := r.API.ReadAttention(t.Context(), f.approver.ID, "", cursor, 1)
		if err != nil || len(p.Items) != 1 {
			t.Fatalf("threshold page: %v", err)
		}
		return p
	}
	first := read("")
	if first.NextCursor == "" || first.Items[0].TargetID != oldest.ID {
		t.Fatal("expected oldest before threshold")
	}
	mustExec(t, r.Owner, "SELECT pg_sleep(GREATEST(0,extract(epoch FROM ($1::timestamptz-clock_timestamp()))))", crossing)
	if p := read(""); p.Items[0].TargetID != newer.ID || !p.Items[0].Interrupt {
		t.Fatal("fresh first page did not re-rank")
	}
	if p := read(first.NextCursor); p.Items[0].TargetID != newer.ID || !p.Items[0].Interrupt || p.NextCursor != "" {
		t.Fatal("threshold skipped or repeated a decision")
	}
}

func TestM4AttentionMemberPrefilter(t *testing.T) {
	r := ledgertest.OpenRoles(t)
	f := newReachFixture(t, r)
	f.request(t, f.scope)
	_, _ = assertionFixture(t, r.Owner)
	// The actor is a member only of the registered case.
	mustExec(t, r.Owner, `CREATE OR REPLACE FUNCTION reach_case_access(p_case uuid,p_actor uuid)
		RETURNS TABLE(registered boolean,fingerprint text) LANGUAGE plpgsql STABLE SECURITY DEFINER AS $$
		BEGIN
			IF NOT EXISTS (SELECT FROM reach_cases WHERE case_id=p_case) THEN
				RAISE EXCEPTION 'fingerprint work for a nonmember';
			END IF;
			RETURN QUERY SELECT true,'fixture'::text;
		END $$`)
	if p, err := r.API.ReadAttention(t.Context(), f.approver.ID, "", "", 10); err != nil || len(p.Items) != 1 {
		t.Fatalf("member prefilter: %v", err)
	}
	// A warm list read should skip even discovery work for the foreign case.
	mustExec(t, r.Owner, `CREATE OR REPLACE FUNCTION graph_visible(p_case uuid,p_actor uuid,p_evidence uuid)
		RETURNS boolean LANGUAGE plpgsql STABLE SECURITY DEFINER AS $$
		BEGIN
			IF NOT EXISTS (SELECT FROM reach_cases WHERE case_id=p_case) THEN
				RAISE EXCEPTION 'graph work for a nonmember';
			END IF;
			RETURN true;
		END $$`)
	if p, err := r.API.ReadAttention(t.Context(), f.approver.ID, "", "", 10); err != nil || len(p.Items) != 1 {
		t.Fatalf("candidate cache: %v", err)
	}
}

func TestM4AttentionHandoff(t *testing.T) {
	f := m5Fixture(t)
	api := ledgertest.RolesFor(t, f.admin).API
	read := func() []ledger.AttentionItem {
		p, err := api.ReadAttention(t.Context(), f.actor, f.caseID, "", 10)
		if err != nil {
			t.Fatal(err)
		}
		return p.Items
	}
	if len(read()) != 0 {
		t.Fatal("passive agent counted")
	}
	h := ledger.AgentHandoff{Reason: "unavailable", NextAction: "review"}
	if err := ledgertest.OpenScopedWorker(t, f.admin).PauseAgentRun(t.Context(), f.turn(t, f.lead).Lease, h); err != nil {
		t.Fatal(err)
	}
	if p := read(); len(p) != 1 || p[0].Kind != "blocked_agent" || p[0].TargetID != f.lead || p[0].Interrupt || p[0].DueAt != nil {
		t.Fatal("explicit handoff missing")
	}
	mustExec(t, f.admin, "UPDATE agent_authorities SET revoked=true")
	if len(read()) != 0 {
		t.Fatal("revoked handoff remained")
	}
}

func TestM4AttentionMixedCases(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	f := newReachFixture(t, roles)
	ctx := t.Context()
	actor := f.approver.ID
	other, err := roles.API.CreateCase(ctx, actor, "fixture approver", "Other review")
	if err != nil {
		t.Fatal(err)
	}
	ref := assertionSource(t, roles.Owner, other)
	a := ledger.AssertionInput{ID: ledger.NewID(), IdempotencyKey: ledger.NewID(), Predicate: "started", Certainty: "inferred", Review: "disputed", SourceID: assertionEntity(t, roles.Owner, other.ID, "process"), TargetID: assertionEntity(t, roles.Owner, other.ID, "process"), Evidence: []ledger.SupportRef{ref}, Reason: &ledger.Reasoning{RuleID: "contradiction", Version: "v1", Explanation: "conflicting observations", Premises: []ledger.SupportRef{ref}}}
	recordAssertion(t, roles.API, other, a)
	later := f.scope
	later.ExpiresAt = later.ExpiresAt.Add(10 * time.Minute)
	ordinary := f.request(t, later)
	critical := f.request(t, f.scope)
	page, err := roles.API.ReadAttention(ctx, actor, "", "", 10)
	if err != nil || len(page.Items) != 3 || page.Items[0].TargetID != critical.ID || page.Items[1].TargetID != ordinary.ID || page.Items[1].Interrupt || page.Items[2].TargetID != a.ID {
		t.Fatalf("wrong cross-case urgency or impact: %v", err)
	}
	first, err := roles.API.ReadAttention(ctx, actor, "", "", 1)
	if err != nil || first.NextCursor == "" {
		t.Fatal("missing cursor")
	}
	mustExec(t, roles.Owner, "UPDATE operators SET investigator=false WHERE id=$1", actor)
	for _, id := range []string{f.scope.CaseID, ""} {
		p, err := roles.API.ReadAttention(ctx, actor, id, "", 10)
		if err != nil || len(p.Items) != 2 || p.Items[0].TargetID != critical.ID || p.Items[1].TargetID != ordinary.ID {
			t.Fatalf("reach-only access: %v", err)
		}
	}
	if _, err := roles.API.ReadAttention(ctx, actor, "", first.NextCursor, 1); !errors.Is(err, ledger.ErrGraphReset) {
		t.Fatal("cursor survived loss of graph access")
	}
	mustExec(t, roles.Owner, "UPDATE operators SET disabled_at=clock_timestamp() WHERE id=$1", actor)
	if p, err := roles.API.ReadAttention(ctx, actor, "", "", 10); err != nil || len(p.Items) != 0 {
		t.Fatalf("disabled operator: %v", err)
	}
}
