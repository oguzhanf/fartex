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
