package ledger_test

import (
	"errors"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestM5RosterLedgerFence(t *testing.T) {
	ctx := t.Context()
	f, roles, lead, spawn := treeFixture(t)
	api := roles.API
	original := f.turn(t, lead.RunID).Scope
	if _, _, err := api.AgentRosterPage(ctx, f.caseID, nil, 1); err == nil {
		t.Fatal("unbound request read roster")
	}
	old, err := api.AgentRosterRun(ctx, lead.RunID, f.actor)
	if err != nil || old.Objective != "triage" || old.Provider != "" || old.Revision == "" {
		t.Fatal("unserved lead", old, err)
	}
	child, _, err := roles.Scoped.SpawnAgentRun(ctx, lead, spawn)
	if err != nil {
		t.Fatal(err)
	}
	rows, more, err := api.AgentRosterPageForActor(ctx, f.caseID, f.actor, nil, 1)
	if err != nil || !more || len(rows) != 1 || rows[0].ID != lead.RunID {
		t.Fatal("first page", rows, more, err)
	}
	key := &ledger.PageKey{At: rows[0].CreatedAt, ID: rows[0].ID}
	page, more, err := api.AgentRosterPageForActor(ctx, f.caseID, f.actor, key, 1)
	if err != nil || more || len(page) != 1 || page[0].ID != child.ID || page[0].ParentID != lead.RunID || page[0].Status != "queued" {
		t.Fatal("second page", page, more, err)
	}
	in := ledger.AgentRedirect{ExpectedRevision: old.Revision, PlaybookStep: "triage", Sources: spawn.Scope.Sources}
	if _, err := api.RedirectAgentRun(ctx, f.caseID, lead.RunID, f.actor, in); !errors.Is(err, ledger.ErrAgentRevision) {
		t.Fatal("child creation did not invalidate root revision", err)
	}
	in.ExpectedRevision = rows[0].Revision
	for _, bad := range []ledger.AgentRedirect{
		{ExpectedRevision: in.ExpectedRevision, PlaybookStep: "identity"},
		{ExpectedRevision: in.ExpectedRevision, PlaybookStep: "triage", Sources: []string{}},
		{ExpectedRevision: in.ExpectedRevision, PlaybookStep: "triage", Entities: []string{ledger.NewID()}},
		{ExpectedRevision: in.ExpectedRevision, PlaybookStep: "triage", Tools: []string{"outside"}},
	} {
		if _, err := api.RedirectAgentRun(ctx, f.caseID, lead.RunID, f.actor, bad); err == nil {
			t.Fatal("accepted invalid redirect", bad)
		}
	}
	if _, err := api.RedirectAgentRun(ctx, ledger.NewID(), lead.RunID, f.actor, in); err == nil {
		t.Fatal("cross-case redirect")
	}
	if _, err := api.RedirectAgentRun(ctx, f.caseID, lead.RunID, ledger.NewID(), in); err == nil {
		t.Fatal("cross-actor redirect")
	}
	results := make(chan ledger.AgentRun, 2)
	for range 2 {
		go func() {
			next, _ := api.RedirectAgentRun(ctx, f.caseID, lead.RunID, f.actor, in)
			results <- next
		}()
	}
	a, b := <-results, <-results
	if (a.ID == "") == (b.ID == "") {
		t.Fatal("expected one committed redirect", a, b)
	}
	if a.ID == "" {
		a = b
	}
	next := f.turn(t, a.ID)
	if next.Lease.EpochID != f.epoch || !next.Lease.Deadline.Equal(lead.Deadline) ||
		len(next.Scope.Sources) != 1 || next.Scope.Sources[0] != in.Sources[0] ||
		count(t, f.admin, "SELECT count(*) FROM agent_workers WHERE active") != 1 ||
		count(t, f.admin, "SELECT count(*) FROM agent_tree_jobs WHERE status='stopped'") != 1 ||
		count(t, f.admin, "SELECT count(*) FROM audit_log WHERE action='agent.redirect'") != 1 {
		t.Fatal("redirect lost scope, deadline, fence or audit")
	}
	if _, _, err := f.db.AgentLease(ctx, lead.RunID, lead.Generation); err == nil {
		t.Fatal("old lease usable")
	}
	if _, _, err := roles.Scoped.ClaimAgentChild(ctx, lead, child.ID); err == nil {
		t.Fatal("old child claimable")
	}
	rows, _, err = api.AgentRosterPage(ledger.WithAgentRosterActor(ctx, f.actor), f.caseID, nil, 10)
	if err != nil || len(rows) != 3 || rows[0].Status != "redirected" || rows[1].Status != "stopped" ||
		rows[2].PredecessorID != lead.RunID || rows[2].Status != "running" {
		t.Fatal("missing segment history", rows, err)
	}
	// These sources are still authorized for the epoch, but the analyst
	// deliberately narrowed this branch. A second fork cannot restore them.
	in.ExpectedRevision, in.Sources = rows[2].Revision, original.Sources
	if _, err := api.RedirectAgentRun(ctx, f.caseID, a.ID, f.actor, in); err == nil {
		t.Fatal("restored an excluded source on a second redirect")
	}
}

func TestM5RosterLedgerBudgetAndRevocation(t *testing.T) {
	ctx := t.Context()
	f := m5Fixture(t)
	api := ledgertest.RolesFor(t, f.admin).API
	mustExec(t, f.admin, "UPDATE agent_epochs SET max_attempts=1")
	a := f.turn(t, f.lead)
	a.Operation = "generate"
	id := f.reserve(t, a)
	if err := f.db.ConsumeAgentTurn(ctx, id, a.Digest); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SettleAgentTurn(ctx, id, ledger.AgentTurnReceipt{Disposition: "settled", Outcome: "success",
		InputTokens: 10, OutputTokens: 7, SpendMicros: 17}); err != nil {
		t.Fatal(err)
	}
	row, err := api.AgentRosterRun(ctx, f.lead, f.actor)
	if err != nil || row.Provider != "openai_compatible" || row.Model != "fixture" ||
		row.Attempts != 1 || row.TokensIn != 10 || row.TokensOut != 7 || row.Qualification != "unverified" {
		t.Fatal(row, err)
	}
	in := ledger.AgentRedirect{PlaybookStep: "triage", ExpectedRevision: row.Revision}
	if _, err := api.RedirectAgentRun(ctx, f.caseID, f.lead, f.actor, in); err == nil {
		t.Fatal("exhausted epoch redirected")
	}
	mustExec(t, f.admin, "UPDATE agent_epochs SET max_attempts=2")
	mustExec(t, f.admin, "UPDATE agent_authorities SET revoked=true")
	if _, _, err := api.AgentRosterPageForActor(ctx, f.caseID, f.actor, nil, 10); err == nil {
		t.Fatal("revoked roster visible")
	}
	if _, err := api.RedirectAgentRun(ctx, f.caseID, f.lead, f.actor, in); err == nil {
		t.Fatal("revoked redirect")
	}
	if count(t, f.admin, "SELECT count(*) FROM agent_workers WHERE active") != 1 {
		t.Fatal("failed redirect stopped the original")
	}
}

func TestM5RosterLedgerChild(t *testing.T) {
	ctx := t.Context()
	f, roles, lead, spawn := treeFixture(t)
	child, _, err := roles.Scoped.SpawnAgentRun(ctx, lead, spawn)
	if err != nil {
		t.Fatal(err)
	}
	row, err := roles.API.AgentRosterRun(ctx, child.ID, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	next, err := roles.API.RedirectAgentRun(ctx, f.caseID, child.ID, f.actor,
		ledger.AgentRedirect{PlaybookStep: "identity", ExpectedRevision: row.Revision})
	if err != nil || next.ID == child.ID {
		t.Fatal(next, err)
	}
	retry, created, err := roles.Scoped.SpawnAgentRun(ctx, lead, spawn)
	if err != nil || created || retry.ID != next.ID {
		t.Fatal("retry resolved to stale child", retry, err)
	}
	if _, _, err := roles.Scoped.ClaimAgentChild(ctx, lead, child.ID); err == nil {
		t.Fatal("old child claimable")
	}
	lease, _, err := roles.Scoped.ClaimAgentChild(ctx, lead, next.ID)
	if err != nil || lease.ParentID != lead.RunID || !lease.Deadline.Equal(row.Deadline) {
		t.Fatal(lease, err)
	}
	if err := roles.API.StopAgentBranch(ctx, f.caseID, next.ID, f.actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.db.AgentLease(ctx, next.ID, lease.Generation); err == nil {
		t.Fatal("child stop left lease active")
	}
	if _, _, err := f.db.AgentLease(ctx, lead.RunID, lead.Generation); err != nil {
		t.Fatal("child stop affected parent", err)
	}
}

func TestM5RosterRemainingBudget(t *testing.T) {
	ctx := t.Context()
	f := m5Fixture(t)
	api := ledgertest.RolesFor(t, f.admin).API
	mustExec(t, f.admin, "UPDATE agent_workers SET max_output=23 WHERE id=root_id")
	a := f.turn(t, f.lead)
	a.Operation = "generate"
	id := f.reserve(t, a)
	if err := f.db.ConsumeAgentTurn(ctx, id, a.Digest); err != nil {
		t.Fatal(err)
	}
	receipt := ledger.AgentTurnReceipt{Disposition: "settled", Outcome: "success", InputTokens: 10, OutputTokens: 7, SpendMicros: 17}
	if err := f.db.SettleAgentTurn(ctx, id, receipt); err != nil {
		t.Fatal(err)
	}
	a.TurnID, a.OutputTokens = ledger.NewID(), 16
	pending := f.reserve(t, a)
	row, err := api.AgentRosterRun(ctx, f.lead, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	next, err := api.RedirectAgentRun(ctx, f.caseID, f.lead, f.actor,
		ledger.AgentRedirect{ExpectedRevision: row.Revision, PlaybookStep: "triage"})
	if err != nil {
		t.Fatal(err)
	}
	b := f.turn(t, next.ID)
	if _, left, err := f.db.AgentRouteBounds(ctx, b.Lease, 1); err != nil || left != 16 ||
		count(t, f.admin, "SELECT count(*) FROM agent_permits WHERE id=$1 AND state='cancelled'", pending) != 1 {
		t.Fatal("settled charges or outstanding reservation lost", left, err)
	}
}

func TestM5RosterStreamScope(t *testing.T) {
	ctx := t.Context()
	f := m5Fixture(t)
	api := ledgertest.RolesFor(t, f.admin).API
	for _, stale := range []string{
		"UPDATE agent_authorities SET authority_revision=2",
		"UPDATE agent_authorities SET projection_revision=2",
		"UPDATE agent_authorities SET sources='{}'",
	} {
		mustExec(t, f.admin, "UPDATE agent_authorities SET authority_revision=1,projection_revision=1,sources='{fixture_source}'")
		if ok, err := api.AgentRosterStreamAccess(ctx, f.caseID, f.actor); err != nil || !ok {
			t.Fatal("current stream denied", err)
		}
		mustExec(t, f.admin, stale)
		if ok, err := api.AgentRosterStreamAccess(ctx, f.caseID, f.actor); err != nil || ok {
			t.Error("stale stream retained", stale, err)
		}
	}
}
