package api

import (
	"net/url"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

func TestM4GraphPagedResume(t *testing.T) {
	f := newDBFixture(t)
	id, actor, a, rev := seedProjection(t, f)
	base := "/api/v1/cases/" + id + "/graph/"
	get := func(path string) map[string]any { return m3RouteOK(t, m3RouteGet(f, base+path)) }
	changes := func(after string, scope any) string {
		return "changes?after=" + after + "&scope=" + url.QueryEscape(scope.(string))
	}
	first := get("projection")
	a.ID, a.IdempotencyKey = ledger.NewID(), ledger.NewID()
	a.Predicate, a.Certainty = "possible_alias", "possible"
	if _, err := f.apiDB.RecordAssertions(t.Context(), id, actor, []ledger.AssertionInput{a}); err != nil {
		t.Fatal(err)
	}
	// The new edge and current coverage cannot fit in one row.
	gap := get(changes(rev, first["scope"]) + "&limit=1")
	if gap["reset"] != true || gap["scope"] != "" || gap["caseStatus"] != "" {
		t.Fatalf("oversized delta did not reset: %v", gap)
	}
	for _, key := range []string{"upsertNodes", "upsertEdges", "removeNodeIds", "removeEdgeIds", "coverage"} {
		if len(list(t, gap, key)) != 0 {
			t.Fatalf("partial %s in reset", key)
		}
	}
	fresh := get("projection")
	page := get("projection?limit=1")
	if page["nextCursor"] == nil || fresh["revision"] != gap["through"] {
		t.Fatal("expected a multi-page replacement snapshot at the reset head")
	}
	// Advance the head between pages. The cursor pins the old head, and the
	// final receipt must allow catching up without restarting pagination.
	if err := f.apiDB.SetCaseStatus(t.Context(), id, actor, "contained"); err != nil {
		t.Fatal(err)
	}
	nodes, edges := map[string]map[string]any{}, map[string]map[string]any{}
	var coverage []any
	rows := len(list(t, fresh, "nodes")) + len(list(t, fresh, "edges")) + len(list(t, fresh, "coverage"))
	for i := range rows {
		if page["revision"] != fresh["revision"] || page["caseStatus"] != "open" {
			t.Fatal("page crossed revisions")
		}
		for key, node := range graphItems(t, page, "nodes") {
			nodes[key] = node // edge pages repeat their endpoints
		}
		for key, edge := range graphItems(t, page, "edges") {
			edges[key] = edge
		}
		coverage = append(coverage, list(t, page, "coverage")...)
		if i+1 < rows {
			cursor, ok := page["nextCursor"].(string)
			if !ok || cursor == "" || page["scope"] != "" {
				t.Fatalf("invalid continuation on page %d", i+1)
			}
			page = get("projection?limit=1&cursor=" + url.QueryEscape(cursor))
		}
	}
	if page["nextCursor"] != nil || page["scope"] != fresh["scope"] ||
		!reflect.DeepEqual(nodes, graphItems(t, fresh, "nodes")) || !reflect.DeepEqual(edges, graphItems(t, fresh, "edges")) ||
		!reflect.DeepEqual(coverage, fresh["coverage"]) {
		t.Fatal("paged resnapshot differs from the complete snapshot")
	}
	if edge := edges[a.ID]; edge["label"] != "may be the same as" || edge["certainty"] != "possible" || edge["sourceId"] != a.SourceID || edge["targetId"] != a.TargetID {
		t.Fatalf("missing alias caption or certainty: %v", edge)
	}
	delta := get(changes(page["revision"].(string), page["scope"]))
	head := get("projection")
	if delta["reset"] != false || delta["through"] != head["revision"] || delta["caseStatus"] != "contained" || delta["scope"] != head["scope"] {
		t.Fatal("completed page receipt failed to resume at current head")
	}
	if again := get(changes(delta["through"].(string), delta["scope"])); again["reset"] != false || again["through"] != delta["through"] {
		t.Fatal("delta receipt failed to resume")
	}
}

func TestM4GraphStreamResumeAndWithdrawal(t *testing.T) {
	f := newDBFixture(t)
	id, actor, _, _ := seedProjection(t, f)
	approver := ledger.NewID()
	secondReachSession(t, f, approver)
	seedReachTarget(t, f, reach.Scope{CaseID: id, TenantID: "fixture", PolicyRevision: 1,
		Target: reach.Target{ID: ledger.NewID(), ProfileID: "brokered:fixture-logs", Operation: "read"}}, actor, approver)
	lastGraphID := func() string {
		t.Helper()
		var n int64
		if err := f.db.QueryRow(t.Context(), "SELECT max(id) FROM case_events WHERE case_id=$1 AND type='graph.changed'", id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(n, 10)
	}
	last := lastGraphID()
	if err := f.apiDB.SetCaseStatus(t.Context(), id, actor, "contained"); err != nil {
		t.Fatal(err)
	}
	f.start(10*time.Second, 10*time.Second)
	stream := f.openStream(id, last)
	defer stream.cancel()
	next := func() (sseEvent, bool) {
		t.Helper()
		select {
		case event, ok := <-stream.events:
			return event, ok
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for stream")
			return sseEvent{}, false
		}
	}
	access := sseEvent{Type: "reach.access_changed", Data: "{}"}
	if event, _ := next(); event != access {
		t.Fatalf("missing reconnect scope check: %+v", event)
	}
	if event, _ := next(); event.Type != "graph.changed" || event.Data != "{}" || strconv.FormatInt(event.ID, 10) != lastGraphID() {
		t.Fatalf("expected only the newer invalidation: %+v", event)
	}
	execReachFixture(t, f, "UPDATE reach_memberships SET can_request=false WHERE case_id=$1 AND actor_id=$2", id, actor)
	event, _ := next()
	if event == (sseEvent{Type: "analysis.updated", Data: "{}"}) {
		event, _ = next()
	}
	if event != access {
		t.Fatalf("missing midstream withdrawal: %+v", event)
	}
	if event, ok := next(); ok {
		t.Fatalf("stream continued after withdrawal: %+v", event)
	}
	reconnect := f.openStream(id, last)
	defer reconnect.cancel()
	if got := reconnect.response.StatusCode; got != 404 {
		t.Fatalf("reconnected after withdrawal: %d", got)
	}
}
