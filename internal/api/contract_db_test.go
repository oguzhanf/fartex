package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
)

// These tests hold the API contract points that the portal asked for after the
// first live check: one shape for a host, an entity route, a graph document that
// carries the live state, one page size for the occurrences, and findings paging
// that keeps its place while new findings arrive.

// (a) A host is an object {id, display} everywhere. The string stays as host_display.
func TestHostIsAnObjectOnFindingsTimelineAndGraphNodes(t *testing.T) {
	f := newDBFixture(t)
	caseID, _ := seedFindings(t, f)

	findings := list(t, mustJSON(t, f, "/api/v1/cases/"+caseID+"/findings"), "items")
	var hostID string
	for _, item := range findings {
		m := item.(map[string]any)
		if m["title"] == "Suspicious thing A" {
			hostID = m["host"].(map[string]any)["id"].(string)
		}
	}
	if hostID == "" {
		t.Fatal("the finding has no host")
	}

	for _, entry := range list(t, mustJSON(t, f, "/api/v1/cases/"+caseID+"/timeline"), "items") {
		item := entry.(map[string]any)
		host, ok := item["host"].(map[string]any)
		if !ok {
			t.Fatalf("a timeline item's host is %T (%v), want an object", item["host"], item["host"])
		}
		if item["finding_title"] == "Suspicious thing A" && (host["id"] != hostID || host["display"] != "HOST1") {
			t.Errorf("timeline host = %v, want id %s HOST1", host, hostID)
		}
		if item["host_display"] != host["display"] {
			t.Errorf("host_display = %v, host = %v", item["host_display"], host)
		}
	}

	doc := mustJSON(t, f, "/api/v1/cases/"+caseID+"/graph")
	checked := 0
	for _, n := range list(t, doc, "nodes") {
		node := n.(map[string]any)
		if node["kind"] != "finding" || node["label"] != "Suspicious thing A" {
			continue
		}
		checked++
		host, ok := node["host"].(map[string]any)
		if !ok || host["id"] != hostID || host["display"] != "HOST1" || node["host_display"] != "HOST1" {
			t.Errorf("graph finding node host = %v (%v), host_display = %v", node["host"], hostID, node["host_display"])
		}
	}
	if checked != 1 {
		t.Errorf("saw %d finding nodes of A", checked)
	}
}

// entityIDOf finds an entity of a case by kind and display in the finding detail.
func entityIDOf(t *testing.T, f *dbFixture, findingID, kind, display string) string {
	t.Helper()
	one := mustJSON(t, f, "/api/v1/findings/"+findingID)
	for _, e := range list(t, one, "entities") {
		m := e.(map[string]any)
		if m["kind"] == kind && m["display"] == display {
			return m["id"].(string)
		}
	}
	for _, e := range list(t, one, "hosts") {
		m := e.(map[string]any)
		if kind == "host" && m["display"] == display {
			return m["id"].(string)
		}
	}
	t.Fatalf("no %s %s in %v", kind, display, one)
	return ""
}

// seedEntityCase makes one finding on HOST1 with an account that logged on to it,
// and a second finding on HOST1 that involves another account.
func seedEntityCase(t *testing.T, f *dbFixture) (caseID, findingID string) {
	t.Helper()
	caseID = f.createCase("Entities")["id"].(string)
	ev := f.logEvidence(caseID, "Security.evtx")
	run := f.beginRun(ev.ID)
	var matches []ledger.DetectionMatch
	for i := 0; i < 3; i++ {
		key := fmt.Sprintf(`corp\user%d`, i)
		m := match("rule-a", "Thing A", "high", int64(i+1), "host1")
		m.Links = []ledger.EntityLink{{Entity: ledger.EntityInput{Kind: ledger.EntityAccount, Key: key, Display: strings.ToUpper(key)}, Role: "subject"}}
		m.Edges = []ledger.EdgeInput{{Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: key},
			Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "host1"}, Kind: ledger.EdgeLoggedOnTo}}
		matches = append(matches, m)
	}
	matches = append(matches, match("rule-b", "Thing B", "low", 9, "host1"))
	f.addMatches(run.ID, matches...)
	findings := list(t, mustJSON(t, f, "/api/v1/cases/"+caseID+"/findings"), "items")
	for _, item := range findings {
		if m := item.(map[string]any); m["title"] == "Thing A" {
			findingID = m["id"].(string)
		}
	}
	return caseID, findingID
}

// (b) GET /api/v1/entities/{id}
func TestEntityRouteShowsTheEntityItsFindingsAndNeighbours(t *testing.T) {
	f := newDBFixture(t)
	caseID, findingID := seedEntityCase(t, f)
	hostID := entityIDOf(t, f, findingID, "host", "HOST1")

	body := mustJSON(t, f, "/api/v1/entities/"+hostID)
	if body["id"] != hostID || body["case_id"] != caseID || body["kind"] != "host" || body["display"] != "HOST1" {
		t.Fatalf("entity = %v", body)
	}
	for _, key := range []string{"attrs", "first_seen", "last_seen", "findings", "neighbours"} {
		if _, ok := body[key]; !ok {
			t.Errorf("the entity has no %q: %v", key, body)
		}
	}
	findings := body["findings"].(map[string]any)
	titlesSeen := map[string]bool{}
	for _, item := range list(t, findings, "items") {
		m := item.(map[string]any)
		titlesSeen[m["title"].(string)] = true
		for _, key := range []string{"id", "ref", "title", "severity", "certainty", "roles", "created_at"} {
			if _, ok := m[key]; !ok {
				t.Errorf("an entity finding has no %q: %v", key, m)
			}
		}
	}
	if !titlesSeen["Thing A"] || !titlesSeen["Thing B"] || findings["total"] != float64(2) {
		t.Errorf("findings of the host = %v (total %v)", titlesSeen, findings["total"])
	}
	neighbours := body["neighbours"].(map[string]any)
	items := list(t, neighbours, "items")
	if len(items) != 3 || neighbours["total"] != float64(3) || neighbours["next_cursor"] != nil {
		t.Fatalf("neighbours = %v", neighbours)
	}
	first := items[0].(map[string]any)
	other := first["entity"].(map[string]any)
	if first["edge_kind"] != "logged_on_to" || first["direction"] != "in" || other["kind"] != "account" || first["count"] != float64(1) ||
		other["id"] == "" || first["first_seen"] == nil || first["last_seen"] == nil {
		t.Errorf("neighbour = %v", first)
	}

	// The account sees the host the other way round.
	accountID := other["id"].(string)
	account := mustJSON(t, f, "/api/v1/entities/"+accountID)
	back := list(t, account["neighbours"].(map[string]any), "items")[0].(map[string]any)
	if back["direction"] != "out" || back["entity"].(map[string]any)["id"] != hostID {
		t.Errorf("the account's neighbour = %v", back)
	}

	assertError(t, f.do("GET", "/api/v1/entities/"+ledger.NewID(), nil, ""), 404, "not_found")
	assertError(t, f.do("GET", "/api/v1/entities/not-a-uuid", nil, ""), 404, "not_found")
}

func TestEntityRouteIsPagedAndBoundByCursors(t *testing.T) {
	f := newDBFixture(t)
	_, findingID := seedEntityCase(t, f)
	hostID := entityIDOf(t, f, findingID, "host", "HOST1")
	oldF, oldN := entityFindingsPageSize, entityNeighboursPageSize
	entityFindingsPageSize, entityNeighboursPageSize = 1, 2
	t.Cleanup(func() { entityFindingsPageSize, entityNeighboursPageSize = oldF, oldN })
	path := "/api/v1/entities/" + hostID

	body := mustJSON(t, f, path)
	neighbours := body["neighbours"].(map[string]any)
	cursor, _ := neighbours["next_cursor"].(string)
	if len(list(t, neighbours, "items")) != 2 || cursor == "" || neighbours["total"] != float64(3) {
		t.Fatalf("neighbours page 1 = %v", neighbours)
	}
	seen := map[string]bool{}
	for _, item := range list(t, neighbours, "items") {
		seen[item.(map[string]any)["entity"].(map[string]any)["id"].(string)] = true
	}
	next := mustJSON(t, f, path+"?neighbours_cursor="+url.QueryEscape(cursor))["neighbours"].(map[string]any)
	if len(list(t, next, "items")) != 1 || next["next_cursor"] != nil {
		t.Fatalf("neighbours page 2 = %v", next)
	}
	for _, item := range list(t, next, "items") {
		id := item.(map[string]any)["entity"].(map[string]any)["id"].(string)
		if seen[id] {
			t.Errorf("neighbour %s is on both pages", id)
		}
	}

	findings := body["findings"].(map[string]any)
	fcursor, _ := findings["next_cursor"].(string)
	if len(list(t, findings, "items")) != 1 || fcursor == "" {
		t.Fatalf("findings page 1 = %v", findings)
	}
	rest := mustJSON(t, f, path+"?findings_cursor="+url.QueryEscape(fcursor))["findings"].(map[string]any)
	if len(list(t, rest, "items")) != 1 || rest["next_cursor"] != nil {
		t.Fatalf("findings page 2 = %v", rest)
	}

	// A bad cursor, and a cursor that belongs to another entity.
	assertError(t, f.do("GET", path+"?neighbours_cursor=zzz", nil, ""), 400, "bad_request")
	assertError(t, f.do("GET", path+"?findings_cursor=zzz", nil, ""), 400, "bad_request")
	accountID := list(t, neighbours, "items")[0].(map[string]any)["entity"].(map[string]any)["id"].(string)
	assertError(t, f.do("GET", "/api/v1/entities/"+accountID+"?neighbours_cursor="+url.QueryEscape(cursor), nil, ""), 400, "bad_request")
}

// (c) The graph document carries the case id, the progress of each collection and
// the connection state of each endpoint.
func TestGraphDocumentCarriesCaseProgressAndConnectionState(t *testing.T) {
	f := newDBFixture(t)
	ctx := context.Background()
	caseID := f.createCase("Live")["id"].(string)
	now := time.Now()
	fresh := f.seedEndpoint("C.fresh", "WS-FRESH", "linux", now)
	stale := f.seedEndpoint("C.stale", "WS-STALE", "linux", now.Add(-time.Hour))
	if err := f.db.SetCollectorState(ctx, true); err != nil {
		t.Fatal(err)
	}
	for _, endpointID := range []string{fresh, stale} {
		if _, _, err := f.db.CreateCollection(ctx, ledger.NewCollection{CaseID: caseID, EndpointID: endpointID, Profile: "triage-linux",
			Limits: json.RawMessage(`{}`), Actor: "operator"}); err != nil {
			t.Fatal(err)
		}
	}
	// The collector sets the progress without a case event of its own kind that
	// the graph version would follow.
	if _, err := f.db.Exec(ctx, `UPDATE collections SET status = 'transferring', stats = '{"files_done": 3, "files_total": 8, "files_failed": 1, "bytes_done": 4096}'
		WHERE endpoint_id = $1`, fresh); err != nil {
		t.Fatal(err)
	}

	path := "/api/v1/cases/" + caseID + "/graph"
	response := f.do("GET", path, nil, "")
	if response.Code != 200 {
		t.Fatal(response.Code, response.Body)
	}
	etag := response.Header().Get("ETag")
	doc := decodeJSON(t, response)
	if doc["case_id"] != caseID {
		t.Errorf("case_id = %v, want %s", doc["case_id"], caseID)
	}
	if collector, ok := doc["collector"].(map[string]any); !ok || collector["reachable"] != true {
		t.Errorf("collector = %v", doc["collector"])
	}
	endpoints := map[string]map[string]any{}
	var progress map[string]any
	for _, n := range list(t, doc, "nodes") {
		node := n.(map[string]any)
		switch node["kind"] {
		case "endpoint":
			endpoints[node["label"].(string)] = node
		case "collection":
			if node["status"] == "transferring" {
				progress, _ = node["progress"].(map[string]any)
			} else if _, ok := node["progress"].(map[string]any); !ok {
				t.Errorf("a collection node has no progress: %v", node)
			}
		}
	}
	if endpoints["WS-FRESH"]["connected"] != true || endpoints["WS-STALE"]["connected"] != false {
		t.Errorf("connected = fresh %v stale %v", endpoints["WS-FRESH"]["connected"], endpoints["WS-STALE"]["connected"])
	}
	if endpoints["WS-FRESH"]["last_seen"] == nil {
		t.Errorf("an endpoint node has no last_seen: %v", endpoints["WS-FRESH"])
	}
	if progress["files_done"] != float64(3) || progress["files_total"] != float64(8) || progress["files_failed"] != float64(1) || progress["bytes_done"] != float64(4096) {
		t.Errorf("progress = %v", progress)
	}

	// Same state: 304.
	request := newRequestWithCookie(f, "GET", path)
	request.Header.Set("If-None-Match", etag)
	if got := serve(f, request); got.Code != http.StatusNotModified {
		t.Fatalf("an unchanged graph gave %d", got.Code)
	}
	// The ETag follows the live state, not only the case events: progress that
	// moves, and an endpoint that stops answering, each give a new document.
	if _, err := f.db.Exec(ctx, `UPDATE collections SET stats = '{"files_done": 4, "files_total": 8, "files_failed": 1, "bytes_done": 8192}' WHERE endpoint_id = $1`, fresh); err != nil {
		t.Fatal(err)
	}
	request = newRequestWithCookie(f, "GET", path)
	request.Header.Set("If-None-Match", etag)
	moved := serve(f, request)
	if moved.Code != 200 || moved.Header().Get("ETag") == etag {
		t.Fatalf("after progress: %d, etag %q (was %q)", moved.Code, moved.Header().Get("ETag"), etag)
	}
	etag = moved.Header().Get("ETag")
	if _, err := f.db.Exec(ctx, `UPDATE endpoints SET last_seen_at = now() - interval '1 hour' WHERE id = $1`, fresh); err != nil {
		t.Fatal(err)
	}
	request = newRequestWithCookie(f, "GET", path)
	request.Header.Set("If-None-Match", etag)
	lost := serve(f, request)
	if lost.Code != 200 || lost.Header().Get("ETag") == etag {
		t.Fatalf("after an endpoint went quiet: %d, etag %q (was %q)", lost.Code, lost.Header().Get("ETag"), etag)
	}
	for _, n := range list(t, decodeJSON(t, lost), "nodes") {
		if node := n.(map[string]any); node["kind"] == "endpoint" && node["label"] == "WS-FRESH" && node["connected"] != false {
			t.Errorf("the quiet endpoint is still connected: %v", node)
		}
	}
}

// (d) The detail of a finding and the occurrences list use one page size and one
// cursor scheme: walking the detail and then the list sees every occurrence once.
func TestFindingDetailAndOccurrencesListPageTheSameWay(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Pages")["id"].(string)
	ev := f.logEvidence(caseID, "Security.evtx")
	run := f.beginRun(ev.ID)
	var matches []ledger.DetectionMatch
	const total = 2*50 + 17
	for i := int64(1); i <= total; i++ {
		matches = append(matches, match("rule-a", "Many", "high", i, "host1"))
	}
	f.addMatches(run.ID, matches...)
	id := list(t, mustJSON(t, f, "/api/v1/cases/"+caseID+"/findings"), "items")[0].(map[string]any)["id"].(string)

	one := mustJSON(t, f, "/api/v1/findings/"+id)
	page := one["occurrences"].(map[string]any)
	seen := map[float64]bool{}
	sizes := []int{}
	collect := func(page map[string]any) {
		items := list(t, page, "items")
		sizes = append(sizes, len(items))
		for _, o := range items {
			rec := o.(map[string]any)["id"].(float64)
			if seen[rec] {
				t.Errorf("occurrence %v is on two pages", rec)
			}
			seen[rec] = true
		}
	}
	collect(page)
	for guard := 0; page["next_cursor"] != nil && guard < 10; guard++ {
		page = mustJSON(t, f, "/api/v1/findings/"+id+"/occurrences?cursor="+url.QueryEscape(page["next_cursor"].(string)))
		collect(page)
	}
	if len(seen) != total || one["occurrence_count"] != float64(total) {
		t.Errorf("saw %d occurrences of %v", len(seen), one["occurrence_count"])
	}
	if len(sizes) != 3 || sizes[0] != occurrencesPerPage || sizes[1] != occurrencesPerPage || sizes[2] != 17 {
		t.Errorf("page sizes = %v, want the detail and the list to use %d", sizes, occurrencesPerPage)
	}
	// The first page of the list is the same as the occurrences of the detail.
	first := mustJSON(t, f, "/api/v1/findings/"+id+"/occurrences")
	if fmt.Sprint(list(t, first, "items")[0].(map[string]any)["id"]) != fmt.Sprint(list(t, one["occurrences"].(map[string]any), "items")[0].(map[string]any)["id"]) ||
		len(list(t, first, "items")) != len(list(t, one["occurrences"].(map[string]any), "items")) ||
		first["next_cursor"] != one["occurrences"].(map[string]any)["next_cursor"] {
		t.Errorf("the detail and the list do not start the same way")
	}
}

// (e) Findings paging keeps its place when new findings arrive between two pages.
func TestFindingsPagingIsStableWhileNewFindingsArrive(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Arrivals")["id"].(string)
	ev := f.logEvidence(caseID, "Security.evtx")
	run := f.beginRun(ev.ID)
	for i := int64(1); i <= 5; i++ {
		f.addMatches(run.ID, match(fmt.Sprintf("rule-%d", i), fmt.Sprintf("Old %d", i), "high", i, "host1"))
	}
	old := findingsPageSize
	findingsPageSize = 2
	t.Cleanup(func() { findingsPageSize = old })
	base := "/api/v1/cases/" + caseID + "/findings"

	var got []string
	page := mustJSON(t, f, base)
	got = append(got, titles(t, page)...)
	// Three findings arrive after the first page was read.
	for i := int64(6); i <= 8; i++ {
		f.addMatches(run.ID, match(fmt.Sprintf("rule-%d", i), fmt.Sprintf("New %d", i), "high", i, "host1"))
	}
	for guard := 0; page["next_cursor"] != nil && guard < 10; guard++ {
		page = mustJSON(t, f, base+"?cursor="+url.QueryEscape(page["next_cursor"].(string)))
		got = append(got, titles(t, page)...)
	}
	if want := "[Old 5 Old 4 Old 3 Old 2 Old 1]"; fmt.Sprint(got) != want {
		t.Errorf("the pages gave %v, want %s: no repeat, no gap, and the new findings are not in the old pages", got, want)
	}
	// A new read from the start sees the new findings first.
	if first := titles(t, mustJSON(t, f, base)); fmt.Sprint(first) != "[New 8 New 7]" {
		t.Errorf("a fresh first page = %v", first)
	}
}
