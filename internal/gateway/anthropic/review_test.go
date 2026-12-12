package anthropic

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

// attempts counts the upstream requests a retried call makes.
func attempts(t *testing.T, p *Provider, server *fixture) (error, int) {
	t.Helper()
	retry := gateway.RetryProvider(p, gateway.RetryOptions{Sleep: func(context.Context, time.Duration) error { return nil }})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, err := retry.GenerateTurn(ctx, simpleRequest())
	return err, len(server.all())
}

// Review item 2: once the stream has begun, output may be billed. A retry would
// pay again, so nothing after message_start is retried, and the usage the
// provider gave is reported.
func TestFailureAfterMessageStartIsNotRetriedAndReportsUsage(t *testing.T) {
	started := messageStart("m", 321)
	for name, test := range map[string]struct {
		events []string
		want   error
	}{
		"cut inside text":      {join([]string{started}, []string{blockStart(0, `{"type":"text","text":""}`), blockDelta(0, `{"type":"text_delta","text":"half"}`)}), gateway.ErrUnavailable{}},
		"cut between blocks":   {join([]string{started}, textBlock(0, "whole block")), gateway.ErrUnavailable{}},
		"overloaded mid-way":   {[]string{started, ev("error", `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`)}, gateway.ErrUnavailable{}},
		"rate limit mid-way":   {[]string{started, ev("error", `{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`)}, gateway.ErrRateLimited{}},
		"unusable stop reason": {join([]string{started}, textBlock(0, "x"), messageEnd("pause_turn", 9)), gateway.ErrBadResponse{}},
	} {
		t.Run(name, func(t *testing.T) {
			server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, test.events...) })
			err, upstream := attempts(t, newProvider(t, server.URL), server)
			if !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %T", err, test.want)
			}
			if upstream != 1 {
				t.Errorf("%d upstream requests, want 1: a failed stream that began must not be paid for again", upstream)
			}
			if usage, ok := gateway.UsageOf(err); !ok || usage.InputTokens != 321 {
				t.Errorf("UsageOf = %+v, %v, want the 321 input tokens from message_start", usage, ok)
			}
		})
	}
}

func TestFailureBeforeMessageStartIsStillRetried(t *testing.T) {
	// No event arrived, so nothing was billed.
	server := serve(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		if n == 0 {
			sse(w)
			return
		}
		sse(w, textStream("msg_1", "ok")...)
	})
	err, upstream := attempts(t, newProvider(t, server.URL), server)
	if err != nil || upstream != 2 {
		t.Errorf("error = %v after %d requests, want success on the second", err, upstream)
	}
	// A 529 before any output is retried too.
	server = serve(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		if n == 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(529)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`)
			return
		}
		sse(w, textStream("msg_1", "ok")...)
	})
	if err, upstream := attempts(t, newProvider(t, server.URL), server); err != nil || upstream != 2 {
		t.Errorf("after a 529: error = %v after %d requests", err, upstream)
	}
}

func TestHeaderTimeoutIsNotRetried(t *testing.T) {
	release := make(chan struct{})
	server := serve(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer close(release)
	p := newProvider(t, server.URL, func(c *Config) { c.ResponseHeaderTimeout = 80 * time.Millisecond })
	err, upstream := attempts(t, p, server)
	if !errors.Is(err, gateway.ErrTimeout{}) || upstream != 1 {
		t.Errorf("error = %v after %d requests, want one request and a timeout: the request was accepted", err, upstream)
	}
}

func TestDeadlineMidStreamReportsUsage(t *testing.T) {
	release := make(chan struct{})
	server := serve(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		sse(w, messageStart("m", 77))
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := newProvider(t, server.URL).GenerateTurn(ctx, simpleRequest())
	if usage, ok := gateway.UsageOf(err); !ok || usage.InputTokens != 77 || !errors.Is(err, gateway.ErrTimeout{}) {
		t.Errorf("error = %v, usage = %+v, %v, want a timeout that carries the 77 input tokens", err, usage, ok)
	}
}

// Review item 3: duplicate tool call ids are refused, not rewritten, because the
// replay check compares the ids in the state with the ids in the message.
func TestDuplicateToolCallIDsAreRefused(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		sse(w, join([]string{messageStart("m", 40)},
			toolBlock(0, "toolu_same", "lookup_entity", `{"entity_id":"ent-1"}`),
			toolBlock(1, "toolu_same", "lookup_entity", `{"entity_id":"ent-2"}`),
			messageEnd("tool_use", 8))...)
	})
	err, upstream := attempts(t, newProvider(t, server.URL), server)
	if !errors.Is(err, gateway.ErrBadResponse{}) || upstream != 1 {
		t.Fatalf("error = %v after %d requests, want ErrBadResponse once", err, upstream)
	}
	if usage, ok := gateway.UsageOf(err); !ok || usage.InputTokens != 40 || usage.OutputTokens != 8 {
		t.Errorf("UsageOf = %+v, %v, want the billed 40 and 8", usage, ok)
	}
	// Distinct ids pass.
	server = serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		sse(w, join([]string{messageStart("m", 40)},
			toolBlock(0, "toolu_a", "lookup_entity", `{"entity_id":"ent-1"}`),
			toolBlock(1, "toolu_b", "lookup_entity", `{"entity_id":"ent-2"}`),
			messageEnd("tool_use", 8))...)
	})
	if _, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest()); err != nil {
		t.Errorf("distinct ids: %v", err)
	}
}

// The SDK keys blocks by position and checks that a block starts at the next
// index. The adapter keys its "complete" map by event index. A stream whose
// indexes do not follow the positions must be refused, never mixed up.
func TestMismatchedBlockIndexesAreRefused(t *testing.T) {
	text := func(i int) []string { return textBlock(i, "x") }
	for name, events := range map[string][]string{
		"first block at index 1":     join([]string{messageStart("m", 1)}, text(1), messageEnd("end_turn", 2)),
		"gap between blocks":         join([]string{messageStart("m", 1)}, text(0), text(2), messageEnd("end_turn", 2)),
		"index repeated":             join([]string{messageStart("m", 1)}, text(0), text(0), messageEnd("end_turn", 2)),
		"delta for an unknown index": join([]string{messageStart("m", 1)}, []string{blockStart(0, `{"type":"text","text":""}`), blockDelta(5, `{"type":"text_delta","text":"x"}`), blockStop(0)}, messageEnd("end_turn", 2)),
		"stop for an unknown index":  join([]string{messageStart("m", 1)}, []string{blockStart(0, `{"type":"text","text":""}`), blockStop(3)}, messageEnd("end_turn", 2)),
		"stop before any start":      join([]string{messageStart("m", 1), blockStop(0)}, text(0), messageEnd("end_turn", 2)),
		"negative index":             join([]string{messageStart("m", 1)}, []string{blockStart(-1, `{"type":"text","text":""}`)}, messageEnd("end_turn", 2)),
	} {
		t.Run(name, func(t *testing.T) {
			server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, events...) })
			result, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest())
			if !errors.Is(err, gateway.ErrBadResponse{}) || len(result.Blocks) != 0 {
				t.Errorf("result = %+v, error = %v, want ErrBadResponse and no blocks", result, err)
			}
		})
	}
	// Interleaved deltas for open blocks are legal and must still work.
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		sse(w, messageStart("m", 1),
			blockStart(0, `{"type":"text","text":""}`),
			blockStart(1, `{"type":"text","text":""}`),
			blockDelta(0, `{"type":"text_delta","text":"first"}`),
			blockDelta(1, `{"type":"text_delta","text":"second"}`),
			blockStop(1), blockStop(0),
			messageEnd("end_turn", 2)[0], messageEnd("end_turn", 2)[1])
	})
	result, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest())
	if err != nil || len(result.Blocks) != 2 || result.Blocks[0].Text != "first" || result.Blocks[1].Text != "second" {
		t.Errorf("interleaved blocks: %+v, %v", result, err)
	}
}

func TestEnvironmentCredentialIsNeverUsed(t *testing.T) {
	// A real-looking key in the environment must never reach any server, and the
	// OpenTelemetry settings of the SDK must not switch on content capture.
	const envKey = "sk-ant-api03-ENVIRONMENT-DECOY-0123456789abcdefghijklmnopqrstuvwxyz"
	decoy := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })
	t.Setenv("ANTHROPIC_API_KEY", envKey)
	t.Setenv("ANTHROPIC_AUTH_TOKEN", envKey)
	t.Setenv("ANTHROPIC_BASE_URL", decoy.URL)
	t.Setenv("ANTHROPIC_OPEN_TELEMETRY_TRACES_CONTENT_MODE", "content")
	t.Setenv("ANTHROPIC_OPEN_TELEMETRY_PROPAGATION", "true")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	real := serve(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/models/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"type":"model","id":"claude-opus-5-5","display_name":"x","created_at":"2026-01-01T00:00:00Z"}`)
			return
		}
		sse(w, textStream("msg_1", "ok")...)
	})
	p := newProvider(t, real.URL)
	if _, err := p.GenerateTurn(context.Background(), simpleRequest()); err != nil {
		t.Fatal(err)
	}
	if err := p.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(decoy.all()); n != 0 {
		t.Errorf("the decoy server got %d requests from the environment", n)
	}
	requests := real.all()
	if len(requests) != 2 {
		t.Fatalf("%d requests", len(requests))
	}
	for _, r := range requests {
		dump := fmt.Sprint(r.header) + string(r.body)
		if strings.Contains(dump, envKey) || strings.Contains(dump, "ENVIRONMENT-DECOY") {
			t.Errorf("the environment credential reached the server: %v", r.header)
		}
		if r.header.Get("X-Api-Key") != testKey || r.header.Get("Authorization") != "" || r.header.Get("Traceparent") != "" {
			t.Errorf("headers = %v, want only the configured credential", r.header)
		}
	}
}

// The model id is configuration. It must not add or change a path segment of
// any call the adapter makes.
func TestModelIDCannotChangeTheRequestPath(t *testing.T) {
	for _, model := range []string{"claude-opus-5-5", "a/../b", "../v1/organizations", "a/b", "..", "a?b=c", "a#b", "a%2Fb", "a b", "a\nb"} {
		t.Run(model, func(t *testing.T) {
			server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"type":"model","id":"x","display_name":"x","created_at":"2026-01-01T00:00:00Z"}`)
			})
			p, err := New(Config{CredentialFile: writeKey(t, testKey), BaseURL: server.URL, Model: model})
			if err != nil {
				return // refused at configuration: nothing can be sent
			}
			if err := p.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			for _, r := range server.all() {
				if r.path != "/v1/models/"+model && r.path != "/v1/models/claude-opus-5-5" {
					t.Errorf("model %q produced the path %q", model, r.path)
				}
				if strings.Contains(r.path, "..") || strings.Count(strings.TrimPrefix(r.path, "/v1/models"), "/") > 1 {
					t.Errorf("model %q produced the path %q, which holds extra segments", model, r.path)
				}
			}
		})
	}
}

func TestIdentityHasModelURLAndNoCredential(t *testing.T) {
	a := newProvider(t, "https://api.example.com", func(c *Config) { c.Model = "claude-sonnet-5-5" })
	b := newProvider(t, "https://api.example.com", func(c *Config) { c.Model = "claude-opus-5-5" })
	c := newProvider(t, "https://other.example.com", func(c *Config) { c.Model = "claude-sonnet-5-5" })
	ia, ok := gateway.IdentityOf(a)
	ib, _ := gateway.IdentityOf(b)
	ic, _ := gateway.IdentityOf(c)
	if !ok || ia.Model != "claude-sonnet-5-5" || ia.BaseURL != "https://api.example.com" || ia.Family != "anthropic" || len(ia.Fingerprint) != 64 {
		t.Fatalf("identity = %+v, %v", ia, ok)
	}
	if ia.Fingerprint == ib.Fingerprint || ia.Fingerprint == ic.Fingerprint {
		t.Error("a different model or address gave the same fingerprint")
	}
	if strings.Contains(fmt.Sprintf("%+v", ia), testKey) {
		t.Error("the identity holds the credential")
	}
	// The same settings with another credential file give the same fingerprint:
	// the fingerprint says which model answers, it is not a credential check.
	d := newProvider(t, "https://api.example.com", func(c *Config) { c.Model = "claude-sonnet-5-5"; c.CredentialFile = writeKey(t, testKey+"-other") })
	if id, _ := gateway.IdentityOf(d); id.Fingerprint != ia.Fingerprint {
		t.Error("the fingerprint depends on the credential")
	}
}
