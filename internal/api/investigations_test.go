package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
)

func TestInvestigationRoutesRequireSessionAndRequestHeader(t *testing.T) {
	f := newAuthFixture(t)
	cookie := f.signIn(t)
	for _, route := range []struct{ method, path string }{
		{"GET", "/api/v1/model"},
		{"POST", "/api/v1/cases/" + sampleID + "/investigations"},
		{"GET", "/api/v1/cases/" + sampleID + "/investigations"},
		{"GET", "/api/v1/investigations/" + sampleID},
		{"POST", "/api/v1/investigations/" + sampleID + "/stop"},
		{"GET", "/api/v1/cases/" + sampleID + "/notes"},
	} {
		assertError(t, f.do(route.method, route.path, "", nil, false), http.StatusUnauthorized, "unauthorized")
		if route.method == "POST" {
			assertError(t, f.do(route.method, route.path, "", cookie, false), http.StatusForbidden, "request_header")
		}
	}
}

func TestInvestigationStepEscapesNestedStringsAndKeepsExactNumbers(t *testing.T) {
	payload := json.RawMessage(`{"key\u202e":["before\u202eafter",{"line":"one\ntwo","n":18446744073709551615,"nil":null}]}`)
	step, err := investigationStepOf(ledger.AgentStep{Summary: "one\ntwo", Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
	if step.Summary != `one\u000atwo` || step.PayloadBytes != len(payload) ||
		!strings.Contains(string(step.Payload), `"n":18446744073709551615`) ||
		!strings.Contains(string(step.Payload), `"nil":null`) ||
		!strings.Contains(string(step.Payload), `"before\\u202eafter"`) ||
		!strings.Contains(string(step.Payload), `"key\\u202e"`) {
		t.Fatalf("display step = %+v, payload = %s", step, step.Payload)
	}

	for _, bytes := range []int{maxShownStepPayloadBytes, maxShownStepPayloadBytes + 1} {
		step, err = investigationStepOf(ledger.AgentStep{Payload: json.RawMessage(`"` + strings.Repeat("x", bytes-2) + `"`)})
		if err != nil || step.PayloadBytes != bytes {
			t.Fatalf("payload of %d bytes = %d, %v", bytes, step.PayloadBytes, err)
		}
		if got := strings.HasPrefix(string(step.Payload), "{"); got != (bytes > maxShownStepPayloadBytes) {
			t.Errorf("payload of %d bytes truncated = %v", bytes, got)
		}
	}
}

func TestInvestigationStepEventWritesOutDisplayCharacters(t *testing.T) {
	data, err := caseEventData(ledger.CaseEvent{Type: ledger.EventAgentStep,
		Payload: json.RawMessage(`{"run_id":"test","seq":2,"kind":"tool_result","summary":"one\u202etwo"}`)})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 4 || fields["summary"] != `one\u202etwo` || fields["seq"] != float64(2) ||
		fields["kind"] != "tool_result" || fields["run_id"] != "test" {
		t.Fatalf("step event = %s", data)
	}
}

// The model of a run and of a note is plain text by the rules of the database and the
// code. It still goes through showText, as every other string from a stored row does,
// so a row from before those rules (or one written by hand) cannot put a control or
// direction character on a reader's screen.
func TestTheModelOfARunAndOfANoteIsShownThroughShowText(t *testing.T) {
	family := "anth" + string(rune(0x202e)) + "ropic"
	model := "claude" + string(rune(0x200b)) + "-x\x1b[31m<b>"
	run := investigationRunOf(ledger.AgentRun{ID: "r", Status: ledger.AgentDone, ModelFamily: &family, ModelID: &model})
	note := shownNote(ledger.AgentNote{ID: "n", Text: "t", ModelFamily: &family, ModelID: &model})
	for name, view := range map[string]any{"run": run, "note": note} {
		data, err := json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		for _, bad := range []rune{0x202e, 0x200b, 0x1b} {
			if strings.ContainsRune(text, bad) {
				t.Errorf("the %s view holds the raw character U+%04X: %s", name, bad, text)
			}
		}
		if !strings.Contains(text, `"model_id":"claude`) {
			t.Errorf("the %s view has no model id: %s", name, text)
		}
	}
	// A plain model id is shown as it is.
	plain := "claude-opus-5-5"
	if got := investigationRunOf(ledger.AgentRun{ModelID: &plain, ModelFamily: &plain}); got.ModelID == nil || *got.ModelID != plain {
		t.Errorf("a plain model id changed: %v", got.ModelID)
	}
	if got := investigationRunOf(ledger.AgentRun{}); got.ModelID != nil || got.ModelFamily != nil {
		t.Errorf("a run with no model shows one: %v %v", got.ModelFamily, got.ModelID)
	}
}

// The agent.run event carries the model of the run. It is shown like the run view.
func TestAgentRunEventShowsTheModelThroughShowText(t *testing.T) {
	bs := string(rune(0x5c)) // a backslash
	payload, err := json.Marshal(map[string]any{"run_id": "test", "status": "running", "turns": 0,
		"model_family": "anth" + string(rune(0x202e)) + "ropic", "model_id": "claude" + string(rune(0x200b)) + "-x"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := caseEventData(ledger.CaseEvent{Type: ledger.EventAgentRun, Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["model_family"] != "anth"+bs+"u202eropic" || fields["model_id"] != "claude"+bs+"u200b-x" || fields["status"] != "running" || fields["turns"] != float64(0) {
		t.Fatalf("run event = %s", data)
	}
	// A run event with no model is passed on as it is.
	data, err = caseEventData(ledger.CaseEvent{Type: ledger.EventAgentRun, Payload: json.RawMessage(`{"run_id":"test","status":"queued"}`)})
	if err != nil || strings.Contains(string(data), "model") {
		t.Errorf("run event with no model = %s, %v", data, err)
	}
}

func TestAgentEventsEscapeNestedDisplayText(t *testing.T) {
	payload := json.RawMessage(`{"run_id":"test","model_id":null,"details":{"key\u202e":["one\u202etwo","three\n<four>",18446744073709551615]}}`)
	for _, eventType := range []string{ledger.EventAgentRun, ledger.EventAgentStep, ledger.EventAgentNote} {
		t.Run(eventType, func(t *testing.T) {
			data, err := caseEventData(ledger.CaseEvent{Type: eventType, Payload: payload})
			if err != nil {
				t.Fatal(err)
			}
			var fields struct {
				ModelID json.RawMessage              `json:"model_id"`
				Details map[string][]json.RawMessage `json:"details"`
			}
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			values := fields.Details[`key\u202e`]
			if len(values) != 3 || string(values[0]) != `"one\\u202etwo"` ||
				string(values[1]) != `"three\\u000a\u003cfour\u003e"` || string(values[2]) != "18446744073709551615" ||
				string(fields.ModelID) != "null" {
				t.Fatalf("agent event = %s", data)
			}
		})
	}
}
