package ledger_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/analysis/parquet"
	"github.com/oguzhanf/fartex/internal/lakequery"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// The original budget fixture has no projection permissions. Issue a new
// immutable root with explicit local grants, never edit an existing scope.
func (f m5World) projectionLease(t *testing.T, sources, entities, tools []string) ledger.AgentTurnAdmission {
	t.Helper()
	id := ledger.NewID()
	mustExec(t, f.admin, `UPDATE agent_authorities SET sources=$2,entities=$3,tools=$4 WHERE epoch_id=$1`,
		f.epoch, sources, entities, tools)
	mustExec(t, f.admin, `UPDATE agent_workers SET active=false WHERE epoch_id=$1`, f.epoch)
	mustExec(t, f.admin, `INSERT INTO agent_workers(id,epoch_id,root_id,slot,role,deadline,scope)
		SELECT $1,w.epoch_id,$1,'lead','lead',w.deadline,w.scope || jsonb_build_object(
			'Sources',a.sources,'Entities',a.entities,'Tools',a.tools,'End',agent_utc(clock_timestamp()))
		FROM agent_workers w JOIN agent_authorities a USING(epoch_id) WHERE w.id=$2`, id, f.lead)
	return f.turn(t, id)
}

func TestM5ProjectionScopeAndLineage(t *testing.T) {
	t.Run("lake search and summary", checkModelLake)
	ctx := t.Context()
	f := m5Fixture(t)
	base := f.turn(t, f.lead)
	q := ledger.AgentReadQuery{Kind: "list_evidence", Start: base.Scope.Start, End: base.Scope.End, Limit: 1}
	if _, err := f.db.AgentModelProjection(ctx, base.Lease, q); err == nil {
		t.Fatal("legacy fixture_read conferred model access")
	}
	c := ledger.Case{ID: f.caseID, CreatedBy: f.actor}
	allowed := queueEvidence(t, f.admin, f.caseID, f.actor)
	second := queueEvidence(t, f.admin, f.caseID, f.actor)
	outside := queueEvidence(t, f.admin, f.caseID, f.actor)
	sealed := queueEvidence(t, f.admin, f.caseID, f.actor)
	other, actor := queueCase(t, f.admin, "other")
	foreign := queueEvidence(t, f.admin, other, actor)
	mustExec(t, f.admin, `INSERT INTO brokered_artifacts(id,case_id,sha256,size_bytes,restricted)
		VALUES ($1,$2,$3,12,true)`, ledger.NewID(), f.caseID, hashOf(sealed))
	at := base.Scope.End.Add(-time.Minute).Truncate(time.Second)
	endpoint := seedEndpoint(t, f.admin, "projection-host", "denied-prose")
	col := newCollection(t, f.admin, f.caseID, endpoint.ID)
	mustExec(t, f.admin, `INSERT INTO collection_files(collection_id,key,original_path,status,evidence_id,at)
		VALUES ($1,'fixture','denied-prose','stored',$2,$3)`, col.ID, allowed, at)
	for _, source := range []string{allowed, outside} {
		id := ledger.NewID()
		mustExec(t, f.admin, `INSERT INTO findings(id,case_id,title,summary,severity,certainty,source,created_by,evidence_id,occurred_at,uncertainty_s)
			VALUES ($1,$2,'denied-prose','denied-prose','high','observed','{}','fixture',$3,$4,2)`, id, f.caseID, allowed, at)
		mustExec(t, f.admin, `INSERT INTO finding_evidence(finding_id,evidence_id) VALUES ($1,$2)`, id, source)
		mustExec(t, f.admin, `INSERT INTO finding_occurrences(finding_id,case_id,evidence_id,channel,event_id,record_id,happened_at,fields)
			VALUES ($1,$2,$3,'denied-prose',42,1,$4,'{"denied-prose":"denied-prose"}'),
				($1,$2,$3,'denied-prose',42,2,$4::timestamptz-interval '1 second','{}')`, id, f.caseID, allowed, at)
	}
	bound := 3 * time.Second
	a := ledger.AssertionInput{
		ID: ledger.NewID(), IdempotencyKey: ledger.NewID(), Predicate: "started",
		SourceID:  assertionEntity(t, f.admin, f.caseID, "process"),
		TargetID:  assertionEntity(t, f.admin, f.caseID, "process"),
		Certainty: "inferred", Review: "unreviewed",
		Reason:    &ledger.Reasoning{RuleID: "fixture", Version: "1", Explanation: "denied-prose"},
		EventTime: analysis.ResolveTime(analysis.TimeInput{Claimed: at.Format(time.RFC3339), Basis: "source", ErrorBound: &bound}),
		Evidence:  []ledger.SupportRef{{Kind: "evidence", ObjectID: allowed, EvidenceID: allowed, Locator: "sha256:" + hashOf(allowed)}},
	}
	recordAssertion(t, f.admin, c, a)
	// A permitted endpoint alone must not admit a join to a denied parent.
	a.ID, a.IdempotencyKey = ledger.NewID(), ledger.NewID()
	a.Evidence = append(a.Evidence, ledger.SupportRef{Kind: "evidence", ObjectID: outside, EvidenceID: outside, Locator: "sha256:" + hashOf(outside)})
	rev := recordAssertion(t, f.admin, c, a)
	turn := f.projectionLease(t, []string{allowed, second, sealed, foreign},
		[]string{strings.TrimPrefix(a.SourceID, "entity:"), strings.TrimPrefix(a.TargetID, "entity:"), endpoint.ID},
		[]string{"case_summary", "list_evidence", "list_assertions", "get_entity", "neighbours", "list_collections",
			"list_findings", "get_finding", "list_occurrences", "timeline"})
	q.End = turn.Scope.End
	for _, extra := range []string{`{"url":"fixture.invalid"}`, `{"code":"6003"}`, `{"limit":"5"}`} {
		if _, err := f.db.Exec(ctx, "SELECT agent_model_projection($1,$2::jsonb || $3::jsonb)", turn.Lease, q, extra); err == nil {
			t.Fatal("direct gateway call accepted extra or mistyped selector")
		}
	}
	read := func(query ledger.AgentReadQuery) ledger.AgentReadPage {
		t.Helper()
		p, err := f.db.AgentModelProjection(ctx, turn.Lease, query)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, marker := range []string{allowed, second, outside, sealed, foreign, "denied-prose", f.caseID} {
			if strings.Contains(string(raw), marker) {
				t.Fatal("unprojected lineage in response")
			}
		}
		return p
	}
	deny := func(l ledger.AgentRunLease, query ledger.AgentReadQuery) {
		t.Helper()
		if _, err := f.db.AgentModelProjection(ctx, l, query); err == nil {
			t.Errorf("unexpected access for %s", query.Kind)
		}
	}
	first := read(q)
	if len(first.Facts) != 1 || len(first.Facts[0].ID) != 64 || len(first.NextCursor) != 64 {
		t.Fatalf("first scoped page = %+v", first)
	}
	next := q
	next.Cursor = first.NextCursor
	last := read(next)
	if len(last.Facts) != 1 || first.Facts[0].ID == last.Facts[0].ID || last.NextCursor != "" {
		t.Fatalf("last scoped page = %+v", last)
	}
	next.Start = next.Start.Add(time.Second)
	deny(turn.Lease, next)
	next = q
	next.Start = next.Start.Add(-time.Second)
	deny(turn.Lease, next)
	next = q
	next.Limit = 101
	deny(turn.Lease, next)
	forged := turn.Lease
	forged.ParentID = ledger.NewID()
	deny(forged, q)
	summary := q
	summary.Kind = "case_summary"
	if p := read(summary); len(p.Facts) != 1 || p.Facts[0].Count != 2 {
		t.Fatalf("summary counted unpermitted evidence: %+v", p)
	}
	detail := q
	detail.Kind, detail.Limit = "list_findings", 5
	found := read(detail)
	if len(found.Facts) != 1 || found.Facts[0].Severity != "high" || !found.Facts[0].Earliest.Equal(at.Add(-2*time.Second)) {
		t.Fatalf("unscoped parent or lost finding clock: %+v", found)
	}
	detail.Kind, detail.ID = "get_finding", found.Facts[0].ID
	if p := read(detail); len(p.Facts) != 1 || p.Facts[0] != found.Facts[0] {
		t.Fatal("finding lookup changed")
	}
	detail.Kind = "list_occurrences"
	if p := read(detail); len(p.Facts) != 2 || p.Facts[0].RelatedID != detail.ID {
		t.Fatal("occurrence lineage changed")
	}
	detail.Kind, detail.ID, detail.Limit = "timeline", "", 1
	earlier := read(detail)
	detail.Cursor = earlier.NextCursor
	later := read(detail)
	if len(earlier.Facts) != 1 || len(later.Facts) != 1 || later.NextCursor != "" || !earlier.Facts[0].At.Before(later.Facts[0].At) {
		t.Fatal("timeline order or excluded occurrence")
	}
	detail.Kind, detail.Cursor = "list_collections", ""
	if p := read(detail); len(p.Facts) != 1 || p.Facts[0].Status != col.Status {
		t.Fatal("collection status mismatch")
	}
	graph := q
	graph.Kind, graph.Revision, graph.Limit = "list_assertions", int64(rev), 10
	p := read(graph)
	if len(p.Facts) != 1 || p.Facts[0].Certainty != "inferred" || p.Facts[0].EvidenceID == "" ||
		!p.Facts[0].At.Equal(at) || !p.Facts[0].Earliest.Equal(at.Add(-bound)) || !p.Facts[0].Latest.Equal(at.Add(bound)) {
		t.Fatalf("graph lineage or bounds = %+v", p)
	}
	entity := graph
	entity.Kind, entity.ID = "get_entity", p.Facts[0].EntityID
	if page := read(entity); len(page.Facts) != 1 || page.Facts[0].ID != entity.ID {
		t.Fatal("scoped entity unavailable")
	}
	near := entity
	near.Kind, near.Depth = "neighbours", 1
	if page := read(near); len(page.Facts) != 1 || page.Facts[0].ID != p.Facts[0].ID {
		t.Fatal("neighbour lineage mismatch")
	}
	for _, id := range []string{foreign, hashOf(foreign), first.Facts[0].ID, hashOf(outside)} {
		entity.ID = id
		deny(turn.Lease, entity)
	}
	graph.Revision++
	deny(turn.Lease, graph)
	graph.Revision--
	mustExec(t, f.admin, `DELETE FROM analysis_readers WHERE evidence_id=$1`, allowed)
	if p := read(graph); len(p.Facts) != 0 {
		t.Fatal("assertion survived loss of support")
	}
	if p := read(summary); len(p.Facts) != 1 || p.Facts[0].Count != 1 {
		t.Fatal("source reader revocation ignored")
	}
	mustExec(t, f.admin, `UPDATE agent_authorities SET revoked=true WHERE epoch_id=$1`, f.epoch)
	deny(turn.Lease, q)
}

// Only the SQL engine is substituted. The published Parquet segment,
// manifest, private broker, snapshot and grant rechecks are real.
type modelEventEngine struct{ other, event analysis.Event }

func (m modelEventEngine) Search(_ context.Context, req lakequery.EngineRequest, segments []lakequery.SegmentInput) ([]analysis.Event, error) {
	if len(segments) != 1 || segments[0].Segment.EvidenceID != m.event.Ref.EvidenceID ||
		!(req.Query.EqualField == "event_id" && req.Query.EqualValue == m.event.ID ||
			req.Query.EqualField == "evidence_id" && req.Query.EqualValue == m.event.Ref.EvidenceID) {
		return nil, analysis.ErrInvalidQuery
	}
	if req.Query.EqualField == "event_id" || req.After.ID == m.other.ID {
		return []analysis.Event{m.event}, nil
	}
	if req.TotalMatches != nil {
		*req.TotalMatches = 2
	}
	return []analysis.Event{m.other, m.event}, nil
}

func checkModelLake(t *testing.T) {
	l := newLakeFixture(t)
	mustExec(t, l.roles.Owner, "UPDATE operators SET investigator=true WHERE id=$1", l.actorID)
	lease := l.start(t, "fixture1")
	spec := l.spec(lease, "fixture1", 0)
	ctx := l.ctx(t)
	w, err := parquet.OpenWriter(ctx, l.root, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Abort()
	ref := analysis.RawRef{CaseID: l.caseID, EvidenceID: l.evidenceID, SHA256: l.sha, Size: l.size, Format: spec.SourceFormat, Locator: "offset:0"}
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	bound := time.Second
	event := analysis.Event{Ref: ref, ID: analysis.EventID(ref), SourceID: "denied-host", ClassUID: 6003,
		ParserVersion: spec.ParserVersion, SchemaVersion: spec.SchemaVersion, MappingVersion: spec.MappingVersion,
		Time:   analysis.ResolveTime(analysis.TimeInput{Claimed: at.Format(time.RFC3339), Basis: "source", ErrorBound: &bound}),
		Fields: map[string]string{"denied-field": "denied-value"}}
	other := event
	other.Ref.Locator = "offset:1"
	other.ID = analysis.EventID(other.Ref)
	other.ClassUID = 3002
	other.Time = analysis.ResolveTime(analysis.TimeInput{Claimed: at.Add(-time.Second).Format(time.RFC3339), Basis: "source", ErrorBound: &bound})
	if err := w.Append(ctx, []analysis.Event{other, event}); err != nil {
		t.Fatal(err)
	}
	segment, err := w.Seal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	coverage := analysis.Coverage{Parsed: 2}
	if err := l.normalizer.PublishSegment(ctx, lease, segment, coverage); err != nil {
		t.Fatal(err)
	}
	if err := l.normalizer.ActivateLakeGeneration(ctx, lease, spec.GenerationID, coverage); err != nil {
		t.Fatal(err)
	}
	cfg := l.roles.Owner.Pool.Config().Copy()
	cfg.ConnConfig.RuntimeParams["role"] = "fartex_gateway"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	f := m5World{l.roles.Owner, &ledger.DB{Pool: pool}, ledger.NewID(), ledger.NewID(), l.actorID, l.caseID}
	mustExec(t, f.admin, "SELECT agent_fixture_epoch($1,$2,$3,NULL,$4)", f.epoch, f.caseID, f.actor, f.lead)
	turn := f.projectionLease(t, []string{l.evidenceID}, []string{ledger.NewID()}, []string{"list_evidence", "search_events", "get_event_summary"})
	query := ledger.AgentReadQuery{Kind: "list_evidence", Start: turn.Scope.Start, End: turn.Scope.End, Limit: 5}
	p, err := f.db.AgentModelProjection(ctx, turn.Lease, query)
	if err != nil || len(p.Facts) != 1 {
		t.Fatalf("source selection: %+v, %v", p, err)
	}
	client := &lakequery.Client{Broker: &lakequery.Broker{
		Authority: l.roles.API, Root: l.root, CursorKey: make([]byte, 32), Engine: modelEventEngine{other, event},
	}}
	ctx = ledger.WithAgentEventReader(ctx, l.roles.API, client)
	query.SourceID, query.Family, query.Code = p.Facts[0].ID, "ocsf", "6003"
	query.Kind, query.Limit = "search_events", 1
	first, err := f.db.AgentModelProjection(ctx, turn.Lease, query)
	if err != nil || len(first.Facts) != 0 || len(first.NextCursor) != 64 || first.Coverage != "partial" {
		t.Fatalf("filtered first page: %+v, %v", first, err)
	}
	query.Cursor = first.NextCursor
	changed := query
	changed.Code = "3002"
	if _, err := f.db.AgentModelProjection(ctx, turn.Lease, changed); err == nil {
		t.Fatal("cursor accepted across event classes")
	}
	for _, kind := range []ledger.AgentReadKind{"search_events", "get_event_summary"} {
		query.Kind = kind
		page, err := f.db.AgentModelProjection(ctx, turn.Lease, query)
		if err != nil || len(page.Facts) != 1 {
			t.Fatalf("%s: %+v, %v", kind, page, err)
		}
		got := page.Facts[0]
		raw, err := json.Marshal(page)
		if err != nil || strings.Contains(string(raw), "denied-") || got.ID != event.ID || got.Code != "6003" ||
			got.EvidenceID != query.SourceID || !got.At.Equal(at) || !got.Earliest.Equal(at.Add(-bound)) || !got.Latest.Equal(at.Add(bound)) {
			t.Fatalf("event projection = %+v, %v", got, err)
		}
		query.ID, query.Cursor = got.ID, ""
	}
	mustExec(t, f.admin, "DELETE FROM analysis_readers WHERE evidence_id=$1", l.evidenceID)
	if _, err := f.db.AgentModelProjection(ctx, turn.Lease, query); err == nil {
		t.Fatal("event summary survived revocation")
	}
}
