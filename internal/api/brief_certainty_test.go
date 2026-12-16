package api

import (
	"strings"
	"testing"
)

func TestM7ClaimCertaintyReviewerMessage(t *testing.T) {
	f := newBriefHTTP(t)
	edit := f.review()
	edit["action"] = "edit"
	draft := map[string]any{"text": "Edited", "qualifiers": []string{}, "certainty": "confirmed", "support": edit["checked_support"], "contrary": []string{}}
	edit["replacement"] = draft
	for _, level := range []string{"confirmed", "arbitrary"} {
		draft["certainty"] = level
		resp := f.call("POST", "/reviews", edit, 400)
		if !strings.Contains(resp.Body.String(), "The cited support does not justify this certainty.") {
			t.Fatalf("missing plain explanation: %s", resp.Body)
		}
	}
	draft["certainty"] = "confirmed"
	execReachFixture(t, f.dbFixture, "UPDATE brief_sources SET independently_verified=true")
	f.call("POST", "/reviews", edit, 200)
	f.call("POST", "/reviews", edit, 404)
	view := decodeJSON(t, f.call("GET", "", nil, 200))
	claim := view["claims"].([]any)[0].(map[string]any)
	if claim["certainty"] != "confirmed" || claim["revision"] != "2" || claim["state"] != "pending" {
		t.Fatal("confirmed edit did not require renewed review", claim)
	}
	accept := f.review()
	accept["expected_claim_revision"], accept["expected_work_revision"] = "2", "2"
	f.call("POST", "/reviews", accept, 200)
	key := decodeJSON(t, f.call("POST", "/records", `{"expected_work_revision":"3","expected_record_revision":"0"}`, 200))["key"]
	approval := f.stage(map[string]any{"record": key, "audience_id": "team", "kind": "executive_briefing", "formats": []string{"txt"}})
	issued := decodeJSON(t, f.call("POST", "/releases", approval, 200))
	file := "/releases/" + issued["id"].(string) + "/files/txt"
	if !strings.Contains(f.call("GET", file, nil, 200).Body.String(), "[confirmed] Edited") {
		t.Fatal("missing confirmed statement")
	}
	execReachFixture(t, f.dbFixture, "UPDATE brief_sources SET independently_verified=false")
	f.call("GET", file, nil, 404)
}
