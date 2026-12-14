package api

import (
	"strconv"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
)

func TestM4GraphLegacySupportCount(t *testing.T) {
	// Two rules cited the same evidence item and original locator.
	_, edges := legacyGraph(ledger.GraphSnapshot{
		Nodes: []ledger.GraphNode{{ID: "src"}, {ID: "dst"}},
		Edges: []ledger.GraphEdge{{
			Source: "src", Target: "dst", Kind: "started",
			AssertionIDs: []string{"rule-a", "rule-b"}, SupportCount: 1,
		}},
	})
	if len(edges) != 1 || edges[0].Count == nil {
		t.Fatalf("missing legacy count: %+v", edges)
	}
	if got := *edges[0].Count; got != 1 {
		t.Fatalf("shared original counted %d times, want 1", got)
	}
}

func TestM4GraphLegacyScope(t *testing.T) {
	f := newDBFixture(t)
	caseID, findingID := seedEntityCase(t, f)
	hostID := entityIDOf(t, f, findingID, "host", "HOST1")
	path := "/api/v1/cases/" + caseID + "/graph"
	entityPath := "/api/v1/entities/" + hostID
	response := f.do("GET", path, nil, "")
	doc := decodeJSON(t, response)
	tag := response.Header().Get("ETag")
	if response.Code != 200 || tag == "" || doc["case_id"] != caseID || doc["version"] == nil ||
		doc["truncated"] != false || doc["dropped_nodes"] != float64(0) || doc["endpoints_outside"] == nil ||
		doc["collector"] == nil || len(list(t, doc, "nodes")) == 0 || len(list(t, doc, "edges")) == 0 {
		t.Fatalf("legacy graph shape changed: %v", doc)
	}
	for _, item := range list(t, doc, "edges") {
		edge := item.(map[string]any)
		if want := ledger.GraphPredicateLabel(edge["kind"].(string)); want == "" || edge["label"] != want {
			t.Errorf("missing or incorrect legacy caption: %v", edge)
		}
	}
	entity := mustJSON(t, f, entityPath)
	for _, item := range list(t, entity["neighbours"].(map[string]any), "items") {
		if item.(map[string]any)["label"] != "logged on to" {
			t.Errorf("missing neighbour caption: %v", item)
		}
	}
	for k, count := range map[string]int{"findings": 2, "neighbours": 3} {
		page := entity[k].(map[string]any)
		if _, ok := page["next_cursor"]; !ok || len(list(t, page, "items")) != count || page["total"] != float64(count) {
			t.Errorf("legacy %s page changed: %v", k, page)
		}
	}

	t.Run("stream invalidation", func(t *testing.T) {
		event := ledger.CaseEvent{CaseID: caseID, Type: "graph.changed", Payload: []byte(`{"unexpected":"private"}`)}
		kind, data, err := f.server.visibleCaseEvent(t.Context(), event, m3RouteActor(t, f), false)
		if err != nil || kind != "graph.changed" || string(data) != "{}" {
			t.Errorf("unexpected graph invalidation %q %s: %v", kind, data, err)
		}
		f.start(10*time.Second, 10*time.Second)
		var id int64
		if err := f.db.QueryRow(t.Context(), "SELECT max(id) FROM case_events WHERE case_id=$1 AND type='graph.changed'", caseID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		stream := f.openStream(caseID, strconv.FormatInt(id-1, 10))
		defer stream.cancel()
		select {
		case ev := <-stream.events:
			if ev.ID != id || ev.Type != "graph.changed" || ev.Data != "{}" {
				t.Fatalf("wanted empty graph invalidation at %d, got %+v", id, ev)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("missing graph.changed invalidation")
		}
	})

	t.Run("foreign operator", func(t *testing.T) {
		other := secondReachSession(t, f, ledger.NewID())
		for _, url := range []string{path, entityPath} {
			got := doRequest(f.server, "GET", url, "", other, false)
			if got.Code != 404 || got.Header().Get("ETag") != "" {
				t.Errorf("foreign operator received %d and tag %q on %s", got.Code, got.Header().Get("ETag"), url)
			}
		}
	})

	// The original case event version is unchanged when the sole source
	// starts requiring an explicit analysis grant.
	execReachFixture(t, f, "INSERT INTO analysis_sources(case_id,evidence_id) SELECT case_id,id FROM evidence WHERE case_id=$1", caseID)
	request := newRequestWithCookie(f, "GET", path)
	request.Header.Set("If-None-Match", tag)
	got := serve(f, request)
	if got.Code != 200 || got.Header().Get("ETag") == tag {
		t.Errorf("withdrawn source retained cached graph: %d tag %q", got.Code, got.Header().Get("ETag"))
	} else {
		filtered := decodeJSON(t, got)
		if len(list(t, filtered, "nodes")) != 0 || len(list(t, filtered, "edges")) != 0 || filtered["dropped_nodes"] != float64(0) {
			t.Errorf("hidden graph content or counts: %v", filtered)
		}
	}
	assertError(t, f.do("GET", entityPath, nil, ""), 404, "not_found")
}
