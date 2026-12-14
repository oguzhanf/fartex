package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
	"github.com/oguzhanf/fartex/internal/auth/authtest"
)

const sampleID = "00000000-0000-4000-8000-000000000000"

type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time { return c.now }

// authFixture is a server with sign-in backed by an in-memory store, so these
// tests need no database. Routes that need the ledger are not called.
type authFixture struct {
	server  *Server
	service *auth.Service
	clock   *testClock
}

func newAuthFixture(t *testing.T) *authFixture {
	t.Helper()
	clock := &testClock{now: time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)}
	service := &auth.Service{Store: authtest.NewMemoryStore(), Now: clock.Now}
	server := NewServer(stubDatabase{schemaVersion: 2}, portalDir(t), clock.now)
	server.MarkMigrationsApplied(2)
	server.SetBackend(Backend{Auth: service})
	return &authFixture{server: server, service: service, clock: clock}
}

// signIn makes a link, redeems it through the HTTP route and returns the cookie.
func (f *authFixture) signIn(t *testing.T) *http.Cookie {
	t.Helper()
	link, err := f.service.NewLoginLink(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	response := f.do(http.MethodPost, "/api/v1/session/login", `{"token":"`+link+`"}`, nil, true)
	if response.Code != http.StatusNoContent {
		t.Fatalf("login = %d: %s", response.Code, response.Body)
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == auth.CookieName {
			return cookie
		}
	}
	t.Fatal("login set no session cookie")
	return nil
}

func (f *authFixture) do(method, path, body string, cookie *http.Cookie, withHeader bool) *httptest.ResponseRecorder {
	return doRequest(f.server, method, path, body, cookie, withHeader)
}

func doRequest(handler http.Handler, method, path, body string, cookie *http.Cookie, withHeader bool) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request := httptest.NewRequest(method, path, reader)
	request.Host = "127.0.0.1:7780"
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		request.AddCookie(cookie)
	}
	if withHeader {
		request.Header.Set(requestHeader, "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func decodeJSON(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not a JSON object: %v: %s", err, response.Body)
	}
	return body
}

// protectedRoutes lists every route that needs a session.
var protectedRoutes = []struct{ method, path string }{
	{"GET", "/api/v1/session"},
	{"POST", "/api/v1/session/logout"},
	{"GET", "/api/v1/cases"},
	{"POST", "/api/v1/cases"},
	{"GET", "/api/v1/cases/" + sampleID},
	{"GET", "/api/v1/cases/" + sampleID + "/evidence"},
	{"POST", "/api/v1/cases/" + sampleID + "/evidence"},
	{"GET", "/api/v1/cases/" + sampleID + "/findings"},
	{"GET", "/api/v1/cases/" + sampleID + "/events"},
	{"GET", "/api/v1/evidence/" + sampleID},
	{"GET", "/api/v1/evidence/" + sampleID + "/custody"},
	{"GET", "/api/v1/evidence/" + sampleID + "/content"},
	{"GET", "/api/v1/findings/" + sampleID},
	{"GET", "/api/v1/findings/" + sampleID + "/occurrences"},
	{"GET", "/api/v1/cases/" + sampleID + "/timeline"},
	{"GET", "/api/v1/cases/" + sampleID + "/graph"},
	{"GET", "/api/v1/cases/" + sampleID + "/detection"},
	{"POST", "/api/v1/evidence/" + sampleID + "/analyse"},
	{"GET", "/api/v1/endpoints"},
	{"GET", "/api/v1/collection-profiles"},
	{"GET", "/api/v1/cases/" + sampleID + "/collections"},
	{"POST", "/api/v1/cases/" + sampleID + "/collections"},
	{"POST", "/api/v1/collections/" + sampleID + "/cancel"},
	{"POST", "/api/v1/cases/" + sampleID + "/collection-registration"},
	{"POST", "/api/v1/cases/" + sampleID + "/collection-targets"},
	{"POST", "/api/v1/cases/" + sampleID + "/collection-memberships"},
}

func TestProtectedRoutesRequireSession(t *testing.T) {
	f := newAuthFixture(t)
	bogus := &http.Cookie{Name: auth.CookieName, Value: strings.Repeat("A", 43)}
	for _, route := range protectedRoutes {
		for name, cookie := range map[string]*http.Cookie{"no cookie": nil, "unknown token": bogus} {
			// Send the request header so that only the session is missing.
			response := f.do(route.method, route.path, "", cookie, true)
			if response.Code != http.StatusUnauthorized {
				t.Errorf("%s %s (%s) = %d, want 401", route.method, route.path, name, response.Code)
				continue
			}
			if got := response.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("%s %s: Content-Type = %q", route.method, route.path, got)
			}
			if body := decodeJSON(t, response); body["error"] != "unauthorized" || body["message"] == "" {
				t.Errorf("%s %s: body = %v", route.method, route.path, body)
			}
		}
		// The session check comes before the request-header check.
		if response := f.do(route.method, route.path, "", nil, false); response.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without cookie or header = %d, want 401", route.method, route.path, response.Code)
		}
	}
}

func TestPublicRoutesNeedNoSession(t *testing.T) {
	f := newAuthFixture(t)
	for _, path := range []string{"/healthz", "/readyz", "/api/v1/status", "/", "/login"} {
		if response := f.do("GET", path, "", nil, false); response.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", path, response.Code)
		}
	}
	// Login itself needs no session, only the request header.
	response := f.do("POST", "/api/v1/session/login", `{"token":"nope"}`, nil, true)
	if response.Code != http.StatusUnauthorized || decodeJSON(t, response)["error"] != "link_invalid" {
		t.Errorf("login with a bad token = %d %s", response.Code, response.Body)
	}
}

func TestUnknownAPIPathIs404WithoutSession(t *testing.T) {
	f := newAuthFixture(t)
	for _, method := range []string{"GET", "POST"} {
		if response := f.do(method, "/api/v1/nope", "", nil, false); response.Code != http.StatusNotFound {
			t.Errorf("%s /api/v1/nope = %d, want 404", method, response.Code)
		}
	}
}

func TestNonGetRequiresRequestHeader(t *testing.T) {
	f := newAuthFixture(t)
	cookie := f.signIn(t)

	for _, header := range []string{"", "0", "true"} {
		request := httptest.NewRequest("POST", "/api/v1/session/logout", nil)
		request.Host = "127.0.0.1:7780"
		request.AddCookie(cookie)
		if header != "" {
			request.Header.Set(requestHeader, header)
		}
		response := httptest.NewRecorder()
		f.server.ServeHTTP(response, request)
		if response.Code != http.StatusForbidden {
			t.Fatalf("POST with header %q = %d, want 403", header, response.Code)
		}
		if body := decodeJSON(t, response); body["error"] != "request_header" || body["message"] == "" {
			t.Errorf("403 body = %v", body)
		}
	}
	// The refused request did not log the session out.
	if response := f.do("GET", "/api/v1/session", "", cookie, false); response.Code != http.StatusOK {
		t.Fatalf("session after refused logout = %d, want 200", response.Code)
	}
	// Login needs the header too.
	if response := f.do("POST", "/api/v1/session/login", `{"token":"x"}`, nil, false); response.Code != http.StatusForbidden {
		t.Errorf("login without header = %d, want 403", response.Code)
	}
	// GET and HEAD need no header.
	if response := f.do("HEAD", "/api/v1/session", "", cookie, false); response.Code == http.StatusForbidden {
		t.Errorf("HEAD must not need the header")
	}
	// With the header, logout works.
	if response := f.do("POST", "/api/v1/session/logout", "", cookie, true); response.Code != http.StatusNoContent {
		t.Errorf("logout with header = %d, want 204", response.Code)
	}
}

func TestRevokedAndExpiredSessionsAre401(t *testing.T) {
	f := newAuthFixture(t)

	revoked := f.signIn(t)
	if response := f.do("POST", "/api/v1/session/logout", "", revoked, true); response.Code != http.StatusNoContent {
		t.Fatalf("logout = %d", response.Code)
	}
	if response := f.do("GET", "/api/v1/session", "", revoked, false); response.Code != http.StatusUnauthorized {
		t.Errorf("revoked session = %d, want 401", response.Code)
	}

	expiring := f.signIn(t)
	if response := f.do("GET", "/api/v1/session", "", expiring, false); response.Code != http.StatusOK {
		t.Fatalf("fresh session = %d, want 200", response.Code)
	}
	f.clock.now = f.clock.now.Add(auth.SessionTTL)
	if response := f.do("GET", "/api/v1/session", "", expiring, false); response.Code != http.StatusUnauthorized {
		t.Errorf("expired session = %d, want 401", response.Code)
	}
}

func TestProtectedRouteWithoutBackendIs401(t *testing.T) {
	server := NewServer(stubDatabase{}, portalDir(t), time.Now())
	if response := doRequest(server, "GET", "/api/v1/cases", "", nil, false); response.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/cases with no backend = %d, want 401", response.Code)
	}
}
