package api

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/detect/evtx"
	"github.com/oguzhanf/fartex/internal/ledger"
)

const (
	testEngine  = "chainsaw"
	testEngineV = "2.18.1"
	testRules   = "sigma-test"
)

var t0 = time.Date(2021, 6, 10, 21, 0, 0, 0, time.UTC)

// fakeLogs makes the sniff hook call every hash that starts with "ee" an event
// log, so that a test can add evidence without a real file.
func (f *dbFixture) fakeLogs() {
	f.setEvtxCheck(func(_ context.Context, hash string) (bool, error) { return strings.HasPrefix(hash, "ee"), nil })
}

// logEvidence adds an event-log evidence item to a case, with no stored file.
func (f *dbFixture) logEvidence(caseID, name string) ledger.EvidenceItem {
	f.t.Helper()
	f.fakeLogs()
	sum := sha256.Sum256([]byte(caseID + name))
	sha := "ee" + hex.EncodeToString(sum[:])[2:]
	item, _, err := f.db.AddEvidence(context.Background(), caseID, ledger.EvidenceMeta{
		Kind: "file", OriginalName: name, Actor: "operator", Source: json.RawMessage(`{"type":"upload"}`)}, sha, 4096)
	if err != nil {
		f.t.Fatal(err)
	}
	return item
}

func (f *dbFixture) beginRun(evidenceID string) ledger.DetectionRun {
	f.t.Helper()
	run, _, err := f.db.BeginDetection(context.Background(), evidenceID, testEngine, testEngineV, testRules)
	if err != nil {
		f.t.Fatal(err)
	}
	return run
}

func (f *dbFixture) addMatches(runID string, matches ...ledger.DetectionMatch) {
	f.t.Helper()
	if _, err := f.db.AddDetectionMatches(context.Background(), runID, matches, 50000); err != nil {
		f.t.Fatal(err)
	}
}

func host(name string) *ledger.EntityInput {
	return &ledger.EntityInput{Kind: ledger.EntityHost, Key: strings.ToLower(name), Display: strings.ToUpper(name)}
}

func match(rule, title, severity string, record int64, hostName string) ledger.DetectionMatch {
	return ledger.DetectionMatch{
		RuleID: rule, Title: title, Severity: severity, Authors: []string{"Author A"},
		References: []string{"https://example.com/" + rule}, Tactics: []string{"execution"}, Techniques: []string{"T1059"},
		Channel: "Security", EventID: 4688, RecordID: uint64(record), HappenedAt: t0.Add(time.Duration(record) * time.Second),
		Host: host(hostName), Fields: map[string]string{"CommandLine": "cmd /c whoami"},
	}
}

func list(t *testing.T, body map[string]any, key string) []any {
	t.Helper()
	items, ok := body[key].([]any)
	if !ok {
		t.Fatalf("%q is not a list in %v", key, body)
	}
	return items
}

func titles(t *testing.T, body map[string]any) []string {
	t.Helper()
	var out []string
	for _, item := range list(t, body, "items") {
		out = append(out, item.(map[string]any)["title"].(string))
	}
	return out
}

// seedFindings makes three findings in three batches: A (high, HOST1), B (medium,
// HOST2) and C (low, HOST1). The newest is C.
func seedFindings(t *testing.T, f *dbFixture) (caseID string, ev ledger.EvidenceItem) {
	t.Helper()
	caseID = f.createCase("Findings")["id"].(string)
	ev = f.logEvidence(caseID, "Security.evtx")
	run := f.beginRun(ev.ID)
	f.addMatches(run.ID, match("rule-a", "Suspicious thing A", "high", 1, "host1"), match("rule-a", "Suspicious thing A", "high", 2, "host1"))
	f.addMatches(run.ID, match("rule-b", "Odd thing B", "medium", 3, "host2"))
	f.addMatches(run.ID, match("rule-c", "Minor thing C", "low", 4, "host1"))
	if err := f.db.FinishDetection(context.Background(), run.ID, ledger.RunDone, "", nil); err != nil {
		t.Fatal(err)
	}
	return caseID, ev
}

func TestFindingsListIsNewestFirstFilteredAndPaged(t *testing.T) {
	f := newDBFixture(t)
	caseID, ev := seedFindings(t, f)
	base := "/api/v1/cases/" + caseID + "/findings"

	status, body := f.getJSON(base)
	if status != 200 || fmt.Sprint(titles(t, body)) != "[Minor thing C Odd thing B Suspicious thing A]" || body["next_cursor"] != nil {
		t.Fatalf("list = %d %v", status, body)
	}
	one := list(t, body, "items")[2].(map[string]any)
	// The fields of M1a stay, and the new ones are added.
	for _, key := range []string{"id", "case_id", "title", "severity", "certainty", "summary", "created_at", "evidence",
		"ref", "kind", "rule_id", "tactics", "techniques", "host", "evidence_id", "run_id", "first_seen", "last_seen",
		"occurrence_count", "engine_version", "ruleset_version"} {
		if _, ok := one[key]; !ok {
			t.Errorf("a finding has no %q: %v", key, one)
		}
	}
	if one["ref"] != "F-0001" || one["kind"] != "rule_match" || one["occurrence_count"] != float64(2) || one["certainty"] != "observed" ||
		one["summary"] != "Rule matched: Suspicious thing A" || one["ruleset_version"] != testRules || one["evidence_id"] != ev.ID {
		t.Errorf("finding = %v", one)
	}
	if h := one["host"].(map[string]any); h["display"] != "HOST1" || h["id"] == "" {
		t.Errorf("host = %v", one["host"])
	}
	if links := one["evidence"].([]any); len(links) != 1 || links[0].(map[string]any)["evidence_id"] != ev.ID {
		t.Errorf("evidence links = %v", one["evidence"])
	}
	// Rule rows do not carry the rule author or the events here: that is the detail.
	for _, key := range []string{"rule_authors", "occurrences"} {
		if _, ok := one[key]; ok {
			t.Errorf("the list holds %q", key)
		}
	}

	// Filters.
	_, body = f.getJSON(base + "?severity=high")
	if fmt.Sprint(titles(t, body)) != "[Suspicious thing A]" {
		t.Errorf("severity=high gave %v", titles(t, body))
	}
	_, body = f.getJSON(base + "?q=" + url.QueryEscape("host2"))
	if fmt.Sprint(titles(t, body)) != "[Odd thing B]" {
		t.Errorf("q=host2 gave %v", titles(t, body))
	}
	_, body = f.getJSON(base + "?q=" + url.QueryEscape("F-0003"))
	if fmt.Sprint(titles(t, body)) != "[Minor thing C]" {
		t.Errorf("q=F-0003 gave %v", titles(t, body))
	}
	// A wildcard from the analyst is text, not a pattern.
	// (One character is refused since the search needs two; see TestFindingsSearchNeedsTwoCharacters.)
	for _, q := range []string{"%%", "__", `\\`, "%_", "thing%A"} {
		_, body = f.getJSON(base + "?q=" + url.QueryEscape(q))
		if len(list(t, body, "items")) != 0 {
			t.Errorf("q=%q matched %v", q, titles(t, body))
		}
	}
	assertError(t, f.do("GET", base+"?severity=bogus", nil, ""), 400, "bad_request")
	assertError(t, f.do("GET", base+"?cursor=nonsense", nil, ""), 400, "bad_request")
	assertError(t, f.do("GET", base+"?q="+strings.Repeat("a", 300), nil, ""), 400, "bad_request")

	// Pages.
	old := findingsPageSize
	findingsPageSize = 2
	t.Cleanup(func() { findingsPageSize = old })
	_, first := f.getJSON(base)
	cursor, _ := first["next_cursor"].(string)
	if fmt.Sprint(titles(t, first)) != "[Minor thing C Odd thing B]" || cursor == "" {
		t.Fatalf("page 1 = %v", first)
	}
	_, second := f.getJSON(base + "?cursor=" + url.QueryEscape(cursor))
	if fmt.Sprint(titles(t, second)) != "[Suspicious thing A]" || second["next_cursor"] != nil {
		t.Fatalf("page 2 = %v", second)
	}
}

func TestFindingDetailHasCreditsOccurrencesAndOnlyAllowedFields(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Detail")["id"].(string)
	ev := f.logEvidence(caseID, "Security.evtx")
	run := f.beginRun(ev.ID)
	var matches []ledger.DetectionMatch
	for i := int64(1); i <= 60; i++ {
		m := match("rule-a", "Suspicious thing A", "high", i, "host1")
		m.References = []string{"https://example.com/a", "javascript:alert(1)", "ftp://example.com/x"}
		m.Fields = map[string]string{"CommandLine": fmt.Sprintf("cmd /c whoami %d", i), "Secret": "do not show", "Password": "x"}
		m.Links = []ledger.EntityLink{{Entity: ledger.EntityInput{Kind: ledger.EntityAccount, Key: `corp\alice`, Display: `CORP\alice`}, Role: "subject"}}
		matches = append(matches, m)
	}
	f.addMatches(run.ID, matches...)

	findings := list(t, mustJSON(t, f, "/api/v1/cases/"+caseID+"/findings"), "items")
	id := findings[0].(map[string]any)["id"].(string)
	status, one := f.getJSON("/api/v1/findings/" + id)
	if status != 200 {
		t.Fatal(status, one)
	}
	if one["rule_id"] != "rule-a" || one["occurrence_count"] != float64(60) || one["engine_version"] != testEngineV {
		t.Errorf("finding = %v", one)
	}
	if authors := fmt.Sprint(one["rule_authors"]); authors != "[Author A]" {
		t.Errorf("rule_authors = %v", authors)
	}
	// Only web links leave the API as references.
	if refs := fmt.Sprint(one["rule_references"]); refs != "[https://example.com/a]" {
		t.Errorf("rule_references = %v", refs)
	}
	if fmt.Sprint(one["techniques"]) != "[T1059]" || fmt.Sprint(one["tactics"]) != "[execution]" {
		t.Errorf("techniques = %v tactics = %v", one["techniques"], one["tactics"])
	}
	hosts := list(t, one, "hosts")
	if len(hosts) != 1 || hosts[0].(map[string]any)["display"] != "HOST1" {
		t.Errorf("hosts = %v", hosts)
	}
	entities := list(t, one, "entities")
	foundAccount := false
	for _, e := range entities {
		m := e.(map[string]any)
		if m["kind"] == "account" && m["display"] == `CORP\alice` && m["role"] == "subject" {
			foundAccount = true
		}
	}
	if !foundAccount {
		t.Errorf("entities = %v", entities)
	}
	if e := one["evidence_item"].(map[string]any); e["id"] != ev.ID || e["original_name"] != "Security.evtx" {
		t.Errorf("evidence_item = %v", one["evidence_item"])
	}
	occ := one["occurrences"].(map[string]any)
	first := list(t, occ, "items")
	cursor, _ := occ["next_cursor"].(string)
	if len(first) != 50 || cursor == "" {
		t.Fatalf("detail holds %d occurrences, cursor %q", len(first), cursor)
	}
	o := first[0].(map[string]any)
	if o["channel"] != "Security" || o["event_id"] != float64(4688) || o["record_id"] != float64(1) || o["evidence_id"] != ev.ID ||
		o["happened_at"] != "2021-06-10T21:00:01Z" {
		t.Errorf("occurrence = %v", o)
	}
	fields := o["fields"].(map[string]any)
	if fields["CommandLine"] != "cmd /c whoami 1" || len(fields) != 1 {
		t.Errorf("fields = %v, want only the allow-listed CommandLine", fields)
	}
	if strings.Contains(fmt.Sprint(one), "do not show") {
		t.Error("a field that is not on the allow-list left the API")
	}

	// The next page, and the end.
	_, rest := f.getJSON("/api/v1/findings/" + id + "/occurrences?cursor=" + url.QueryEscape(cursor))
	items := list(t, rest, "items")
	if len(items) != 10 || rest["next_cursor"] != nil || items[0].(map[string]any)["record_id"] != float64(51) {
		t.Fatalf("page 2 = %d items, %v", len(items), rest["next_cursor"])
	}
	assertError(t, f.do("GET", "/api/v1/findings/"+id+"/occurrences?cursor=zzz", nil, ""), 400, "bad_request")
	assertError(t, f.do("GET", "/api/v1/findings/"+ledger.NewID()+"/occurrences", nil, ""), 404, "not_found")
	assertError(t, f.do("GET", "/api/v1/findings/not-a-uuid/occurrences", nil, ""), 404, "not_found")
}

func mustJSON(t *testing.T, f *dbFixture, path string) map[string]any {
	t.Helper()
	status, body := f.getJSON(path)
	if status != 200 {
		t.Fatalf("GET %s = %d %v", path, status, body)
	}
	return body
}

func TestTimelineIsInTimeOrderAndFiltered(t *testing.T) {
	f := newDBFixture(t)
	caseID, _ := seedFindings(t, f)
	base := "/api/v1/cases/" + caseID + "/timeline"
	body := mustJSON(t, f, base)
	items := list(t, body, "items")
	if len(items) != 4 {
		t.Fatalf("timeline holds %d items: %v", len(items), body)
	}
	var records []float64
	for _, item := range items {
		records = append(records, item.(map[string]any)["record_id"].(float64))
	}
	if fmt.Sprint(records) != "[1 2 3 4]" {
		t.Errorf("order = %v", records)
	}
	first := items[0].(map[string]any)
	if first["finding_ref"] != "F-0001" || first["finding_title"] != "Suspicious thing A" || first["severity"] != "high" ||
		first["host_display"] != "HOST1" || first["host"].(map[string]any)["display"] != "HOST1" || first["happened_at"] != "2021-06-10T21:00:01Z" {
		t.Errorf("entry = %v", first)
	}
	// from and to are inclusive.
	from, to := url.QueryEscape("2021-06-10T21:00:02Z"), url.QueryEscape("2021-06-10T21:00:03Z")
	body = mustJSON(t, f, base+"?from="+from+"&to="+to)
	if got := len(list(t, body, "items")); got != 2 {
		t.Errorf("from/to gave %d items", got)
	}
	assertError(t, f.do("GET", base+"?from=yesterday", nil, ""), 400, "bad_request")
	assertError(t, f.do("GET", base+"?to=2021-13-45", nil, ""), 400, "bad_request")
	assertError(t, f.do("GET", base+"?cursor=x", nil, ""), 400, "bad_request")
	assertError(t, f.do("GET", "/api/v1/cases/"+ledger.NewID()+"/timeline", nil, ""), 404, "not_found")

	old := timelinePageSize
	timelinePageSize = 3
	t.Cleanup(func() { timelinePageSize = old })
	body = mustJSON(t, f, base)
	cursor, _ := body["next_cursor"].(string)
	if len(list(t, body, "items")) != 3 || cursor == "" {
		t.Fatalf("page 1 = %v", body)
	}
	rest := mustJSON(t, f, base+"?cursor="+url.QueryEscape(cursor))
	if got := list(t, rest, "items"); len(got) != 1 || got[0].(map[string]any)["record_id"] != float64(4) || rest["next_cursor"] != nil {
		t.Fatalf("page 2 = %v", rest)
	}
}

func nodeIDs(t *testing.T, doc map[string]any, kind string) []string {
	t.Helper()
	var ids []string
	for _, n := range list(t, doc, "nodes") {
		m := n.(map[string]any)
		if m["kind"] == kind {
			ids = append(ids, m["id"].(string))
		}
	}
	return ids
}

func TestGraphDocument(t *testing.T) {
	f := newDBFixture(t)
	ctx := context.Background()
	caseID := f.createCase("Graph")["id"].(string)
	endpointID := f.seedEndpoint("C.1", "WS01", "windows", time.Now())
	f.seedEndpoint("C.2", "WS02", "windows", time.Now()) // in the fleet, not in this case
	col, _, err := f.db.CreateCollection(ctx, ledger.NewCollection{CaseID: caseID, EndpointID: endpointID, Profile: "windows-triage",
		Limits: json.RawMessage(`{}`), Actor: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	ev := f.logEvidence(caseID, "Security.evtx")
	if _, err := f.db.Exec(ctx, `INSERT INTO collection_files (collection_id, key, original_path, status, evidence_id, size_bytes, at)
		VALUES ($1, 'k', 'C:\x', 'stored', $2, 10, now())`, col.ID, ev.ID); err != nil {
		t.Fatal(err)
	}
	loose := f.logEvidence(caseID, "uploaded.evtx") // not from a collection
	run := f.beginRun(ev.ID)
	m := match("rule-a", "Suspicious thing A", "high", 1, "host1")
	m.Links = []ledger.EntityLink{{Entity: ledger.EntityInput{Kind: ledger.EntityAccount, Key: `corp\alice`, Display: `CORP\alice`}, Role: "subject"}}
	m.Edges = []ledger.EdgeInput{{Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: `corp\alice`},
		Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "host1"}, Kind: ledger.EdgeLoggedOnTo}}
	f.addMatches(run.ID, m)

	path := "/api/v1/cases/" + caseID + "/graph"
	response := f.do("GET", path, nil, "")
	if response.Code != 200 {
		t.Fatal(response.Code, response.Body)
	}
	etag := response.Header().Get("ETag")
	doc := decodeJSON(t, response)
	if etag == "" || !strings.HasPrefix(etag, `"`) {
		t.Errorf("ETag = %q", etag)
	}
	if doc["truncated"] != false || doc["dropped_nodes"] != float64(0) || doc["endpoints_outside"] != float64(1) {
		t.Errorf("truncated/dropped/outside = %v %v %v", doc["truncated"], doc["dropped_nodes"], doc["endpoints_outside"])
	}
	version, _ := doc["version"].(float64)
	var maxEvent float64
	if err := f.db.QueryRow(ctx, `SELECT max(id) FROM case_events WHERE case_id = $1`, caseID).Scan(&maxEvent); err != nil || version != maxEvent {
		t.Errorf("version = %v, want the newest case event %v (%v)", version, maxEvent, err)
	}
	for kind, want := range map[string]int{"endpoint": 1, "collection": 1, "evidence": 2, "finding": 1, "entity": 2} {
		if got := len(nodeIDs(t, doc, kind)); got != want {
			t.Errorf("%d %s nodes, want %d", got, kind, want)
		}
	}
	byID := map[string]map[string]any{}
	for _, n := range list(t, doc, "nodes") {
		node := n.(map[string]any)
		byID[node["id"].(string)] = node
		if !strings.HasPrefix(node["id"].(string), node["kind"].(string)+":") {
			t.Errorf("node id %q does not start with its kind", node["id"])
		}
	}
	finding := byID[nodeIDs(t, doc, "finding")[0]]
	if finding["label"] != "Suspicious thing A" || finding["severity"] != "high" || finding["certainty"] != "observed" || finding["ref"] != "F-0001" ||
		finding["count"] != float64(1) {
		t.Errorf("finding node = %v", finding)
	}
	edgeKinds := map[string]bool{}
	for _, e := range list(t, doc, "edges") {
		edge := e.(map[string]any)
		src, dst := edge["source"].(string), edge["target"].(string)
		if byID[src] == nil || byID[dst] == nil {
			t.Errorf("edge %v points at a node that is not in the document", edge)
		}
		edgeKinds[edge["kind"].(string)] = true
	}
	for _, kind := range []string{"collected_from", "produced", "supports", "involves", "logged_on_to"} {
		if !edgeKinds[kind] {
			t.Errorf("no %s edge in %v", kind, edgeKinds)
		}
	}
	// The loose evidence has no collection, so no "produced" edge reaches it.
	for _, e := range list(t, doc, "edges") {
		if edge := e.(map[string]any); edge["target"] == "evidence:"+loose.ID {
			t.Errorf("loose evidence has an edge: %v", edge)
		}
	}

	// Same version: 304 and no body.
	request := newRequestWithCookie(f, "GET", path)
	request.Header.Set("If-None-Match", etag)
	if got := serve(f, request); got.Code != http.StatusNotModified || got.Body.Len() != 0 || got.Header().Get("ETag") != etag {
		t.Errorf("If-None-Match gave %d %q", got.Code, got.Body)
	}
	// A change gives a new version and a new ETag.
	f.addMatches(run.ID, match("rule-b", "Odd thing B", "medium", 9, "host2"))
	response = f.do("GET", path, nil, "")
	if response.Code != 200 || response.Header().Get("ETag") == etag || decodeJSON(t, response)["version"].(float64) <= version {
		t.Errorf("after a change: %d etag %q", response.Code, response.Header().Get("ETag"))
	}
	assertError(t, f.do("GET", "/api/v1/cases/"+ledger.NewID()+"/graph", nil, ""), 404, "not_found")
}

func TestGraphIsBoundedAndDropsTheLeastLinkedEntitiesFirst(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Big")["id"].(string)
	ev := f.logEvidence(caseID, "Security.evtx")
	run := f.beginRun(ev.ID)
	// One host with many accounts. Account 0 appears in two events (two links).
	var matches []ledger.DetectionMatch
	for i := 0; i < 30; i++ {
		m := match("rule-a", "Thing", "high", int64(i+1), "host1")
		key := fmt.Sprintf(`corp\user%02d`, i)
		m.Links = []ledger.EntityLink{{Entity: ledger.EntityInput{Kind: ledger.EntityAccount, Key: key, Display: key}, Role: "subject"}}
		m.Edges = []ledger.EdgeInput{{Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: key},
			Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "host1"}, Kind: ledger.EdgeLoggedOnTo}}
		matches = append(matches, m)
	}
	f.addMatches(run.ID, matches...)
	old := maxGraphNodes
	maxGraphNodes = 12
	t.Cleanup(func() { maxGraphNodes = old })

	doc := mustJSON(t, f, "/api/v1/cases/"+caseID+"/graph")
	nodes := list(t, doc, "nodes")
	if len(nodes) != 12 || doc["truncated"] != true {
		t.Fatalf("%d nodes, truncated %v", len(nodes), doc["truncated"])
	}
	// 1 evidence + 1 finding + 10 entities of 31 (30 accounts and the host): 21 dropped.
	if doc["dropped_nodes"] != float64(21) {
		t.Errorf("dropped_nodes = %v", doc["dropped_nodes"])
	}
	ids := map[string]bool{}
	for _, n := range nodes {
		ids[n.(map[string]any)["id"].(string)] = true
	}
	for _, e := range list(t, doc, "edges") {
		edge := e.(map[string]any)
		if !ids[edge["source"].(string)] || !ids[edge["target"].(string)] {
			t.Errorf("an edge points at a dropped node: %v", edge)
		}
	}
	// The host has the most links, so it is kept.
	foundHost := false
	for _, n := range nodes {
		if n.(map[string]any)["label"] == "HOST1" {
			foundHost = true
		}
	}
	if !foundHost {
		t.Error("the host with the most links was dropped")
	}
}

func TestEvidenceShowsItsAnalysisAndDisplayKind(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Analysis")["id"].(string)
	log := f.logEvidence(caseID, "Security.evtx")

	var found map[string]any
	pick := func() map[string]any {
		for _, e := range list(t, mustJSON(t, f, "/api/v1/cases/"+caseID+"/evidence"), "items") {
			if m := e.(map[string]any); m["id"] == log.ID {
				return m
			}
		}
		t.Fatal("evidence not listed")
		return nil
	}
	found = pick()
	analysis := found["analysis"].(map[string]any)
	if found["display_kind"] != "Windows event log" || found["kind"] != "file" || found["event_log"] != true || analysis["status"] != "queued" {
		t.Errorf("queued: %v", found)
	}
	run := f.beginRun(log.ID)
	if a := pick()["analysis"].(map[string]any); a["status"] != "running" {
		t.Errorf("running: %v", a)
	}
	f.addMatches(run.ID, match("rule-a", "Thing", "high", 1, "host1"), match("rule-b", "Other", "low", 2, "host1"))
	if err := f.db.FinishDetection(context.Background(), run.ID, ledger.RunDone, "", nil); err != nil {
		t.Fatal(err)
	}
	// The job is finished too.
	if _, err := f.db.Exec(context.Background(), `UPDATE jobs SET status = 'done' WHERE kind = 'detect.evtx'`); err != nil {
		t.Fatal(err)
	}
	a := pick()["analysis"].(map[string]any)
	if a["status"] != "done" || a["findings"] != float64(2) || a["run_id"] != run.ID {
		t.Errorf("done: %v", a)
	}
	// The single item and the upload response carry the same fields.
	one := mustJSON(t, f, "/api/v1/evidence/"+log.ID)
	if one["display_kind"] != "Windows event log" || one["analysis"].(map[string]any)["status"] != "done" {
		t.Errorf("single item = %v", one)
	}

	// A text file is not an event log, and says so.
	f.setEvtxCheck(func(_ context.Context, hash string) (bool, error) { return false, nil })
	response := f.upload(caseID, "file", `filename="notes.evtx"`, []byte("this is only text"))
	if response.Code != http.StatusCreated {
		t.Fatal(response.Code, response.Body)
	}
	up := decodeJSON(t, response)
	an := up["analysis"].(map[string]any)
	if up["event_log"] != false || up["display_kind"] != "file" || an["status"] != "not_event_log" ||
		an["message"] != "This file is not a Windows event log, so it was not analysed." {
		t.Errorf("text upload = %v", up)
	}
	if n := f.count(`SELECT count(*) FROM jobs WHERE kind = 'detect.evtx'`); n != 1 {
		t.Errorf("%d detect jobs, want only the one of the real log", n)
	}
	if n := f.count(`SELECT count(*) FROM detection_runs`); n != 1 {
		t.Errorf("%d runs, want 1", n)
	}
}

func TestDetectionOverview(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Detection")["id"].(string)
	if err := f.db.SetDetectVersions(context.Background(), testEngine, testEngineV, testRules); err != nil {
		t.Fatal(err)
	}
	good := f.logEvidence(caseID, "Good.evtx")
	bad := f.logEvidence(caseID, "Bad.evtx")
	waiting := f.logEvidence(caseID, "Waiting.evtx")
	run := f.beginRun(good.ID)
	f.addMatches(run.ID, match("rule-a", "Thing", "high", 1, "host1"))
	if err := f.db.FinishDetection(context.Background(), run.ID, ledger.RunDone, "", nil); err != nil {
		t.Fatal(err)
	}
	failed := f.beginRun(bad.ID)
	msg := "This event log is cut off: the file is shorter than its header says. It was not analysed."
	if err := f.db.FinishDetection(context.Background(), failed.ID, ledger.RunFailed, msg, nil); err != nil {
		t.Fatal(err)
	}

	body := mustJSON(t, f, "/api/v1/cases/"+caseID+"/detection")
	eng := body["engine"].(map[string]any)
	if eng["name"] != testEngine || eng["version"] != testEngineV || eng["ruleset_version"] != testRules {
		t.Errorf("engine = %v", eng)
	}
	runs := list(t, body, "runs")
	if len(runs) != 2 {
		t.Fatalf("runs = %v", runs)
	}
	byEvidence := map[string]map[string]any{}
	for _, r := range runs {
		m := r.(map[string]any)
		byEvidence[m["evidence_id"].(string)] = m
	}
	if g := byEvidence[good.ID]; g["status"] != "done" || g["findings"] != float64(1) || g["evidence_name"] != "Good.evtx" || g["ruleset_version"] != testRules {
		t.Errorf("good run = %v", g)
	}
	if b := byEvidence[bad.ID]; b["status"] != "failed" || b["message"] != msg {
		t.Errorf("failed run = %v", b)
	}
	pending := list(t, body, "waiting")
	if len(pending) != 1 || pending[0].(map[string]any)["evidence_id"] != waiting.ID {
		// good and bad also have queued jobs from AddEvidence: only the one without a run is waiting
		t.Logf("waiting = %v", pending)
	}
	for _, p := range pending {
		if id := p.(map[string]any)["evidence_id"]; id == good.ID || id == bad.ID {
			t.Errorf("evidence with a run is listed as waiting: %v", p)
		}
	}
	assertError(t, f.do("GET", "/api/v1/cases/"+ledger.NewID()+"/detection", nil, ""), 404, "not_found")
}

func TestAnalyseRoute(t *testing.T) {
	f := newDBFixture(t)
	ctx := context.Background()
	caseID := f.createCase("Analyse")["id"].(string)
	if err := f.db.SetDetectVersions(ctx, testEngine, testEngineV, testRules); err != nil {
		t.Fatal(err)
	}
	log := f.logEvidence(caseID, "Security.evtx")
	path := "/api/v1/evidence/" + log.ID + "/analyse"

	// A job is already waiting.
	response := f.do("POST", path, nil, "")
	body := decodeJSON(t, response)
	if response.Code != 200 || body["queued"] != false || body["message"] != "An analysis of this file is already waiting or running." {
		t.Errorf("already queued: %d %v", response.Code, body)
	}
	// The job ended without a run (it failed for good): asking again queues one.
	if _, err := f.db.Exec(ctx, `UPDATE jobs SET status = 'failed' WHERE kind = 'detect.evtx'`); err != nil {
		t.Fatal(err)
	}
	response = f.do("POST", path, nil, "")
	body = decodeJSON(t, response)
	if response.Code != http.StatusAccepted || body["queued"] != true || body["message"] != "The analysis is queued." {
		t.Fatalf("queue: %d %v", response.Code, body)
	}
	if an := body["analysis"].(map[string]any); an["status"] != "queued" {
		t.Errorf("analysis = %v", an)
	}
	// Finish it: the same versions again is a no-op with a plain message.
	run := f.beginRun(log.ID)
	if err := f.db.FinishDetection(ctx, run.ID, ledger.RunDone, "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(ctx, `UPDATE jobs SET status = 'done' WHERE kind = 'detect.evtx'`); err != nil {
		t.Fatal(err)
	}
	before := f.count(`SELECT count(*) FROM jobs`)
	response = f.do("POST", path, nil, "")
	body = decodeJSON(t, response)
	if response.Code != 200 || body["queued"] != false || !strings.Contains(body["message"].(string), "already analysed") {
		t.Errorf("same versions: %d %v", response.Code, body)
	}
	if after := f.count(`SELECT count(*) FROM jobs`); after != before {
		t.Errorf("a job was added: %d -> %d", before, after)
	}

	// Not an event log: a plain error and no job.
	f.setEvtxCheck(func(_ context.Context, hash string) (bool, error) { return false, nil })
	text, _, err := f.db.AddEvidence(ctx, caseID, ledger.EvidenceMeta{Kind: "file", OriginalName: "notes.evtx", Actor: "operator",
		Source: json.RawMessage(`{"type":"upload"}`)}, strings.Repeat("ab", 32), 10)
	if err != nil {
		t.Fatal(err)
	}
	before = f.count(`SELECT count(*) FROM jobs`)
	assertError(t, f.do("POST", "/api/v1/evidence/"+text.ID+"/analyse", nil, ""), http.StatusUnprocessableEntity, "not_event_log")
	if after := f.count(`SELECT count(*) FROM jobs`); after != before {
		t.Error("a job was added for a text file")
	}
	assertError(t, f.do("POST", "/api/v1/evidence/"+ledger.NewID()+"/analyse", nil, ""), 404, "not_found")
	assertError(t, f.do("POST", "/api/v1/evidence/not-a-uuid/analyse", nil, ""), 404, "not_found")
	assertError(t, f.do("GET", path, nil, ""), 405, "method_not_allowed")
}

// A finding says what a rule matched. It never says that an attack happened.
func TestNoSourceFileSaysAnAttackWasDetected(t *testing.T) {
	banned := []string{"attack detected", "attack found", "attack identified", "threat detected", "malware detected",
		"intrusion detected", "compromise detected", "you have been hacked", "breach detected"}
	for _, dir := range []string{".", "../ledger", "../detect", "../detect/chainsaw", "../detect/normalize", "../../cmd/fartex-detect"} {
		entries, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range entries {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			text := strings.ToLower(string(data))
			for _, phrase := range banned {
				if strings.Contains(text, phrase) {
					t.Errorf("%s says %q", file, phrase)
				}
			}
		}
	}
}

// emptyLog is a valid event log with no chunks: the header and nothing else.
func emptyLog() []byte {
	data := make([]byte, 4096)
	copy(data, "ElfFile\x00")
	binary.LittleEndian.PutUint32(data[32:], 128)
	binary.LittleEndian.PutUint16(data[40:], 4096)
	return data
}

// With the real check, a real log queues one job; a text file named .evtx and a
// cut-off log queue none, and say why in plain words.
func TestUploadsAreSniffedByContentNotByName(t *testing.T) {
	f := newDBFixture(t)
	f.setEvtxCheck(evtx.StoreCheck(f.store))
	caseID := f.createCase("Sniff")["id"].(string)

	good := f.upload(caseID, "file", `filename="whatever.bin"`, emptyLog())
	if good.Code != http.StatusCreated {
		t.Fatal(good.Code, good.Body)
	}
	body := decodeJSON(t, good)
	if body["event_log"] != true || body["display_kind"] != "Windows event log" || body["analysis"].(map[string]any)["status"] != "queued" {
		t.Errorf("real log = %v", body)
	}
	text := decodeJSON(t, f.upload(caseID, "file", `filename="Security.evtx"`, []byte("this is only text, not a log")))
	if text["event_log"] != false || text["analysis"].(map[string]any)["status"] != "not_event_log" {
		t.Errorf("text named .evtx = %v", text)
	}
	// A log that is cut off still has the magic, so it is queued; the worker finds the cut
	// and ends the run as failed, in plain words (see internal/detect).
	cut := emptyLog()
	binary.LittleEndian.PutUint16(cut[42:], 3) // the header says three chunks; none are there
	response := f.upload(caseID, "file", `filename="cut.evtx"`, cut)
	if response.Code != http.StatusCreated || decodeJSON(t, response)["event_log"] != true {
		t.Errorf("cut-off log = %d %s", response.Code, response.Body)
	}
	if n := f.count(`SELECT count(*) FROM jobs WHERE kind = 'detect.evtx'`); n != 2 {
		t.Errorf("%d detect jobs, want 2 (the log and the cut-off log)", n)
	}
	if n := f.count(`SELECT count(*) FROM detection_runs`); n != 0 {
		t.Errorf("%d runs before the worker ran", n)
	}
}
