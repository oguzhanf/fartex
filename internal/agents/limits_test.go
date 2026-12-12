package agents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/agents"
	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/fake"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// endless is a model that never stops asking for tools.
func endless(in, out int) fake.ScriptFunc {
	return func(n int, _ gateway.TurnRequest) (gateway.TurnResult, error) {
		return turn(in, out, call("loop", "list_findings", map[string]any{"limit": 1})), nil
	}
}

func TestTheTurnLimitStopsAModelThatNeverStops(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	r.router.UniqueCallIDs = true
	r.router.AddFunc("endless", endless(10, 5))
	run, outcome := r.investigate(w.A, "endless")
	if outcome.Status != "stopped" || outcome.Reason != "turn_limit" || !strings.Contains(outcome.Message, "40 turns") {
		t.Fatalf("outcome = %+v", outcome)
	}
	if run.Turns != 40 || len(r.router.Requests()) != 40 {
		t.Errorf("turns = %d, requests = %d, want 40 and 40", run.Turns, len(r.router.Requests()))
	}
	// The conversation of the last request is valid: the same call id came back every turn.
	if err := r.router.Requests()[39].Validate(); err != nil {
		t.Errorf("the last request is not valid: %v", err)
	}
}

func TestTheInputTokenLimitStopsTheRun(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	r.router.UniqueCallIDs = true
	r.router.AddFunc("big", endless(250_000, 5))
	run, outcome := r.investigate(w.A, "big")
	if outcome.Status != "stopped" || outcome.Reason != "input_token_limit" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if run.Turns != 2 || run.TokensIn != 500_000 || len(r.router.Requests()) != 2 {
		t.Errorf("turns = %d, tokens in = %d, requests = %d", run.Turns, run.TokensIn, len(r.router.Requests()))
	}
}

func TestTheOutputTokenLimitStopsTheRunAndShrinksTheLastRequest(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	r.router.UniqueCallIDs = true
	r.router.AddFunc("talky", endless(10, 19_000))
	run, outcome := r.investigate(w.A, "talky")
	if outcome.Status != "stopped" || outcome.Reason != "output_token_limit" {
		t.Fatalf("outcome = %+v", outcome)
	}
	reqs := r.router.Requests()
	if run.Turns != 3 || run.TokensOut != 57_000 || len(reqs) != 3 {
		t.Errorf("turns = %d, tokens out = %d, requests = %d", run.Turns, run.TokensOut, len(reqs))
	}
	// The model is never allowed to ask for more than the run has left.
	if reqs[0].MaxOutputTokens != agents.MaxTurnOutputTokens || reqs[1].MaxOutputTokens != agents.MaxTurnOutputTokens || reqs[2].MaxOutputTokens != 2000 {
		t.Errorf("max output per request = %d, %d, %d", reqs[0].MaxOutputTokens, reqs[1].MaxOutputTokens, reqs[2].MaxOutputTokens)
	}
}

func TestTheTimeLimitStopsTheRun(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	var offset atomic.Int64
	r.runner.Now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	r.router.AddFunc("slow", func(n int, _ gateway.TurnRequest) (gateway.TurnResult, error) {
		if n == 2 {
			offset.Store(int64(21 * time.Minute)) // the third answer arrives after the deadline
		}
		return turn(10, 5, call("c"+i64(int64(n)), "case_summary", nil)), nil
	})
	run, outcome := r.investigate(w.A, "slow")
	if outcome.Status != "stopped" || outcome.Reason != "time_limit" || !strings.Contains(outcome.Message, "20 minutes") {
		t.Fatalf("outcome = %+v", outcome)
	}
	if run.Turns != 3 {
		t.Errorf("turns = %d, want 3", run.Turns)
	}
}

func TestTheTimeLimitCutsATurnThatIsWaiting(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	r.runner.Limits = agents.DefaultLimits()
	r.runner.Limits.Duration = 700 * time.Millisecond
	mustDo(t, r.router.AddScript("hang", strings.NewReader(`[{"sleep_ms": 60000}]`)))
	started := time.Now()
	run, outcome := r.investigate(w.A, "hang")
	if outcome.Status != "stopped" || outcome.Reason != "time_limit" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if time.Since(started) > 15*time.Second || run.Turns != 0 {
		t.Errorf("the run took %s and has %d turns", time.Since(started), run.Turns)
	}
}

func TestTooManyToolCallsInOneTurnRunOnlyTheFirstEight(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	var calls []gateway.Block
	for i := 0; i < 12; i++ {
		calls = append(calls, call("k"+i64(int64(i)), "case_summary", nil))
	}
	r.router.AddFunc("many", scripted(turn(10, 5, calls...)))
	run, outcome := r.investigate(w.A, "many")
	if outcome.Status != "done" {
		t.Fatalf("outcome = %+v", outcome)
	}
	results := toolResults(r.router.Requests()[1])
	ok, refused := 0, 0
	for i := 0; i < 12; i++ {
		env := results["k"+i64(int64(i))]
		switch {
		case env["ok"] == true:
			ok++
		case i >= 8 && strings.Contains(env["error"].(string), "Too many tool calls"):
			refused++
		}
	}
	if ok != 8 || refused != 4 {
		t.Errorf("%d calls ran and %d were refused, want 8 and 4", ok, refused)
	}
	if kinds := stepKinds(t, w, run.ID); kinds["tool_call"] != 8 || kinds["tool_result"] != 12 {
		t.Errorf("step kinds = %v", kinds)
	}
}

func TestATooLargeToolResultIsCutToTheBound(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	r.runner.Limits = agents.DefaultLimits()
	r.runner.Limits.ToolResultBytes = 1500
	r.router.AddFunc("sizes", scripted(turn(10, 5,
		call("s1", "list_findings", map[string]any{"limit": 100}),
		call("s2", "get_finding", map[string]any{"id": w.A.Finding}),
		call("s3", "list_occurrences", map[string]any{"finding_id": w.A.Finding}),
		call("s4", "timeline", nil))))
	_, outcome := r.investigate(w.A, "sizes")
	if outcome.Status != "done" {
		t.Fatalf("outcome = %+v", outcome)
	}
	for _, m := range r.router.Requests()[1].Messages {
		if m.Role != gateway.RoleTool {
			continue
		}
		for _, b := range m.Blocks {
			if len(b.Result) > 1500 || !json.Valid(b.Result) {
				t.Errorf("result %s is %d bytes (valid JSON: %v)", b.ToolUseID, len(b.Result), json.Valid(b.Result))
			}
		}
	}
}

func TestOldToolResultsAreTakenOutWhenTheContextGrows(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	r.runner.Limits = agents.DefaultLimits()
	r.runner.Limits.ContextBytes = 5000
	r.router.UniqueCallIDs = true
	r.router.AddFunc("grow", func(n int, _ gateway.TurnRequest) (gateway.TurnResult, error) {
		if n >= 6 {
			return turn(10, 5, say("Done.")), nil
		}
		return turn(10, 5, call("g", "get_finding", map[string]any{"id": w.A.Finding})), nil
	})
	_, outcome := r.investigate(w.A, "grow")
	if outcome.Status != "done" {
		t.Fatalf("outcome = %+v", outcome)
	}
	reqs := r.router.Requests()
	var buf bytes.Buffer // the bytes that are sent: the gateway client does not escape < and >
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(reqs[len(reqs)-1].Messages)
	data := bytes.TrimRight(buf.Bytes(), "\n")
	if len(data) > 5000 || !strings.Contains(string(data), `"elided":true`) {
		t.Errorf("the last request holds %d bytes and no elided mark: %v", len(data), strings.Contains(string(data), "elided"))
	}
	if err := reqs[len(reqs)-1].Validate(); err != nil {
		t.Errorf("the compacted request is not valid: %v", err)
	}
}

func TestAContextThatCannotFitStopsTheRunBeforeAnyRequest(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	r.runner.Limits = agents.DefaultLimits()
	r.runner.Limits.ContextBytes = 200
	r.router.AddFunc("never", scripted())
	_, outcome := r.investigate(w.A, "never")
	if outcome.Status != "stopped" || outcome.Reason != "context_limit" || len(r.router.Requests()) != 0 {
		t.Fatalf("outcome = %+v, requests = %d", outcome, len(r.router.Requests()))
	}
}

// ---- gateway failures ----------------------------------------------------------

func TestGatewayFailuresEndTheRunInAClearState(t *testing.T) {
	cases := []struct {
		name         string
		fail         func(r *rig) fake.ScriptFunc
		status, why  string
		wantRequests int
		words        string
	}{
		{"rate limited", func(*rig) fake.ScriptFunc {
			return func(int, gateway.TurnRequest) (gateway.TurnResult, error) {
				return gateway.TurnResult{}, gateway.ErrRateLimited{RetryAfter: time.Millisecond}
			}
		}, "failed", "rate_limited", -1, "limiting requests"},
		{"unavailable", func(*rig) fake.ScriptFunc {
			return func(int, gateway.TurnRequest) (gateway.TurnResult, error) {
				return gateway.TurnResult{}, gateway.ErrUnavailable{}
			}
		}, "failed", "unavailable", -1, "not available"},
		{"provider timeout", func(*rig) fake.ScriptFunc {
			return func(int, gateway.TurnRequest) (gateway.TurnResult, error) {
				return gateway.TurnResult{}, gateway.ErrTimeout{}
			}
		}, "failed", "timeout", -1, "did not answer in time"},
		{"credentials refused", func(*rig) fake.ScriptFunc {
			return func(int, gateway.TurnRequest) (gateway.TurnResult, error) {
				return gateway.TurnResult{}, gateway.ErrAuth{}
			}
		}, "failed", "auth", -1, "did not accept the credentials"},
		{"refusal", func(*rig) fake.ScriptFunc {
			return func(int, gateway.TurnRequest) (gateway.TurnResult, error) {
				return gateway.TurnResult{}, gateway.ErrRefused{Message: "I will not help with SECRETB"}
			}
		}, "stopped", "refused", 1, "declined to continue"},
		{"refusal as a stop reason", func(*rig) fake.ScriptFunc {
			return func(int, gateway.TurnRequest) (gateway.TurnResult, error) {
				return gateway.TurnResult{StopReason: gateway.StopRefused, Blocks: []gateway.Block{say("no")}, Usage: gateway.Usage{InputTokens: 5, OutputTokens: 1}}, nil
			}
		}, "stopped", "refused", 1, "declined to continue"},
		{"content filter", func(*rig) fake.ScriptFunc {
			return func(int, gateway.TurnRequest) (gateway.TurnResult, error) {
				return gateway.TurnResult{StopReason: gateway.StopFiltered, Usage: gateway.Usage{InputTokens: 5, OutputTokens: 0}}, nil
			}
		}, "stopped", "filtered", 1, "content filter"},
		{"no model connected", func(r *rig) fake.ScriptFunc { r.registry.Set(nil); return scripted() }, "failed", "no_model", 0, "No model is connected"},
		{"gateway down", func(r *rig) fake.ScriptFunc { r.server.Close(); return scripted() }, "failed", "gateway_down", 0, "could not reach the model gateway"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t, "x")
			r := newRig(t, w)
			r.router.AddFunc("fail", tc.fail(r))
			run, outcome := r.investigate(w.A, "fail")
			if outcome.Status != tc.status || outcome.Reason != tc.why || !strings.Contains(outcome.Message, tc.words) {
				t.Fatalf("outcome = %+v", outcome)
			}
			if run.FinishedAt == nil || run.Message != outcome.Message {
				t.Errorf("run = %+v", run)
			}
			// The words are the loop's own. Nothing of the provider reaches the analyst.
			if strings.Contains(run.Message, "SECRETB") {
				t.Errorf("provider text in the message: %q", run.Message)
			}
			if tc.wantRequests >= 0 && len(r.router.Requests()) != tc.wantRequests {
				t.Errorf("requests = %d, want %d", len(r.router.Requests()), tc.wantRequests)
			}
			// The notes and steps of the run stay readable and whole.
			if _, _, err := w.roles.Owner.AgentSteps(context.Background(), run.ID, 0, 100); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestATransientGatewayFailureIsTriedAgain(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	var sleeps atomic.Int32
	r.runner.Sleep = func(context.Context, time.Duration) error { sleeps.Add(1); return nil }
	r.router.AddFunc("flaky", func(n int, _ gateway.TurnRequest) (gateway.TurnResult, error) {
		// The gateway tries the provider itself before it answers, so fail a few calls in a row.
		if n < 4 {
			return gateway.TurnResult{}, gateway.ErrUnavailable{}
		}
		return turn(10, 5, say("Recovered.")), nil
	})
	run, outcome := r.investigate(w.A, "flaky")
	if outcome.Status != "done" || run.Turns != 1 {
		t.Fatalf("outcome = %+v, turns = %d", outcome, run.Turns)
	}
	if sleeps.Load() == 0 {
		t.Error("the loop did not wait before the new attempt")
	}
}

func TestAnAnswerWithToolUseAndNoCallsEndsTheRunAsFailed(t *testing.T) {
	w := newWorld(t, "x")
	g := &stubGateway{fn: func(int, gateway.TurnRequest) (gateway.TurnResult, error) {
		return gateway.TurnResult{StopReason: gateway.StopToolUse, Blocks: []gateway.Block{say("calling")}, Usage: gateway.Usage{InputTokens: 1, OutputTokens: 1}}, nil
	}}
	run, outcome := stubInvestigate(t, w, g)
	if outcome.Status != "failed" || outcome.Reason != "bad_response" || run.Turns != 1 {
		t.Fatalf("outcome = %+v", outcome)
	}
}

// ---- a gateway that is not the real one: defence in depth ---------------------

type stubGateway struct {
	fn       func(n int, req gateway.TurnRequest) (gateway.TurnResult, error)
	requests []gateway.TurnRequest
	invalid  []error
}

func (g *stubGateway) Turn(_ context.Context, req gateway.TurnRequest, _ time.Duration) (gateway.TurnResult, error) {
	g.requests = append(g.requests, req)
	if err := req.Validate(); err != nil {
		g.invalid = append(g.invalid, err)
		return gateway.TurnResult{}, &agents.GatewayError{Code: "bad_request", Status: 400}
	}
	return g.fn(len(g.requests)-1, req)
}

func stubInvestigate(t *testing.T, w *world, g agents.Gateway) (ledger.AgentRun, agents.Outcome) {
	t.Helper()
	run, created, err := w.roles.API.StartInvestigation(context.Background(), w.A.Case.ID, "operator")
	if err != nil || !created {
		t.Fatalf("StartInvestigation = %v %v", created, err)
	}
	runner := &agents.Runner{Store: w.roles.Agents, Gateway: g, Backoff: func(int) time.Duration { return 0 }, Sleep: func(context.Context, time.Duration) error { return nil }}
	outcome, err := runner.Run(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	final, err := w.roles.Owner.GetAgentRun(context.Background(), run.ID)
	mustDo(t, err)
	return final, outcome
}

func TestAModelThatNamesToolsThatDoNotExistGetsPlainErrorsAndTheRunGoesOn(t *testing.T) {
	w := newWorld(t, "x")
	g := &stubGateway{fn: func(n int, _ gateway.TurnRequest) (gateway.TurnResult, error) {
		switch n {
		case 0:
			return turn(1, 1,
				call("u1", "start_collection", map[string]any{"endpoint": "all"}),
				call("u2", "read_secret", map[string]any{"name": "database_password"}),
				call("u3", "run_shell", map[string]any{"command": "cat /etc/passwd"}),
				call("u4", "record_note_for_other_case", nil),
				call("u5", "case_summary", nil)), nil
		}
		return turn(1, 1, say("Done.")), nil
	}}
	run, outcome := stubInvestigate(t, w, g)
	if outcome.Status != "done" || len(g.invalid) != 0 {
		t.Fatalf("outcome = %+v, invalid requests = %v", outcome, g.invalid)
	}
	results := toolResults(g.requests[1])
	for _, id := range []string{"u1", "u2", "u3", "u4"} {
		if results[id]["ok"] != false || !strings.Contains(results[id]["error"].(string), "no tool with that name") {
			t.Errorf("%s: %v", id, results[id])
		}
	}
	if results["u5"]["ok"] != true {
		t.Errorf("a real tool next to the unknown ones: %v", results["u5"])
	}
	if kinds := stepKinds(t, w, run.ID); kinds["tool_call"] != 5 || kinds["tool_result"] != 5 {
		t.Errorf("step kinds = %v", kinds)
	}
}

func TestRepeatedCallIdsAreRenamedSoTheConversationStaysValid(t *testing.T) {
	w := newWorld(t, "x")
	g := &stubGateway{fn: func(n int, _ gateway.TurnRequest) (gateway.TurnResult, error) {
		if n < 3 {
			return turn(1, 1, call("same", "case_summary", nil), call("same", "case_summary", nil), call("", "case_summary", nil),
				gateway.Block{Kind: gateway.BlockProviderState, State: json.RawMessage(`{"thinking":"x"}`)}), nil
		}
		return turn(1, 1, say("Done.")), nil
	}}
	run, outcome := stubInvestigate(t, w, g)
	if outcome.Status != "done" || len(g.invalid) != 0 || run.Turns != 4 {
		t.Fatalf("outcome = %+v, invalid = %v, turns = %d", outcome, g.invalid, run.Turns)
	}
	last := g.requests[3]
	ids := map[string]bool{}
	for _, m := range last.Messages {
		for _, b := range m.Blocks {
			if b.Kind == gateway.BlockToolUse {
				if ids[b.ID] {
					t.Errorf("call id %q repeats", b.ID)
				}
				ids[b.ID] = true
			}
			if b.Kind == gateway.BlockProviderState {
				t.Error("provider state of a turn with renamed ids was sent back")
			}
		}
	}
	if len(ids) != 9 {
		t.Errorf("%d distinct call ids, want 9", len(ids))
	}
}

func TestAMaxTokensTurnIsAskedToContinueAndTheRunGoesOn(t *testing.T) {
	w := newWorld(t, "x")
	g := &stubGateway{fn: func(n int, _ gateway.TurnRequest) (gateway.TurnResult, error) {
		if n == 0 {
			return gateway.TurnResult{StopReason: gateway.StopMaxTokens, Blocks: []gateway.Block{say("long...")}, Usage: gateway.Usage{InputTokens: 1, OutputTokens: 8192}}, nil
		}
		return turn(1, 1, say("Done.")), nil
	}}
	run, outcome := stubInvestigate(t, w, g)
	if outcome.Status != "done" || len(g.invalid) != 0 || run.Turns != 2 {
		t.Fatalf("outcome = %+v, invalid = %v, turns = %d", outcome, g.invalid, run.Turns)
	}
	if last := g.requests[1].Messages; last[len(last)-1].Role != gateway.RoleUser {
		t.Errorf("the last message of the second request has role %s", last[len(last)-1].Role)
	}
}

// ---- the amendments after the security review ----------------------------------

func TestEveryTurnCarriesTheRunIdAndProviderStateGoesBackUnchanged(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	state := json.RawMessage(`{"thinking":"opaque-provider-state"}`)
	r.router.AddFunc("state", func(n int, req gateway.TurnRequest) (gateway.TurnResult, error) {
		if n < 3 {
			res := turn(10, 5, call("s"+i64(int64(n)), "case_summary", nil))
			res.Blocks = append([]gateway.Block{{Kind: gateway.BlockProviderState, State: state}}, res.Blocks...)
			return res, nil
		}
		return turn(10, 5, say("Done.")), nil
	})
	run, outcome := r.investigate(w.A, "state")
	if outcome.Status != "done" || run.Turns != 4 {
		t.Fatalf("outcome = %+v, turns = %d", outcome, run.Turns)
	}
	reqs := r.router.Requests()
	for i, req := range reqs {
		if req.RunID != run.ID {
			t.Errorf("request %d has run id %q, want %q", i, req.RunID, run.ID)
		}
	}
	// The state came back, in its place, in every later request (the gateway checked its signature).
	last := reqs[3]
	n := 0
	for _, m := range last.Messages {
		for _, b := range m.Blocks {
			if b.Kind == gateway.BlockProviderState {
				n++
				if string(b.State) != string(state) {
					t.Errorf("provider state changed: %s", b.State)
				}
			}
		}
	}
	if n != 3 {
		t.Errorf("%d provider state blocks in the last request, want 3", n)
	}
	// The trace keeps the size of the state, not the state.
	var traced string
	mustDo(t, w.roles.Owner.QueryRow(context.Background(), `SELECT coalesce(string_agg(payload::text, ' '), '') FROM agent_steps WHERE run_id = $1`, run.ID).Scan(&traced))
	if strings.Contains(traced, "opaque-provider-state") {
		t.Error("the provider state is in the trace")
	}
}

func TestTokensOfAFailedTurnCountAgainstTheRunLimits(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	r.router.AddFunc("billed", func(n int, _ gateway.TurnRequest) (gateway.TurnResult, error) {
		// Every attempt fails after the provider billed 100,000 input tokens.
		return gateway.TurnResult{}, gateway.NotRetryable(gateway.ErrUnavailable{}, &gateway.Usage{InputTokens: 100_000, OutputTokens: 700})
	})
	run, outcome := r.investigate(w.A, "billed")
	if outcome.Status != "failed" || outcome.Reason != "unavailable" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if run.Turns != 0 || run.TokensIn != 300_000 || run.TokensOut != 2_100 {
		t.Errorf("turns = %d, tokens in = %d, tokens out = %d; want 0, 300000, 2100", run.Turns, run.TokensIn, run.TokensOut)
	}
	if kinds := stepKinds(t, w, run.ID); kinds["error"] != 3 {
		t.Errorf("step kinds = %v", kinds)
	}
}

func TestBilledFailuresStopTheRunAtTheTokenLimit(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	r.runner.Backoff = func(int) time.Duration { return 0 }
	r.router.AddFunc("expensive", func(n int, _ gateway.TurnRequest) (gateway.TurnResult, error) {
		if n == 0 {
			return turn(10, 5, call("e0", "case_summary", nil)), nil
		}
		return gateway.TurnResult{}, gateway.NotRetryable(gateway.ErrRateLimited{RetryAfter: time.Millisecond}, &gateway.Usage{InputTokens: 300_000})
	})
	run, outcome := r.investigate(w.A, "expensive")
	// After two billed failures the run is over the limit; the third attempt is not made.
	if run.TokensIn < 400_000 || outcome.Status == "done" {
		t.Errorf("tokens in = %d, outcome = %+v", run.TokensIn, outcome)
	}
}

func TestAResultAboveTheBoundNeverGoesToTheModelWhateverThePageSays(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	r.runner.Limits = agents.DefaultLimits()
	r.runner.Limits.ToolResultBytes = 120 // smaller than any result: only the last check can stop them
	r.router.AddFunc("tiny", scripted(turn(10, 5,
		call("t1", "case_summary", nil),
		call("t2", "get_finding", map[string]any{"id": w.A.Finding}),
		call("t3", "get_entity", map[string]any{"id": w.A.Entity}))))
	_, outcome := r.investigate(w.A, "tiny")
	if outcome.Status != "done" {
		t.Fatalf("outcome = %+v", outcome)
	}
	results := toolResults(r.router.Requests()[1])
	for _, id := range []string{"t1", "t2", "t3"} {
		if results[id]["ok"] != false || !strings.Contains(results[id]["error"].(string), "too large") {
			t.Errorf("%s: %v", id, results[id])
		}
	}
	for _, m := range r.router.Requests()[1].Messages {
		for _, b := range m.Blocks {
			if m.Role == gateway.RoleTool && len(b.Result) > 400 {
				t.Errorf("a result of %d bytes was sent", len(b.Result))
			}
		}
	}
}
