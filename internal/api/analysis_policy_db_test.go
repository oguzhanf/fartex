package api

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
)

func TestAnalysisPolicyAPI(t *testing.T) {
	f := newDBFixture(t)
	actor := m3RouteActor(t, f)
	other := secondReachSession(t, f, ledger.NewID())
	id := f.createCase("Analysis owner")["id"].(string)
	path := "/api/v1/cases/" + id + "/analysis-policy"
	upload := func(caseID string) string {
		r := f.upload(caseID, "", `filename="fixture.txt"`, []byte("synthetic original\n"))
		if r.Code != 201 {
			t.Fatalf("upload returned %d", r.Code)
		}
		return decodeJSON(t, r)["id"].(string)
	}
	old := upload(id)
	foreign := upload(f.createCase("Another case")["id"].(string))
	policy := `{"sources":["upload"],"readers":["` + actor + `"]}`
	approve := func(evidence string) string { return `{"evidence_ids":["` + evidence + `"]}` }
	check := func(method, route, body string, cookie *http.Cookie, want int) map[string]any {
		t.Helper()
		r := doRequest(f.server, method, route, body, cookie, true)
		if r.Code != want || strings.Contains(r.Body.String(), "HOSTILE") {
			t.Fatalf("%s %s status %d, want %d with safe response", method, route, r.Code, want)
		}
		if want == 200 {
			return m3RouteOK(t, r)
		}
		return nil
	}
	for _, route := range []struct{ method, suffix, body string }{
		{"GET", "", ""}, {"PUT", "", policy}, {"POST", "/backfill", approve(old)},
	} {
		check(route.method, path+route.suffix, route.body, nil, 401)
		check(route.method, path+route.suffix, route.body, other, 404)
		check(route.method, "/api/v1/cases/"+ledger.NewID()+"/analysis-policy"+route.suffix, route.body, f.cookie, 404)
	}
	for _, invalid := range []string{
		`{"sources":["HOSTILE\u202e"],"readers":[]}`, `{"sources":[],"readers":["HOSTILE"]}`,
		`{"sources":[]}`, `{"sources":null,"readers":[]}`, `{"sources":[],"readers":[],"backfill":true}`,
	} {
		check("PUT", path, invalid, f.cookie, 400)
	}
	empty := map[string]any{"sources": []any{}, "readers": []any{}}
	if !reflect.DeepEqual(check("GET", path, "", f.cookie, 200), empty) {
		t.Fatal("unexpected initial policy")
	}
	want := map[string]any{"sources": []any{"upload"}, "readers": []any{actor}}
	if !reflect.DeepEqual(check("PUT", path, policy, f.cookie, 200), want) ||
		!reflect.DeepEqual(check("GET", path, "", f.cookie, 200), want) {
		t.Fatal("owner policy did not round-trip")
	}
	backfill := path + "/backfill"
	check("POST", backfill, approve(foreign), f.cookie, 400)
	check("POST", backfill, approve("HOSTILE"), f.cookie, 400)
	check("POST", backfill, `{"evidence_ids":[]}`, f.cookie, 400)
	if f.count("SELECT count(*) FROM analysis_sources WHERE evidence_id IN ($1,$2)", old, foreign) != 0 {
		t.Fatal("policy or rejected backfill processed existing evidence")
	}
	if check("POST", backfill, approve(old), f.cookie, 200)["approved"] != float64(1) ||
		f.count("SELECT count(*) FROM analysis_readers WHERE case_id=$1 AND evidence_id=$2 AND actor_id=$3", id, old, actor) != 1 {
		t.Fatal("explicit approval did not grant the named reader")
	}
	for _, action := range []string{"analysis.policy.set", "analysis.policy.backfill"} {
		if f.count("SELECT count(*) FROM audit_log WHERE actor=$1 AND action=$2 AND detail->>'case_id'=$3", actor, action, id) != 1 {
			t.Fatalf("missing or duplicate audit for %s", action)
		}
	}
}
