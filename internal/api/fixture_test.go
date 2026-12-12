package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	assets "github.com/oguzhanf/fartex/deploy/collector"
	"github.com/oguzhanf/fartex/internal/auth"
	"github.com/oguzhanf/fartex/internal/collector"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// dbFixture is a server wired to a real PostgreSQL (skipped when
// FARTEX_TEST_DB_URL is unset) and a real evidence store in a temporary
// directory. Requests can go through ServeHTTP or over real HTTP.
type dbFixture struct {
	t        *testing.T
	server   *Server
	db       *ledger.DB
	store    *evidence.Store
	dir      string
	service  *auth.Service
	cookie   *http.Cookie
	listener *httptest.Server
	// apiDB is the pool of the server: it signs in as the fartex_api role. db is the
	// owner pool; the tests seed and inspect through it, as the other services and
	// an operator would.
	apiDB *ledger.DB
}

func newDBFixture(t *testing.T) *dbFixture {
	t.Helper()
	roles := ledgertest.OpenRoles(t)
	db, apiDB := roles.Owner, roles.API
	dir := filepath.Join(t.TempDir(), "evidence")
	store, err := evidence.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	service := &auth.Service{Store: apiDB}
	server := NewServer(apiDB, portalDir(t), time.Now())
	server.MarkMigrationsApplied(2)
	profiles, err := collector.LoadProfiles(assets.Files)
	if err != nil {
		t.Fatal(err)
	}
	server.SetBackend(Backend{Auth: service, Ledger: apiDB, Evidence: store, Profiles: profiles})
	f := &dbFixture{t: t, server: server, db: db, apiDB: apiDB, store: store, dir: dir, service: service}
	f.cookie = f.signIn()
	return f
}

func (f *dbFixture) signIn() *http.Cookie {
	f.t.Helper()
	link, err := f.service.NewLoginLink(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	response := doRequest(f.server, "POST", "/api/v1/session/login", `{"token":"`+link+`"}`, nil, true)
	if response.Code != http.StatusNoContent {
		f.t.Fatalf("login = %d %s", response.Code, response.Body)
	}
	return response.Result().Cookies()[0]
}

// start serves the fixture over real HTTP, with the given server timeouts.
func (f *dbFixture) start(readTimeout, writeTimeout time.Duration) *httptest.Server {
	f.t.Helper()
	listener := httptest.NewUnstartedServer(f.server)
	listener.Config.ReadTimeout = readTimeout
	listener.Config.WriteTimeout = writeTimeout
	listener.Start()
	f.t.Cleanup(listener.Close)
	f.listener = listener
	return listener
}

// do sends a request through ServeHTTP with the session cookie and the request header.
func (f *dbFixture) do(method, path string, body []byte, contentType string) *httptest.ResponseRecorder {
	f.t.Helper()
	request := httptest.NewRequest(method, path, bytes.NewReader(body))
	request.Host = "127.0.0.1:7780"
	request.AddCookie(f.cookie)
	request.Header.Set(requestHeader, "1")
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	response := httptest.NewRecorder()
	f.server.ServeHTTP(response, request)
	return response
}

func (f *dbFixture) getJSON(path string) (int, map[string]any) {
	f.t.Helper()
	response := f.do("GET", path, nil, "")
	return response.Code, decodeJSON(f.t, response)
}

func (f *dbFixture) createCase(title string) map[string]any {
	f.t.Helper()
	response := f.do("POST", "/api/v1/cases", []byte(`{"title":`+jsonString(title)+`}`), "application/json")
	if response.Code != http.StatusCreated {
		f.t.Fatalf("create case = %d %s", response.Code, response.Body)
	}
	return decodeJSON(f.t, response)
}

func jsonString(s string) string {
	data, _ := json.Marshal(s)
	return string(data)
}

const multipartBoundary = "fartexTestBoundary"

// uploadBody builds a multipart body by hand, so a test controls the exact
// Content-Disposition of the file part (for example an RFC 2231 file name).
func uploadBody(kind, fileParam string, content []byte) ([]byte, string) {
	var body bytes.Buffer
	if kind != "" {
		fmt.Fprintf(&body, "--%s\r\nContent-Disposition: form-data; name=\"kind\"\r\n\r\n%s\r\n", multipartBoundary, kind)
	}
	fmt.Fprintf(&body, "--%s\r\nContent-Disposition: form-data; name=\"file\"; %s\r\nContent-Type: application/octet-stream\r\n\r\n", multipartBoundary, fileParam)
	body.Write(content)
	fmt.Fprintf(&body, "\r\n--%s--\r\n", multipartBoundary)
	return body.Bytes(), "multipart/form-data; boundary=" + multipartBoundary
}

func (f *dbFixture) upload(caseID, kind, fileParam string, content []byte) *httptest.ResponseRecorder {
	f.t.Helper()
	body, contentType := uploadBody(kind, fileParam, content)
	return f.do("POST", "/api/v1/cases/"+caseID+"/evidence", body, contentType)
}

// storedFiles lists the files under the store, relative to it, with no tmp files.
func (f *dbFixture) storedFiles() []string {
	f.t.Helper()
	var files []string
	err := filepath.WalkDir(f.dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			rel, _ := filepath.Rel(f.dir, path)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return files
}

func (f *dbFixture) count(query string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.db.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// httpDo sends a request over the real listener with the session cookie.
func (f *dbFixture) httpDo(method, path string, body io.Reader, headers map[string]string) (*http.Response, error) {
	request, err := http.NewRequest(method, f.listener.URL+path, body)
	if err != nil {
		return nil, err
	}
	request.AddCookie(f.cookie)
	request.Header.Set(requestHeader, "1")
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	return http.DefaultClient.Do(request)
}

// assertError checks the shape of an error response.
func assertError(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("status = %d, want %d: %s", response.Code, status, response.Body)
	}
	if got := response.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	body := decodeJSON(t, response)
	if body["error"] != code || body["message"] == nil || body["message"] == "" || len(body) != 2 {
		t.Errorf("error body = %v, want error %q and a message", body, code)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

func newRequestWithCookie(f *dbFixture, method, path string) *http.Request {
	request := httptest.NewRequest(method, path, nil)
	request.Host = "127.0.0.1:7780"
	request.AddCookie(f.cookie)
	return request
}

func serve(f *dbFixture, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	f.server.ServeHTTP(response, request)
	return response
}

// setEvtxCheck installs the event-log check on both pools: the server's pool
// (adding evidence through the API) and the owner pool (tests that add evidence
// directly).
func (f *dbFixture) setEvtxCheck(check func(ctx context.Context, hash string) (bool, error)) {
	f.apiDB.SetEvtxCheck(check)
	f.db.SetEvtxCheck(check)
}
