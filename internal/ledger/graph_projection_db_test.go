package ledger_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestM4GraphScope(t *testing.T) {
	ctx := context.Background()
	r := ledgertest.OpenRoles(t)
	c, a := assertionFixture(t, r.Owner)
	outsider := ledger.NewID()
	mustExec(t, r.Owner, `INSERT INTO operators(id,name) VALUES ($1,'graph-outsider')`, outsider)
	other, err := r.Owner.CreateCase(ctx, outsider, "graph-outsider", "Other case")
	if err != nil {
		t.Fatal(err)
	}
	visible := assertionSource(t, r.Owner, c)
	rev := recordAssertion(t, r.API, c, a)
	read := func(q ledger.GraphQuery) ledger.GraphProjection {
		t.Helper()
		p, err := r.API.ReadGraphProjection(ctx, c.ID, c.CreatedBy, q)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, actor := range []string{"", other.CreatedBy} {
		if _, err := r.API.ReadGraphProjection(ctx, c.ID, actor, ledger.GraphQuery{At: rev}); !errors.Is(err, ledger.ErrNotFound) {
			t.Fatalf("foreign projection: %v", err)
		}
		if _, err := r.API.ReadGraphChanges(ctx, c.ID, actor, rev, 10); !errors.Is(err, ledger.ErrNotFound) {
			t.Fatalf("foreign changes: %v", err)
		}
	}
	full := read(ledger.GraphQuery{Whole: true})
	if full.Revision != rev || len(full.Nodes) != 4 || len(full.Edges) != 1 || full.Edges[0].ID != a.ID ||
		full.Scope == "" || full.KnownFrom.IsZero() || full.RecordedAt.Before(full.KnownFrom) {
		t.Fatalf("authorized projection: %+v", full)
	}
	page := ledger.GraphQuery{Whole: true, Limit: 1}
	page.Cursor = read(page).NextCursor
	if page.Cursor == "" || strings.Contains(page.Cursor, c.ID) {
		t.Fatal("missing or transparent cursor")
	}
	for _, bad := range []ledger.GraphQuery{
		{Whole: true, Limit: 1, Cursor: page.Cursor + "x"},
		{Whole: true, Limit: 1, Cursor: page.Cursor, At: rev - 1},
		{FocusID: a.SourceID, Limit: 1, Cursor: page.Cursor},
	} {
		if _, err := r.API.ReadGraphProjection(ctx, c.ID, c.CreatedBy, bad); !errors.Is(err, ledger.ErrGraphReset) {
			t.Fatalf("cursor escaped binding: %v", err)
		}
	}
	if _, err := r.API.ReadGraphProjection(ctx, other.ID, other.CreatedBy, page); !errors.Is(err, ledger.ErrGraphReset) {
		t.Fatalf("cross-case cursor: %v", err)
	}
	mustExec(t, r.Owner, `DELETE FROM analysis_readers WHERE evidence_id=$1`, a.Evidence[0].EvidenceID)
	if _, err := r.API.ReadGraphProjection(ctx, c.ID, c.CreatedBy, page); !errors.Is(err, ledger.ErrGraphReset) {
		t.Fatalf("stale cursor: %v", err)
	}
	d, err := r.API.ReadGraphChanges(ctx, c.ID, c.CreatedBy, rev, 10)
	if err != nil || !d.Reset || len(d.RemoveNodeIDs)+len(d.RemoveEdgeIDs)+len(d.UpsertNodes)+len(d.UpsertEdges)+len(d.Coverage) != 0 {
		t.Fatalf("scope change must reset without disclosing old IDs: %+v %v", d, err)
	}
	if _, err := r.API.ReadGraphAssertion(ctx, c.ID, c.CreatedBy, a.ID, rev); !errors.Is(err, ledger.ErrNotFound) {
		t.Fatalf("revoked historical assertion: %v", err)
	}
	for _, at := range []ledger.GraphRevision{0, rev} {
		p := read(ledger.GraphQuery{At: at, Whole: true})
		body, err := json.Marshal(p)
		if err != nil || strings.Contains(string(body), a.Evidence[0].EvidenceID) || p.Scope == full.Scope ||
			len(p.Nodes) != 1 || p.Nodes[0].ID != "evidence:"+visible.EvidenceID || len(p.Edges) != 0 ||
			len(p.Coverage) != 1 || p.Coverage[0].SourceID != p.Nodes[0].ID || p.Coverage[0].State != "unknown" ||
			p.Coverage[0].ReasonCode != "unavailable" {
			t.Fatalf("unavailable vs hidden evidence: %+v %v", p, err)
		}
	}
}

func TestM4GraphDeltaConverges(t *testing.T) {
	ctx := context.Background()
	r := ledgertest.OpenRoles(t)
	c, a := assertionFixture(t, r.Owner)
	first := recordAssertion(t, r.API, c, a)
	read := func(q ledger.GraphQuery) ledger.GraphProjection {
		t.Helper()
		p, err := r.API.ReadGraphProjection(ctx, c.ID, c.CreatedBy, q)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	page := read(ledger.GraphQuery{Whole: true, Limit: 1})
	focused := read(ledger.GraphQuery{FocusID: a.SourceID})
	if focused.NextCursor != "" || focused.Scope != "" {
		t.Error("focused view issued a whole-graph changes receipt")
	}
	if page.NextCursor == "" || page.Scope != "" {
		t.Error("partial page issued a whole-graph changes receipt")
	}
	if incomplete, err := r.API.ReadGraphChanges(ctx, c.ID, c.CreatedBy, first, 100); err != nil || !incomplete.Reset {
		t.Fatalf("partial reads authorized a resume: %+v %v", incomplete, err)
	}
	done := make(chan error, 1)
	go func() { done <- r.API.SetCaseStatus(ctx, c.ID, c.CreatedBy, "contained") }()
	base := read(ledger.GraphQuery{Whole: true})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !((base.Revision == first && base.CaseStatus == "open") || (base.Revision == first+1 && base.CaseStatus == "contained")) {
		t.Fatalf("torn read: %+v", base)
	}
	a.Review, a.Expected, a.IdempotencyKey = "rejected", first, ledger.NewID()
	recordAssertion(t, r.API, c, a)
	ep := seedEndpoint(t, r.Owner, "C.0123456789abcdef", "server")
	col := newCollection(t, r.Owner, c.ID, ep.ID)
	seen := map[string]bool{}
	for i := 0; ; i++ {
		if i > 4 || page.Revision != first || page.CaseStatus != "open" {
			t.Fatal("page drift or cursor loop")
		}
		for _, n := range page.Nodes {
			seen[n.ID] = true
		}
		for _, e := range page.Edges {
			seen[e.ID] = true
		}
		if page.NextCursor == "" {
			break
		}
		if page.Scope != "" {
			t.Fatal("receipt before last page")
		}
		page = read(ledger.GraphQuery{Whole: true, Limit: 1, Cursor: page.NextCursor})
	}
	if len(seen) != 4 || !seen[a.ID] || !seen[a.SourceID] || !seen[a.TargetID] {
		t.Fatalf("incomplete pages: %v", seen)
	}
	resumed, err := r.API.ReadScopedGraphChanges(ctx, c.ID, c.CreatedBy, first, 100, page.Scope)
	if page.Scope == "" || err != nil || resumed.Reset || resumed.Through <= first {
		t.Fatalf("final page failed to authorize resume: %+v %v", resumed, err)
	}
	changes := func(after ledger.GraphRevision) ledger.GraphChanges {
		t.Helper()
		d, err := r.API.ReadGraphChanges(ctx, c.ID, c.CreatedBy, after, 100)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	d := changes(base.Revision)
	if d.Reset || d.After != base.Revision || d.Through <= base.Revision+1 || !reflect.DeepEqual(d, changes(base.Revision)) {
		t.Fatalf("duplicate or skipped invalidation: %+v", d)
	}
	if gap := changes(d.Through + 1); !gap.Reset {
		t.Fatal("future resume point did not reset")
	}
	if same := changes(d.Through); same.Reset || same.Through != d.Through ||
		len(same.UpsertNodes)+len(same.UpsertEdges)+len(same.RemoveNodeIDs)+len(same.RemoveEdgeIDs) != 0 {
		t.Fatalf("duplicate delivery: %+v", same)
	}
	nodes, edges := map[string]ledger.GraphNode{}, map[string]ledger.Assertion{}
	for _, n := range append(base.Nodes, d.UpsertNodes...) {
		nodes[n.ID] = n
	}
	for _, e := range append(base.Edges, d.UpsertEdges...) {
		edges[e.ID] = e
	}
	for _, id := range d.RemoveNodeIDs {
		delete(nodes, id)
	}
	for _, id := range d.RemoveEdgeIDs {
		delete(edges, id)
	}
	fresh := read(ledger.GraphQuery{Whole: true})
	if fresh.Revision != d.Through || fresh.Scope != d.Scope || fresh.CaseStatus != d.CaseStatus ||
		!reflect.DeepEqual(fresh.Coverage, d.Coverage) || len(fresh.Nodes) != len(nodes) || len(edges) != 1 || len(fresh.Edges) != 1 {
		t.Fatalf("did not converge: %+v vs %+v", d, fresh)
	}
	for _, n := range fresh.Nodes {
		if !reflect.DeepEqual(nodes[n.ID], n) {
			t.Fatalf("lost node: %+v", n)
		}
	}
	e := fresh.Edges[0]
	if e.Predicate != ledger.EdgeCollectedFrom || e.SourceID != "endpoint:"+ep.ID || e.TargetID != "collection:"+col.ID ||
		!reflect.DeepEqual(edges[e.ID], e) || ledger.GraphPredicateLabel(e.Predicate) == "" || ledger.GraphPredicateLabel("unknown") != "" {
		t.Fatalf("provenance mismatch: %+v", e)
	}
}

func TestM4GraphProjectionLineage(t *testing.T) {
	ctx := context.Background()
	r := ledgertest.OpenRoles(t)
	c, a := assertionFixture(t, r.Owner)
	read := func(at ledger.GraphRevision) ledger.GraphProjection {
		t.Helper()
		p, err := r.API.ReadGraphProjection(ctx, c.ID, c.CreatedBy, ledger.GraphQuery{At: at, Whole: true})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	baseline := read(1)
	if !baseline.KnownFrom.Equal(baseline.RecordedAt) {
		t.Fatal("first revision is not the history boundary")
	}
	rev := recordAssertion(t, r.API, c, a)
	m, err := r.API.MergeEntities(ctx, c.ID, c.CreatedBy, ledger.MergeInput{
		LeftID: a.SourceID, RightID: a.TargetID, Evidence: a.Evidence, Expected: rev,
		Reason: "Same task instance", IdempotencyKey: ledger.NewID(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.API.ReverseEntityMerge(ctx, c.ID, c.CreatedBy, m.ID, m.Revision, "Separate instances"); err != nil {
		t.Fatal(err)
	}
	merged := read(m.Revision)
	if len(merged.Edges) != 1 || merged.Edges[0].SourceID != m.CanonicalID || merged.Edges[0].TargetID != m.CanonicalID ||
		!merged.KnownFrom.Equal(baseline.KnownFrom) || !reflect.DeepEqual(merged.Edges[0].Evidence, a.Evidence) {
		t.Fatalf("historical canonical endpoints or citations: %+v", merged)
	}
	detail, err := r.API.ReadGraphAssertion(ctx, c.ID, c.CreatedBy, a.ID, m.Revision)
	if err != nil || !reflect.DeepEqual(detail, merged.Edges[0]) {
		t.Fatalf("canonical detail: %+v %v", detail, err)
	}
	original, err := r.API.ReadAssertion(ctx, c.ID, c.CreatedBy, a.ID, m.Revision)
	if err != nil || original.SourceID != a.SourceID || original.TargetID != a.TargetID ||
		!reflect.DeepEqual(read(0).Edges, []ledger.Assertion{original}) {
		t.Fatal("lost original identity or failed to reverse merge")
	}
	// Many evidence links must not expand every finding/entity relationship
	// into another copy of the entire evidence list.
	f := ledger.NewID()
	mustExec(t, r.Owner, `INSERT INTO evidence(id,case_id,sha256,size_bytes,kind,original_name,source,stored_at,added_by)
		SELECT gen_random_uuid(),$1,encode(sha256(i::text::bytea),'hex'),1,'log','source','{}','store','fixture'
		FROM generate_series(1,32) i`, c.ID)
	mustExec(t, r.Owner, `INSERT INTO findings(id,case_id,title,summary,source,created_by)
		VALUES ($1,$2,'Finding','Summary','{}','fixture')`, f, c.ID)
	mustExec(t, r.Owner, `INSERT INTO finding_evidence(finding_id,evidence_id) SELECT $1,id FROM evidence WHERE case_id=$2`, f, c.ID)
	mustExec(t, r.Owner, `INSERT INTO finding_entities(finding_id,entity_id,role) VALUES ($1,$2,'opaque-role')`, f, strings.TrimPrefix(a.SourceID, "entity:"))
	if err := r.API.SetCaseStatus(ctx, c.ID, c.CreatedBy, "contained"); err != nil {
		t.Fatal(err)
	}
	var involves ledger.Assertion
	sources := map[string]bool{}
	for _, edge := range read(0).Edges {
		switch edge.Predicate {
		case ledger.EdgeSupports:
			sources[edge.Evidence[0].EvidenceID] = true
		case ledger.EdgeInvolves:
			involves = edge
		}
	}
	if len(sources) != 33 || !ledger.ValidID(involves.ID) || involves.SupportCount != 33 ||
		!reflect.DeepEqual(involves.Evidence, []ledger.SupportRef{{Kind: "finding", ObjectID: f}}) {
		t.Fatalf("unbounded or unsupported finding provenance: %d %+v", len(sources), involves)
	}
	if got, err := r.API.ReadGraphAssertion(ctx, c.ID, c.CreatedBy, involves.ID, 0); err != nil || !reflect.DeepEqual(got, involves) {
		t.Fatalf("provenance detail: %+v %v", got, err)
	}
}
