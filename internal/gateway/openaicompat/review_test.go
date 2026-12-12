package openaicompat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

func attempts(t *testing.T, p *Provider, server *fixture) (error, int) {
	t.Helper()
	retry := gateway.RetryProvider(p, gateway.RetryOptions{Sleep: func(context.Context, time.Duration) error { return nil }})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, err := retry.GenerateTurn(ctx, simpleRequest())
	return err, len(server.all())
}

// Review item 2: once the answer has begun to arrive, a failure is not retried.
func TestBodyCutAfterTheHeadersIsNotRetried(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "100000") // promise more than we send
		w.WriteHeader(200)
		fmt.Fprint(w, `{"id":"c1","choices":[{"message":{"role":"assistant","content":"half`)
	})
	err, upstream := attempts(t, newProvider(t, server.URL), server)
	if !errors.Is(err, gateway.ErrUnavailable{}) || upstream != 1 {
		t.Errorf("error = %v after %d requests, want ErrUnavailable after one request", err, upstream)
	}
}

func TestFailureBeforeAnyAnswerIsStillRetried(t *testing.T) {
	for _, status := range []int{429, 500, 503} {
		server := serve(t, func(n int, w http.ResponseWriter, _ *http.Request) {
			if n == 0 {
				w.WriteHeader(status)
				return
			}
			reply(w, completion(`"stop"`, textMessage("ok"), ""))
		})
		if err, upstream := attempts(t, newProvider(t, server.URL), server); err != nil || upstream != 2 {
			t.Errorf("status %d: error = %v after %d requests, want success on the second", status, err, upstream)
		}
	}
}

func TestUnusableAnswerReportsUsageAndIsNotRetried(t *testing.T) {
	// The server answered 200 with usage, but the answer cannot be used: it was billed.
	for name, body := range map[string]string{
		"unknown finish reason": completion(`"weird"`, textMessage("x"), `{"prompt_tokens":50,"completion_tokens":6}`),
		"no tool call":          completion(`"tool_calls"`, textMessage("x"), `{"prompt_tokens":50,"completion_tokens":6}`),
		"bad arguments":         completion(`"tool_calls"`, toolMessage(call("c1", "lookup_entity", "not json")), `{"prompt_tokens":50,"completion_tokens":6}`),
	} {
		t.Run(name, func(t *testing.T) {
			server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { reply(w, body) })
			err, upstream := attempts(t, newProvider(t, server.URL), server)
			if !errors.Is(err, gateway.ErrBadResponse{}) || upstream != 1 {
				t.Fatalf("error = %v after %d requests", err, upstream)
			}
			if usage, ok := gateway.UsageOf(err); !ok || usage != (gateway.Usage{InputTokens: 50, OutputTokens: 6}) {
				t.Errorf("UsageOf = %+v, %v, want the 50 and 6 the server reported", usage, ok)
			}
		})
	}
}

// Review item 4: the provider request id is bounded and clean, from the header
// and from the body.
func TestRequestIDIsBoundedAndClean(t *testing.T) {
	long := strings.Repeat("r", 400)
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Request-Id", "id\t"+long)
		reply(w, completion(`"stop"`, textMessage("ok"), ""))
	})
	result, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest())
	if err != nil || len(result.ProviderRequestID) != 256 || strings.ContainsAny(result.ProviderRequestID, "\t") {
		t.Errorf("header id = %q (%d bytes), %v", result.ProviderRequestID, len(result.ProviderRequestID), err)
	}
	server = serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		reply(w, strings.Replace(completion(`"stop"`, textMessage("ok"), ""), "chatcmpl-abc123", long+`\u0000\u001b[2J`, 1))
	})
	result, err = newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest())
	if err != nil || len(result.ProviderRequestID) > 256 || strings.ContainsAny(result.ProviderRequestID, "\x00\x1b") {
		t.Errorf("body id = %q (%d bytes), %v", result.ProviderRequestID, len(result.ProviderRequestID), err)
	}
}

// Review item 8.
func TestIdentity(t *testing.T) {
	a := newProvider(t, "https://llm.example.com")
	b := newProvider(t, "https://llm.example.com", func(c *Config) { c.Model = "other-model" })
	c := newProvider(t, "https://llm.example.com", func(c *Config) { c.MaxTokensField = "max_completion_tokens" })
	d := newProvider(t, "https://elsewhere.example.com")
	ia, ok := gateway.IdentityOf(a)
	if !ok || ia.Family != "openai_compatible" || ia.Model != "test-model-7b" || ia.BaseURL != "https://llm.example.com/v1" || len(ia.Fingerprint) != 64 {
		t.Fatalf("identity = %+v, %v", ia, ok)
	}
	for name, other := range map[string]*Provider{"model": b, "tokens field": c, "address": d} {
		if io, _ := gateway.IdentityOf(other); io.Fingerprint == ia.Fingerprint {
			t.Errorf("a different %s gave the same fingerprint", name)
		}
	}
	if strings.Contains(fmt.Sprintf("%+v", ia), testKey) {
		t.Error("the identity holds the credential")
	}
	// A keyless server has an identity too.
	keyless, err := New(Config{BaseURL: "http://127.0.0.1:9/v1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if id, ok := gateway.IdentityOf(keyless); !ok || id.Fingerprint == "" {
		t.Errorf("keyless identity = %+v, %v", id, ok)
	}
}
