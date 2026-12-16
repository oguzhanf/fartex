package agents_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/agents"
	"github.com/oguzhanf/fartex/internal/agents/playbook"
	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/openaicompat"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestM5TreeFixtureReconstructs(t *testing.T) {
	ctx := t.Context()
	w, store, lead, _ := modelFixture(t, injection)
	const effects = `SELECT (SELECT count(*) FROM jobs)+(SELECT count(*) FROM collections)+
		(SELECT count(*) FROM reach_requests)+(SELECT count(*) FROM reach_decisions)+
		(SELECT count(*) FROM brokered_execution)+(SELECT count(*) FROM brokered_outcomes)+
		(SELECT count(*) FROM agent_notes)`
	before := countRows(t, w, effects)
	catalog, err := playbook.NewCatalog(playbook.Limits{Pages: agents.MaxToolCallsPerTurn, Turns: 10, Seconds: 150})
	mustDo(t, err)
	def, err := catalog.Pin(lead.RootID)
	mustDo(t, err)
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"reviewed"}}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`)
	}))
	defer stub.Close()
	provider, err := openaicompat.New(openaicompat.Config{BaseURL: stub.URL, Model: "fixture"})
	mustDo(t, err)
	key, file := ledger.NewID(), filepath.Join(t.TempDir(), "key")
	mustDo(t, os.WriteFile(file, []byte(key), 0600))
	var roles []string
	tree := &agents.FixtureTree{Ledger: ledgertest.OpenScopedWorker(t, w.roles.Owner), Lead: lead, Turn: func(ctx context.Context, l ledger.AgentRunLease, q ledger.AgentReadQuery, req gateway.TurnRequest) (gateway.TurnResult, error) {
		roles = append(roles, l.Role)
		handler, err := gateway.NewServer(gateway.NewRegistry(provider), file, gateway.ServerOptions{FixtureProjection: agents.FixtureProjection(store.DB, l, q)})
		if err != nil {
			return gateway.TurnResult{}, err
		}
		server := httptest.NewServer(handler)
		defer server.Close()
		return agents.NewGatewayClient(server.URL, key).Turn(ctx, req, time.Second*10)
	}}
	runner := &agents.Runner{Store: store, FixtureTree: tree}
	forged, err := catalog.Pin(lead.RootID)
	mustDo(t, err)
	forged.Steps[2].ChildSteps[0] = "handoff"
	if _, err := runner.ExecutePlaybookStep(ctx, lead, forged, "intake"); err == nil || len(roles) != 0 {
		t.Fatal("accepted an altered playbook")
	}
	if _, err := runner.ExecutePlaybookStep(ctx, lead, def, "intake"); err != nil {
		t.Fatal(err)
	}
	// Restart with no process-local cursor. The saved intake must not be billed twice.
	runner = &agents.Runner{Store: store, FixtureTree: tree}
	runner.Limits = agents.DefaultLimits()
	runner.Limits.OutputTokens = 2 * 512
	if _, err := runner.Run(ctx, lead.RunID); err == nil || len(roles) != 2 || countRows(t, w, "SELECT count(*) FROM agent_tree_jobs") != 0 {
		t.Fatal("queued children beyond the remaining local output budget")
	}
	runner.Limits = agents.DefaultLimits()
	out, err := runner.Run(ctx, lead.RunID)
	mustDo(t, err)
	if out.Status != "done" || !slices.Contains(roles, "analysis") || !slices.Contains(roles, "bulk_extraction") || !slices.Contains(roles, "lead") {
		t.Fatalf("incomplete investigation %+v roles %v", out, roles)
	}
	results, err := tree.Ledger.AgentTreeSteps(ctx, lead)
	mustDo(t, err)
	byStep := map[string]ledger.AgentStepResult{}
	for _, result := range results {
		byStep[result.Step] = result
	}
	if len(results) != len(def.Steps) || len(byStep) != len(def.Steps) {
		t.Fatalf("steps %+v", results)
	}
	joined := byStep["review"]
	for id, gap := range map[string]string{"identity": "source_gap", "chronology": "clock_uncertain"} {
		child := byStep[id]
		want := ledger.Citation{Kind: "evidence", ID: hashOf(child.RunID + ":evidence:" + w.A.Evidence)}
		if child.RunID == lead.RunID || !slices.Contains(child.Citations, want) || !slices.Contains(child.Gaps, gap) ||
			!slices.Contains(joined.Children, child.RunID) || !slices.Contains(joined.Gaps, gap) || !slices.Contains(byStep["handoff"].Gaps, gap) {
			t.Fatalf("lost %s review %+v", id, results)
		}
	}
	want := ledger.Citation{Kind: "evidence", ID: hashOf(lead.RunID + ":evidence:" + w.A.Evidence)}
	if len(joined.Children) != 2 || !slices.Equal(joined.Citations, []ledger.Citation{want}) || !slices.Contains(byStep["handoff"].Citations, want) {
		t.Fatalf("lead citation provenance %+v", results)
	}
	if len(roles) != len(def.Steps) || countRows(t, w, effects) != before || countRows(t, w, "SELECT count(*) FROM agent_permits WHERE state='settled'") != len(roles) {
		t.Fatal("unexpected effects or unaccounted turns")
	}
}

func TestM5TreeRunningChildCancelled(t *testing.T) {
	ctx := t.Context()
	w, store, lead, scope := modelFixture(t, "ordinary")
	catalog, err := playbook.NewCatalog(playbook.Limits{Pages: agents.MaxToolCallsPerTurn, Turns: 10, Seconds: 150})
	mustDo(t, err)
	def, err := catalog.Pin(lead.RootID)
	mustDo(t, err)
	db := ledgertest.OpenScopedWorker(t, w.roles.Owner)
	mustDo(t, db.PinAgentPlaybook(ctx, lead, def.Digest))
	scope.Tools = []string{"list_evidence"}
	run, _, err := db.SpawnAgentRun(ctx, lead, ledger.AgentSpawn{
		Slot: "identity", PlaybookStep: "identity", Role: "analysis", Scope: scope, Attempts: 1,
		InputTokens: 20000, OutputTokens: 4000, SpendMicros: 24000, Deadline: lead.Deadline,
	})
	mustDo(t, err)
	child, _, err := db.ClaimAgentChild(ctx, lead, run.ID)
	mustDo(t, err)
	started := make(chan struct{})
	runner := agents.Runner{Store: store, StopPoll: 10 * time.Millisecond, FixtureTree: &agents.FixtureTree{
		Ledger: db, Lead: lead,
		Turn: func(ctx context.Context, _ ledger.AgentRunLease, _ ledger.AgentReadQuery, _ gateway.TurnRequest) (gateway.TurnResult, error) {
			close(started)
			<-ctx.Done()
			return gateway.TurnResult{}, ctx.Err()
		},
	}}
	ended := make(chan error, 1)
	go func() {
		_, err := runner.ExecutePlaybookStep(ctx, child, def, "identity")
		ended <- err
	}()
	select {
	case <-started:
	case err := <-ended:
		t.Fatalf("child failed before blocking: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("child did not start")
	}
	mustDo(t, w.roles.API.StopAgentTree(ctx, w.A.Case.ID, lead.RootID, lead.ActorID))
	select {
	case err := <-ended:
		if err != context.Canceled || countRows(t, w, "SELECT count(*) FROM agent_tree_results") != 0 {
			t.Fatalf("stale child result: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("child did not promptly stop")
	}
}
