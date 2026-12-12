package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/version"
)

type stubDatabase struct {
	pingErr       error
	schemaVersion int
}

func (db stubDatabase) Ping(context.Context) error { return db.pingErr }

func (db stubDatabase) SchemaVersion(context.Context) (int, error) {
	return db.schemaVersion, nil
}

func TestHealthz(t *testing.T) {
	server := NewServer(stubDatabase{pingErr: errors.New("database is down")}, "", time.Now())
	response := get(server, "/healthz")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 1 || body["status"] != "ok" {
		t.Fatalf("unexpected response: %v", body)
	}
}

func TestReadyzStartingWhenDatabaseDown(t *testing.T) {
	server := NewServer(stubDatabase{pingErr: errors.New("database is down")}, "", time.Now())
	server.MarkMigrationsApplied(1)
	response := get(server, "/readyz")
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", response.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["status"] != "starting" || body["reason"] == "" {
		t.Fatalf("unexpected response: %v", body)
	}
}

func TestReadyzWaitsForMigrations(t *testing.T) {
	server := NewServer(stubDatabase{schemaVersion: 1}, "", time.Now())
	if response := get(server, "/readyz"); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("before migration: status = %d, want 503", response.Code)
	}
	server.MarkMigrationsApplied(2)
	if response := get(server, "/readyz"); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("with an old schema: status = %d, want 503", response.Code)
	}
	server.MarkMigrationsApplied(1)
	response := get(server, "/readyz")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 1 || body["status"] != "ready" {
		t.Fatalf("unexpected response: %v", body)
	}
}

func TestStatusShape(t *testing.T) {
	startedAt := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	server := NewServer(stubDatabase{schemaVersion: 1}, "", startedAt)
	server.MarkMigrationsApplied(1)
	response := get(server, "/api/v1/status")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"version":        version.Version,
		"profile":        "kit",
		"database":       "ok",
		"schema_version": float64(1),
		"model":          "not configured",
		"started_at":     startedAt.Format(time.RFC3339),
		"ready":          true,
	}
	if len(body) != len(want) {
		t.Fatalf("response fields = %v, want %v", body, want)
	}
	for key, value := range want {
		if body[key] != value {
			t.Errorf("%s = %v, want %v", key, body[key], value)
		}
	}
}

func TestUnknownAPIPathIs404JSON(t *testing.T) {
	server := NewServer(stubDatabase{}, portalDir(t), time.Now())
	response := get(server, "/api/v1/nope")
	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", response.Code)
	}
	if got := response.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if !json.Valid(response.Body.Bytes()) {
		t.Errorf("response is not valid JSON: %s", response.Body.String())
	}
}

func TestPortalFallback(t *testing.T) {
	server := NewServer(stubDatabase{}, portalDir(t), time.Now())
	response := get(server, "/cases/1")
	if response.Code != http.StatusOK || response.Body.String() != portalIndex {
		t.Fatalf("response = %d %q, want 200 %q", response.Code, response.Body, portalIndex)
	}
}

const portalIndex = "<!doctype html><title>Fartex</title>"

func portalDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(portalIndex), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func get(handler http.Handler, path string) *httptest.ResponseRecorder {
	return getWithHost(handler, path, "127.0.0.1:7780")
}

func getWithHost(handler http.Handler, path, host string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Host = host
	handler.ServeHTTP(response, request)
	return response
}

func TestHostHeaderAllowList(t *testing.T) {
	server := NewServer(stubDatabase{schemaVersion: 1}, portalDir(t), time.Now())
	allowed := []string{"127.0.0.1", "127.0.0.1:7780", "localhost", "localhost:9999", "LocalHost:7780", "[::1]", "[::1]:7780"}
	denied := []string{"evil.example", "evil.example:7780", "127.0.0.1.evil.example", "", "10.0.0.5:7780", "localhost.evil.example"}
	paths := []string{"/healthz", "/readyz", "/api/v1/status", "/", "/api/v1/nope"}
	for _, route := range protectedRoutes {
		paths = append(paths, route.path)
	}
	paths = append(paths, "/api/v1/session/login")
	for _, path := range paths {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			for _, host := range allowed {
				if response := requestWithHost(server, method, path, host); response.Code == http.StatusForbidden && decodeJSON(t, response)["error"] == "host_not_allowed" {
					t.Errorf("%s %s with Host %q was rejected", method, path, host)
				}
			}
			for _, host := range denied {
				response := requestWithHost(server, method, path, host)
				if response.Code != http.StatusForbidden {
					t.Errorf("%s %s with Host %q = %d, want 403", method, path, host, response.Code)
					continue
				}
				if got := response.Header().Get("Content-Type"); got != "application/json" || !json.Valid(response.Body.Bytes()) ||
					decodeJSON(t, response)["error"] != "host_not_allowed" {
					t.Errorf("%s %s with Host %q: want the host_not_allowed JSON error, got %q %s", method, path, host, got, response.Body)
				}
			}
		}
	}
}

func requestWithHost(handler http.Handler, method, path, host string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	request := httptest.NewRequest(method, path, nil)
	request.Host = host
	request.Header.Set(requestHeader, "1")
	handler.ServeHTTP(response, request)
	return response
}

var wantSecurityHeaders = map[string]string{
	"Referrer-Policy":              "no-referrer",
	"X-Content-Type-Options":       "nosniff",
	"Cross-Origin-Resource-Policy": "same-origin",
}

func checkSecurityHeaders(t *testing.T, label string, response *httptest.ResponseRecorder) {
	t.Helper()
	for name, want := range wantSecurityHeaders {
		if got := response.Header().Get(name); got != want {
			t.Errorf("%s: %s = %q, want %q", label, name, got, want)
		}
	}
	csp := response.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "frame-ancestors 'none'", "script-src 'self'", "object-src 'none'", "base-uri 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("%s: Content-Security-Policy = %q, lacks %q", label, csp, want)
		}
	}
	for _, bad := range []string{"unsafe-inline", "unsafe-eval", "*"} {
		if strings.Contains(csp, bad) {
			t.Errorf("%s: Content-Security-Policy = %q must not hold %q", label, csp, bad)
		}
	}
	for name := range response.Header() {
		if strings.HasPrefix(strings.ToLower(name), "access-control-") {
			t.Errorf("%s: the response has the CORS header %s", label, name)
		}
	}
}

// TestSecurityHeadersOnEveryResponse: the same headers are on every answer,
// success or error, API or portal.
func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	server := NewServer(stubDatabase{schemaVersion: 1}, portalDir(t), time.Now())
	server.MarkMigrationsApplied(1)
	for _, tc := range []struct{ method, path, host string }{
		{"GET", "/", "127.0.0.1:7780"},
		{"GET", "/login", "127.0.0.1:7780"},
		{"GET", "/cases/1", "localhost"},
		{"GET", "/healthz", "127.0.0.1:7780"},
		{"GET", "/readyz", "127.0.0.1:7780"},
		{"GET", "/api/v1/status", "127.0.0.1:7780"},
		{"GET", "/api/v1/nope", "127.0.0.1:7780"},
		{"GET", "/api/v1/cases", "127.0.0.1:7780"},                    // 401
		{"POST", "/api/v1/status", "127.0.0.1:7780"},                  // 405
		{"POST", "/api/v1/session/login", "127.0.0.1:7780"},           // 403 without the request header
		{"DELETE", "/", "127.0.0.1:7780"},                             // 405
		{"GET", "/healthz", "evil.example"},                           // 403 host
		{"GET", "/api/v1/evidence/" + sampleID + "/content", "[::1]"}, // 401
	} {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(tc.method, tc.path, nil)
		request.Host = tc.host
		server.ServeHTTP(response, request)
		checkSecurityHeaders(t, tc.method+" "+tc.path+" -> "+strconv.Itoa(response.Code), response)
	}
}

// TestNoCrossOriginAccess: the server never answers a preflight request or an
// Origin header with CORS headers. A page on another site cannot read it.
func TestNoCrossOriginAccess(t *testing.T) {
	server := NewServer(stubDatabase{schemaVersion: 1}, portalDir(t), time.Now())
	server.MarkMigrationsApplied(1)
	for _, path := range []string{"/", "/api/v1/status", "/healthz", "/api/v1/cases", "/api/v1/session/login", "/api/v1/nope"} {
		for _, method := range []string{"OPTIONS", "GET", "POST"} {
			response := httptest.NewRecorder()
			request := httptest.NewRequest(method, path, nil)
			request.Host = "127.0.0.1:7780"
			request.Header.Set("Origin", "https://evil.example")
			request.Header.Set("Access-Control-Request-Method", "POST")
			request.Header.Set("Access-Control-Request-Headers", requestHeader)
			server.ServeHTTP(response, request)
			for name := range response.Header() {
				if strings.HasPrefix(strings.ToLower(name), "access-control-") {
					t.Errorf("%s %s with an Origin header: the response has %s", method, path, name)
				}
			}
			if method == "OPTIONS" && response.Code < 400 && path != "/api/v1/status" {
				t.Errorf("OPTIONS %s = %d: a preflight request must not succeed", path, response.Code)
			}
		}
	}
}

func TestAllowedHostsFromEnvironment(t *testing.T) {
	if got := ParseAllowedHosts(""); len(got) != 3 {
		t.Fatalf("default hosts = %v, want three", got)
	}
	server := NewServer(stubDatabase{}, "", time.Now())
	server.SetAllowedHosts(ParseAllowedHosts(" fartex.lan , [::1] ,,"))
	if response := getWithHost(server, "/healthz", "fartex.lan:7780"); response.Code != http.StatusOK {
		t.Errorf("configured host rejected: %d", response.Code)
	}
	if response := getWithHost(server, "/healthz", "localhost"); response.Code != http.StatusForbidden {
		t.Errorf("a host outside the configured list must be rejected, got %d", response.Code)
	}
	if response := getWithHost(server, "/healthz", "[::1]:1"); response.Code != http.StatusOK {
		t.Errorf("bracketed IPv6 entry rejected: %d", response.Code)
	}
}

func TestStatusReadyFollowsReadiness(t *testing.T) {
	server := NewServer(stubDatabase{schemaVersion: 1}, "", time.Now())
	read := func() (bool, string) {
		var body map[string]any
		if err := json.Unmarshal(get(server, "/api/v1/status").Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		ready, ok := body["ready"].(bool)
		if !ok {
			t.Fatalf("ready is missing or not a bool: %v", body)
		}
		return ready, body["database"].(string)
	}
	if ready, db := read(); ready || db != "ok" {
		t.Fatalf("before migrations: ready=%v database=%s, want false and ok", ready, db)
	}
	server.MarkMigrationsApplied(2)
	if ready, _ := read(); ready {
		t.Fatal("an old schema must not be ready")
	}
	server.MarkMigrationsApplied(1)
	if ready, _ := read(); !ready {
		t.Fatal("ready must be true when /readyz returns 200")
	}
	down := NewServer(stubDatabase{pingErr: errors.New("down")}, "", time.Now())
	down.MarkMigrationsApplied(1)
	var body map[string]any
	_ = json.Unmarshal(get(down, "/api/v1/status").Body.Bytes(), &body)
	if body["ready"] != false || body["database"] != "down" {
		t.Fatalf("database down: %v", body)
	}
}
