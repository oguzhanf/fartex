package api

import (
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

func TestM4GraphReplayRoute(t *testing.T) {
	f := newDBFixture(t)
	id, actor, a, rev := seedProjection(t, f)
	base := "/api/v1/cases/" + id + "/graph/replay?"
	revision := "mode=revision&knownAt=" + rev
	incident := "mode=incident&knownAt=" + rev + "&from=2026-01-01T12:00:00%2B04:00&through=2026-01-01T08:00:00Z"
	if r := doRequest(f.server, "GET", base+revision, "", nil, true); r.Code != 401 {
		t.Fatalf("anonymous %d", r.Code)
	}
	for _, q := range []string{
		"", "knownAt=" + rev, "mode=revision", "mode=unknown&knownAt=" + rev,
		"mode=revision&knownAt=0", "mode=revision&knownAt=01", "mode=revision&knownAt=9223372036854775808",
		revision + "&mode=incident", revision + "&from=2026-01-01T08:00:00Z",
		revision + "&from=2026-01-01T08:00:00Z&through=2026-01-01T09:00:00Z",
		revision + "&limit=5001", revision + "&limit=0", revision + "&whole=true",
		"mode=incident&knownAt=" + rev, incident + "&knownAt=" + rev,
		strings.Replace(incident, "08:00:00Z", "07:59:59Z", 1),
		strings.Replace(incident, "08:00:00Z", "08:00:00", 1),
		strings.Replace(incident, "08:00:00Z", "08:00:00-00:00", 1),
	} {
		if r := m3RouteGet(f, base+q); r.Code != 400 {
			t.Fatalf("invalid %q got %d", q, r.Code)
		}
	}
	if r := m3RouteGet(f, base+"mode=revision&knownAt=9223372036854775807"); r.Code != 404 {
		t.Fatalf("future revision %d", r.Code)
	}
	get := func(q string) map[string]any {
		t.Helper()
		r := m3RouteGet(f, base+q)
		doc := m3RouteOK(t, r)
		if r.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("cacheable replay")
		}
		p := m3RouteObject(t, doc["projection"])
		if p["revision"] != rev || p["scope"] != "" || p["nextCursor"] != nil || p["knownFrom"] == nil || p["recordedAt"] == nil {
			t.Fatalf("invalid projection metadata: %v", p)
		}
		return doc
	}
	all := get(revision)
	edge := graphItems(t, m3RouteObject(t, all["projection"]), "edges")[a.ID]
	unknown := get(incident)
	if edge == nil || all["nextCursor"] != nil || len(list(t, all, "unknownTime")) != 0 || !reflect.DeepEqual(edge, graphItems(t, unknown, "unknownTime")[a.ID]) || len(list(t, m3RouteObject(t, unknown["projection"]), "edges")) != 0 {
		t.Fatalf("lost or duplicated unknown time: %v", unknown)
	}
	page := revision + "&limit=1"
	cursor := url.QueryEscape(get(page)["nextCursor"].(string))
	for _, q := range []string{page + "&cursor=" + cursor + "x", revision + "&limit=2&cursor=" + cursor, incident + "&limit=1&cursor=" + cursor} {
		if r := m3RouteGet(f, base+q); r.Code != 409 {
			t.Fatalf("cursor reuse %d", r.Code)
		}
	}
	m3RouteGrant(t, f, id, a.Evidence[0].EvidenceID, actor, false)
	if r := m3RouteGet(f, base+page+"&cursor="+cursor); r.Code != 409 {
		t.Fatalf("withdrawn page %d", r.Code)
	}
	for _, q := range []string{revision, incident} {
		r := m3RouteGet(f, base+q)
		m3RouteOK(t, r)
		for _, hidden := range []string{a.ID, a.SourceID, a.TargetID, a.Evidence[0].EvidenceID} {
			if strings.Contains(r.Body.String(), hidden) {
				t.Fatal("withdrawn evidence disclosed")
			}
		}
	}
}

func TestM4GraphReplayScope(t *testing.T) {
	f := newDBFixture(t)
	id, actor, a, rev := seedProjection(t, f)
	otherCase, _, _, otherRev := seedProjection(t, f)
	if otherRev != rev {
		t.Fatal("need matching cutoffs for case swap")
	}
	root := "/api/v1/cases/" + id + "/graph/"
	page := root + "replay?mode=revision&knownAt=" + rev + "&limit=1"
	live := root + "projection?whole=true&at=" + rev + "&limit=1"
	other := ledger.NewID()
	member := secondReachSession(t, f, other)
	absent := doRequest(f.server, "GET", strings.Replace(page, id, ledger.NewID(), 1), "", member, true)
	assertError(t, absent, 404, "not_found")
	checkDenied := func(path string) {
		t.Helper()
		r := doRequest(f.server, "GET", path, "", member, true)
		if r.Code != absent.Code || r.Body.String() != absent.Body.String() {
			t.Fatalf("foreign or revoked case distinguishable: %d %s", r.Code, r.Body)
		}
	}
	checkDenied(page)
	seedReachTarget(t, f, reach.Scope{CaseID: id, TenantID: "fixture", PolicyRevision: 1,
		Target: reach.Target{ID: ledger.NewID(), ProfileID: "brokered:fixture-logs", Operation: "read"}}, actor, other)
	ref := a.Evidence[0]
	m3RouteGrant(t, f, id, ref.EvidenceID, other, true)
	cursor := func(doc map[string]any) string {
		return "&cursor=" + url.QueryEscape(doc["nextCursor"].(string))
	}
	replayCursor := cursor(m3RouteOK(t, m3RouteGet(f, page)))
	liveCursor := cursor(m3RouteOK(t, m3RouteGet(f, live)))
	memberCursor := cursor(m3RouteOK(t, doRequest(f.server, "GET", page, "", member, true)))
	m3RouteOK(t, doRequest(f.server, "GET", page+memberCursor, "", member, true))
	m3RouteOK(t, m3RouteGet(f, strings.Replace(page, id, otherCase, 1)))
	assertError(t, doRequest(f.server, "GET", page+replayCursor, "", member, true), 409, "graph_reset")
	assertError(t, m3RouteGet(f, strings.Replace(page, id, otherCase, 1)+replayCursor), 409, "graph_reset")
	assertError(t, m3RouteGet(f, live+replayCursor), 409, "graph_reset")
	assertError(t, m3RouteGet(f, page+liveCursor), 409, "graph_reset")

	execReachFixture(t, f, "DELETE FROM reach_memberships WHERE case_id=$1 AND actor_id=$2", id, other)
	checkDenied(page)
	checkDenied(page + memberCursor)

	// A custody restriction hides an otherwise granted upload retroactively.
	m3RouteOK(t, m3RouteGet(f, page+replayCursor))
	execReachFixture(t, f, `INSERT INTO brokered_artifacts(case_id,sha256,size_bytes,restricted)
		SELECT case_id,sha256,size_bytes,true FROM evidence WHERE id=$1`, ref.EvidenceID)
	assertError(t, m3RouteGet(f, page+replayCursor), 409, "graph_reset")
	for _, mode := range []string{"revision", "incident&from=2026-01-01T00:00:00Z&through=2026-01-02T00:00:00Z"} {
		doc := m3RouteOK(t, m3RouteGet(f, root+"replay?knownAt="+rev+"&mode="+mode))
		p := m3RouteObject(t, doc["projection"])
		if len(list(t, p, "nodes"))+len(list(t, p, "edges"))+len(list(t, p, "coverage"))+len(list(t, doc, "unknownTime")) != 0 || doc["nextCursor"] != nil {
			t.Fatal("restricted evidence exposed in replay")
		}
	}
}
