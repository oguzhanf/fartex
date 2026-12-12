package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
)

func (f *dbFixture) seedEndpoint(clientID, hostname, os string, lastSeen time.Time) string {
	f.t.Helper()
	err := f.db.UpsertEndpoints(context.Background(), []ledger.EndpointInput{
		{ClientID: clientID, Hostname: hostname, OS: os, LastSeen: lastSeen, Raw: json.RawMessage(`{}`)}})
	if err != nil {
		f.t.Fatal(err)
	}
	list, _ := f.db.ListEndpoints(context.Background())
	for _, e := range list {
		if e.ClientID == clientID {
			return e.ID
		}
	}
	f.t.Fatal("endpoint not found")
	return ""
}

func (f *dbFixture) postJSON(path, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.do("POST", path, []byte(body), "application/json")
}

func TestEndpointsListShapeAndConnectedState(t *testing.T) {
	f := newDBFixture(t)
	now := time.Now().UTC()
	fresh := f.seedEndpoint("C.aaaa000000000001", "web-01", "linux", now.Add(-10*time.Second))
	stale := f.seedEndpoint("C.aaaa000000000002", "old-box", "windows", now.Add(-time.Hour))

	// The collector has never run: not reachable, no time, nobody is connected.
	status, body := f.getJSON("/api/v1/endpoints")
	if status != 200 {
		t.Fatalf("status = %d", status)
	}
	collector := body["collector"].(map[string]any)
	if collector["reachable"] != false || collector["since"] != nil {
		t.Errorf("collector = %v, want unreachable with since null", collector)
	}
	for _, item := range body["items"].([]any) {
		if item.(map[string]any)["connected"] != false {
			t.Errorf("an endpoint is connected while the collector is not running: %v", item)
		}
	}

	if err := f.db.SetCollectorState(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	_, body = f.getJSON("/api/v1/endpoints")
	collector = body["collector"].(map[string]any)
	if collector["reachable"] != true || collector["since"] == nil {
		t.Errorf("collector = %v", collector)
	}
	items := body["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items = %v", items)
	}
	byID := map[string]map[string]any{}
	for _, item := range items {
		m := item.(map[string]any)
		for _, field := range []string{"id", "hostname", "os", "last_seen_at", "connected"} {
			if _, ok := m[field]; !ok {
				t.Errorf("item lacks %s: %v", field, m)
			}
		}
		if len(m) != 5 {
			t.Errorf("item has other fields than the contract: %v", m)
		}
		byID[m["id"].(string)] = m
	}
	if byID[fresh]["connected"] != true || byID[stale]["connected"] != false {
		t.Errorf("connected flags = %v, %v", byID[fresh]["connected"], byID[stale]["connected"])
	}
	if !strings.HasSuffix(byID[fresh]["last_seen_at"].(string), "Z") {
		t.Errorf("last_seen_at must be UTC: %v", byID[fresh]["last_seen_at"])
	}

	// A collector that stopped writing its heartbeat is not reachable, whatever it wrote last.
	f.db.Exec(context.Background(), `UPDATE ledger_meta SET value = $1 WHERE key = 'collector.heartbeat'`, now.Add(-10*time.Minute).Format(time.RFC3339Nano))
	_, body = f.getJSON("/api/v1/endpoints")
	if body["collector"].(map[string]any)["reachable"] != false {
		t.Errorf("a stale heartbeat must read as not reachable: %v", body["collector"])
	}
	for _, item := range body["items"].([]any) {
		if item.(map[string]any)["connected"] != false {
			t.Errorf("connected while the collector heartbeat is stale: %v", item)
		}
	}
}

func TestEndpointListEscapesHostileHostNames(t *testing.T) {
	f := newDBFixture(t)
	f.seedEndpoint("C.aaaa000000000009", `<script>alert(1)</script>"'`, "linux", time.Now())
	response := f.do("GET", "/api/v1/endpoints", nil, "")
	if strings.Contains(response.Body.String(), "<script>") {
		t.Error("the response contains a raw <script> tag")
	}
}

func TestProfilesListShapeAndDefaultFirst(t *testing.T) {
	f := newDBFixture(t)
	status, body := f.getJSON("/api/v1/collection-profiles")
	if status != 200 {
		t.Fatal(status, body)
	}
	items := body["items"].([]any)
	if len(items) < 2 {
		t.Fatalf("items = %v", items)
	}
	if items[0].(map[string]any)["id"] != "triage-windows" {
		t.Errorf("the first profile is the default: %v", items[0])
	}
	for _, item := range items {
		m := item.(map[string]any)
		for _, field := range []string{"id", "title", "description", "limits"} {
			if m[field] == nil || m[field] == "" {
				t.Errorf("profile lacks %s: %v", field, m)
			}
		}
		limits := m["limits"].(map[string]any)
		for _, field := range []string{"timeout_seconds", "max_bytes", "cpu_percent"} {
			if limits[field] == nil || limits[field].(float64) <= 0 {
				t.Errorf("limits.%s = %v", field, limits[field])
			}
		}
		// Artifact names and parameters stay on the server.
		if _, ok := m["artifacts"]; ok {
			t.Errorf("profile exposes its artifacts: %v", m)
		}
	}
}

func collectionPath(caseID string) string { return "/api/v1/cases/" + caseID + "/collections" }

func TestRequestACollection(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Collect")["id"].(string)
	endpointID := f.seedEndpoint("C.aaaa000000000001", "web-01", "linux", time.Now())

	response := f.postJSON(collectionPath(caseID), `{"endpoint_id":"`+endpointID+`","profile":"triage-linux"}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", response.Code, response.Body)
	}
	col := decodeJSON(t, response)
	for _, field := range []string{"id", "case_id", "endpoint_id", "endpoint_hostname", "profile", "status", "flow_id", "message", "requested_at", "started_at", "finished_at", "stats"} {
		if _, ok := col[field]; !ok {
			t.Errorf("collection lacks %s: %v", field, col)
		}
	}
	if col["status"] != "queued" || col["case_id"] != caseID || col["endpoint_hostname"] != "web-01" || col["flow_id"] != nil || col["profile"] != "triage-linux" {
		t.Errorf("collection = %v", col)
	}
	stats := col["stats"].(map[string]any)
	for _, field := range []string{"files_done", "files_total", "files_failed", "bytes_done"} {
		if stats[field] == nil {
			t.Errorf("stats lacks %s: %v", field, stats)
		}
	}
	if f.count(`SELECT count(*) FROM jobs WHERE kind = 'collector.collect' AND payload->>'collection_id' = $1`, col["id"]) != 1 {
		t.Error("the request did not queue its job")
	}
	if f.count(`SELECT count(*) FROM audit_log WHERE action = 'collection.requested'`) != 1 {
		t.Error("no audit row")
	}

	status, list := f.getJSON(collectionPath(caseID))
	items := list["items"].([]any)
	if status != 200 || len(items) != 1 || items[0].(map[string]any)["id"] != col["id"] {
		t.Errorf("list = %d %v", status, list)
	}
	// Another case has none.
	other := f.createCase("Other")["id"].(string)
	if _, list := f.getJSON(collectionPath(other)); len(list["items"].([]any)) != 0 {
		t.Errorf("another case lists %v", list)
	}
}

// Review Focus 7: the same collection requested twice.
func TestSecondRequestReturnsTheActiveCollection(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Collect")["id"].(string)
	endpointID := f.seedEndpoint("C.aaaa000000000001", "web-01", "linux", time.Now())
	body := `{"endpoint_id":"` + endpointID + `","profile":"triage-linux"}`
	first := f.postJSON(collectionPath(caseID), body)
	second := f.postJSON(collectionPath(caseID), body)
	if first.Code != http.StatusCreated || second.Code != http.StatusOK {
		t.Fatalf("statuses = %d, %d; want 201 then 200", first.Code, second.Code)
	}
	if decodeJSON(t, first)["id"] != decodeJSON(t, second)["id"] {
		t.Error("the second request returned another collection")
	}
	if f.count(`SELECT count(*) FROM collections`) != 1 || f.count(`SELECT count(*) FROM jobs WHERE kind = 'collector.collect'`) != 1 {
		t.Error("a second collection or job was made")
	}
	// Another case gets a 409 that does not name the case that holds it.
	otherCase := f.createCase("Other")
	response := f.postJSON(collectionPath(otherCase["id"].(string)), body)
	assertError(t, response, http.StatusConflict, "collection_active_elsewhere")
	if message := decodeJSON(t, response)["message"].(string); strings.Contains(message, "C-0001") || !strings.Contains(message, "another case") {
		t.Errorf("the message must not name the other case: %s", response.Body)
	}
}

func TestRequestACollectionValidation(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Collect")["id"].(string)
	linux := f.seedEndpoint("C.aaaa000000000001", "web-01", "linux", time.Now())
	windows := f.seedEndpoint("C.aaaa000000000002", "dc-01", "windows", time.Now())
	for name, tc := range map[string]struct {
		body   string
		status int
		code   string
	}{
		"unknown profile":    {`{"endpoint_id":"` + linux + `","profile":"nope"}`, 400, "unknown_profile"},
		"profile with query": {`{"endpoint_id":"` + linux + `","profile":"triage-linux') --"}`, 400, "unknown_profile"},
		"empty profile":      {`{"endpoint_id":"` + linux + `","profile":""}`, 400, "unknown_profile"},
		"unknown endpoint":   {`{"endpoint_id":"` + ledger.NewID() + `","profile":"triage-linux"}`, 400, "unknown_endpoint"},
		"endpoint not uuid":  {`{"endpoint_id":"C.aaaa000000000001","profile":"triage-linux"}`, 400, "unknown_endpoint"},
		"endpoint missing":   {`{"profile":"triage-linux"}`, 400, "unknown_endpoint"},
		"wrong os":           {`{"endpoint_id":"` + windows + `","profile":"triage-linux"}`, 400, "profile_os_mismatch"},
		"not json":           {`endpoint=1`, 400, "bad_request"},
		"unknown field":      {`{"endpoint_id":"` + linux + `","profile":"triage-linux","artifacts":["X"]}`, 400, "bad_request"},
		"empty body":         {``, 400, "bad_request"},
	} {
		response := f.postJSON(collectionPath(caseID), tc.body)
		assertError(t, response, tc.status, tc.code)
		_ = name
	}
	if f.count(`SELECT count(*) FROM collections`) != 0 || f.count(`SELECT count(*) FROM jobs`) != 0 {
		t.Error("a refused request left rows behind")
	}
	// An unknown case is a 404, not a 400.
	response := f.postJSON(collectionPath(ledger.NewID()), `{"endpoint_id":"`+linux+`","profile":"triage-linux"}`)
	assertError(t, response, http.StatusNotFound, "not_found")
	response = f.do("GET", collectionPath(ledger.NewID()), nil, "")
	assertError(t, response, http.StatusNotFound, "not_found")
	response = f.do("GET", collectionPath("not-a-uuid"), nil, "")
	assertError(t, response, http.StatusNotFound, "not_found")
}

func TestCancelWorksInEveryActiveState(t *testing.T) {
	for _, status := range []string{"queued", "waiting_endpoint", "running", "transferring"} {
		f := newDBFixture(t)
		caseID := f.createCase("Collect")["id"].(string)
		endpointID := f.seedEndpoint("C.aaaa000000000001", "web-01", "linux", time.Now())
		col := decodeJSON(t, f.postJSON(collectionPath(caseID), `{"endpoint_id":"`+endpointID+`","profile":"triage-linux"}`))
		id := col["id"].(string)
		if _, err := f.db.Exec(context.Background(), `UPDATE collections SET status = $2 WHERE id = $1`, id, status); err != nil {
			t.Fatal(err)
		}
		response := f.postJSON("/api/v1/collections/"+id+"/cancel", ``)
		if response.Code != http.StatusOK {
			t.Fatalf("cancel from %s = %d %s", status, response.Code, response.Body)
		}
		got := decodeJSON(t, response)
		if got["status"] != "cancelled" || got["finished_at"] == nil || got["id"] != id {
			t.Errorf("cancel from %s: %v", status, got)
		}
		if f.count(`SELECT count(*) FROM case_events WHERE type = 'collection.updated' AND payload->>'status' = 'cancelled'`) != 1 {
			t.Errorf("cancel from %s wrote no collection.updated event", status)
		}
		if f.count(`SELECT count(*) FROM audit_log WHERE action = 'collection.cancelled' AND actor = 'operator' OR action = 'collection.cancelled'`) < 1 {
			t.Errorf("cancel from %s wrote no audit row", status)
		}
		// Cancelling again is not an error and changes nothing.
		again := f.postJSON("/api/v1/collections/"+id+"/cancel", ``)
		if again.Code != http.StatusOK || decodeJSON(t, again)["status"] != "cancelled" {
			t.Errorf("second cancel = %d %s", again.Code, again.Body)
		}
		if f.count(`SELECT count(*) FROM audit_log WHERE action = 'collection.cancelled'`) != 1 {
			t.Errorf("a second cancel wrote another audit row")
		}
	}
}

func TestCancelAFinishedCollectionKeepsItsStatus(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Collect")["id"].(string)
	endpointID := f.seedEndpoint("C.aaaa000000000001", "web-01", "linux", time.Now())
	col := decodeJSON(t, f.postJSON(collectionPath(caseID), `{"endpoint_id":"`+endpointID+`","profile":"triage-linux"}`))
	id := col["id"].(string)
	f.db.Exec(context.Background(), `UPDATE collections SET status = 'done', finished_at = now() WHERE id = $1`, id)
	response := f.postJSON("/api/v1/collections/"+id+"/cancel", ``)
	if response.Code != http.StatusOK || decodeJSON(t, response)["status"] != "done" {
		t.Errorf("cancel of a finished collection = %d %s", response.Code, response.Body)
	}
	assertError(t, f.postJSON("/api/v1/collections/"+ledger.NewID()+"/cancel", ``), http.StatusNotFound, "not_found")
	assertError(t, f.postJSON("/api/v1/collections/not-a-uuid/cancel", ``), http.StatusNotFound, "not_found")
}

func TestCollectionStatusIsAlwaysOneOfTheNineNames(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Collect")["id"].(string)
	nine := map[string]bool{"queued": true, "waiting_endpoint": true, "running": true, "transferring": true, "done": true, "partial": true, "failed": true, "cancelled": true, "expired": true}
	for name := range nine {
		endpointID := f.seedEndpoint("C.aaaa0000000000"+name[:2], "host-"+name, "linux", time.Now())
		col := decodeJSON(t, f.postJSON(collectionPath(caseID), `{"endpoint_id":"`+endpointID+`","profile":"triage-linux"}`))
		if _, err := f.db.Exec(context.Background(), `UPDATE collections SET status = $2 WHERE id = $1`, col["id"], name); err != nil {
			t.Fatal(err)
		}
	}
	_, list := f.getJSON(collectionPath(caseID))
	seen := map[string]bool{}
	for _, item := range list["items"].([]any) {
		status := item.(map[string]any)["status"].(string)
		if !nine[status] {
			t.Errorf("status %q is not one of the nine", status)
		}
		seen[status] = true
	}
	if len(seen) != 9 {
		t.Errorf("statuses seen = %v", seen)
	}
}

func TestCollectedEvidenceSourceFlowIDMatchesTheCollection(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Collect")["id"].(string)
	endpointID := f.seedEndpoint("C.aaaa000000000001", "web-01", "linux", time.Now())
	col := decodeJSON(t, f.postJSON(collectionPath(caseID), `{"endpoint_id":"`+endpointID+`","profile":"triage-linux"}`))
	id := col["id"].(string)
	flow := "F.ABCDEF1"
	if _, _, err := f.db.UpdateCollection(context.Background(), id, ledger.CollectionChange{
		From: []string{"queued"}, Status: "transferring", FlowID: &flow}); err != nil {
		t.Fatal(err)
	}
	meta := ledger.EvidenceMeta{Kind: "collected_file", OriginalName: "/etc/passwd", Actor: "collector",
		Source: json.RawMessage(`{"collector":"velociraptor","flow_id":"` + flow + `"}`)}
	hash := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if _, _, err := f.db.AddCollectedFile(context.Background(), id, "k", meta, hash, 0); err != nil {
		t.Fatal(err)
	}
	_, collections := f.getJSON(collectionPath(caseID))
	gotFlow := collections["items"].([]any)[0].(map[string]any)["flow_id"]
	_, evidence := f.getJSON("/api/v1/cases/" + caseID + "/evidence")
	source := evidence["items"].([]any)[0].(map[string]any)["source"].(map[string]any)
	if gotFlow != flow || source["flow_id"] != gotFlow {
		t.Errorf("collection flow_id = %v, evidence source.flow_id = %v", gotFlow, source["flow_id"])
	}
}

func TestCollectionRoutesNeedTheRequestHeader(t *testing.T) {
	f := newDBFixture(t)
	for _, path := range []string{collectionPath(sampleID), "/api/v1/collections/" + sampleID + "/cancel"} {
		request := newRequestWithCookie(f, "POST", path)
		response := serve(f, request)
		assertError(t, response, http.StatusForbidden, "request_header")
	}
}
