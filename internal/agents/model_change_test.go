package agents_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/gateway"
)

// The gateway names the model with every turn result. A run keeps the model it began
// with. If the gateway is restarted with another provider or model between two turns,
// the run ends at once: later notes must not carry the model of the first turns.
func TestARunStopsWhenTheModelChangesBetweenTwoTurns(t *testing.T) {
	w := newWorld(t, "benign text")
	r := newRig(t, w)
	noteScript(w)(r)
	ctx := context.Background()

	r.router.SetIdentity("anthropic", "claude-opus-5-5")
	r.runner.BeforeTurn = func(turn int) {
		if turn == 1 {
			r.router.SetIdentity("openai_compatible", "other-model-7")
		}
	}
	run, outcome := r.investigate(w.A, "one-note")
	if outcome.Status != "stopped" || outcome.Reason != "model_changed" {
		t.Fatalf("outcome = %+v, want stopped/model_changed", outcome)
	}
	if !strings.Contains(outcome.Message, "model") || strings.Contains(outcome.Message, "other-model-7") || strings.Contains(outcome.Message, "claude-opus-5-5") {
		t.Errorf("the message is %q: it should say in plain words that the model changed, and name no model", outcome.Message)
	}
	// The run keeps the model it began with, and no note was written under the new model.
	if run.ModelID == nil || *run.ModelID != "claude-opus-5-5" {
		t.Errorf("the run holds %v", run.ModelID)
	}
	if notes, err := w.roles.API.AgentRunNotes(ctx, w.A.Case.ID, run.ID, 10); err != nil || len(notes) != 0 {
		t.Errorf("notes = %+v, %v; the answer of the new model must not be used", notes, err)
	}
	// The turn of the new model was billed by the provider: its tokens are in the totals,
	// but it is not a turn of the run and none of its tool calls ran.
	if run.Turns != 1 || run.TokensIn != 3000 || run.TokensOut != 300 {
		t.Errorf("turns %d, tokens %d in %d out; want 1 turn, 3000 in, 300 out", run.Turns, run.TokensIn, run.TokensOut)
	}
	if n := countRows(t, w, `SELECT count(*) FROM agent_steps WHERE run_id = '`+run.ID+`' AND kind = 'tool_call'`); n != 1 {
		t.Errorf("tool calls of the run = %d, want only the call of the first turn", n)
	}
}

// A run that began with no model recorded (the status could not be read) holds the
// model of its first turn, and stops when a later turn names another.
func TestARunWithNoRecordedModelStopsWhenTheModelOfItsTurnsChanges(t *testing.T) {
	w := newWorld(t, "benign text")
	r := newRig(t, w)
	noteScript(w)(r)

	r.router.SetIdentity("anthropic", "claude-opus-5-5")
	r.runner.Gateway = statusFails{r.runner.Gateway}
	r.runner.BeforeTurn = func(turn int) {
		if turn == 2 {
			r.router.SetIdentity("anthropic", "claude-sonnet-5-5")
		}
	}
	run, outcome := r.investigate(w.A, "one-note")
	if run.ModelID != nil {
		t.Fatalf("the run recorded %v although the status failed", *run.ModelID)
	}
	if outcome.Status != "stopped" || outcome.Reason != "model_changed" {
		t.Fatalf("outcome = %+v, want stopped/model_changed", outcome)
	}
}

// A provider that loses its identity is a change too.
func TestARunStopsWhenTheGatewayStopsNamingAModel(t *testing.T) {
	w := newWorld(t, "benign text")
	r := newRig(t, w)
	noteScript(w)(r)
	r.router.SetIdentity("anthropic", "claude-opus-5-5")
	// SetIdentity cannot clear, so swap the gateway for a provider with no identity.
	r.runner.BeforeTurn = func(turn int) {
		if turn == 1 {
			r.registry.Set(unnamed{r.router})
		}
	}
	run, outcome := r.investigate(w.A, "one-note")
	if outcome.Status != "stopped" || outcome.Reason != "model_changed" || run.ModelID == nil {
		t.Fatalf("outcome = %+v, model %v", outcome, run.ModelID)
	}
}

// The ordinary case: the same model for every turn, with and without a recorded model.
func TestARunThatKeepsItsModelIsNotStopped(t *testing.T) {
	w := newWorld(t, "benign text")
	r := newRig(t, w)
	noteScript(w)(r)
	r.router.SetIdentity("anthropic", "claude-opus-5-5")
	if _, outcome := r.investigate(w.A, "one-note"); outcome.Status != "done" {
		t.Fatalf("with a model: outcome = %+v", outcome)
	}
	r.runner.Gateway = statusFails{r.runner.Gateway}
	if _, outcome := r.investigate(w.A, "one-note"); outcome.Status != "done" {
		t.Fatalf("with a model that was not recorded: outcome = %+v", outcome)
	}
}

// unnamed hides the identity of a provider: only Name, GenerateTurn and Probe show.
type unnamed struct{ gateway.Provider }

// The gateway can change between the read of the status (when the run begins) and the
// first turn. The run holds the model it recorded, so the very first turn is checked too.
func TestARunStopsWhenTheModelChangesBetweenTheStatusAndItsFirstTurn(t *testing.T) {
	w := newWorld(t, "benign text")
	r := newRig(t, w)
	noteScript(w)(r)
	r.router.SetIdentity("anthropic", "claude-opus-5-5")
	r.runner.BeforeTurn = func(turn int) {
		if turn == 0 {
			r.router.SetIdentity("openai_compatible", "other-model-7")
		}
	}
	run, outcome := r.investigate(w.A, "one-note")
	if outcome.Status != "stopped" || outcome.Reason != "model_changed" {
		t.Fatalf("outcome = %+v, want stopped/model_changed", outcome)
	}
	if run.ModelID == nil || *run.ModelID != "claude-opus-5-5" || run.Turns != 0 || run.TokensIn != 1000 {
		t.Errorf("run holds model %v, %d turns, %d tokens in; want the recorded model, no turn, and the billed 1000 tokens", run.ModelID, run.Turns, run.TokensIn)
	}
	if n := countRows(t, w, `SELECT count(*) FROM agent_steps WHERE run_id = '`+run.ID+`' AND kind = 'tool_call'`); n != 0 {
		t.Errorf("%d tool calls ran under the new model", n)
	}
}

// ---- a run that carries provider state ----
//
// The gateway signs the provider state of a turn for the provider that made it. When the
// provider or the model changes, the state in the next request no longer verifies, and the
// gateway answers bad_request before any provider is called. That answer is the sign of a
// changed model for such a run, and the run must say so and not "a fault in Fartex".

func stateTurn(in, out int, blocks ...gateway.Block) gateway.TurnResult {
	state := gateway.Block{Kind: gateway.BlockProviderState, State: json.RawMessage(`{"kept":"provider content"}`)}
	return turn(in, out, append([]gateway.Block{state}, blocks...)...)
}

func stateScript(w *world) func(r *rig) {
	return func(r *rig) {
		r.router.AddFunc("with-state", scripted(
			stateTurn(1000, 100, call("c1", "list_findings", map[string]any{"limit": 5})),
			stateTurn(2000, 200, call("c2", "record_note", map[string]any{
				"text": "A command ran on the host.", "certainty": "observed", "citations": []map[string]string{{"kind": "finding", "id": w.A.Finding}}})),
			turn(3000, 300, say("A command ran. Nothing more is shown.")),
		))
	}
}

func TestARunWithProviderStateStopsAsModelChangedWhenTheModelChanges(t *testing.T) {
	w := newWorld(t, "benign text")
	r := newRig(t, w)
	stateScript(w)(r)
	r.router.SetIdentity("anthropic", "claude-opus-5-5")
	r.runner.BeforeTurn = func(turn int) {
		if turn == 1 {
			r.router.SetIdentity("anthropic", "claude-sonnet-5-5")
		}
	}
	run, outcome := r.investigate(w.A, "with-state")
	if outcome.Status != "stopped" || outcome.Reason != "model_changed" {
		t.Fatalf("outcome = %+v, want stopped/model_changed (and not failed/bad_request, a fault in Fartex)", outcome)
	}
	if notes, err := w.roles.API.AgentRunNotes(context.Background(), w.A.Case.ID, run.ID, 10); err != nil || len(notes) != 0 {
		t.Errorf("notes = %+v, %v", notes, err)
	}
}

// A bad request from the gateway for another reason is still a fault, and still says so.
func TestABadRequestWithProviderStateAndTheSameModelStaysABadRequest(t *testing.T) {
	w := newWorld(t, "benign text")
	r := newRig(t, w)
	r.router.AddFunc("bad-second", func(n int, _ gateway.TurnRequest) (gateway.TurnResult, error) {
		if n == 0 {
			return stateTurn(1000, 100, call("c1", "list_findings", map[string]any{"limit": 5})), nil
		}
		return gateway.TurnResult{}, gateway.ErrBadRequest{Message: "The provider did not accept the request."}
	})
	r.router.SetIdentity("anthropic", "claude-opus-5-5")
	_, outcome := r.investigate(w.A, "bad-second")
	if outcome.Status != "failed" || outcome.Reason != "bad_request" {
		t.Fatalf("outcome = %+v, want failed/bad_request", outcome)
	}
}

type modelEndpoint struct {
	gateway.Provider
	identity gateway.ProviderIdentity
}

func (p modelEndpoint) Identity() (gateway.ProviderIdentity, bool) { return p.identity, true }

func TestARunStopsWhenTheModelEndpointChanges(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		script                string
		initiallyUnconfigured bool
		switchTurn            int
		turns                 int
		tokensIn              int64
	}{
		{name: "before first turn", script: "one-note", switchTurn: 0, turns: 0, tokensIn: 1000},
		{name: "between turns", script: "one-note", switchTurn: 1, turns: 1, tokensIn: 3000},
		{name: "provider state rejection", script: "with-state", switchTurn: 1, turns: 1, tokensIn: 1000},
		{name: "provider rejects the turn", script: "rejected", switchTurn: 0, turns: 0, tokensIn: 0},
		{name: "provider configured after status", script: "rejected", initiallyUnconfigured: true, switchTurn: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t, "benign text")
			r := newRig(t, w)
			noteScript(w)(r)
			stateScript(w)(r)
			r.router.AddFunc("rejected", func(_ int, _ gateway.TurnRequest) (gateway.TurnResult, error) {
				return gateway.TurnResult{}, gateway.ErrBadRequest{Message: "The provider did not accept the request."}
			})
			endpoint := func(baseURL string) modelEndpoint {
				return modelEndpoint{r.router, gateway.NewProviderIdentity("anthropic", baseURL, "test-model")}
			}
			original := endpoint("https://first.example/v1")
			r.registry.Set(original)
			if tc.initiallyUnconfigured {
				r.registry.Set(nil)
			}
			r.runner.BeforeTurn = func(turn int) {
				if turn == tc.switchTurn {
					r.registry.Set(endpoint("https://second.example/v1"))
				}
			}
			run, outcome := r.investigate(w.A, tc.script)
			if outcome.Status != "stopped" || outcome.Reason != "model_changed" {
				t.Fatalf("outcome = %+v, want stopped/model_changed", outcome)
			}
			if tc.initiallyUnconfigured {
				if run.ModelID != nil {
					t.Error("the run recorded a model before one was configured")
				}
			} else if run.ModelID == nil || *run.ModelID != original.identity.Model {
				t.Error("the run did not retain its original model")
			}
			if run.Turns != tc.turns || run.TokensIn != tc.tokensIn {
				t.Errorf("run: turns %d, tokens %d; want %d turns, %d tokens", run.Turns, run.TokensIn, tc.turns, tc.tokensIn)
			}
			if notes, err := w.roles.API.AgentRunNotes(t.Context(), w.A.Case.ID, run.ID, 10); err != nil || len(notes) != 0 {
				t.Errorf("notes = %d, %v; the changed endpoint must not write notes", len(notes), err)
			}
		})
	}
}
