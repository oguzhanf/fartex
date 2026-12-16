package agents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oguzhanf/fartex/internal/agents"
	"github.com/oguzhanf/fartex/internal/agents/playbook"
	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/replay"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// stableReplayID maps the synthetic case, root, evidence and attempts into
// the same disposable namespace in two independent, freshly migrated schemas.
func stableReplayID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

type replayTrace struct {
	Reads    []string
	Digests  [][32]byte
	Receipts []string
	Handoff  ledger.AgentHandoff
}

// Test-only subset of the planned M4 ReadGraphReplay contract. This one
// committed revision covers a single source and no historical assertions.
// There is no head lookup, incident-mode fallback or live graph connection.
type syntheticCaseHistory struct{}

type replayQuery struct {
	Mode, Cursor  string
	KnownAt       ledger.GraphRevision
	From, Through *time.Time
	Limit         int
}

type replayPage struct {
	Projection  ledger.GraphProjection
	UnknownTime []ledger.Assertion
	NextCursor  string
}

func (syntheticCaseHistory) ReadGraphReplay(ctx context.Context, caseID, actorID string, q replayQuery) (replayPage, error) {
	if err := ctx.Err(); err != nil {
		return replayPage{}, err
	}
	if caseID != stableReplayID(1) || actorID != stableReplayID(4) || q.Mode != "revision" || q.KnownAt != 1 ||
		q.Cursor != "" || q.From != nil || q.Through != nil || q.Limit < 1 || q.Limit > 100 {
		return replayPage{}, ledger.ErrGraphQuery
	}
	at := time.Date(2021, 6, 10, 21, 0, 0, 0, time.UTC)
	return replayPage{Projection: ledger.GraphProjection{
		Revision: q.KnownAt, RecordedAt: at, KnownFrom: at, CaseStatus: "open",
		Coverage: []ledger.GraphCoverage{{SourceID: stableReplayID(3), State: "complete"}},
	}}, nil
}

func TestM5ReplayPinnedCaseRevision(t *testing.T) {
	p := replay.OfflinePolicy()
	stub := syntheticCaseHistory{}
	q := replayQuery{Mode: "revision", KnownAt: 1, Limit: 10}
	actor := stableReplayID(4)
	page, err := stub.ReadGraphReplay(t.Context(), p.CaseID, actor, q)
	if err != nil || page.Projection.Revision != q.KnownAt || page.Projection.RecordedAt != p.Clock ||
		page.Projection.CaseStatus != "open" || len(page.Projection.Coverage) != 1 ||
		page.Projection.Coverage[0].SourceID != p.SourceID || len(page.UnknownTime) != 0 || page.NextCursor != "" {
		t.Fatalf("missing synthetic case revision: %+v %v", page, err)
	}
	for _, change := range []func(*replayQuery){
		func(v *replayQuery) { v.KnownAt = 0 },
		func(v *replayQuery) { v.KnownAt++ },
		func(v *replayQuery) { v.Mode = "incident" },
		func(v *replayQuery) { v.Cursor = "live" },
		func(v *replayQuery) { v.From = &p.Clock },
		func(v *replayQuery) { v.Through = &p.Clock },
		func(v *replayQuery) { v.Limit = 101 },
	} {
		bad := q
		change(&bad)
		if _, err := stub.ReadGraphReplay(t.Context(), p.CaseID, actor, bad); err == nil {
			t.Fatal("changed historical selector accepted")
		}
	}
	for _, pair := range [][2]string{{p.RunID, actor}, {p.CaseID, p.RunID}} {
		if _, err := stub.ReadGraphReplay(t.Context(), pair[0], pair[1], q); err == nil {
			t.Fatal("foreign case or actor read replay")
		}
	}
}

type replayReadStore struct {
	*readTrace
	clock time.Time
}

func (s *replayReadStore) AgentModelProjection(ctx context.Context, l ledger.AgentRunLease, q ledger.AgentReadQuery) (ledger.AgentReadPage, error) {
	order := [...]ledger.AgentReadKind{"case_summary", "list_evidence", "list_collections"}
	i := len(s.queries)
	if i >= len(order) || q != (ledger.AgentReadQuery{
		Kind: order[i], Start: s.clock.Add(-time.Hour), End: s.clock, Limit: 10,
	}) {
		return ledger.AgentReadPage{}, errors.New("recorded read mismatch")
	}
	return s.readTrace.AgentModelProjection(ctx, l, q)
}

func TestM5ReplaySelectorDrift(t *testing.T) {
	clock := replay.OfflinePolicy().Clock
	for _, change := range []func(*ledger.AgentReadQuery){
		func(q *ledger.AgentReadQuery) { q.Kind = "case_summary" },
		func(q *ledger.AgentReadQuery) { q.ID = hashOf("other") },
		func(q *ledger.AgentReadQuery) { q.Cursor = hashOf("cursor") },
		func(q *ledger.AgentReadQuery) { q.Start = q.Start.Add(time.Second) },
		func(q *ledger.AgentReadQuery) { q.Limit++ },
	} {
		store := &replayReadStore{readTrace: &readTrace{queries: []ledger.AgentReadQuery{{}, {}}}, clock: clock}
		q := ledger.AgentReadQuery{Kind: "list_collections", Start: clock.Add(-time.Hour), End: clock, Limit: 10}
		change(&q)
		if _, err := store.AgentModelProjection(t.Context(), ledger.AgentRunLease{}, q); err == nil || len(store.queries) != 2 {
			t.Fatal("drifted secondary selector reached the ledger")
		}
	}
}

type replayHTTPTrap struct{ calls atomic.Int32 }

func (trap *replayHTTPTrap) RoundTrip(*http.Request) (*http.Response, error) {
	trap.calls.Add(1)
	return nil, errors.New("unexpected model request")
}

func TestM5ReplayDeterministicNoEgress(t *testing.T) {
	raw, err := os.ReadFile("../gateway/replay/testdata/readonly-run.v1.json")
	mustDo(t, err)
	first := recordedInvestigation(t, raw)
	second := recordedInvestigation(t, raw)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("recorded investigation drifted: %+v / %+v", first, second)
	}
}

func recordedInvestigation(t *testing.T, raw []byte) replayTrace {
	t.Helper()
	ctx := t.Context()
	policy := replay.OfflinePolicy()
	p, err := replay.Open(bytes.NewReader(raw), policy)
	mustDo(t, err)
	roles := ledgertest.OpenRoles(t)
	owner := roles.Owner
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := owner.Exec(ctx, query, args...)
		mustDo(t, err)
	}
	c, run, actor, epoch := policy.CaseID, policy.RunID, stableReplayID(4), stableReplayID(5)
	snapshot, err := (syntheticCaseHistory{}).ReadGraphReplay(ctx, c, actor, replayQuery{
		Mode: "revision", KnownAt: ledger.GraphRevision(policy.CaseRevision), Limit: 10,
	})
	mustDo(t, err)
	projection := snapshot.Projection
	if projection.Revision != ledger.GraphRevision(policy.CaseRevision) || projection.CaseStatus != "open" ||
		projection.RecordedAt != policy.Clock || len(projection.Coverage) != 1 || projection.Coverage[0].SourceID != policy.SourceID ||
		projection.Coverage[0].State != "complete" || snapshot.NextCursor != "" || len(snapshot.UnknownTime) != 0 {
		t.Fatal("wrong synthetic revision")
	}
	clock, source := projection.RecordedAt, projection.Coverage[0].SourceID
	exec("INSERT INTO operators(id,name,investigator) VALUES ($1,'operator',true)", actor)
	exec("INSERT INTO cases(id,ref,title,created_by) VALUES ($1,'C-0001','Offline fixture',$2)", c, actor)
	exec(`INSERT INTO evidence(id,case_id,sha256,size_bytes,kind,original_name,source,stored_at,added_by,added_at)
		VALUES ($1,$2,$3,12,'file','fixture.txt','{"type":"upload"}','fixture','operator',$4)`, source, c, hashOf(source), clock)
	ledgertest.GrantUpload(t, owner, c, source)
	exec("INSERT INTO analysis_readers(case_id,evidence_id,actor_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING", c, source, actor)
	exec("INSERT INTO agent_epochs(id,case_id,actor_id,deadline) VALUES ($1,$2,$3,now()+interval '20 minutes')", epoch, c, actor)
	exec(`INSERT INTO agent_authorities(epoch_id,sources,entities,tools,replay_only) VALUES ($1,$2,$3,$4,true)`,
		epoch, []string{source}, []string{stableReplayID(6)}, []string{"case_summary", "list_evidence", "list_collections"})
	// The incident clock is fixed. Lease and grant deadlines still use the
	// live disposable database clock, so replay cannot resurrect stale work.
	exec(`INSERT INTO agent_workers(id,epoch_id,root_id,slot,role,deadline,scope)
		SELECT $1,epoch_id,$1,'lead','lead',now()+interval '10 minutes',jsonb_build_object(
		'TenantID','fixture','CaseID',$3::text,'Sources',sources,'Entities',entities,'Tools',tools,
		'Start',agent_utc($4::timestamptz-interval '1 hour'),'End',agent_utc($4::timestamptz),'ExpiresAt',agent_utc(now()+interval '20 minutes'),
		'Purpose','fixture','Residency','local','Retention','offline','AuthorityRevision',1,'ProjectionRevision',1)
		FROM agent_authorities WHERE epoch_id=$2`, run, epoch, c, clock)
	cfg := owner.Pool.Config().Copy()
	cfg.ConnConfig.RuntimeParams["role"] = "fartex_gateway"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	mustDo(t, err)
	t.Cleanup(pool.Close)
	store := &replayReadStore{readTrace: &readTrace{DB: &ledger.DB{Pool: pool}}, clock: clock}
	var user string
	mustDo(t, store.QueryRow(ctx, "SELECT current_user").Scan(&user))
	if user != "fartex_gateway" {
		t.Fatal("replay projection needs restricted role")
	}
	lease, _, err := store.AgentLease(ctx, run, 1)
	mustDo(t, err)
	ref := gateway.RunReference{ActorID: actor, CaseID: c, RunID: run, LeaseGeneration: lease.Generation}
	limits := agents.DefaultLimits()
	catalog, err := playbook.NewCatalog(playbook.Limits{Pages: limits.ToolCalls, Turns: limits.Turns, Seconds: int(limits.Duration / time.Second)})
	mustDo(t, err)
	def, err := catalog.Pin(run)
	mustDo(t, err)
	first, ok := def.Step(def.EntryStep)
	if def.Digest != policy.PlaybookDigest || def.Version != policy.Playbook || !ok ||
		first.ID != "intake" || !slices.Equal(first.NextSteps, []string{"preserve"}) {
		t.Fatal("playbook drift")
	}
	var trace replayTrace
	tree := &agents.FixtureTree{Ledger: ledgertest.OpenScopedWorker(t, owner), Lead: lease}
	tree.Turn = func(ctx context.Context, current ledger.AgentRunLease, q ledger.AgentReadQuery, req gateway.TurnRequest) (gateway.TurnResult, error) {
		// Preservation has two reads. Both must finish before its turn.
		if current != lease || gateway.ValidateProjectedTurn(req) != nil || len(trace.Digests) >= 2 ||
			len(store.queries) != 1+2*len(trace.Digests) || q != store.queries[len(trace.Digests)] {
			t.Fatal("unexpected request")
		}
		var page gateway.ContextPage
		mustDo(t, json.Unmarshal([]byte(req.Messages[0].Blocks[0].Text), &page))
		digest, err := gateway.ProjectionDigest(req)
		mustDo(t, err)
		trace.Digests = append(trace.Digests, digest)
		router, err := gateway.NewReplayRouter(agents.NewFixtureRouteLedger(store.DB, q), p)
		mustDo(t, err)
		out, err := router.GenerateTurn(ctx, gateway.RoutedTurn{
			Run: ref, Role: page.Role, TurnID: stableReplayID(6 + len(trace.Digests)), Projection: page,
		})
		if err != nil {
			return gateway.TurnResult{}, err
		}
		if out.ModelFamily != "replay" || out.ModelID != "replay" || string(out.StructuredOutput) != `{"ok":true}` {
			t.Fatalf("unexpected replay result %+v", out)
		}
		return gateway.TurnResult{StopReason: gateway.StopEnd, UsageKnown: true, Usage: out.Usage,
			Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "reviewed"}}}, nil
	}
	runner := &agents.Runner{Store: store, FixtureTree: tree}
	mustDo(t, tree.Ledger.Pool.Ping(ctx))
	var trap replayHTTPTrap
	func() {
		transport, resolver := http.DefaultTransport, net.DefaultResolver
		defer func() { http.DefaultTransport, net.DefaultResolver = transport, resolver }()
		http.DefaultTransport = &trap
		net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
			trap.calls.Add(1)
			return nil, errors.New("unexpected DNS lookup")
		}}
		_, err = runner.Run(ctx, run)
	}()
	if trap.calls.Load() != 0 {
		t.Fatal("replay attempted HTTP or DNS")
	}
	var failure gateway.RouteFailure
	if !errors.As(err, &failure) || failure.Reason != "refusal" || p.Complete() != nil || len(trace.Digests) != 2 {
		t.Fatalf("expected one acknowledged turn then refusal, got %v, %d attempts", err, len(trace.Digests))
	}
	for _, q := range store.queries {
		trace.Reads = append(trace.Reads, string(q.Kind))
	}
	if !slices.Equal(trace.Reads, []string{"case_summary", "list_evidence", "list_collections"}) || !slices.Equal(trace.Reads, p.Reads()) {
		t.Fatalf("changed read dispatch %v", trace.Reads)
	}
	for i, expected := range []string{"success:17:5", "refusal:18:4"} {
		var receipt string
		var digest []byte
		mustDo(t, owner.QueryRow(ctx, `SELECT outcome||':'||input_tokens||':'||output_tokens,digest FROM agent_permits
			WHERE run_id=$1 AND turn_id=$2 AND provider='replay' AND model='replay' AND operation='replay'
			AND state='settled' AND attempt=1`, run, stableReplayID(7+i)).Scan(&receipt, &digest))
		if receipt != expected || !bytes.Equal(digest, trace.Digests[i][:]) {
			t.Fatalf("drifted receipt %s, digest %x", receipt, digest)
		}
		trace.Receipts = append(trace.Receipts, receipt)
	}
	var permits, steps, writes, spend, synthetic, linked int
	mustDo(t, owner.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM agent_permits),
		(SELECT count(*) FROM agent_tree_results WHERE step_id='intake'),
		(SELECT count(*) FROM jobs)+(SELECT count(*) FROM collections)+(SELECT count(*) FROM agent_notes)
		+(SELECT count(*) FROM reach_requests)+(SELECT count(*) FROM brokered_execution),
		(SELECT coalesce(sum(spend_micros),0) FROM agent_permits WHERE provider<>'replay'),
		(SELECT sum(spend_micros) FROM agent_permits WHERE operation='replay'),
		(SELECT count(*) FROM agent_epochs WHERE exercise_id IS NOT NULL)`).Scan(&permits, &steps, &writes, &spend, &synthetic, &linked))
	if permits != 2 || steps != 1 || writes != 0 || spend != 0 || synthetic != 44 || linked != 0 {
		t.Fatalf("replay side effects: %d permits, %d steps, %d writes, %d model spend", permits, steps, writes, spend)
	}
	h, err := roles.API.AgentRunHandoff(ctx, c, actor, run)
	mustDo(t, err)
	want := ledger.Citation{Kind: ledger.CiteEvidence, ID: hashOf(run + ":evidence:" + source)}
	if h.Reason != "refusal" || h.NextAction != "review" || h.BlockedAt.IsZero() || !slices.Equal(h.Evidence, []ledger.Citation{want}) {
		t.Fatalf("missing replay handoff %+v", h)
	}
	h.BlockedAt = clock
	trace.Handoff = h
	return trace
}
