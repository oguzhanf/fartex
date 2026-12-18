package api

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

func TestM4AttentionRoute(t *testing.T) {
	f := newDBFixture(t)
	id, actor, a, _ := seedProjection(t, f)
	all := "/api/v1/attention"
	path := "/api/v1/cases/" + id + "/attention"
	other := secondReachSession(t, f, ledger.NewID())
	for _, url := range []string{all, path} {
		if got := doRequest(f.server, "GET", url, "", nil, true); got.Code != 401 {
			t.Fatalf("anonymous %d", got.Code)
		}
		for _, q := range []string{"?limit=0", "?limit=101", "?limit=1&limit=2", "?actor=bad", "?cursor="} {
			if got := f.do("GET", url+q, nil, ""); got.Code != 400 {
				t.Fatalf("%s: %d", q, got.Code)
			}
		}
	}
	foreign := doRequest(f.server, "GET", path, "", other, true)
	missing := doRequest(f.server, "GET", "/api/v1/cases/"+ledger.NewID()+"/attention", "", other, true)
	if foreign.Code != 404 || missing.Code != 404 || !bytes.Equal(foreign.Body.Bytes(), missing.Body.Bytes()) {
		t.Fatalf("foreign and missing cases distinguishable (%d, %d)", foreign.Code, missing.Code)
	}
	a.ID, a.IdempotencyKey, a.Review = ledger.NewID(), ledger.NewID(), "disputed"
	a.Reason.RuleID, a.Reason.Premises = "contradiction", a.Evidence
	if _, err := f.apiDB.RecordAssertions(t.Context(), id, actor, []ledger.AssertionInput{a}); err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{all, path} {
		got := f.do("GET", url, nil, "")
		if got.Code != 200 || !strings.Contains(got.Header().Get("Cache-Control"), "no-store") || strings.Contains(got.Body.String(), a.Evidence[0].EvidenceID) {
			t.Fatalf("unsafe response %d", got.Code)
		}
		body := decodeJSON(t, got)
		items := list(t, body, "items")
		if len(body) != 2 || len(items) != 1 || body["nextCursor"] != nil {
			t.Fatal("unexpected page shape")
		}
		item := m3RouteObject(t, items[0])
		if _, ok := item["revision"].(string); !ok || item["caseId"] != id || item["targetId"] != a.ID || item["kind"] != "contradiction" || item["interrupt"] != false || item["dueAt"] != nil || len(item) != 11 {
			t.Fatal("unexpected decision shape")
		}
		if got := f.do("GET", url+"?cursor=tampered", nil, ""); got.Code != 409 {
			t.Fatalf("stale %d", got.Code)
		}
	}
	empty := decodeJSON(t, doRequest(f.server, "GET", all, "", other, true))
	if len(list(t, empty, "items")) != 0 || len(empty) != 2 || empty["nextCursor"] != nil {
		t.Fatal("foreign decision disclosed")
	}
}

func TestM4AttentionReachOnlyRoute(t *testing.T) {
	f := newDBFixture(t)
	id := f.createCase("Collection review")["id"].(string)
	requester, approver := m3RouteActor(t, f), ledger.NewID()
	cookie := secondReachSession(t, f, approver)
	execReachFixture(t, f, "UPDATE operators SET investigator=false WHERE id=$1", approver)
	now := time.Now().UTC().Truncate(time.Second)
	scope := reach.Scope{
		TenantID: "fixture", CaseID: id, PolicyRevision: 1,
		Target: reach.Target{ID: ledger.NewID(), Revision: 1, ProfileID: "brokered:fixture-logs", ProfileRevision: 1,
			Operation: "read", Purpose: "investigate", Destination: "fixture.invalid", Peer: "fixture-peer",
			Source: "fixture", Boundary: "stream", CredentialBinding: "synthetic", CredentialRevision: 1},
		WindowStart: now.Add(-time.Hour), WindowEnd: now, ExpiresAt: now.Add(time.Hour),
		Limits: reach.Limits{Requests: 3, Pages: 3, Objects: 3, Bytes: 4096, Deadline: time.Second, Concurrent: 1},
	}
	seedReachTarget(t, f, scope, requester, approver)
	scope.ExpiresAt = now.Add(2 * time.Minute)
	service := ledger.NewReach(f.apiDB, reach.GoPolicy{Revision: 1}, nil)
	req, err := service.RequestReach(t.Context(), scope, reach.Actor{ID: requester}, "private fixture prose")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/attention", "/api/v1/cases/" + id + "/attention"} {
		got := doRequest(f.server, "GET", path, "", cookie, true)
		if got.Code != 200 || strings.Contains(got.Body.String(), "private fixture prose") || strings.Contains(got.Body.String(), scope.Target.ID) {
			t.Fatalf("approver response %d", got.Code)
		}
		items := list(t, decodeJSON(t, got), "items")
		if len(items) != 1 || m3RouteObject(t, items[0])["targetId"] != req.ID || m3RouteObject(t, items[0])["interrupt"] != true {
			t.Fatal("missing scoped urgent approval")
		}
	}
	// The review must work even when the collection list no longer includes
	// this request. Its newer neighbours have separate decision identities.
	for range 100 {
		if _, err := service.RequestReach(t.Context(), scope, reach.Actor{ID: requester}, "newer request"); err != nil {
			t.Fatal(err)
		}
	}
	latest, err := f.apiDB.ReachRequests(t.Context(), id, approver)
	if err != nil || len(latest) != 100 {
		t.Fatalf("latest requests: %v", err)
	}
	for _, r := range latest {
		if r.ID == req.ID {
			t.Fatal("fixture did not exceed collection list")
		}
	}
	base := "/api/v1/cases/" + id + "/attention"
	query := "?preview=" + req.ID + "&revision=1"
	for _, path := range []string{"/api/v1/attention" + query, base + query + "&cursor=bad", base + query + "&limit=1", base + query + "&revision=1", base + "?preview=" + req.ID, base + "?revision=1", base + "?preview=bad&revision=1", base + "?preview=" + req.ID + "&revision=01"} {
		if got := doRequest(f.server, "GET", path, "", cookie, true); got.Code != 400 {
			t.Fatalf("invalid preview %d", got.Code)
		}
	}
	got := doRequest(f.server, "GET", base+query, "", cookie, true)
	if got.Code != 200 || !strings.Contains(got.Header().Get("Cache-Control"), "no-store") || strings.Contains(got.Body.String(), "fixture.invalid") || strings.Contains(got.Body.String(), "newer request") {
		t.Fatalf("scoped review %d", got.Code)
	}
	page := decodeJSON(t, got)
	rows := list(t, page, "items")
	review := m3RouteObject(t, page["review"])
	if len(page) != 3 || page["nextCursor"] != nil || len(rows) != 1 || m3RouteObject(t, rows[0])["targetId"] != req.ID || review["id"] != req.ID || review["revision"] != float64(1) || review["can_approve"] != true || review["reason"] != "private fixture prose" {
		t.Fatal("wrong review")
	}
	if f.count("SELECT count(*) FROM reach_decisions") != 0 {
		t.Fatal("preview made a decision")
	}
	expired := ledger.NewID()
	execReachFixture(t, f, `INSERT INTO reach_requests(id,case_id,requester_id,requester_revision,authority_record,authority_digest,source_owner,scope,expires_at,reason,at)
		SELECT $2,case_id,requester_id,requester_revision,authority_record,authority_digest,source_owner,
		    jsonb_set(scope,'{expires_at}',to_jsonb(now()-interval '1 minute')),now()-interval '1 minute',reason,at
		FROM reach_requests WHERE id=$1`, req.ID, expired)
	reject := func(path string, want int) {
		t.Helper()
		resp := doRequest(f.server, "GET", path, "", cookie, true)
		if resp.Code != want || strings.Contains(resp.Body.String(), "private fixture prose") || strings.Contains(resp.Body.String(), req.ID) {
			t.Fatalf("preview failure %d, want %d", resp.Code, want)
		}
	}
	reject(base+"?preview="+req.ID+"&revision=2", 409)
	reject(base+"?preview="+expired+"&revision=1", 409)
	if got := f.do("GET", base+query, nil, ""); got.Code != 409 || strings.Contains(got.Body.String(), "private fixture prose") {
		t.Fatalf("requester saw review %d", got.Code)
	}
	if err := service.DenyReach(t.Context(), id, req.ID, req.Revision, reach.Actor{ID: approver}); err != nil {
		t.Fatal(err)
	}
	reject(base+query, 409)
	execReachFixture(t, f, "DELETE FROM reach_memberships WHERE actor_id=$1", approver)
	reject(base+query, 404)
}
