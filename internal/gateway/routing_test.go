package gateway_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	g "github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/anthropic"
	"github.com/oguzhanf/fartex/internal/gateway/openaicompat"
)

type routeStore struct {
	b        g.RouteBinding
	attempts []g.RouteAttempt
	receipts []g.RouteReceipt
	consumed []string
	paused   []string
	switches int
	fault    string
}

func (s *routeStore) AllowRole(_ context.Context, role g.AgentRole, route g.Route) error {
	if s.fault == "unqualified" || role != s.b.Role || len(route.EndpointFingerprint) != 64 {
		return errors.New("denied")
	}
	return nil
}
func (s *routeStore) Resolve(context.Context, g.RunReference, string, int64) (g.RouteBinding, error) {
	b := s.b
	if len(s.attempts) > 0 && s.fault == "changed" {
		b.Page.Coverage = "partial"
	}
	return b, nil
}
func (s *routeStore) Reserve(_ context.Context, a g.RouteAttempt) (g.RoutePermit, error) {
	s.attempts = append(s.attempts, a)
	p := g.RoutePermit{ID: fmt.Sprint(len(s.attempts)), Generation: a.Binding.Run.LeaseGeneration, RouteID: a.Binding.RouteID, InputTokens: a.InputTokens, OutputTokens: a.OutputTokens, SpendMicros: a.InputTokens + a.OutputTokens, Deadline: a.Deadline}
	switch s.fault {
	case "unresolved":
		return g.RoutePermit{}, errors.New("unknown usage")
	case "generation":
		p.Generation++
	case "deadline":
		p.Deadline = p.Deadline.Add(-time.Second)
	case "amount":
		p.OutputTokens++
	case "route":
		p.RouteID = "fixture-alt"
	case "spend":
		p.SpendMicros--
	}
	return p, nil
}
func (s *routeStore) Consume(_ context.Context, id string, d [32]byte) error {
	if s.fault == "stop" || id != fmt.Sprint(len(s.attempts)) || d != s.attempts[len(s.attempts)-1].Digest {
		return errors.New("dispatch refused")
	}
	s.consumed = append(s.consumed, id)
	return nil
}
func (s *routeStore) Settle(_ context.Context, id string, r g.RouteReceipt) error {
	if s.fault == "audit" || id != fmt.Sprint(len(s.attempts)) {
		return errors.New("audit failed")
	}
	s.receipts = append(s.receipts, r)
	return nil
}
func (s *routeStore) Pause(_ context.Context, _ g.RunReference, reason string) error {
	s.paused = append(s.paused, reason)
	return nil
}
func (s *routeStore) Fallback(_ context.Context, run g.RunReference, route string) (g.RunReference, error) {
	s.switches++
	if run != s.b.Run || route != "fixture-alt" || s.fault == "deny" {
		return g.RunReference{}, errors.New("no grant")
	}
	s.b.Run.RunID = "successor"
	s.b.RouteID = route
	if s.fault == "drift" {
		s.b.Page.Read = "case_summary"
	}
	return s.b.Run, nil
}

const routeOK = `{"id":"answer","model":"fixture","choices":[{"index":0,"message":{"role":"assistant","content":"{\"ok\":true}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":17,"completion_tokens":5}}`
const routeRefusal = `{"id":"answer","model":"fixture","choices":[{"index":0,"message":{"role":"assistant","content":"PRIVATE","refusal":"PRIVATE"},"finish_reason":"stop"}],"usage":{"prompt_tokens":17,"completion_tokens":5}}`

func routeRig(t *testing.T, second bool, opts g.RouteOptions, handler http.HandlerFunc) (*g.Router, *routeStore, g.RoutedTurn) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint := server.URL + "/v1"
	p, err := openaicompat.New(openaicompat.Config{BaseURL: endpoint, Model: "fixture", Fixture: &openaicompat.FixtureProfile{
		Endpoint: endpoint, IsolatedLocal: true, Server: "s", Weights: "w", Quantization: "q", Template: "t", Parser: "p",
		Capabilities: g.RouteCapabilities{StructuredOutputs: true, RefusalSignaling: true, TokenBoundMode: "fixture", OutputTokenField: "max_tokens"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var alt g.Provider
	if second {
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		alt, err = anthropic.New(anthropic.Config{BaseURL: srv.URL, Model: "claude-haiku-5-5", Fixture: &anthropic.FixtureConfig{RouteID: "fixture-alt", Thinking: "disabled", APIVersion: "2026-10-21", MaxOutputTokens: 512, AllowedEfforts: []g.Effort{g.EffortMedium}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	b := g.RouteBinding{Run: g.RunReference{ActorID: "actor", CaseID: "case", RunID: "run", LeaseGeneration: 1}, Role: g.AgentRoleLead, Page: g.ContextPage{Revision: 1, Role: g.AgentRoleLead, Read: "list_evidence", Coverage: "complete"}, RouteID: "fixture", Deadline: time.Now().UTC().Add(time.Minute), RemainingOutput: 29}
	s := &routeStore{b: b}
	r, err := g.NewFixtureRouter(s, s, p, alt, opts)
	if err != nil {
		t.Fatal(err)
	}
	return r, s, g.RoutedTurn{Run: b.Run, Role: b.Role, Projection: b.Page, TurnID: "turn"}
}

var routeLimits = g.RouteOptions{RPM: 100, ITPM: 100000, OTPM: 10000}

func TestM5RouteAdmissionAndUsage(t *testing.T) {
	for _, fault := range []string{"", "generation", "amount", "spend", "route", "deadline", "changed", "unresolved", "stop", "unqualified", "case", "actor", "run", "role", "forged", "short", "budget", "audit", "rpm", "itpm", "otpm"} {
		t.Run("binding-"+fault, func(t *testing.T) {
			var bodies [][]byte
			limits := routeLimits
			switch fault {
			case "rpm":
				limits.RPM = 1
			case "itpm":
				limits.ITPM = 1
			case "otpm":
				limits.OTPM = 28
			}
			r, s, in := routeRig(t, false, limits, func(w http.ResponseWriter, req *http.Request) {
				body, _ := io.ReadAll(req.Body)
				bodies = append(bodies, body)
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, strings.Replace(routeOK, ":true", ": true", 1))
			})
			s.fault = fault
			switch fault {
			case "case":
				in.Run.CaseID = "other"
			case "actor":
				in.Run.ActorID = "other"
			case "run":
				in.Run.RunID = "other"
			case "role":
				in.Role = g.AgentRoleAnalysis
			case "forged":
				in.Projection.Coverage = "partial"
			case "short":
				s.b.Deadline = time.Now().Add(time.Millisecond)
			case "budget":
				s.b.RemainingOutput = 0
			}
			out, err := r.GenerateTurn(t.Context(), in)
			if fault == "audit" {
				if err == nil || len(bodies) != 1 || len(out.StructuredOutput) > 0 {
					t.Fatal("failed settlement published output")
				}
				return
			}
			if fault != "" && fault != "rpm" {
				if err == nil || len(bodies) != 0 {
					t.Fatalf("unauthorized dispatch: %v, %d", err, len(bodies))
				}
				return
			}
			if err != nil || len(bodies) != 1 || len(s.attempts) != 1 || len(s.receipts) != 1 || !reflect.DeepEqual(s.consumed, []string{"1"}) || string(out.StructuredOutput) != `{"ok":true}` {
				t.Fatalf("admission: %v %+v", err, s)
			}
			a := s.attempts[0]
			var wire struct {
				Max int `json:"max_tokens"`
			}
			if json.Unmarshal(bodies[0], &wire) != nil || wire.Max != 29 || a.OutputTokens != 29 || a.InputTokens < int64(len(bodies[0])) || a.Digest != sha256.Sum256(bodies[0]) || a.Attempt != 1 || a.Operation != "generate" || a.TurnID != in.TurnID || s.receipts[0].InputTokens != 17 || s.receipts[0].OutputTokens != 5 {
				t.Fatal("bound or charged wrong request")
			}
			if fault == "rpm" {
				in.TurnID = "next"
				if _, err := r.GenerateTurn(t.Context(), in); err == nil || len(bodies) != 1 {
					t.Fatal("rate ceiling bypassed")
				}
			}
		})
	}
}

func TestM5RouteDegradedAndFallback(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status, hits int
		reason       string
		second       bool
		switches     int
	}{
		{"retry", 429, 2, "", false, 0}, {"late", 429, 1, "throttled", true, 0}, {"timeout", 408, 1, "timeout", true, 0},
		{"overload", 529, 2, "unavailable", false, 0}, {"outage", 503, 4, "unavailable", true, 1},
		{"auth", 401, 1, "authentication", true, 0}, {"unsupported", 400, 1, "unsupported", true, 0}, {"malformed", 200, 1, "malformed", true, 0},
		{"refusal", 200, 1, "refusal", false, 0}, {"deny", 200, 1, "refusal", true, 1}, {"alternate", 200, 3, "unavailable", true, 1},
		{"negative", 200, 1, "malformed", true, 0},
		{"filtered", 200, 1, "policy", true, 0},
		{"drift", 200, 1, "policy", true, 1},
		{"inflight", 200, 1, "cancelled", true, 0},
		{"cancel", 200, 0, "cancelled", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var times []time.Time
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r, s, in := routeRig(t, tc.second, routeLimits, func(w http.ResponseWriter, req *http.Request) {
				times = append(times, time.Now())
				if tc.name == "inflight" {
					cancel()
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if req.URL.Path == "/v1/messages" {
					w.WriteHeader(503)
					return
				}
				if tc.name == "retry" && len(times) == 2 {
					io.WriteString(w, routeOK)
					return
				}
				if tc.name == "retry" {
					w.Header().Set("Retry-After", "1")
				}
				if tc.name == "late" {
					w.Header().Set("Retry-After", "120")
				}
				w.WriteHeader(tc.status)
				if tc.name == "negative" {
					io.WriteString(w, strings.Replace(routeOK, ":true", ":false", 1))
				} else if tc.name == "filtered" {
					io.WriteString(w, strings.Replace(routeOK, "stop", "content_filter", 1))
				} else if tc.status == 200 && tc.name != "malformed" {
					io.WriteString(w, routeRefusal)
				} else {
					io.WriteString(w, "PRIVATE")
				}
			})
			s.fault = tc.name
			if tc.name == "cancel" {
				cancel()
			}
			out, err := r.GenerateTurn(ctx, in)
			if tc.reason == "" {
				if err != nil || len(times) != 2 || times[1].Sub(times[0]) < time.Second || len(s.paused) != 0 {
					t.Fatalf("Retry-After violated: %v %v", err, times)
				}
			} else {
				var failure g.RouteFailure
				if !errors.As(err, &failure) || failure.Reason != tc.reason || strings.Contains(err.Error(), "PRIVATE") || len(out.Blocks) != 0 || len(out.StructuredOutput) != 0 {
					t.Fatalf("unsafe terminal result: %v %+v", err, out)
				}
				if tc.name != "cancel" && !reflect.DeepEqual(s.paused, []string{tc.reason}) {
					t.Fatalf("handoffs %v", s.paused)
				}
			}
			if s.switches != tc.switches || len(times) != tc.hits || len(s.receipts) != tc.hits || len(s.consumed) != tc.hits {
				t.Fatalf("unexpected attempts: %+v %v", s, times)
			}
			for i, id := range s.consumed {
				if id != fmt.Sprint(i+1) {
					t.Fatal("reused permit")
				}
			}
			if (tc.name == "timeout" || tc.name == "inflight") && s.receipts[0].Disposition != "unknown" {
				t.Fatal("ambiguous charge released")
			}
		})
	}
}

func TestM5RouteScopedSecrets(t *testing.T) {
	const blocked = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	hits := 0
	router, ledger, in := routeRig(t, false, routeLimits, func(w http.ResponseWriter, req *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, routeOK)
	})
	in.Projection.Facts = []g.ContextFact{{Kind: "evidence", ID: blocked}}
	ledger.b.Page = in.Projection
	for _, source := range []string{"gateway", "options", "clean"} {
		t.Run(source, func(t *testing.T) {
			opts := g.ServerOptions{FixtureRouter: router, FixtureRun: in.Run, FixtureRole: in.Role}
			key := strings.Repeat("z", 32)
			if source == "gateway" {
				key = blocked
			} else if source == "options" {
				opts.Secrets = []string{blocked}
			}
			path := filepath.Join(t.TempDir(), "fixture")
			if err := os.WriteFile(path, []byte(key), 0600); err != nil {
				t.Fatal(err)
			}
			server, err := g.NewServer(nil, path, opts)
			if err != nil {
				t.Fatal(err)
			}
			payload, _ := json.Marshal(g.ScopedFixtureRequest{Binding: g.FixtureBinding(in.Run, in.Role), Turn: in})
			req := httptest.NewRequest(http.MethodPost, "/v1/turn/scoped", strings.NewReader(string(payload)))
			req.Header.Set(g.GatewayKeyHeader, key)
			req.Header.Set("Content-Type", "application/json")
			reply := httptest.NewRecorder()
			server.ServeHTTP(reply, req)
			if source == "clean" {
				if reply.Code != 200 || hits != 1 || len(reply.Header().Get(g.ModelFingerprintHeader)) != 64 {
					t.Fatal("scoped secrets leaked into another server or lost model attribution")
				}
			} else if reply.Code != 502 || hits != 0 || len(ledger.attempts) != 0 {
				t.Fatal("scoped gateway sent an exact secret")
			}
		})
	}
}
