package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

func TestM2CollectionRegistryHTTP(t *testing.T) {
	f := newDBFixture(t)
	casePath := "/api/v1/cases/" + f.createCase("Collection registration")["id"].(string)
	for _, suffix := range []string{"/collection-registration", "/collection-targets", "/collection-memberships"} {
		t.Run(suffix[1:], func(t *testing.T) {
			path := casePath + suffix
			assertError(t, doRequest(f.server, http.MethodPost, path, `{}`, nil, true), http.StatusUnauthorized, "unauthorized")
			assertError(t, doRequest(f.server, http.MethodPost, path, `{}`, f.cookie, false), http.StatusForbidden, "request_header")
			assertError(t, doRequest(f.server, http.MethodPost, path, `{"actor_id":"`+ledger.NewID()+`"}`, f.cookie, true), http.StatusBadRequest, "bad_request")
		})
	}
}

func TestM2KitCollectionApproval(t *testing.T) {
	f := newDBFixture(t)
	f.server.reachApprovalKey = bytes.Repeat([]byte{1}, 32)
	f.start(10*time.Second, 10*time.Second)

	owner, err := f.service.Authenticate(t.Context(), f.cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	operators := &auth.OperatorService{Store: f.apiDB}
	approver, link, err := operators.AddOperator(t.Context(), "reviewer", false, true, false)
	if err != nil {
		t.Fatal(err)
	}
	_, loginCookies := kitCollectionHTTP(t, f, http.MethodPost, "/api/v1/session/login", map[string]string{"token": link}, nil, 204)
	if len(loginCookies) != 1 || approver.ID == owner.Operator.ID {
		t.Fatal("the approver did not sign in as a separate operator")
	}
	approvalCookie := loginCookies[0]
	kitCollectionHTTP(t, f, http.MethodPost, "/api/v1/session/login", map[string]string{"token": link}, nil, 401)
	session, _ := kitCollectionHTTP(t, f, http.MethodGet, "/api/v1/session", nil, approvalCookie, 200)
	identity, _ := session["operator"].(map[string]any)
	if identity["id"] != approver.ID || identity["investigator"] != false || identity["approver"] != true || identity["admin"] != false {
		t.Fatalf("approver session = %v", identity)
	}

	post := func(path string, body any, cookie *http.Cookie, want int) map[string]any {
		result, _ := kitCollectionHTTP(t, f, http.MethodPost, path, body, cookie, want)
		return result
	}
	caseID := post("/api/v1/cases", map[string]string{"title": "Collection case"}, f.cookie, 201)["id"].(string)
	otherID := post("/api/v1/cases", map[string]string{"title": "Other case"}, f.cookie, 201)["id"].(string)
	base := "/api/v1/cases/" + caseID
	other := "/api/v1/cases/" + otherID
	post(base+"/collection-registration", nil, approvalCookie, 403)
	post(base+"/collection-registration", nil, f.cookie, 204)
	post(other+"/collection-registration", nil, f.cookie, 204)

	var now time.Time
	if err := f.db.QueryRow(t.Context(), `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	now = now.UTC().Truncate(time.Second)
	const targetID = "kit-target"
	const profileID = "brokered:fixture-logs"
	authority := reach.Authority{
		Owner: "Fixture owner", Record: "Fixture authorization", IdentityVerified: true,
		Retention: 24 * time.Hour, ExpectedCoverage: "Fixture records",
		Scope: reach.Scope{
			Target: reach.Target{ID: targetID, Revision: 1, ProfileID: profileID, ProfileRevision: 1,
				Operation: "read", Purpose: "investigate", Source: "Fixture logs", Boundary: "Fixture stream",
				Destination: "collection.invalid", Peer: "fixture-peer", CredentialBinding: "fixture-binding", CredentialRevision: 1},
			WindowStart: now.Add(-time.Hour), WindowEnd: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour),
			Limits: reach.Limits{Requests: 2, Pages: 2, Objects: 2, Bytes: 4096, Deadline: time.Second, Concurrent: 1},
		},
	}
	expired := authority
	expired.Scope.ExpiresAt = now.Add(-time.Second)
	failure := post(base+"/collection-targets", map[string]any{"authority": expired}, f.cookie, 400)
	if failure["error"] != "reach_authority_expired" {
		t.Fatalf("expired authority error = %v", failure)
	}
	post(base+"/collection-targets", map[string]any{"authority": authority}, f.cookie, 204)

	grant := func(base, operatorID, right string, want int) map[string]any {
		return post(base+"/collection-memberships", map[string]string{
			"operator_id": operatorID, "target_id": targetID, "profile_id": profileID, "right": right,
		}, f.cookie, want)
	}
	if failure := grant(other, owner.Operator.ID, "request", 404); failure["error"] != "reach_target_unregistered" {
		t.Fatalf("cross-case membership error = %v", failure)
	}
	grant(base, owner.Operator.ID, "request", 204)
	if failure := grant(base, owner.Operator.ID, "approve", 403); failure["error"] != "reach_self_grant" {
		t.Fatalf("self-grant error = %v", failure)
	}
	if failure := grant(base, approver.ID, "request", 403); failure["error"] != "reach_operator_ineligible" {
		t.Fatalf("missing investigator role error = %v", failure)
	}

	proposal := map[string]any{"target_id": targetID, "profile_id": profileID,
		"window_start": now.Add(-30 * time.Minute), "window_end": now.Add(-5 * time.Minute)}
	requested := post(base+"/reach-requests", proposal, f.cookie, 201)
	requestID, _ := requested["id"].(string)
	if !ledger.ValidID(requestID) || requested["requester_id"] != owner.Operator.ID || requested["state"] != "pending" {
		t.Fatalf("request = %v", requested)
	}
	decision := base + "/reach-requests/" + requestID
	approve := map[string]int{"revision": 1}
	if failure := post(decision+"/approve", approve, f.cookie, 403); !strings.Contains(failure["message"].(string), "fartex operator add --approver") {
		t.Fatalf("self-approval error = %v", failure)
	}
	if failure := post(decision+"/approve", approve, approvalCookie, 404); !strings.Contains(failure["message"].(string), "membership") {
		t.Fatalf("approval without membership error = %v", failure)
	}
	// An agent cannot use its initiating operator's ID in lieu of a session.
	post(base+"/collection-memberships", map[string]string{"actor_id": owner.Operator.ID}, nil, 401)
	post(decision+"/approve", approve, nil, 401)
	if got := f.count(`SELECT count(*) FROM jobs WHERE kind='reach.collect'`); got != 0 {
		t.Fatalf("refused approvals queued %d jobs", got)
	}

	grant(base, approver.ID, "approve", 204)
	if failure := post(base+"/reach-requests", proposal, approvalCookie, 403); failure["error"] != "reach_denied" {
		t.Fatalf("missing request membership error = %v", failure)
	}
	for action, want := range map[string]int{"reach.case_registered": 1, "reach.target_registered": 1, "reach.membership_granted": 2} {
		if audits := f.count(`SELECT count(*) FROM audit_log WHERE action=$1 AND actor=$2 AND detail->>'case_id'=$3`, action, owner.Operator.ID, caseID); audits != want {
			t.Errorf("%s audit records = %d, want %d", action, audits, want)
		}
		if events := f.count(`SELECT count(*) FROM case_events WHERE type=$1 AND case_id=$2`, action, caseID); events != want {
			t.Errorf("%s case events = %d, want %d", action, events, want)
		}
	}
	approved := post(decision+"/approve", approve, approvalCookie, 200)
	collectionID, _ := approved["collection_id"].(string)
	if approved["state"] != "approved" || !ledger.ValidID(collectionID) ||
		f.count(`SELECT count(*) FROM jobs WHERE case_id=$1 AND kind='reach.collect' AND status='queued' AND payload->>'collection_id'=$2`, caseID, collectionID) != 1 {
		t.Fatalf("approval = %v, want one queued job", approved)
	}
	if revoked := post(decision+"/revoke", nil, f.cookie, 200); revoked["state"] != "revoked" {
		t.Fatalf("revocation = %v", revoked)
	}

	requested = post(base+"/reach-requests", proposal, f.cookie, 201)
	decision = base + "/reach-requests/" + requested["id"].(string)
	execReachFixture(t, f, `UPDATE reach_targets SET authority=jsonb_set(authority,'{scope,expires_at}',to_jsonb(now()-interval '1 minute')) WHERE case_id=$1`, caseID)
	post(decision+"/approve", approve, approvalCookie, 409)
	execReachFixture(t, f, `UPDATE reach_targets SET authority=jsonb_set(authority,'{scope,expires_at}',to_jsonb($2::text)) WHERE case_id=$1`,
		caseID, authority.Scope.ExpiresAt.Format(time.RFC3339))
	if count := f.count(`SELECT count(*) FROM reach_memberships WHERE case_id=$1 AND actor_id=$2`, caseID, approver.ID); count != 1 {
		t.Fatalf("approver should have an active membership before disable, got %d", count)
	}
	if err := operators.DisableOperator(t.Context(), approver.ID); err != nil {
		t.Fatal(err)
	}
	post(decision+"/approve", approve, approvalCookie, 401)
	if targets, err := f.apiDB.ReachTargets(t.Context(), caseID, reach.Actor{ID: approver.ID}); err != nil || len(targets) != 0 {
		t.Fatalf("disabled approver has %d delegated targets, error %v", len(targets), err)
	}
	if audits := f.count(`SELECT count(*) FROM audit_log WHERE action='reach.membership_removed' AND object_id=$1`, approver.ID); audits != 1 {
		t.Errorf("disable wrote %d membership audit records, want 1", audits)
	}
	if events := f.count(`SELECT count(*) FROM case_events WHERE type='reach.membership_removed' AND case_id=$1`, caseID); events != 1 {
		t.Errorf("disable wrote %d membership case events, want 1", events)
	}
}

func kitCollectionHTTP(t *testing.T, f *dbFixture, method, path string, body any, cookie *http.Cookie, want int) (map[string]any, []*http.Cookie) {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	r, err := http.NewRequestWithContext(t.Context(), method, f.listener.URL+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set(requestHeader, "1")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	response, err := f.listener.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result map[string]any
	if response.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
			t.Fatalf("%s %s: invalid JSON: %v", method, path, err)
		}
	}
	if response.StatusCode != want {
		t.Fatalf("%s %s = %d %v, want %d", method, path, response.StatusCode, result, want)
	}
	return result, response.Cookies()
}
