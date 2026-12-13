package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// secretProvider is a test provider that holds a credential of its own.
type secretProvider struct {
	testProvider
	secrets []string
}

func (p *secretProvider) Secrets() []string { return p.secrets }

func turnWithText(text string) string {
	data, _ := json.Marshal(map[string]any{
		"messages":          []any{map[string]any{"role": "user", "blocks": []any{map[string]any{"kind": "text", "text": text}}}},
		"max_output_tokens": 64,
	})
	return string(data)
}

func postTurn(server *Server, body string, headers map[string]string) *httptest.ResponseRecorder {
	request := makeRequest(http.MethodPost, "/v1/turn", body, "application/json", testGatewayKey)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, request)
	return recorder
}

func TestProviderSecretsComeFromTheCurrentProvider(t *testing.T) {
	const first, second = "first-provider-credential", "second-provider-credential"
	answer := func(text string) func(context.Context, TurnRequest) (TurnResult, error) {
		return func(context.Context, TurnRequest) (TurnResult, error) {
			return TurnResult{Blocks: []Block{{Kind: BlockText, Text: text}}, StopReason: StopEnd}, nil
		}
	}
	one := &secretProvider{testProvider{name: "one", generate: answer("one says " + first + " and " + second)}, []string{first}}
	two := &secretProvider{testProvider{name: "two", generate: answer("two says " + first + " and " + second)}, []string{second}}
	registry := NewRegistry(one)
	server := makeTestServer(t, registry, ServerOptions{})

	text := func(recorder *httptest.ResponseRecorder) string {
		t.Helper()
		var result TurnResult
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || recorder.Code != http.StatusOK || len(result.Blocks) != 1 {
			t.Fatalf("turn response = %d %s (%v)", recorder.Code, recorder.Body, err)
		}
		return result.Blocks[0].Text
	}
	if got := text(postTurn(server, validTurnJSON, nil)); got != "one says [redacted] and "+second {
		t.Errorf("first provider answer = %q", got)
	}
	// A provider swapped in at run time brings its own secrets, and the old ones go.
	registry.Set(two)
	if got := text(postTurn(server, validTurnJSON, nil)); got != "two says "+first+" and [redacted]" {
		t.Errorf("second provider answer = %q", got)
	}

	// A request that holds the current provider's exact credential is refused.
	recorder := postTurn(server, turnWithText("please use "+second), nil)
	assertGatewayError(t, recorder, http.StatusBadRequest, "bad_request")
	if strings.Contains(recorder.Body.String(), second) {
		t.Error("the refusal repeated the credential")
	}
	// The previous provider's credential is no longer special.
	if recorder := postTurn(server, turnWithText("please use "+first), nil); recorder.Code != http.StatusOK {
		t.Errorf("request with a retired credential = %d %s", recorder.Code, recorder.Body)
	}
}

func TestProviderSecretsRedactErrors(t *testing.T) {
	const providerSecret = "provider-held-credential-9z"
	provider := &secretProvider{testProvider{
		generate: func(context.Context, TurnRequest) (TurnResult, error) {
			return TurnResult{}, errors.New("boom " + providerSecret)
		},
		probe: func(context.Context) error { return ErrBadRequest{Message: "boom " + providerSecret} },
	}, []string{providerSecret}}
	server := makeTestServer(t, NewRegistry(provider), ServerOptions{})
	for _, recorder := range []*httptest.ResponseRecorder{
		postTurn(server, validTurnJSON, nil),
		func() *httptest.ResponseRecorder {
			r := httptest.NewRecorder()
			server.ServeHTTP(r, makeRequest(http.MethodPost, "/v1/probe", "{}", "application/json", testGatewayKey))
			return r
		}(),
	} {
		if recorder.Code < 400 || strings.Contains(recorder.Body.String(), providerSecret) {
			t.Errorf("error response = %d %s", recorder.Code, recorder.Body)
		}
	}
}

func TestRequestsMayCarryCredentialShapedEvidence(t *testing.T) {
	// Evidence will contain text shaped like credentials. Only the exact
	// configured secrets are refused.
	shaped := []string{
		"sk-live-abcdefghijklmnop",
		"Authorization: Basic dXNlcjpwYXNz",
		"Bearer abc.def.ghi",
		"token=abcdefghijklmnopqrstuvwx",
		"AKIAIOSFODNN7EXAMPLE",
	}
	for _, evidence := range shaped {
		t.Run(evidence, func(t *testing.T) {
			var got []TurnRequest
			var mu sync.Mutex
			provider := &testProvider{generate: func(_ context.Context, req TurnRequest) (TurnResult, error) {
				mu.Lock()
				defer mu.Unlock()
				got = append(got, req)
				return TurnResult{Blocks: []Block{{Kind: BlockText, Text: "saw " + evidence}}, StopReason: StopEnd}, nil
			}}
			server := makeTestServer(t, NewRegistry(provider), ServerOptions{})
			quoted, _ := json.Marshal(evidence)
			// Provider state must be one the gateway signed for this run.
			inner := json.RawMessage(`{"quote":` + string(quoted) + `}`)
			sealed := server.sealProviderState("run-1", providerBinding(provider.Name(), ""), inner)
			body := `{"run_id":"run-1","system":` + string(quoted) + `,"max_output_tokens":64,` +
				`"tools":[{"name":"look","description":` + string(quoted) + `,"schema":{"type":"object","description":` + string(quoted) + `}}],` +
				`"messages":[` +
				`{"role":"user","blocks":[{"kind":"text","text":` + string(quoted) + `}]},` +
				`{"role":"assistant","blocks":[{"kind":"provider_state","state":` + string(sealed) + `},{"kind":"tool_use","id":"c1","name":"look","arguments":{"q":` + string(quoted) + `}}]},` +
				`{"role":"tool","blocks":[{"kind":"tool_result","tool_use_id":"c1","result":{"echo":` + string(quoted) + `}}]}]}`
			recorder := postTurn(server, body, nil)
			if recorder.Code != http.StatusOK || len(got) != 1 {
				t.Fatalf("response = %d %s, provider calls = %d", recorder.Code, recorder.Body, len(got))
			}
			if string(got[0].Messages[1].Blocks[0].State) != string(inner) {
				t.Errorf("the provider state did not reach the provider unchanged: %s", got[0].Messages[1].Blocks[0].State)
			}
			if got[0].System != evidence || !strings.Contains(string(got[0].Messages[2].Blocks[0].Result), evidence[:6]) {
				t.Errorf("the provider did not receive the evidence unchanged: %+v", got[0])
			}
			// Credential-shaped text in the model's answer is evidence text too.
			var result TurnResult
			if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || result.Blocks[0].Text != "saw "+evidence {
				t.Errorf("answer = %s", recorder.Body)
			}
		})
	}
}

func TestResultJSONWithExactSecretIsRefused(t *testing.T) {
	for name, block := range map[string]Block{
		"state":     {Kind: BlockProviderState, State: json.RawMessage(`{"thought":"use gateway-fixture-secret-0123456789-xy"}`)},
		"arguments": {Kind: BlockToolUse, ID: "c", Name: "look", Arguments: json.RawMessage(`{"k":"gateway-fixture-secret-0123456789-xy"}`)},
	} {
		t.Run(name, func(t *testing.T) {
			// The tool is declared and the stop reason fits, so the secret is the only defect.
			stop := StopEnd
			if block.Kind == BlockToolUse {
				stop = StopToolUse
			}
			provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
				return TurnResult{Blocks: []Block{block}, StopReason: stop}, nil
			}}
			server := makeTestServer(t, NewRegistry(provider), ServerOptions{})
			assertGatewayError(t, postTurn(server, toolTurnJSON, nil), http.StatusBadGateway, "provider_error")
		})
	}
}

func TestCallerDeadlineWithinCeiling(t *testing.T) {
	remaining := func(t *testing.T, maxTimeout time.Duration, header string, set bool) (time.Duration, *httptest.ResponseRecorder) {
		t.Helper()
		var left time.Duration
		provider := &testProvider{generate: func(ctx context.Context, _ TurnRequest) (TurnResult, error) {
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Error("the turn has no deadline")
			}
			left = time.Until(deadline)
			return TurnResult{StopReason: StopEnd}, nil
		}}
		server := makeTestServer(t, NewRegistry(provider), ServerOptions{MaxTimeout: maxTimeout})
		headers := map[string]string{}
		if set {
			headers[TimeoutHeader] = header
		}
		recorder := postTurn(server, validTurnJSON, headers)
		return left, recorder
	}
	within := func(got, want time.Duration) bool { return got > want-5*time.Second && got <= want }

	if left, rec := remaining(t, 0, "", false); rec.Code != 200 || !within(left, DefaultMaxTimeout) {
		t.Errorf("no header: deadline in %v (status %d), want the %v ceiling", left, rec.Code, DefaultMaxTimeout)
	}
	if left, rec := remaining(t, time.Hour, "120", true); rec.Code != 200 || !within(left, 2*time.Minute) {
		t.Errorf("header 120: deadline in %v (status %d), want 2m", left, rec.Code)
	}
	if left, rec := remaining(t, time.Hour, "99999999999", true); rec.Code != 200 || !within(left, time.Hour) {
		t.Errorf("huge header: deadline in %v (status %d), want the 1h ceiling", left, rec.Code)
	}
	for _, bad := range []string{"0", "-5", "abc", "1.5", "", "1e3", " "} {
		if _, rec := remaining(t, time.Hour, bad, true); rec.Code != http.StatusBadRequest {
			t.Errorf("header %q gave status %d, want 400", bad, rec.Code)
		}
	}
	// Two header values are refused.
	server := makeTestServer(t, NewRegistry(successfulTestProvider()), ServerOptions{})
	request := makeRequest(http.MethodPost, "/v1/turn", validTurnJSON, "application/json", testGatewayKey)
	request.Header.Add(TimeoutHeader, "5")
	request.Header.Add(TimeoutHeader, "6")
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, request)
	assertGatewayError(t, recorder, http.StatusBadRequest, "bad_request")
}

func TestCallerDeadlineCoversAllRetries(t *testing.T) {
	// A provider that is always unavailable: with a 1 second budget and real
	// backoff the answer is a timeout inside about a second, not three tries.
	calls := 0
	provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
		calls++
		return TurnResult{}, ErrUnavailable{}
	}}
	server := makeTestServer(t, NewRegistry(provider), ServerOptions{})
	started := time.Now()
	recorder := postTurn(server, validTurnJSON, map[string]string{TimeoutHeader: "1"})
	if time.Since(started) > 3*time.Second {
		t.Errorf("the turn took %v with a 1 second deadline", time.Since(started))
	}
	if recorder.Code != http.StatusGatewayTimeout && recorder.Code != http.StatusServiceUnavailable {
		t.Errorf("response = %d %s", recorder.Code, recorder.Body)
	}
}

func TestRateLimitBodyHasRetryAfterSeconds(t *testing.T) {
	for _, test := range []struct {
		name       string
		err        error
		wantSecond int
	}{
		{"value", ErrRateLimited{RetryAfter: 90 * time.Second}, 90},
		{"pointer wrapped", fmt.Errorf("wrap: %w", &ErrRateLimited{RetryAfter: 1500 * time.Millisecond}), 2},
		{"unknown", ErrRateLimited{}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			provider := &testProvider{
				generate: func(context.Context, TurnRequest) (TurnResult, error) { return TurnResult{}, test.err },
				probe:    func(context.Context) error { return test.err },
			}
			// Sleep never runs: the budget is too short to retry.
			server := makeTestServer(t, NewRegistry(provider), ServerOptions{
				Retry: RetryOptions{Sleep: func(context.Context, time.Duration) error { return nil }},
			})
			recorder := postTurn(server, validTurnJSON, map[string]string{TimeoutHeader: "1"})
			assertGatewayError(t, recorder, http.StatusTooManyRequests, "rate_limited")
			var body struct {
				Error struct {
					RetryAfterSeconds *int `json:"retry_after_seconds"`
				} `json:"error"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.Error.RetryAfterSeconds == nil || *body.Error.RetryAfterSeconds != test.wantSecond {
				t.Errorf("body = %s, want retry_after_seconds %d", recorder.Body, test.wantSecond)
			}
			if got := recorder.Header().Get("Retry-After"); got != fmt.Sprint(test.wantSecond) {
				t.Errorf("Retry-After = %q, want %d", got, test.wantSecond)
			}
		})
	}
}

func TestRateLimitThatCannotBeRetriedIsNotATimeout(t *testing.T) {
	deadline := time.Now().Add(5 * time.Second)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	clock := fakeRetryClock{now: deadline.Add(-5 * time.Second)}
	calls := 0
	provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
		calls++
		return TurnResult{}, ErrRateLimited{Message: "slow down", RetryAfter: 20 * time.Second}
	}}
	_, err := RetryProvider(provider, clock.options()).GenerateTurn(ctx, TurnRequest{})
	var limited ErrRateLimited
	if !errors.As(err, &limited) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("GenerateTurn() = %v, want a rate limit error", err)
	}
	if limited.RetryAfter != 20*time.Second || limited.Message != "slow down" {
		t.Errorf("rate limit error = %+v, want the provider's wait and message", limited)
	}
	if calls != 1 || len(clock.delays) != 0 {
		t.Errorf("calls = %d, sleeps = %v: the gateway must not wait out a retry it cannot make", calls, clock.delays)
	}
}

func TestRateLimitWithoutAProviderWaitReportsTheBackoff(t *testing.T) {
	deadline := time.Now().Add(100 * time.Millisecond)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	clock := fakeRetryClock{now: deadline.Add(-100 * time.Millisecond)}
	provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
		return TurnResult{}, ErrRateLimited{}
	}}
	_, err := RetryProvider(provider, clock.options()).GenerateTurn(ctx, TurnRequest{})
	var limited ErrRateLimited
	if !errors.As(err, &limited) || limited.RetryAfter <= 0 {
		t.Fatalf("GenerateTurn() = %v (%+v), want a positive retry-after estimate", err, limited)
	}
}

func TestBadResponseError(t *testing.T) {
	err := fmt.Errorf("wrapped: %w", &ErrBadResponse{Message: "no usable content"})
	if !errors.Is(err, ErrBadResponse{}) || errors.Is(err, ErrBadRequest{}) {
		t.Fatal("ErrBadResponse did not match its own type only")
	}
	if retryable(err) {
		t.Error("a malformed provider response must not be retried")
	}
	provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) { return TurnResult{}, err }}
	server := makeTestServer(t, NewRegistry(provider), ServerOptions{})
	assertGatewayError(t, postTurn(server, validTurnJSON, nil), http.StatusBadGateway, "provider_error")
}
