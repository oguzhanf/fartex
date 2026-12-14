package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
	"github.com/oguzhanf/fartex/internal/safetext"
)

const graphHostile = "fixture\u202e\x1b[0m<script>"

func seedProjection(t *testing.T, f *dbFixture) (string, string, ledger.AssertionInput, string) {
	t.Helper()
	id := f.createCase("Projection")["id"].(string)
	actor := m3RouteActor(t, f)
	source := m3RouteSource(t, f, id, actor, "projection", true)
	node := func() string {
		key := ledger.NewID()
		execReachFixture(t, f, `INSERT INTO entities(id,case_id,kind,key,display) VALUES ($1,$2,'process',$1::uuid::text,$3)`, key, id, graphHostile)
		return "entity:" + key
	}
	a := ledger.AssertionInput{
		ID: ledger.NewID(), IdempotencyKey: ledger.NewID(), Predicate: "started",
		SourceID: node(), TargetID: node(), Certainty: "inferred", Review: "unreviewed",
		Evidence: []ledger.SupportRef{{Kind: "evidence", ObjectID: source.ID, EvidenceID: source.ID, Locator: "sha256:" + source.SHA256}},
		Reason:   &ledger.Reasoning{RuleID: "fixture", Version: "v1", Explanation: graphHostile},
	}
	rev, err := f.apiDB.RecordAssertions(t.Context(), id, actor, []ledger.AssertionInput{a})
	if err != nil {
		t.Fatal(err)
	}
	return id, actor, a, strconv.FormatInt(int64(rev), 10)
}

func graphItems(t *testing.T, body map[string]any, field string) map[string]map[string]any {
	t.Helper()
	items := map[string]map[string]any{}
	for _, v := range list(t, body, field) {
		obj := m3RouteObject(t, v)
		id, ok := obj["id"].(string)
		if !ok || id == "" || items[id] != nil {
			t.Fatalf("invalid or duplicate %s: %v", field, obj)
		}
		items[id] = obj
	}
	return items
}

func TestM4GraphScope(t *testing.T) {
	f := newDBFixture(t)
	id, actor, a, rev := seedProjection(t, f)
	base := "/api/v1/cases/" + id + "/graph"
	other := ledger.NewID()
	member := secondReachSession(t, f, other)
	for _, route := range []struct{ method, path string }{
		{"GET", "/projection"}, {"GET", "/changes?after=" + rev},
		{"GET", "/assertions/" + a.ID + "?at=" + rev},
		{"POST", "/merges"}, {"POST", "/merges/" + ledger.NewID() + "/reverse"},
	} {
		r := doRequest(f.server, route.method, base+route.path, "{}", nil, true)
		if r.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s = %d", route.path, r.Code)
		}
		r = doRequest(f.server, route.method, base+route.path, "{}", member, true)
		assertError(t, r, http.StatusNotFound, "not_found")
		absent := doRequest(f.server, route.method, strings.Replace(base, id, ledger.NewID(), 1)+route.path, "{}", f.cookie, true)
		if absent.Code != r.Code || absent.Body.String() != r.Body.String() {
			t.Fatalf("foreign case distinguishable on %s", route.path)
		}
	}
	seedReachTarget(t, f, reach.Scope{CaseID: id, TenantID: "fixture", PolicyRevision: 1,
		Target: reach.Target{ID: ledger.NewID(), ProfileID: "brokered:fixture-logs", Operation: "read"}}, actor, other)
	ref := a.Evidence[0]
	m3RouteGrant(t, f, id, ref.EvidenceID, other, true)
	get := func(path string) map[string]any { return m3RouteOK(t, m3RouteGet(f, base+path)) }
	projection := "/projection?whole=true&at=" + rev
	detail := "/assertions/" + a.ID + "?at=" + rev
	doc := get(projection)
	edge := graphItems(t, doc, "edges")[a.ID]
	if doc["revision"] != rev || doc["caseStatus"] != "open" || edge["revision"] != rev ||
		edge["label"] != "started" || edge["sourceId"] != a.SourceID || edge["targetId"] != a.TargetID ||
		edge["certainty"] != "inferred" || edge["review"] != "unreviewed" || !reflect.DeepEqual(edge, get(detail)) {
		t.Fatalf("projection/detail mismatch: %v", doc)
	}
	if graphItems(t, doc, "nodes")[a.SourceID]["label"] != safetext.Display(graphHostile) ||
		m3RouteObject(t, edge["reason"])["explanation"] != safetext.Display(graphHostile) {
		t.Fatalf("unsafe graph text: %v", doc)
	}
	found := false
	for _, c := range list(t, doc, "coverage") {
		row := m3RouteObject(t, c)
		if row["sourceId"] == "evidence:"+ref.EvidenceID && row["state"] == "unknown" && row["reasonCode"] == "unavailable" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing unavailable-source coverage: %v", doc)
	}
	for _, q := range []string{"at=-1", "at=1&at=2", "at=1.0", "at=9223372036854775808", "limit=0", "whole=1", "unknown=1"} {
		if r := m3RouteGet(f, base+"/projection?"+q); r.Code != 400 {
			t.Fatalf("%s = %d", q, r.Code)
		}
	}
	page := projection + "&limit=1"
	cursor := get(page)["nextCursor"].(string)
	next := base + page + "&cursor=" + url.QueryEscape(cursor)
	if r := m3RouteGet(f, next+"x"); r.Code != 409 {
		t.Fatalf("forged cursor = %d", r.Code)
	}
	if r := doRequest(f.server, "GET", next, "", member, true); r.Code != 409 {
		t.Fatalf("actor-swapped cursor = %d", r.Code)
	}
	m3RouteOK(t, doRequest(f.server, "GET", base+detail, "", member, true))
	body, err := json.Marshal(map[string]any{"leftId": a.SourceID, "rightId": a.TargetID, "reason": graphHostile,
		"idempotencyKey": ledger.NewID(), "expected": rev, "evidence": edge["evidence"]})
	if err != nil {
		t.Fatal(err)
	}
	merge := base + "/merges"
	if r := doRequest(f.server, "POST", merge, string(body), member, true); r.Code != 404 {
		t.Fatalf("non-reviewer merge = %d", r.Code)
	}
	record := m3RouteOK(t, f.postJSON(merge, string(body)))
	if record["actorId"] != nil || record["ActorID"] != nil || record["canonicalId"] == nil ||
		m3RouteObject(t, record["input"])["reason"] != safetext.Display(graphHostile) {
		t.Fatalf("bad merge record: %v", record)
	}
	reverse := merge + "/" + record["id"].(string) + "/reverse"
	undo := `{"reason":"different process","expected":"` + record["revision"].(string) + `"}`
	if r := doRequest(f.server, "POST", reverse, undo, member, true); r.Code != 404 {
		t.Fatalf("non-reviewer reversal = %d", r.Code)
	}
	if r := f.postJSON(reverse, `{"reason":"stale","expected":"`+rev+`"}`); r.Code != 409 {
		t.Fatalf("stale reversal = %d", r.Code)
	}
	if m3RouteOK(t, f.postJSON(reverse, undo))["reversedAt"] == nil {
		t.Fatal("reversal lost revision")
	}
	m3RouteGrant(t, f, id, ref.EvidenceID, actor, false)
	if r := m3RouteGet(f, next); r.Code != 409 {
		t.Fatalf("cursor survived revocation: %d", r.Code)
	}
	if r := m3RouteGet(f, base+detail); r.Code != 404 {
		t.Fatalf("historical assertion survived revocation: %d", r.Code)
	}
	for _, path := range []string{projection, "/projection", "/changes?after=" + rev + "&scope=" + url.QueryEscape(doc["scope"].(string))} {
		r := m3RouteGet(f, base+path)
		view := m3RouteOK(t, r)
		for _, hidden := range []string{a.ID, ref.EvidenceID, ref.Locator, a.SourceID, a.TargetID} {
			if strings.Contains(r.Body.String(), hidden) {
				t.Fatalf("revoked %s in %s", hidden, r.Body)
			}
		}
		if r.Header().Get("ETag") != "" || view["total"] != nil || (strings.HasPrefix(path, "/changes") && view["reset"] != true) {
			t.Fatalf("revoked metadata or stale changes: %v", view)
		}
	}
	execReachFixture(t, f, `UPDATE reach_memberships SET can_approve=false WHERE case_id=$1 AND actor_id=$2`, id, other)
	for _, path := range []string{projection, detail, "/changes?after=" + rev} {
		assertError(t, doRequest(f.server, "GET", base+path, "", member, true), 404, "not_found")
	}
	assertError(t, doRequest(f.server, "POST", merge, string(body), member, true), 404, "not_found")
	assertError(t, doRequest(f.server, "POST", reverse, undo, member, true), 404, "not_found")
}

func TestM4GraphDeltaConverges(t *testing.T) {
	f := newDBFixture(t)
	id, actor, a, rev := seedProjection(t, f)
	base := "/api/v1/cases/" + id + "/graph/"
	get := func(path string) map[string]any { return m3RouteOK(t, m3RouteGet(f, base+path)) }
	snapshot := get("projection?whole=true")
	if snapshot["revision"] != rev || snapshot["scope"] == "" {
		t.Fatalf("incoherent snapshot: %v", snapshot)
	}
	after := "changes?after=" + rev + "&scope=" + url.QueryEscape(snapshot["scope"].(string))
	// Commit while the first snapshot is in flight. A second commit ensures
	// clients cannot assume consecutive invalidations or revision numbers.
	commit := make(chan error, 1)
	go func() {
		commit <- f.apiDB.SetCaseStatus(t.Context(), id, actor, "contained")
	}()
	racing := get("projection?whole=true")
	if err := <-commit; err != nil {
		t.Fatal(err)
	}
	if (racing["revision"] == rev) != (racing["caseStatus"] == "open") {
		t.Fatalf("torn snapshot: %v", racing)
	}
	expected, _ := strconv.ParseInt(rev, 10, 64)
	a.Expected, a.Review, a.IdempotencyKey = ledger.GraphRevision(expected), "accepted", ledger.NewID()
	head, err := f.apiDB.RecordAssertions(t.Context(), id, actor, []ledger.AssertionInput{a})
	if err != nil {
		t.Fatal(err)
	}
	// Another tab's snapshot may have populated the process receipt cache.
	// HTTP callers must present their own receipt before receiving changes.
	missing := get("changes?after=" + rev)
	if missing["reset"] != true || missing["scope"] != "" || missing["caseStatus"] != "" {
		t.Fatalf("resumed HTTP changes without a scope receipt: %v", missing)
	}
	for _, field := range []string{"upsertNodes", "upsertEdges", "removeNodeIds", "removeEdgeIds", "coverage"} {
		if len(list(t, missing, field)) != 0 {
			t.Fatalf("unscoped reset disclosed %s: %v", field, missing)
		}
	}
	delta := get(after)
	if m3RouteObject(t, graphItems(t, delta, "upsertEdges")[a.ID]["reason"])["explanation"] != safetext.Display(graphHostile) {
		t.Fatalf("unsafe change explanation: %v", delta)
	}
	if delta["after"] != rev || delta["through"] != strconv.FormatInt(int64(head), 10) || delta["reset"] != false ||
		graphItems(t, delta, "upsertEdges")[a.ID]["label"] != "started" || !reflect.DeepEqual(delta, get(after)) {
		t.Fatalf("invalid or unstable change: %v", delta)
	}
	fresh := get("projection?whole=true")
	for _, key := range []string{"caseStatus", "coverage"} {
		if !reflect.DeepEqual(delta[key], fresh[key]) {
			t.Fatalf("stale %s in %v", key, delta)
		}
	}
	for _, fields := range [][3]string{{"nodes", "upsertNodes", "removeNodeIds"}, {"edges", "upsertEdges", "removeEdgeIds"}} {
		have := graphItems(t, snapshot, fields[0])
		for range 2 {
			for _, key := range list(t, delta, fields[2]) {
				delete(have, key.(string))
			}
			for key, row := range graphItems(t, delta, fields[1]) {
				have[key] = row
			}
		}
		if !reflect.DeepEqual(have, graphItems(t, fresh, fields[0])) {
			t.Fatalf("%s failed to converge: %v vs %v", fields[0], have, fresh)
		}
	}
	gap := get("changes?after=9223372036854775807&scope=" + url.QueryEscape(snapshot["scope"].(string)))
	if gap["reset"] != true || len(list(t, gap, "upsertEdges")) != 0 || !reflect.DeepEqual(fresh, get("projection?whole=true")) {
		t.Fatalf("failed reset and resnapshot: %v", gap)
	}
}

func TestM4GraphEvidenceText(t *testing.T) {
	// A match object ID embeds a source-supplied rule after the run UUID.
	obj := ledger.NewID() + ":" + graphHostile
	refs := []ledger.SupportRef{{Kind: "match", ObjectID: obj, EvidenceID: ledger.NewID(), Locator: graphHostile + ":1"}}
	rows := graphCoverage([]ledger.GraphCoverage{{SourceID: graphHostile, Evidence: refs}})
	link := rows[0].Evidence[0]
	if rows[0].SourceID != safetext.Display(graphHostile) || link.ObjectID != safetext.Display(obj) ||
		link.Locator == nil || *link.Locator != safetext.Display(refs[0].Locator) ||
		link.EvidenceID == nil || *link.EvidenceID != refs[0].EvidenceID {
		t.Fatalf("unsafe coverage or damaged evidence link: %+v", rows)
	}
	var a ledger.Assertion
	a.Predicate, a.Evidence = "started", refs
	a.Reason = &ledger.Reasoning{RuleID: graphHostile, Premises: refs}
	data, err := json.Marshal(graphAssertionView{assertion: a})
	var edge map[string]any
	if err != nil || json.Unmarshal(data, &edge) != nil {
		t.Fatalf("encode graph assertion: %s, %v", data, err)
	}
	reason := m3RouteObject(t, edge["reason"])
	if reason["ruleId"] != safetext.Display(graphHostile) ||
		m3RouteObject(t, list(t, edge, "evidence")[0])["objectId"] != safetext.Display(obj) ||
		m3RouteObject(t, list(t, reason, "premises")[0])["objectId"] != safetext.Display(obj) {
		t.Fatalf("unsafe match reference: %v", edge)
	}
}

func TestM4GraphProvenanceDetail(t *testing.T) {
	f := newDBFixture(t)
	id, ev := seedFindings(t, f)
	base := "/api/v1/cases/" + id + "/graph/"
	doc := m3RouteOK(t, m3RouteGet(f, base+"projection?whole=true"))
	for key, edge := range graphItems(t, doc, "edges") {
		if edge["predicate"] != "supports" || edge["sourceId"] != "evidence:"+ev.ID {
			continue
		}
		detail := base + "assertions/" + url.PathEscape(key) + "?at=" + doc["revision"].(string)
		if got := m3RouteOK(t, m3RouteGet(f, detail)); !reflect.DeepEqual(got, edge) {
			t.Fatalf("provenance detail differs: %v vs %v", got, edge)
		}
		return
	}
	t.Fatalf("no provenance assertion for visible evidence: %v", doc)
}

func TestM4GraphPredicateLabels(t *testing.T) {
	for predicate, label := range map[string]string{
		"possible_alias": "may be the same as", "logged_on_to": "logged on to",
		"ran_on": "ran on", "started": "started", "ran_as": "ran as", "runs_as": "runs as",
		"wrote": "wrote", "connected_to": "connected to", "connects_to": "connects to",
		"connected_from": "was source of connection to", "is_member_of": "is a member of",
		"collected_from": "is source for", "produced": "produced", "supports": "supports",
		"involves": "involves", "holds": "holds", "records": "records", "group": "groups",
		"groups": "groups", "grouped_with": "is grouped with",
	} {
		var a ledger.Assertion
		a.Predicate, a.Revision = predicate, 9007199254740993
		data, err := json.Marshal(graphAssertionView{assertion: a})
		var row map[string]any
		if err != nil || json.Unmarshal(data, &row) != nil || row["label"] != label || row["revision"] != "9007199254740993" {
			t.Fatalf("predicate %q: %s, %v", predicate, data, err)
		}
	}
	for _, predicate := range []string{"", " ", "invented", graphHostile} {
		var a ledger.Assertion
		a.Predicate = predicate
		rows := graphAssertions([]ledger.Assertion{a})
		for _, view := range []any{rows[0], graphProjectionView{Edges: rows}, graphChangesView{UpsertEdges: rows}} {
			if _, err := json.Marshal(view); err == nil {
				t.Fatalf("%T serialized unknown predicate %q", view, predicate)
			}
		}
	}
}
