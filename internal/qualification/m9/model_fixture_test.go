package m9

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oguzhanf/fartex/internal/agents"
	"github.com/oguzhanf/fartex/internal/agents/playbook"
	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/openaicompat"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

type modelFixtureGate struct{}

func (modelFixtureGate) AllowRole(_ context.Context, role gateway.AgentRole, route gateway.Route) error {
	if role != gateway.AgentRoleLead || route.ID != "fixture" {
		return errors.New("outside fixture scope")
	}
	return nil
}

// TestModelFixture runs inside the disposable PostgreSQL container. The separate
// database carries the run across invocations. Only loopback fake HTTP is used.
func TestModelFixture(t *testing.T) {
	phase := os.Getenv("M9_MODEL_PHASE")
	switch phase {
	case "":
		t.Skip("private model fixture only")
	case "begin", "outage", "resume":
	default:
		t.Fatal("invalid model phase")
	}
	ctx := t.Context()
	check := func(ok bool, label string) {
		t.Helper()
		if !ok {
			t.Fatal(label)
		}
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
	check(err == nil && len(raw) < 4096, "private database input")
	cfg, err := pgxpool.ParseConfig(strings.TrimSpace(string(raw)))
	check(err == nil, "database configuration")
	c := cfg.ConnConfig
	check(c.Host == "127.0.0.1" && c.Port == 5432 && c.User == "fartex" && c.Password != "" &&
		c.Database == "fxm9_model" && len(c.Fallbacks) == 0, "private database binding")
	open := func(role string) *ledger.DB {
		t.Helper()
		conf := cfg.Copy()
		conf.ConnConfig.RuntimeParams["role"] = role
		pool, err := pgxpool.NewWithConfig(ctx, conf)
		check(err == nil, "role pool")
		t.Cleanup(pool.Close)
		var ok bool
		err = pool.QueryRow(ctx, "SELECT current_user=$1 AND current_database()='fxm9_model'", role).Scan(&ok)
		check(err == nil && ok, "database role "+role)
		return &ledger.DB{Pool: pool}
	}
	db := open("fartex")
	assertSQL := func(sql string, args ...any) {
		t.Helper()
		var ok bool
		check(db.QueryRow(ctx, sql, args...).Scan(&ok) == nil && ok, "model inventory mismatch")
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		tag, err := db.Exec(ctx, sql, args...)
		check(err == nil && tag.RowsAffected() == 1, "model fixture seed")
	}
	if phase == "begin" {
		assertSQL("SELECT NOT EXISTS (SELECT FROM pg_tables WHERE schemaname='public')")
		_, err = ledger.Migrate(ctx, db.Pool)
		check(err == nil, "isolated model schema")
		actor, caseID := ledger.NewID(), ledger.NewID()
		exec("INSERT INTO operators(id,name,investigator) VALUES ($1,'fixture',true)", actor)
		exec("INSERT INTO cases(id,ref,title,created_by) VALUES ($1,'C-0001','Fixture',$2)", caseID, actor)
		exec("INSERT INTO agent_epochs(id,case_id,actor_id,deadline) VALUES ($1,$2,$3,now()+interval '20 minutes')",
			ledger.NewID(), caseID, actor)
		exec("INSERT INTO agent_authorities(epoch_id,tools) SELECT id,'{case_summary}' FROM agent_epochs")
	}
	gw, api := open("fartex_gateway"), open("fartex_api")
	var actor, caseID, epoch string
	err = db.QueryRow(ctx, "SELECT actor_id::text,case_id::text,id::text FROM agent_epochs").Scan(&actor, &caseID, &epoch)
	check(err == nil, "fixture epoch")
	var run string
	if phase != "begin" {
		err = db.QueryRow(ctx, "SELECT id::text FROM agent_workers WHERE epoch_id=$1", epoch).Scan(&run)
		check(err == nil, "original worker")
	}
	verifyPause := func() {
		t.Helper()
		h, err := api.AgentRunHandoff(ctx, caseID, actor, run)
		check(err == nil && h.Reason == "unavailable" && h.RetryEligible && h.NextAction == "review" &&
			!h.BlockedAt.IsZero(), "API role handoff")
		_, err = api.AgentRunHandoff(ctx, caseID, ledger.NewID(), run)
		check(err != nil, "foreign handoff access")
		_, _, err = gw.AgentLease(ctx, run, 1)
		check(err != nil, "retired worker lease")
		assertSQL("SELECT paused AND NOT active AND generation>1 FROM agent_workers WHERE id=$1", run)
		assertSQL("SELECT count(*)=1 FROM agent_handoffs WHERE run_id=$1", run)
		assertSQL("SELECT count(*)=0 FROM agent_tree_results WHERE run_id=$1", run)
		assertSQL(`SELECT count(*)=2 AND count(DISTINCT turn_id)=1 AND min(attempt)=1 AND max(attempt)=2
			AND bool_and(state='settled' AND outcome='unavailable') FROM agent_permits
			WHERE run_id=$1 AND outcome<>'success'`, run)
	}
	if phase == "resume" {
		verifyPause()
	}
	// Pause is terminal. A fixture operator seeds a new root in the same
	// epoch for retry, without reactivating the retired lease or widening scope.
	if phase != "outage" {
		run = ledger.NewID()
		exec(`INSERT INTO agent_workers(id,epoch_id,root_id,slot,role,deadline,scope)
			SELECT $1,epoch_id,$1,'lead','lead',now()+interval '10 minutes',jsonb_build_object(
			'TenantID','fixture','CaseID',$3::text,'Sources',sources,'Entities',entities,'Tools',tools,
			'Start',agent_utc(e.deadline-interval '1 hour'),'End',agent_utc(e.deadline-interval '20 minutes'),
			'ExpiresAt',agent_utc(e.deadline),'Purpose','fixture','Residency','local','Retention','offline',
			'AuthorityRevision',1,'ProjectionRevision',1)
			FROM agent_authorities a JOIN agent_epochs e ON a.epoch_id=e.id WHERE epoch_id=$2`, run, epoch, caseID)
	}
	lease, scope, err := gw.AgentLease(ctx, run, 1)
	check(err == nil, "lead lease")
	ref := gateway.RunReference{RunID: run, CaseID: caseID, ActorID: actor, LeaseGeneration: 1}
	q := ledger.AgentReadQuery{Kind: "case_summary", Start: scope.Start, End: scope.End, Limit: 10}
	var hits atomic.Int32
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if phase == "outage" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"answer","model":"fixture","choices":[{"index":0,"message":{"role":"assistant","content":"{\"ok\":true}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":17,"completion_tokens":5}}`)
	}))
	defer stub.Close()
	profile := &openaicompat.FixtureProfile{
		Endpoint: stub.URL + "/v1", IsolatedLocal: true, Server: "s1", Weights: "w1", Quantization: "q1", Template: "t1", Parser: "p1",
		Capabilities: gateway.RouteCapabilities{Tools: true, StrictTools: true, StructuredOutputs: true, RefusalSignaling: true, TokenBoundMode: "fixture", OutputTokenField: "max_tokens"},
	}
	provider, err := openaicompat.New(openaicompat.Config{BaseURL: profile.Endpoint, Model: "fixture", MaxTokensField: "max_tokens", Fixture: profile})
	check(err == nil, "loopback provider")
	router, err := gateway.NewFixtureRouter(agents.NewFixtureRouteLedger(gw, q), modelFixtureGate{}, provider, nil,
		gateway.RouteOptions{RPM: 60, ITPM: 100000, OTPM: 16000})
	check(err == nil, "fixture router")
	key, path := ledger.NewID(), filepath.Join(t.TempDir(), "fixture")
	check(os.WriteFile(path, []byte(key), 0600) == nil, "ephemeral gateway key")
	handler, err := gateway.NewServer(nil, path, gateway.ServerOptions{FixtureRouter: router, FixtureRun: ref, FixtureRole: gateway.AgentRoleLead})
	check(err == nil, "fixture gateway")
	srv := httptest.NewServer(handler)
	defer srv.Close()
	client := agents.NewGatewayClient(srv.URL, key)
	worker := ledgertest.OpenScopedWorker(t, db)
	runner := agents.Runner{Store: gw, FixtureTree: &agents.FixtureTree{
		Ledger: worker, Lead: lease, Turn: client.FixtureScopedTurn(worker, ref, 5*time.Second),
	}}
	page, err := runner.ReadModelPage(ctx, lease, q)
	check(err == nil && len(page.Facts) == 1, "typed case summary")
	denied := q
	denied.Kind = "list_evidence"
	_, err = runner.ReadModelPage(ctx, lease, denied)
	check(err != nil && hits.Load() == 0, "out-of-scope read")
	turn := gateway.RoutedTurn{Run: ref, Role: page.Role, Projection: page, TurnID: ledger.NewID()}
	turn.Run.LeaseGeneration++
	_, err = client.TurnScoped(ctx, turn, time.Second)
	check(err != nil && hits.Load() == 0, "stale generation dispatch")
	if phase == "begin" {
		turn.Run = ref
		_, err = client.TurnScoped(ctx, turn, 5*time.Second)
		check(err == nil && hits.Load() == 1, "baseline route")
		assertSQL("SELECT count(*)=1 AND bool_and(state='settled' AND outcome='success') FROM agent_permits")
		t.Log("overlay baseline fake_calls=1 denied_read=1 stale_generation_denied=1")
		return
	}
	limits := agents.DefaultLimits()
	catalog, err := playbook.NewCatalog(playbook.Limits{Pages: limits.ToolCalls, Turns: limits.Turns, Seconds: int(limits.Duration / time.Second)})
	check(err == nil, "fixture playbook")
	def, err := catalog.Pin(run)
	check(err == nil, "pin intake")
	first, err := runner.ExecutePlaybookStep(ctx, lease, def, "intake")
	if phase == "outage" {
		check(err != nil && hits.Load() == 2, "bounded provider retries")
		verifyPause()
		assertSQL("SELECT count(*)=3 FROM agent_permits")
		t.Log("overlay outage fake_503=2 retries=1 paused=1 api_role_review=1 foreign_denied=1 denied_read=1 stale_generation_denied=1 decisions=0")
		return
	}
	check(err == nil && hits.Load() == 1, "recovered intake")
	second, err := runner.ExecutePlaybookStep(ctx, lease, def, "intake")
	check(err == nil && second.Reason == first.Reason && hits.Load() == 1, "replayed intake")
	assertSQL("SELECT count(*)=1 AND bool_and(run_id=$1 AND step_id='intake') FROM agent_tree_results", run)
	assertSQL("SELECT count(*)=1 AND bool_and(state='settled' AND outcome='success') FROM agent_permits WHERE run_id=$1", run)
	assertSQL("SELECT count(*)=4 FROM agent_permits")
	t.Log("overlay recovery fresh_root=1 intake_executions=2 fake_calls=1 saved_intake=1 old_lease_denied=1")
}
