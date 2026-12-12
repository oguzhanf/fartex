package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
)

func TestCreateListAndGetCase(t *testing.T) {
	f := newDBFixture(t)
	response := f.do("POST", "/api/v1/cases", []byte(`{"title":"  Ransomware at site 2  "}`), "application/json")
	if response.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", response.Code, response.Body)
	}
	created := decodeJSON(t, response)
	for _, field := range []string{"id", "ref", "title", "status", "created_by", "created_at", "updated_at"} {
		if created[field] == nil || created[field] == "" {
			t.Errorf("field %s is missing: %v", field, created)
		}
	}
	if created["ref"] != "C-0001" || created["title"] != "Ransomware at site 2" || created["status"] != "open" {
		t.Errorf("case = %v", created)
	}
	if !strings.HasSuffix(created["created_at"].(string), "Z") {
		t.Errorf("created_at must be UTC: %v", created["created_at"])
	}

	f.createCase("Second case")
	status, list := f.getJSON("/api/v1/cases")
	items, _ := list["items"].([]any)
	if status != 200 || len(items) != 2 {
		t.Fatalf("list = %d %v", status, list)
	}
	if items[0].(map[string]any)["ref"] != "C-0002" {
		t.Errorf("the newest case must come first: %v", items)
	}

	status, one := f.getJSON("/api/v1/cases/" + created["id"].(string))
	if status != 200 || one["id"] != created["id"] || one["title"] != created["title"] {
		t.Fatalf("get = %d %v", status, one)
	}
}

func TestCreateCaseValidatesTitle(t *testing.T) {
	f := newDBFixture(t)
	long := strings.Repeat("é", 200)
	for name, tc := range map[string]struct {
		body string
		ok   bool
	}{
		"empty":                 {`{"title":""}`, false},
		"blank":                 {`{"title":"   "}`, false},
		"missing":               {`{}`, false},
		"201 characters":        {`{"title":"` + long + `x"}`, false},
		"200 characters":        {`{"title":"` + long + `"}`, true},
		"newline":               {`{"title":"a\nb"}`, false},
		"NUL":                   {`{"title":"a\u0000b"}`, false},
		"hostile text is data":  {`{"title":"<script>alert(1)</script>"}`, true},
		"not json":              {`title=x`, false},
		"title is not a string": {`{"title":5}`, false},
	} {
		response := f.do("POST", "/api/v1/cases", []byte(tc.body), "application/json")
		if tc.ok && response.Code != http.StatusCreated {
			t.Errorf("%s: %d %s, want 201", name, response.Code, response.Body)
		}
		if !tc.ok {
			assertErrorStatus(t, name, response.Code, http.StatusBadRequest)
			if body := decodeJSON(t, response); body["error"] == nil || body["message"] == nil {
				t.Errorf("%s: error body = %v", name, body)
			}
		}
	}
	// Hostile text comes back as a JSON string, with < and > escaped.
	response := f.do("GET", "/api/v1/cases", nil, "")
	if strings.Contains(response.Body.String(), "<script>") {
		t.Error("the response contains a raw <script> tag")
	}
}

func assertErrorStatus(t *testing.T, name string, got, want int) {
	t.Helper()
	if got != want {
		t.Errorf("%s: status = %d, want %d", name, got, want)
	}
}

func TestCaseRoutesAnswer404ForBadAndUnknownIds(t *testing.T) {
	f := newDBFixture(t)
	for _, path := range []string{
		"/api/v1/cases/not-a-uuid",
		"/api/v1/cases/" + ledger.NewID(),
		"/api/v1/cases/" + ledger.NewID() + "/evidence",
		"/api/v1/cases/" + ledger.NewID() + "/findings",
		"/api/v1/cases/" + ledger.NewID() + "/events",
		"/api/v1/cases/%2e%2e%2f/evidence",
		"/api/v1/evidence/not-a-uuid",
		"/api/v1/evidence/" + ledger.NewID(),
		"/api/v1/evidence/" + ledger.NewID() + "/custody",
		"/api/v1/evidence/" + ledger.NewID() + "/content",
		"/api/v1/findings/" + ledger.NewID(),
		"/api/v1/findings/" + ledger.NewID() + "/occurrences",
		"/api/v1/cases/" + ledger.NewID() + "/timeline",
		"/api/v1/cases/" + ledger.NewID() + "/graph",
		"/api/v1/cases/" + ledger.NewID() + "/detection",
	} {
		assertError(t, f.do("GET", path, nil, ""), http.StatusNotFound, "not_found")
	}
	assertError(t, f.do("DELETE", "/api/v1/cases", nil, ""), http.StatusMethodNotAllowed, "method_not_allowed")
}

func TestFindingsRoutes(t *testing.T) {
	f := newDBFixture(t)
	c := f.createCase("Findings")
	status, list := f.getJSON("/api/v1/cases/" + c["id"].(string) + "/findings")
	if items, ok := list["items"].([]any); status != 200 || !ok || len(items) != 0 {
		t.Fatalf("empty findings = %d %v, want {\"items\":[]}", status, list)
	}
	findingID := ledger.NewID()
	if _, err := f.db.Exec(t.Context(), `INSERT INTO findings (id, case_id, title, severity, certainty, summary, source, created_by)
		VALUES ($1, $2, 'Finding', 'low', 'possible', 'S', '{}', 'operator')`, findingID, c["id"]); err != nil {
		t.Fatal(err)
	}
	status, one := f.getJSON("/api/v1/findings/" + findingID)
	if status != 200 || one["title"] != "Finding" || one["uncertainty_s"] != float64(0) || one["severity"] != "low" {
		t.Fatalf("finding = %d %v", status, one)
	}
}

func TestErrorResponsesHaveErrorAndMessage(t *testing.T) {
	f := newAuthFixture(t)
	cookie := f.signIn(t)
	// 401, 403, 404, 405 and host errors.
	assertError(t, f.do("GET", "/api/v1/cases", "", nil, false), 401, "unauthorized")
	assertError(t, f.do("POST", "/api/v1/session/logout", "", cookie, false), 403, "request_header")
	assertError(t, f.do("GET", "/api/v1/nope", "", nil, false), 404, "not_found")
	assertError(t, f.do("PATCH", "/api/v1/cases", "", cookie, true), 405, "method_not_allowed")
	assertError(t, f.do("POST", "/api/v1/session/login", `{"token":"x"}`, nil, true), 401, "link_invalid")
	assertError(t, f.do("POST", "/api/v1/session/login", `nope`, nil, true), 400, "bad_request")
	assertError(t, f.do("POST", "/healthz", "", nil, true), 405, "method_not_allowed")
	assertError(t, f.do("POST", "/somewhere", "", nil, true), 405, "method_not_allowed")
	response := getWithHost(f.server, "/api/v1/status", "evil.example")
	assertError(t, response, 403, "host_not_allowed")
}

func TestLoginPathServesThePortal(t *testing.T) {
	f := newAuthFixture(t)
	for _, path := range []string{"/login", "/cases/abc", "/"} {
		response := f.do("GET", path, "", nil, false)
		if response.Code != http.StatusOK || response.Body.String() != portalIndex {
			t.Errorf("GET %s = %d %q, want the portal index.html without a session", path, response.Code, response.Body)
		}
	}
}
