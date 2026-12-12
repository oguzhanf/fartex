package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testGatewayKey = "gateway-fixture-secret-0123456789-xy"
const validTurnJSON = `{"messages":[{"role":"user","blocks":[{"kind":"text","text":"Describe the evidence."}]}],"max_output_tokens":256}`

func makeTestServer(t *testing.T, registry *Registry, options ServerOptions) *Server {
	t.Helper()
	return makeTestServerWithKey(t, registry, testGatewayKey, options)
}

// makeTestServerWithKey builds a server with the given gateway key. Tests that
// do not look at the failed-authentication delay switch it off.
func makeTestServerWithKey(t *testing.T, registry *Registry, key string, options ServerOptions) *Server {
	t.Helper()
	keyFile := filepath.Join(t.TempDir(), "gateway.key")
	if err := os.WriteFile(keyFile, []byte(key+"\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(registry, keyFile, options)
	if err != nil {
		t.Fatal(err)
	}
	server.authDelay = 0
	return server
}

func makeRequest(method, path, body, mediaType string, keys ...string) *http.Request {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if mediaType != "" {
		request.Header.Set("Content-Type", mediaType)
	}
	for _, key := range keys {
		request.Header.Add(GatewayKeyHeader, key)
	}
	return request
}

func assertGatewayError(t *testing.T, recorder *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if recorder.Code != status || recorder.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("response = %d %s %s, want JSON status %d", recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body, status)
	}
	var body errorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != code || body.Error.Message == "" {
		t.Fatalf("error = %+v, want code %q and a message", body.Error, code)
	}
}

func successfulTestProvider() *testProvider {
	return &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
		return TurnResult{StopReason: StopEnd}, nil
	}}
}

func TestServerAuthentication(t *testing.T) {
	server := makeTestServer(t, NewRegistry(successfulTestProvider()), ServerOptions{})
	for _, route := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/status", ""},
		{http.MethodPost, "/v1/turn", validTurnJSON},
		{http.MethodPost, "/v1/probe", `{}`},
	} {
		for _, test := range []struct {
			name string
			keys []string
			ok   bool
		}{
			{"missing", nil, false},
			{"wrong", []string{"wrong-gateway-secret"}, false},
			{"right", []string{testGatewayKey}, true},
			{"duplicate", []string{testGatewayKey, testGatewayKey}, false},
		} {
			t.Run(route.path+"/"+test.name, func(t *testing.T) {
				recorder := httptest.NewRecorder()
				server.ServeHTTP(recorder, makeRequest(route.method, route.path, route.body, "application/json", test.keys...))
				if !test.ok {
					assertGatewayError(t, recorder, http.StatusUnauthorized, "unauthorized")
				} else if recorder.Code != http.StatusOK || !json.Valid(recorder.Body.Bytes()) {
					t.Errorf("response = %d %s", recorder.Code, recorder.Body)
				}
			})
		}
	}
}

func TestServerNotConfigured(t *testing.T) {
	registry := NewRegistry(nil)
	server := makeTestServer(t, registry, ServerOptions{})
	status := func(want string) {
		t.Helper()
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, makeRequest(http.MethodGet, "/v1/status", "", "", testGatewayKey))
		if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != want {
			t.Errorf("status response = %d %s, want %s", recorder.Code, recorder.Body, want)
		}
	}
	status(`{"configured":false}`)
	for _, path := range []string{"/v1/turn", "/v1/probe"} {
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, makeRequest(http.MethodPost, path, "", "", testGatewayKey))
		assertGatewayError(t, recorder, http.StatusConflict, "not_configured")
	}
	registry.Set(successfulTestProvider())
	status(`{"configured":true}`)
	registry.Set(nil)
	status(`{"configured":false}`)
}

func TestServerProviderErrors(t *testing.T) {
	const providerSecret = "provider-fixture-value"
	raw := "provider raw body " + providerSecret + " Bearer abcd.efgh " + testGatewayKey
	tests := []struct {
		err    error
		status int
		code   string
	}{
		{ErrAuth{Message: raw}, http.StatusBadGateway, "auth"},
		{&ErrRateLimited{Message: raw, RetryAfter: time.Second}, http.StatusTooManyRequests, "rate_limited"},
		{ErrUnavailable{Message: raw}, http.StatusServiceUnavailable, "unavailable"},
		{ErrTimeout{Message: raw}, http.StatusGatewayTimeout, "timeout"},
		{ErrBadRequest{Message: raw}, http.StatusBadRequest, "bad_request"},
		{ErrRefused{Message: raw}, http.StatusUnprocessableEntity, "refused"},
		{errors.New(raw), http.StatusBadGateway, "provider_error"},
	}
	for _, test := range tests {
		t.Run(test.code, func(t *testing.T) {
			wrapped := fmt.Errorf("outer error with %s: %w", testGatewayKey, test.err)
			provider := &testProvider{
				generate: func(context.Context, TurnRequest) (TurnResult, error) { return TurnResult{}, wrapped },
				probe:    func(context.Context) error { return wrapped },
			}
			server := makeTestServer(t, NewRegistry(provider), ServerOptions{
				Retry:   RetryOptions{Sleep: func(context.Context, time.Duration) error { return nil }},
				Secrets: []string{providerSecret},
			})
			for _, route := range []struct{ path, body string }{
				{"/v1/turn", validTurnJSON},
				{"/v1/probe", `{}`},
			} {
				recorder := httptest.NewRecorder()
				server.ServeHTTP(recorder, makeRequest(http.MethodPost, route.path, route.body, "application/json", testGatewayKey))
				assertGatewayError(t, recorder, test.status, test.code)
				for _, forbidden := range []string{testGatewayKey, providerSecret, "abcd.efgh", "provider raw body", "outer error"} {
					if strings.Contains(recorder.Body.String(), forbidden) {
						t.Errorf("%s disclosed %q", route.path, forbidden)
					}
				}
			}
		})
	}
}

func TestServerBodyLimit(t *testing.T) {
	server := makeTestServer(t, NewRegistry(successfulTestProvider()), ServerOptions{})
	for _, test := range []struct {
		name    string
		size    int
		unknown bool
		status  int
	}{
		{"exactly at limit", 4194304, false, http.StatusOK},
		{"known oversized length", 4194305, false, http.StatusRequestEntityTooLarge},
		{"oversized stream", 4194305, true, http.StatusRequestEntityTooLarge},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := validTurnJSON + strings.Repeat(" ", test.size-len(validTurnJSON))
			request := makeRequest(http.MethodPost, "/v1/turn", body, "application/json", testGatewayKey)
			if test.unknown {
				request.ContentLength = -1
			}
			recorder := httptest.NewRecorder()
			server.ServeHTTP(recorder, request)
			if test.status == http.StatusRequestEntityTooLarge {
				assertGatewayError(t, recorder, test.status, "body_too_large")
			} else if recorder.Code != test.status {
				t.Errorf("response = %d %s, want %d", recorder.Code, recorder.Body, test.status)
			}
		})
	}
}

func TestServerRejectsInvalidRequests(t *testing.T) {
	provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
		t.Error("invalid request reached the provider")
		return TurnResult{}, nil
	}}
	server := makeTestServer(t, NewRegistry(provider), ServerOptions{})
	for _, test := range []struct {
		name      string
		body      string
		mediaType string
		status    int
		code      string
	}{
		{"missing content type", validTurnJSON, "", http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{"non-JSON content type", validTurnJSON, "text/plain", http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{"multiple objects", validTurnJSON + " {}", "application/json", http.StatusBadRequest, "bad_request"},
		{"null body", "null", "application/json", http.StatusBadRequest, "bad_request"},
		{"unknown field", `{"max_output_tokens":1,"surprise":1}`, "application/json", http.StatusBadRequest, "bad_request"},
		{"bad role", `{"messages":[{"role":"system"}],"max_output_tokens":1}`, "application/json", http.StatusBadRequest, "bad_request"},
		{"credential in system", `{"system":"gateway\u002dfixture-secret-0123456789-xy","max_output_tokens":1}`, "application/json", http.StatusBadRequest, "bad_request"},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			server.ServeHTTP(recorder, makeRequest(http.MethodPost, "/v1/turn", test.body, test.mediaType, testGatewayKey))
			assertGatewayError(t, recorder, test.status, test.code)
		})
	}
}

func TestServerRequestTimeout(t *testing.T) {
	wait := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	provider := &testProvider{
		generate: func(ctx context.Context, _ TurnRequest) (TurnResult, error) { return TurnResult{}, wait(ctx) },
		probe:    wait,
	}
	server := makeTestServer(t, NewRegistry(provider), ServerOptions{MaxTimeout: 10 * time.Millisecond})
	for _, route := range []struct{ path, body string }{
		{"/v1/turn", validTurnJSON},
		{"/v1/probe", ""},
	} {
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, makeRequest(http.MethodPost, route.path, route.body, "application/json", testGatewayKey))
		assertGatewayError(t, recorder, http.StatusGatewayTimeout, "timeout")
	}
}

func TestServerSignsProviderStateAndKeepsTheRest(t *testing.T) {
	// The old version of this test sent state back unsigned, with an assistant
	// message first. Both are refused now. The byte-exact round trip is covered
	// by TestProviderStateIsSignedAndRoundTrips.
	const state = `{ "cursor": "\u003Cnext>", "n": 9007199254740993, "extra": [ true, null ] }`
	provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
		return TurnResult{
			Blocks:            []Block{{Kind: BlockProviderState, State: json.RawMessage(state)}, toolUse("call-1", "look")},
			StopReason:        StopToolUse,
			Usage:             Usage{InputTokens: 100, OutputTokens: 20},
			ProviderRequestID: "request-1",
		}, nil
	}}
	server := makeTestServer(t, NewRegistry(provider), ServerOptions{})
	request := `{"run_id":"run-1","max_output_tokens":256,"tools":[{"name":"look","description":"d","schema":{"type":"object"}}],"messages":[{"role":"user","blocks":[{"kind":"text","text":"go"}]}]}`
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, makeRequest(http.MethodPost, "/v1/turn", request, "application/json; charset=utf-8", testGatewayKey))
	var result TurnResult
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || recorder.Code != http.StatusOK || len(result.Blocks) != 2 {
		t.Fatalf("response = %d %s, decode error = %v", recorder.Code, recorder.Body, err)
	}
	if result.Blocks[0].Kind != BlockProviderState || bytes.Contains(result.Blocks[0].State, []byte("cursor")) || !json.Valid(result.Blocks[0].State) ||
		result.StopReason != StopToolUse || result.Usage != (Usage{InputTokens: 100, OutputTokens: 20}) || result.ProviderRequestID != "request-1" {
		t.Errorf("unexpected turn response: %s", recorder.Body)
	}
}

func TestServerRejectsCredentialInProviderState(t *testing.T) {
	provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
		return TurnResult{
			Blocks:     []Block{{Kind: BlockProviderState, State: json.RawMessage(`{"hidden":"gateway\u002dfixture-secret-0123456789-xy"}`)}},
			StopReason: StopEnd,
		}, nil
	}}
	server := makeTestServer(t, NewRegistry(provider), ServerOptions{})
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, makeRequest(http.MethodPost, "/v1/turn", validTurnJSON, "application/json", testGatewayKey))
	assertGatewayError(t, recorder, http.StatusBadGateway, "provider_error")
	if strings.Contains(recorder.Body.String(), "hidden") {
		t.Error("response leaked opaque state")
	}
}

func TestReadKeyFile(t *testing.T) {
	const longKey = "0123456789abcdef0123456789abcdef"
	dir := t.TempDir()
	written := 0
	write := func(content string) string {
		written++
		path := filepath.Join(dir, fmt.Sprintf("key-%d", written))
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, test := range []struct {
		name string
		path string
		want string
		ok   bool
	}{
		{"plain", write(longKey), longKey, true},
		{"trailing newline", write(longKey + "d\n"), longKey + "d", true},
		{"trailing CRLF", write(longKey + "e\r\n"), longKey + "e", true},
		{"too short", write("abc"), "", false},
		{"empty", write(""), "", false},
		{"only whitespace", write(" \n\t\n"), "", false},
		{"two lines", write(longKey + "\n" + longKey + "\n"), "", false},
		{"NUL byte", write(longKey[:20] + "\x00" + longKey[:20]), "", false},
		{"missing file", filepath.Join(dir, "absent"), "", false},
		{"no path", "", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			key, err := ReadKeyFile(test.path)
			if (err == nil) != test.ok || key != test.want {
				t.Fatalf("ReadKeyFile() = %q, %v", key, err)
			}
			if err != nil && strings.Contains(err.Error(), dir) {
				t.Errorf("error discloses the path: %v", err)
			}
			if _, err := NewServer(nil, test.path, ServerOptions{}); (err == nil) != test.ok {
				t.Errorf("NewServer() error = %v, want ok = %v", err, test.ok)
			}
		})
	}
}

func TestServerAuthenticationIsExact(t *testing.T) {
	server := makeTestServer(t, NewRegistry(nil), ServerOptions{})
	for _, key := range []string{"", testGatewayKey[:len(testGatewayKey)-1], testGatewayKey + "x", testGatewayKey + "\n", strings.ToUpper(testGatewayKey), "\r\n"} {
		recorder := httptest.NewRecorder()
		request := makeRequest(http.MethodGet, "/v1/status", "", "", "x")
		request.Header["X-Fartex-Gateway-Key"] = []string{key}
		server.ServeHTTP(recorder, request)
		assertGatewayError(t, recorder, http.StatusUnauthorized, "unauthorized")
	}
	// The unauthenticated answer must not depend on the route or the body.
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, makeRequest(http.MethodPost, "/nope", "garbage", "", "wrong"))
	assertGatewayError(t, recorder, http.StatusUnauthorized, "unauthorized")
}

func TestServerRoutesAndMethods(t *testing.T) {
	server := makeTestServer(t, NewRegistry(successfulTestProvider()), ServerOptions{})
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, makeRequest(http.MethodGet, "/v1/other", "", "", testGatewayKey))
	assertGatewayError(t, recorder, http.StatusNotFound, "not_found")
	for path, allowed := range map[string]string{"/v1/turn": http.MethodPost, "/v1/probe": http.MethodPost, "/v1/status": http.MethodGet} {
		wrong := http.MethodGet
		if allowed == http.MethodGet {
			wrong = http.MethodPost
		}
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, makeRequest(wrong, path, "", "", testGatewayKey))
		assertGatewayError(t, recorder, http.StatusMethodNotAllowed, "method_not_allowed")
		if recorder.Header().Get("Allow") != allowed {
			t.Errorf("%s Allow = %q", path, recorder.Header().Get("Allow"))
		}
	}
}

func TestServerBodyLimitPrecedesDecoding(t *testing.T) {
	// A body past the limit that is not even JSON must still be answered with
	// 413, which shows the size check runs before any decoding or media check.
	server := makeTestServer(t, NewRegistry(successfulTestProvider()), ServerOptions{})
	request := makeRequest(http.MethodPost, "/v1/turn", strings.Repeat("x", 4194305), "", testGatewayKey)
	request.ContentLength = -1
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, request)
	assertGatewayError(t, recorder, http.StatusRequestEntityTooLarge, "body_too_large")
}

func TestServerRetriesAtMostThreeTimes(t *testing.T) {
	for _, test := range []struct {
		err   error
		calls int
	}{
		{ErrRateLimited{RetryAfter: time.Second}, 3},
		{ErrRateLimited{RetryAfter: time.Hour}, 1}, // does not fit in the 10 minute deadline: returned at once
		{ErrUnavailable{}, 3},
		{ErrTimeout{}, 1}, // a timeout may be billed output: not retried
		{ErrAuth{}, 1},
		{ErrBadRequest{}, 1},
		{ErrRefused{}, 1},
		{errors.New("other"), 1},
	} {
		t.Run(fmt.Sprintf("%T", test.err), func(t *testing.T) {
			calls := 0
			var delays []time.Duration
			provider := &testProvider{
				generate: func(context.Context, TurnRequest) (TurnResult, error) { calls++; return TurnResult{}, test.err },
				probe:    func(context.Context) error { calls++; return test.err },
			}
			server := makeTestServer(t, NewRegistry(provider), ServerOptions{Retry: RetryOptions{
				Sleep: func(_ context.Context, d time.Duration) error { delays = append(delays, d); return nil },
			}})
			for _, route := range []struct{ path, body string }{{"/v1/turn", validTurnJSON}, {"/v1/probe", "{}"}} {
				calls, delays = 0, nil
				server.ServeHTTP(httptest.NewRecorder(), makeRequest(http.MethodPost, route.path, route.body, "application/json", testGatewayKey))
				if calls != test.calls {
					t.Errorf("%s made %d attempts, want %d", route.path, calls, test.calls)
				}
				for _, d := range delays {
					if d > time.Minute {
						t.Errorf("%s slept %v, longer than the provider asked", route.path, d)
					}
				}
			}
		})
	}
}

func TestServerRejectsUnusableProviderResults(t *testing.T) {
	good := Block{Kind: BlockText, Text: "ok"}
	for name, result := range map[string]TurnResult{
		"bad stop reason":     {Blocks: []Block{good}, StopReason: "weird"},
		"missing stop reason": {Blocks: []Block{good}},
		"negative usage":      {Blocks: []Block{good}, StopReason: StopEnd, Usage: Usage{InputTokens: -1}},
		"bad block kind":      {Blocks: []Block{{Kind: "image"}}, StopReason: StopEnd},
		"tool result block":   {Blocks: []Block{{Kind: BlockToolResult, ToolUseID: "c"}}, StopReason: StopEnd},
		"tool call no args":   {Blocks: []Block{{Kind: BlockToolUse, ID: "c", Name: "look"}}, StopReason: StopToolUse},
		"invalid state JSON":  {Blocks: []Block{{Kind: BlockProviderState, State: json.RawMessage(`{`)}}, StopReason: StopEnd},
		"key in tool args":    {Blocks: []Block{{Kind: BlockToolUse, ID: "c", Name: "look", Arguments: json.RawMessage(`{"k":"` + testGatewayKey + `"}`)}}, StopReason: StopToolUse},
	} {
		t.Run(name, func(t *testing.T) {
			provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) { return result, nil }}
			server := makeTestServer(t, NewRegistry(provider), ServerOptions{})
			recorder := httptest.NewRecorder()
			server.ServeHTTP(recorder, makeRequest(http.MethodPost, "/v1/turn", toolTurnJSON, "application/json", testGatewayKey))
			assertGatewayError(t, recorder, http.StatusBadGateway, "provider_error")
		})
	}
}

func TestServerRedactsProviderText(t *testing.T) {
	provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
		return TurnResult{
			Blocks:            []Block{{Kind: BlockText, Text: "key " + testGatewayKey + " and Bearer abc.def"}},
			StopReason:        StopEnd,
			ProviderRequestID: "id-" + testGatewayKey,
		}, nil
	}}
	server := makeTestServer(t, NewRegistry(provider), ServerOptions{})
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, makeRequest(http.MethodPost, "/v1/turn", validTurnJSON, "application/json", testGatewayKey))
	// Only the exact configured secrets are removed from model text. Text that
	// is merely shaped like a credential is evidence and passes through.
	var result TurnResult
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || recorder.Code != http.StatusOK {
		t.Fatalf("response = %d %s", recorder.Code, recorder.Body)
	}
	if result.Blocks[0].Text != "key [redacted] and Bearer abc.def" || strings.Contains(result.ProviderRequestID, testGatewayKey) {
		t.Errorf("unexpected redaction: %+v", result)
	}
}
