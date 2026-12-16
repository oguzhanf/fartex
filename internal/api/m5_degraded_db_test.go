package api

import (
	"context"
	"crypto/sha256"
	"fmt"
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

type m5OfflineGate struct{}

func (m5OfflineGate) AllowRole(context.Context, gateway.AgentRole, gateway.Route) error { return nil }

func m5ServiceRole(t *testing.T, f *dbFixture, role string) *ledger.DB {
	t.Helper()
	cfg := f.db.Pool.Config().Copy()
	cfg.ConnConfig.RuntimeParams["role"] = role
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var current string
	if err := pool.QueryRow(t.Context(), "SELECT current_user").Scan(&current); err != nil || current != role {
		t.Fatalf("expected %s, got %s: %v", role, current, err)
	}
	return &ledger.DB{Pool: pool}
}

func TestM5RouteDegradedServices(t *testing.T) {
	const refusal = `{"id":"answer","model":"fixture","choices":[{"index":0,"message":{"role":"assistant","refusal":"private-marker"},"finish_reason":"stop"}],"usage":{"prompt_tokens":17,"completion_tokens":5}}`
	for _, fault := range []struct {
		name, reason string
		status       int
		body         string
	}{
		{"refusal", "refusal", 200, refusal},
		{"alternate", "fallback_complete", 200, refusal},
		{"rate", "throttled", 429, ""},
		{"timeout", "timeout", 408, ""},
		{"overloaded", "unavailable", 529, ""},
		{"outage", "unavailable", 500, ""},
		{"auth", "authentication", 401, ""},
		{"unsupported", "unsupported", 400, ""},
		{"malformed", "malformed", 200, `{"private-marker":`},
		{"gateway_down", "unavailable", 0, ""},
		{"budget", "budget", 0, ""},
		{"cancel", "cancelled", 0, ""},
		{"success", "", 200, `{"id":"answer","model":"fixture","choices":[{"index":0,"message":{"role":"assistant","content":"{\"ok\":true}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":17,"completion_tokens":5}}`},
	} {
		t.Run(fault.name, func(t *testing.T) {
			ctx := t.Context()
			f := newDBFixture(t)
			caseID, actor, edge, rev := seedProjection(t, f)
			source, err := f.db.GetEvidence(ctx, edge.Evidence[0].EvidenceID)
			if err != nil {
				t.Fatal(err)
			}
			root, events := m3RoutePublish(t, f, source, false)
			f.server.backend.EventReader = m3RouteBroker(f, root, events)
			epoch, run := ledger.NewID(), ledger.NewID()
			execReachFixture(t, f, "UPDATE operators SET investigator=true WHERE id=$1", actor)
			execReachFixture(t, f, `INSERT INTO agent_epochs(id,case_id,actor_id,deadline) VALUES ($1,$2,$3,now()+interval '20 minutes')`, epoch, caseID, actor)
			execReachFixture(t, f, `INSERT INTO agent_authorities(epoch_id,sources,entities,tools) VALUES ($1,$2,$3,'{case_summary,list_evidence}')`,
				epoch, []string{source.ID}, []string{strings.TrimPrefix(edge.SourceID, "entity:")})
			execReachFixture(t, f, `INSERT INTO agent_workers(id,epoch_id,root_id,slot,role,deadline,scope)
				SELECT $1,epoch_id,$1,'lead','lead',now()+interval '10 minutes',jsonb_build_object(
				'TenantID','fixture','CaseID',$3::text,'Sources',sources,'Entities',entities,'Tools',tools,
				'Start',agent_utc(now()-interval '1 hour'),'End',agent_utc(now()),'ExpiresAt',agent_utc(now()+interval '20 minutes'),
				'Purpose','fixture','Residency','local','Retention','offline','AuthorityRevision',1,'ProjectionRevision',1)
				FROM agent_authorities WHERE epoch_id=$2`, run, epoch, caseID)
			if fault.name == "budget" {
				execReachFixture(t, f, "UPDATE agent_workers SET max_input=1 WHERE id=$1", run)
			}
			db := m5ServiceRole(t, f, "fartex_gateway")
			worker := ledgertest.OpenScopedWorker(t, f.db)
			lease, scope, err := db.AgentLease(ctx, run, 1)
			if err != nil {
				t.Fatal(err)
			}
			ref := gateway.RunReference{RunID: run, CaseID: caseID, ActorID: actor, LeaseGeneration: lease.Generation}
			q := ledger.AgentReadQuery{Kind: "case_summary", Start: scope.Start, End: scope.End, Limit: 10}
			var hits atomic.Int32
			stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if fault.status == 0 {
					t.Error("unexpected dispatch")
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(fault.status)
				_, _ = io.WriteString(w, fault.body)
			}))
			defer stub.Close()
			profile := &openaicompat.FixtureProfile{
				Endpoint: stub.URL + "/v1", IsolatedLocal: true, Server: "s1", Weights: "w1", Quantization: "q1", Template: "t1", Parser: "p1",
				Capabilities: gateway.RouteCapabilities{Tools: true, StrictTools: true, StructuredOutputs: true, RefusalSignaling: true, TokenBoundMode: "fixture", OutputTokenField: "max_tokens"},
			}
			provider, err := openaicompat.New(openaicompat.Config{BaseURL: profile.Endpoint, Model: "fixture", MaxTokensField: "max_tokens", Fixture: profile})
			if err != nil {
				t.Fatal(err)
			}
			var alternate gateway.Provider
			if fault.name == "alternate" {
				execReachFixture(t, f, "UPDATE agent_authorities SET allow_fallback=true WHERE epoch_id=$1", epoch)
				alternate = scopedAlternate(t)
			}
			router, err := gateway.NewFixtureRouter(agents.NewFixtureRouteLedger(db, q), m5OfflineGate{}, provider, alternate,
				gateway.RouteOptions{RPM: 60, ITPM: 100000, OTPM: 16000})
			if err != nil {
				t.Fatal(err)
			}
			key, path := ledger.NewID(), filepath.Join(t.TempDir(), "fixture")
			if err := os.WriteFile(path, []byte(key), 0600); err != nil {
				t.Fatal(err)
			}
			handler, err := gateway.NewServer(nil, path, gateway.ServerOptions{FixtureRouter: router, FixtureRun: ref, FixtureRole: gateway.AgentRoleLead})
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(handler)
			defer srv.Close()
			if fault.name == "gateway_down" {
				srv.Close()
			}
			client := agents.NewGatewayClient(srv.URL, key)
			runner := agents.Runner{Store: db, FixtureTree: &agents.FixtureTree{
				Ledger: worker, Lead: lease, Turn: client.FixtureScopedTurn(worker, ref, 5*time.Second),
			}}
			if fault.name == "cancel" {
				turn := runner.FixtureTree.Turn
				runner.FixtureTree.Turn = func(ctx context.Context, l ledger.AgentRunLease, query ledger.AgentReadQuery, req gateway.TurnRequest) (gateway.TurnResult, error) {
					cancelled, cancel := context.WithCancel(ctx)
					cancel()
					return turn(cancelled, l, query, req)
				}
			}
			if fault.name == "success" {
				// Even an identical summary cannot authorize another generation.
				page, err := runner.ReadModelPage(ctx, lease, q)
				if err != nil {
					t.Fatal(err)
				}
				wrong := ref
				wrong.LeaseGeneration++
				if _, err := client.TurnScoped(ctx, gateway.RoutedTurn{
					Run: wrong, Role: page.Role, Projection: page, TurnID: ledger.NewID(),
				}, time.Second); err == nil || hits.Load() != 0 || f.count("SELECT count(*) FROM agent_permits") != 0 {
					t.Fatal("accepted stale scoped gateway assignment")
				}
				limits := agents.DefaultLimits()
				catalog, err := playbook.NewCatalog(playbook.Limits{Pages: limits.ToolCalls, Turns: limits.Turns, Seconds: int(limits.Duration / time.Second)})
				if err != nil {
					t.Fatal(err)
				}
				def, err := catalog.Pin(run)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := runner.ExecutePlaybookStep(ctx, lease, def, "intake"); err != nil || hits.Load() != 1 ||
					f.count("SELECT count(*) FROM agent_handoffs") != 0 || f.count("SELECT count(*) FROM agent_permits WHERE state='settled'") != 1 {
					t.Fatalf("successful scoped intake: %v, calls %d", err, hits.Load())
				}
				return
			}
			if _, err := runner.Run(ctx, run); err == nil || strings.Contains(err.Error(), "private-marker") {
				t.Fatalf("expected sanitized blocker, got %v", err)
			}
			if (hits.Load() > 0) != (fault.status > 0) || f.count("SELECT count(*) FROM collections") != 0 {
				t.Fatalf("unexpected side effects, provider calls %d", hits.Load())
			}
			blocker, err := f.apiDB.AgentRunHandoff(ctx, caseID, actor, run)
			if err != nil || string(blocker.Reason) != fault.reason || blocker.NextAction != "review" || blocker.BlockedAt.IsZero() ||
				f.count("SELECT count(*) FROM agent_handoffs") != 1 {
				t.Fatalf("handoff = %+v, %v", blocker, err)
			}
			origin := run
			if fault.name == "alternate" {
				if err := f.db.QueryRow(ctx, "SELECT id::text FROM agent_workers WHERE predecessor_id=$1", run).Scan(&origin); err != nil {
					t.Fatal(err)
				}
				if origin == run || f.count("SELECT count(*) FROM agent_workers WHERE active") != 0 ||
					f.count("SELECT count(*) FROM agent_tree_results") != 0 ||
					f.count("SELECT count(*) FROM agent_permits WHERE route_id='fixture-alt' AND state='settled' AND outcome='success'") != 1 {
					t.Fatal("alternate acknowledgement lost or predecessor advanced")
				}
			}
			evidenceRef := fmt.Sprintf("%x", sha256.Sum256([]byte(origin+":evidence:"+source.ID)))
			if len(blocker.Evidence) != 1 || blocker.Evidence[0] != (ledger.Citation{Kind: ledger.CiteEvidence, ID: evidenceRef}) {
				t.Fatalf("missing authorized evidence reference: %+v", blocker)
			}
			if _, err := f.apiDB.AgentRunHandoff(ctx, caseID, ledger.NewID(), run); err == nil {
				t.Fatal("foreign actor read the blocker")
			}
			base := "/api/v1/cases/" + caseID
			page := m3RouteOK(t, m3RouteGet(f, base+"/event-records?include_unknown=true"))
			items := list(t, page, "items")
			if len(items) != 3 || m3RouteObject(t, items[0])["id"] != events[0].ID ||
				m3RouteObject(t, m3RouteObject(t, items[0])["time"])["earliest_utc"] != "2021-06-10T20:59:57Z" {
				t.Fatal("event search or timeline lost committed evidence")
			}
			graph := m3RouteOK(t, m3RouteGet(f, base+"/graph/projection?whole=true&at="+rev))
			if graphItems(t, graph, "edges")[edge.ID]["sourceId"] != edge.SourceID {
				t.Fatal("committed graph revision unavailable")
			}
			stored, err := f.apiDB.GetEvidence(ctx, source.ID)
			if err != nil || stored.SHA256 != source.SHA256 || stored.SizeBytes != source.SizeBytes {
				t.Fatalf("committed source changed: %v", err)
			}
			// Only the signed-in human initiates or cancels work. No collector runs.
			endpoint := f.seedEndpoint("C.aaaa000000000001", "fixture", "linux", time.Now())
			queued := f.postJSON(collectionPath(caseID), `{"endpoint_id":"`+endpoint+`","profile":"triage-linux"}`)
			if queued.Code != http.StatusCreated || f.count("SELECT count(*) FROM jobs WHERE kind='collector.collect'") != 1 {
				t.Fatalf("human collection = %d %s", queued.Code, queued.Body)
			}
			id := decodeJSON(t, queued)["id"].(string)
			cancel := f.postJSON("/api/v1/collections/"+id+"/cancel", "")
			if cancel.Code != http.StatusOK || decodeJSON(t, cancel)["status"] != "cancelled" || f.count("SELECT count(*) FROM audit_log WHERE action='collection.cancelled'") != 1 {
				t.Fatalf("human cancellation = %d %s", cancel.Code, cancel.Body)
			}
		})
	}
}
