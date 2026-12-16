package ledger_test

import (
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

const treeDigest = "73611c38bc3e18bfcff753fe4b54b2b0e56963d4f22332afc945596f98262ca0"

func treeFixture(t *testing.T) (m5World, *ledgertest.Roles, ledger.AgentRunLease, ledger.AgentSpawn) {
	t.Helper()
	f := m5Fixture(t)
	roles := ledgertest.RolesFor(t, f.admin)
	roles.Scoped = ledgertest.OpenScopedWorker(t, f.admin)
	lead := f.projectionLease(t, []string{ledger.NewID(), ledger.NewID()}, []string{ledger.NewID()},
		[]string{"list_evidence", "get_entity", "timeline"})
	if err := roles.Scoped.PinAgentPlaybook(t.Context(), lead.Lease, treeDigest); err != nil {
		t.Fatal(err)
	}
	s := lead.Scope
	s.Sources = s.Sources[:1]
	s.Tools = []string{"list_evidence"}
	s.Start = s.Start.Add(time.Minute)
	return f, roles, lead.Lease, ledger.AgentSpawn{Role: "analysis", Slot: "identity", PlaybookStep: "identity",
		Scope: s, InputTokens: 120, OutputTokens: 30, SpendMicros: 150, Attempts: 2, Deadline: lead.Lease.Deadline}
}

func TestM5TreeInheritsScopeAndLimits(t *testing.T) {
	ctx := t.Context()
	f, roles, lead, valid := treeFixture(t)
	if err := roles.Scoped.PinAgentPlaybook(ctx, lead, treeDigest[:63]+"1"); err == nil {
		t.Fatal("accepted a different release")
	}
	variants := map[string]func(*ledger.AgentSpawn){
		"valid":      func(*ledger.AgentSpawn) {},
		"source":     func(s *ledger.AgentSpawn) { s.Scope.Sources = []string{ledger.NewID()} },
		"entity":     func(s *ledger.AgentSpawn) { s.Scope.Entities = []string{ledger.NewID()} },
		"tool":       func(s *ledger.AgentSpawn) { s.Scope.Tools = []string{"timeline"} },
		"window":     func(s *ledger.AgentSpawn) { s.Scope.Start = s.Scope.Start.Add(-time.Hour) },
		"expiry":     func(s *ledger.AgentSpawn) { s.Scope.ExpiresAt = s.Scope.ExpiresAt.Add(time.Hour) },
		"authority":  func(s *ledger.AgentSpawn) { s.Scope.AuthorityRevision++ },
		"projection": func(s *ledger.AgentSpawn) { s.Scope.ProjectionRevision++ },
		"attempts":   func(s *ledger.AgentSpawn) { s.Attempts = 5 },
		"role":       func(s *ledger.AgentSpawn) { s.Role = "bulk_extraction" },
		"slot":       func(s *ledger.AgentSpawn) { s.Slot = "arbitrary" },
		"deadline":   func(s *ledger.AgentSpawn) { s.Deadline = s.Deadline.Add(time.Minute) },
		"tenant":     func(s *ledger.AgentSpawn) { s.Scope.TenantID = "other" },
		"case":       func(s *ledger.AgentSpawn) { s.Scope.CaseID = ledger.NewID() },
		"purpose":    func(s *ledger.AgentSpawn) { s.Scope.Purpose = "other" },
		"empty":      func(s *ledger.AgentSpawn) { s.Scope.Tools = []string{} },
	}
	// A slot conflict must not hide a missing authorization check.
	for name, change := range variants {
		if name == "valid" {
			continue
		}
		in := valid
		change(&in)
		if _, _, err := roles.Scoped.SpawnAgentRun(ctx, lead, in); err == nil {
			t.Fatalf("accepted %s before any slot was allocated", name)
		}
	}
	type result struct {
		name    string
		run     ledger.AgentRun
		created bool
		err     error
	}
	results := make(chan result, len(variants))
	for name, change := range variants {
		go func() {
			in := valid
			change(&in)
			run, created, err := roles.Scoped.SpawnAgentRun(ctx, lead, in)
			results <- result{name, run, created, err}
		}()
	}
	var id string
	for range variants {
		got := <-results
		if got.name == "valid" {
			if got.err != nil || !got.created || got.run.Role != valid.Role || got.run.CaseID != f.caseID {
				t.Errorf("valid spawn = %+v", got)
			}
			id = got.run.ID
		} else if got.err == nil || got.created {
			t.Errorf("accepted %s", got.name)
		}
	}
	child, scope, err := roles.Scoped.ClaimAgentChild(ctx, lead, id)
	if err != nil || child.ParentID != lead.RunID || child.RootID != lead.RootID ||
		child.Deadline.After(lead.Deadline) || child.Deadline.After(valid.Scope.End.Add(time.Minute)) ||
		len(scope.Tools) != 1 || scope.Tools[0] != "list_evidence" || !scope.Start.Equal(valid.Scope.Start) ||
		len(scope.Sources) != 1 || scope.Sources[0] != valid.Scope.Sources[0] {
		t.Fatalf("child = %+v %+v %v", child, scope, err)
	}
	second := valid
	second.Role, second.Slot, second.PlaybookStep = "bulk_extraction", "chronology", "chronology"
	for _, parent := range []ledger.AgentRunLease{child, lead} {
		if _, _, err := roles.Scoped.SpawnAgentRun(ctx, parent, second); err == nil {
			t.Fatal("depth or active limit bypassed")
		}
	}
	in := f.turn(t, lead.RunID)
	in.Lease, in.Scope, in.Deadline = child, scope, child.Deadline.Add(-time.Second)
	in.InputTokens, in.SpendMicros = 121, 150
	if _, err := f.db.ReserveAgentTurn(ctx, in); err == nil ||
		count(t, f.admin, "SELECT count(*) FROM agent_permits") != 0 ||
		count(t, f.admin, "SELECT count(*) FROM agent_tree_jobs") != 1 {
		t.Fatal("over-limit request left work")
	}
	// Without visible evidence the lead must still be able to record the
	// two blocked reviews, with both gaps and no invented references.
	gaps := []string{"source_gap", "clock_uncertain"}
	identity := ledger.AgentStepResult{RunID: id, Step: "identity", Code: "identity_uncertain", Gaps: gaps[:1]}
	if err := roles.Scoped.SaveAgentStep(ctx, child, identity); err != nil {
		t.Fatal(err)
	}
	run, created, err := roles.Scoped.SpawnAgentRun(ctx, lead, second)
	if err != nil || !created {
		t.Fatal("second slot", err)
	}
	chronology, _, err := roles.Scoped.ClaimAgentChild(ctx, lead, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	clock := ledger.AgentStepResult{RunID: run.ID, Step: "chronology", Code: "clock_uncertain", Gaps: gaps[1:]}
	if err := roles.Scoped.SaveAgentStep(ctx, chronology, clock); err != nil {
		t.Fatal(err)
	}
	review := ledger.AgentStepResult{RunID: lead.RunID, Step: "review", Code: "reviews_joined", Children: []string{id, run.ID}, Gaps: gaps}
	if roles.Scoped.SaveAgentStep(ctx, lead, review) == nil {
		t.Fatal("claimed an evidence-free success")
	}
	review.Code = "review_blocked"
	if err := roles.Scoped.SaveAgentStep(ctx, lead, review); err != nil {
		t.Fatal(err)
	}
	if rows, err := roles.Scoped.AgentTreeSteps(ctx, lead); err != nil || len(rows) != 3 {
		t.Fatal("blocked reviews", rows, err)
	}
}

func TestM5TreeIdempotentSpawnAndStop(t *testing.T) {
	ctx := t.Context()
	f, roles, lead, in := treeFixture(t)
	first, created, err := roles.Scoped.SpawnAgentRun(ctx, lead, in)
	if err != nil || !created {
		t.Fatal("spawn", err)
	}
	again, created, err := roles.Scoped.SpawnAgentRun(ctx, lead, in)
	if err != nil || created || again.ID != first.ID || count(t, f.admin, "SELECT count(*) FROM agent_tree_jobs") != 1 ||
		count(t, f.admin, "SELECT count(*) FROM audit_log WHERE action='agent.tree_spawn' AND object_id=$1", first.ID) != 1 {
		t.Fatal("duplicate slot", err)
	}
	if _, _, err := f.db.AgentLease(ctx, first.ID, 1); err == nil {
		t.Fatal("queued child obtained a lease")
	}
	old, oldScope, err := roles.Scoped.ClaimAgentChild(ctx, lead, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := roles.Scoped.ClaimAgentChild(ctx, lead, first.ID); err == nil {
		t.Fatal("fresh claim stolen")
	}
	if _, _, err := roles.Scoped.ClaimAgentChild(ctx, old, first.ID); err == nil {
		t.Fatal("child refreshed itself")
	}
	pending := f.turn(t, lead.RunID)
	pending.Lease, pending.Scope, pending.Deadline = old, oldScope, old.Deadline.Add(-time.Second)
	pid := f.reserve(t, pending)
	mustExec(t, f.admin, "UPDATE agent_tree_jobs SET claim_until=clock_timestamp()-interval '1 second' WHERE run_id=$1", first.ID)
	if f.db.ConsumeAgentTurn(ctx, pid, pending.Digest) == nil {
		t.Fatal("expired claim dispatched before reclaim")
	}
	if err := f.db.SettleAgentTurn(ctx, pid, ledger.AgentTurnReceipt{Disposition: "cancelled"}); err != nil {
		t.Fatal(err)
	}
	pending.TurnID = ledger.NewID()
	if _, err := f.db.ReserveAgentTurn(ctx, pending); err == nil {
		t.Fatal("expired claim reserved before reclaim")
	}
	current, scope, err := roles.Scoped.ClaimAgentChild(ctx, lead, first.ID)
	if err != nil || current.Generation <= old.Generation || !current.Deadline.Equal(old.Deadline) {
		t.Fatal("reclaim", err)
	}
	blocked := ledger.AgentStepResult{RunID: first.ID, Step: "identity", Code: "identity_uncertain", Gaps: []string{"source_gap"}}
	if roles.Scoped.SaveAgentStep(ctx, old, blocked) == nil || roles.API.StopAgentTree(ctx, f.caseID, lead.RunID, ledger.NewID()) == nil {
		t.Fatal("stale result or unauthorized stop")
	}
	turn := f.turn(t, lead.RunID)
	turn.Lease, turn.Scope, turn.Deadline = current, scope, current.Deadline.Add(-time.Second)
	stopped := make(chan error, 1)
	go func() { stopped <- roles.API.StopAgentTree(ctx, f.caseID, lead.RunID, f.actor) }()
	permit, reserveErr := f.db.ReserveAgentTurn(ctx, turn)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if reserveErr == nil && f.db.ConsumeAgentTurn(ctx, permit.ID, turn.Digest) == nil {
		t.Fatal("dispatch survived stop")
	}
	if _, _, err := f.db.AgentLease(ctx, first.ID, current.Generation); err == nil ||
		roles.Scoped.SaveAgentStep(ctx, current, blocked) == nil ||
		count(t, f.admin, "SELECT count(*) FROM agent_workers WHERE active") != 0 ||
		count(t, f.admin, "SELECT count(*) FROM agent_tree_jobs WHERE status='stopped'") != 1 {
		t.Fatal("child survived stop")
	}
	if _, _, err := roles.Scoped.SpawnAgentRun(ctx, lead, in); err == nil {
		t.Fatal("spawn after stop")
	}
	if err := roles.API.StopAgentTree(ctx, f.caseID, lead.RunID, f.actor); err != nil ||
		count(t, f.admin, "SELECT count(*) FROM audit_log WHERE action='agent.tree_stop' AND object_id=$1", lead.RunID) != 1 {
		t.Fatal("stop did not commit exactly once", err)
	}
}
