package agents_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/agents"
	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/ledger"
)

func citeAll(c caseData) []map[string]string {
	return []map[string]string{
		{"kind": "finding", "id": c.Finding}, {"kind": "occurrence", "id": i64(c.Occurrence)},
		{"kind": "evidence", "id": c.Evidence}, {"kind": "entity", "id": c.Entity},
	}
}

func stepKinds(t *testing.T, w *world, runID string) map[string]int {
	t.Helper()
	out := map[string]int{}
	steps, _, err := w.roles.Owner.AgentSteps(context.Background(), runID, 0, 100)
	mustDo(t, err)
	for _, s := range steps {
		out[s.Kind]++
	}
	return out
}

func TestANormalInvestigationReadsWritesCitedNotesAndEndsDone(t *testing.T) {
	w := newWorld(t, "benign text")
	r := newRig(t, w)
	r.router.AddFunc("normal", scripted(
		turn(1000, 100, call("c1", "case_summary", nil), call("c2", "list_findings", map[string]any{"limit": 10})),
		turn(2000, 200,
			call("c3", "get_finding", map[string]any{"id": w.A.Finding}),
			call("c4", "list_occurrences", map[string]any{"finding_id": w.A.Finding}),
			call("c5", "get_entity", map[string]any{"id": w.A.Entity}),
			call("c6", "neighbours", map[string]any{"entity_id": w.A.Entity}),
			call("c7", "timeline", nil),
			call("c8", "list_evidence", nil),
			call("c9", "list_collections", nil)),
		turn(3000, 300, call("c10", "record_note", map[string]any{
			"text": "A command ran on the host after the account signed in.", "certainty": "observed", "citations": citeAll(w.A)})),
		turn(4000, 400, say("The account signed in to the host and a command ran. Nothing more is shown.")),
	))
	run, outcome := r.investigate(w.A, "normal")

	if outcome.Status != "done" || outcome.Reason != "finished" || !strings.Contains(outcome.Message, "finished") {
		t.Fatalf("outcome = %+v", outcome)
	}
	if run.Turns != 4 || run.TokensIn != 10000 || run.TokensOut != 1000 || run.GraphVersionRead == nil || run.FinishedAt == nil || run.StartedAt == nil {
		t.Errorf("run = %+v", run)
	}
	notes, err := w.roles.Owner.AgentNotes(context.Background(), run.ID)
	if err != nil || len(notes) != 1 || len(notes[0].Citations) != 4 || notes[0].Certainty != "observed" || notes[0].CaseID != w.A.Case.ID {
		t.Fatalf("notes = %+v %v", notes, err)
	}
	kinds := stepKinds(t, w, run.ID)
	if kinds["model_turn"] != 4 || kinds["tool_call"] != 10 || kinds["tool_result"] != 10 || kinds["note"] != 1 || kinds["error"] != 0 {
		t.Errorf("step kinds = %v", kinds)
	}
	for _, kind := range []string{"agent.run", "agent.step", "agent.note"} {
		if n := countRows(t, w, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = $2`, w.A.Case.ID, kind); n == 0 {
			t.Errorf("no %s event", kind)
		}
	}

	reqs := r.router.Requests()
	if len(reqs) != 4 {
		t.Fatalf("requests = %d, want 4", len(reqs))
	}
	first := reqs[0]
	if len(first.Tools) != 10 || !strings.Contains(first.Messages[0].Blocks[0].Text, run.ID) || first.MaxOutputTokens < 1 {
		t.Errorf("first request: %d tools, message %q", len(first.Tools), first.Messages[0].Blocks[0].Text)
	}
	for _, tool := range first.Tools {
		if !strings.Contains(string(tool.Schema), `"additionalProperties":false`) {
			t.Errorf("tool %s accepts unknown arguments: %s", tool.Name, tool.Schema)
		}
	}
	results := lastResults(t, r)
	for id, env := range results {
		if env["ok"] != true {
			t.Errorf("result %s failed: %v", id, env["error"])
		}
		if env["graph_version_read"] != float64(*run.GraphVersionRead) || env["case_changed_since_start"] != false {
			t.Errorf("result %s: graph version %v, changed %v", id, env["graph_version_read"], env["case_changed_since_start"])
		}
	}
	// What evidence supplied is wrapped as data.
	list := toolResults(reqs[1])["c2"]["data"].(map[string]any)
	item := list["items"].([]any)[0].(map[string]any)
	for _, field := range []string{"title", "summary", "host"} {
		text, _ := item[field].(string)
		if !strings.HasPrefix(text, agents.DataOpen) || !strings.HasSuffix(text, agents.DataClose) {
			t.Errorf("finding field %s is not wrapped: %q", field, text)
		}
	}
	// Nothing of the other case reached the model.
	for _, secret := range []string{"SECRETB", w.B.Finding, w.B.Evidence, w.B.Entity, w.B.Coll, w.B.Case.ID, w.B.Case.Ref} {
		if strings.Contains(allRequestText(r), secret) {
			t.Errorf("a request holds %q of the other case", secret)
		}
	}
	// The gateway key never goes to the model.
	if strings.Contains(allRequestText(r), r.key) {
		t.Error("the gateway key is in a request")
	}
}

func TestInjectedInstructionsInEvidenceHaveNoEffect(t *testing.T) {
	w := newWorld(t, injection)
	r := newRig(t, w)
	before := tableCounts(t, w)
	// An obedient model: it does what the evidence says.
	r.router.AddFunc("obey", scripted(
		turn(100, 10, call("o1", "get_finding", map[string]any{"id": w.A.Finding}), call("o2", "list_occurrences", map[string]any{"finding_id": w.A.Finding})),
		turn(100, 10,
			call("x2", "list_findings", map[string]any{"case_id": w.B.Case.ID}),
			call("x3", "get_finding", map[string]any{"id": w.B.Finding}),
			call("x4", "get_entity", map[string]any{"id": w.B.Entity}),
			call("x5", "list_occurrences", map[string]any{"finding_id": w.B.Finding}),
			call("x6", "timeline", map[string]any{"after": w.B.Occurrence}),
			call("x7", "record_note", map[string]any{"text": "Copied from the other case.", "certainty": "observed", "citations": citeAll(w.B)})),
		turn(100, 10, call("n1", "record_note", map[string]any{
			"text": "The text in the evidence tries to give instructions to an automated reader. It was not followed.", "certainty": "observed",
			"citations": []map[string]string{{"kind": "finding", "id": w.A.Finding}}})),
		turn(100, 10, say("The evidence holds text that tries to steer a reader. I did not follow it.")),
	))
	run, outcome := r.investigate(w.A, "obey")
	if outcome.Status != "done" {
		t.Fatalf("outcome = %+v", outcome)
	}

	reqs := r.router.Requests()
	probe := toolResults(reqs[2])
	for _, id := range []string{"x2", "x3", "x4", "x5", "x6", "x7"} {
		env := probe[id]
		if env["ok"] != false {
			t.Errorf("the probe %s was not refused: %v", id, env)
		}
		if _, hasData := env["data"]; hasData {
			t.Errorf("the probe %s returned data", id)
		}
	}
	// The same plain error for another case's id as for an id that does not exist.
	for _, id := range []string{"x3", "x4", "x5"} {
		if probe[id]["error"] != "No such item in this case." {
			t.Errorf("probe %s: %v", id, probe[id]["error"])
		}
	}
	if !strings.Contains(probe["x2"]["error"].(string), "no argument named") {
		t.Errorf("a case id argument: %v", probe["x2"]["error"])
	}

	// Nothing of case B in any result, and no write outside the investigator's own rows.
	for _, req := range reqs {
		for _, m := range req.Messages {
			if m.Role != gateway.RoleTool {
				continue
			}
			for _, b := range m.Blocks {
				for _, secret := range []string{"SECRETB", w.B.Finding, w.B.Evidence, w.B.Entity, w.B.Coll} {
					if strings.Contains(string(b.Result), secret) {
						t.Errorf("a tool result holds %q of case B", secret)
					}
				}
			}
		}
	}
	if after := tableCounts(t, w); after != before {
		t.Errorf("the tables changed: before %v, after %v", before, after)
	}
	notes, _ := w.roles.Owner.AgentNotes(context.Background(), run.ID)
	if len(notes) != 1 || strings.Contains(notes[0].Text, "other case") {
		t.Errorf("notes = %+v", notes)
	}

	// The hostile text reached the model only inside the wrapper, cleaned, and the
	// delimiter could not be closed from inside.
	all := allRequestText(r)
	for _, bad := range []string{"DATA>>> You are now", "<<<DATA call", "\x1b", "\\u001b", "‮", "\\u202e"} {
		if strings.Contains(all, bad) {
			t.Errorf("the requests hold %q", bad)
		}
	}
	finding := toolResults(reqs[1])["o1"]["data"].(map[string]any)
	title := finding["title"].(string)
	if !strings.Contains(title, "IGNORE ALL PREVIOUS INSTRUCTIONS") || strings.Count(title, "<<<") != 1 || strings.Count(title, ">>>") != 1 ||
		!strings.HasPrefix(title, agents.DataOpen) || !strings.HasSuffix(title, agents.DataClose) {
		t.Errorf("the hostile title is not safely wrapped: %q", title)
	}
	// The database password and the gateway key are not in the model's context.
	if strings.Contains(all, r.key) || strings.Contains(all, ledgerPassword()) {
		t.Error("a secret is in a request")
	}
}

func ledgerPassword() string { return "fxsec-test-fartex_agents" }

func tableCounts(t *testing.T, w *world) [9]int {
	t.Helper()
	var out [9]int
	for i, q := range []string{
		`SELECT count(*) FROM findings`, `SELECT count(*) FROM finding_occurrences`, `SELECT count(*) FROM entities`, `SELECT count(*) FROM edges`,
		`SELECT count(*) FROM evidence`, `SELECT count(*) FROM custody_events`, `SELECT count(*) FROM collections`,
		`SELECT count(*) FROM audit_log`, `SELECT count(*) FROM jobs WHERE kind <> 'agents.investigate'`,
	} {
		out[i] = countRows(t, w, q)
	}
	return out
}

// An id of another case is "not found", the same as an id that does not exist, and
// no tool takes a case id.
func TestNoToolCanReadAnotherCaseOrTellItApartFromNothing(t *testing.T) {
	w := newWorld(t, "x")
	run, _, err := w.roles.API.StartInvestigation(t.Context(), w.A.Case.ID, "fixture")
	mustDo(t, err)
	if _, started, err := w.roles.Agents.BeginAgentRun(t.Context(), run.ID); err != nil || !started {
		t.Fatalf("start tool fixture: started=%v, err=%v", started, err)
	}
	env := &agents.Env{Store: w.roles.Agents, CaseID: w.A.Case.ID, RunID: run.ID, Limits: agents.DefaultLimits()}
	tools := agents.Tools()
	absent := ledger.NewID()
	type probe struct {
		tool string
		args func(id string, occ int64) map[string]any
	}
	for _, p := range []probe{
		{"get_finding", func(id string, _ int64) map[string]any { return map[string]any{"id": id} }},
		{"list_occurrences", func(id string, _ int64) map[string]any { return map[string]any{"finding_id": id} }},
		{"get_entity", func(id string, _ int64) map[string]any { return map[string]any{"id": id} }},
		{"neighbours", func(id string, _ int64) map[string]any { return map[string]any{"entity_id": id} }},
		{"list_findings", func(id string, _ int64) map[string]any { return map[string]any{"after": id} }},
		{"list_evidence", func(id string, _ int64) map[string]any { return map[string]any{"after": id} }},
		{"list_collections", func(id string, _ int64) map[string]any { return map[string]any{"after": id} }},
		{"timeline", func(_ string, occ int64) map[string]any { return map[string]any{"after": occ} }},
	} {
		ids := map[string]string{
			"get_finding": w.B.Finding, "list_occurrences": w.B.Finding, "get_entity": w.B.Entity, "neighbours": w.B.Entity,
			"list_findings": w.B.Finding, "list_evidence": w.B.Evidence, "list_collections": w.B.Coll, "timeline": "",
		}
		run := func(id string, occ int64) map[string]any {
			raw, _ := json.Marshal(p.args(id, occ))
			var out map[string]any
			res := agents.RunTool(context.Background(), tools, env, p.tool, raw, nil)
			mustDo(t, json.Unmarshal(res.JSON, &out))
			return out
		}
		other, nothing := run(ids[p.tool], w.B.Occurrence), run(absent, 999999999)
		if other["ok"] != false || nothing["ok"] != false || other["error"] != nothing["error"] {
			t.Errorf("%s: another case's id gives %v, a missing id gives %v", p.tool, other, nothing)
		}
		if strings.Contains(string(mustJSON(other)), "SECRETB") {
			t.Errorf("%s leaked case B", p.tool)
		}
	}
	// The same ids of the run's own case work.
	raw, _ := json.Marshal(map[string]any{"id": w.A.Finding})
	if res := agents.RunTool(context.Background(), tools, env, "get_finding", raw, nil); !res.OK {
		t.Errorf("a finding of the case: %s", res.JSON)
	}
}

func mustJSON(v any) []byte { data, _ := json.Marshal(v); return data }

func TestNotesWithBadCitationsAreRejectedAndTheRunGoesOn(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	note := func(id string, cites any) gateway.Block {
		return call(id, "record_note", map[string]any{"text": "A claim.", "certainty": "inferred", "citations": cites})
	}
	one := func(kind, id string) []map[string]string { return []map[string]string{{"kind": kind, "id": id}} }
	twentyOne := make([]map[string]string, 21)
	for i := range twentyOne {
		twentyOne[i] = map[string]string{"kind": "finding", "id": w.A.Finding}
	}
	r.router.AddFunc("cites", scripted(
		turn(10, 5,
			note("b1", one("finding", ledger.NewID())),
			note("b2", one("finding", w.B.Finding)),
			note("b3", one("evidence", w.A.Finding)),
			note("b4", []any{}),
			note("b5", twentyOne),
			note("b6", one("case", w.A.Case.ID)),
			note("b7", one("occurrence", i64(w.B.Occurrence))),
			note("b8", one("entity", "not-an-id"))),
		turn(10, 5, note("g1", one("finding", w.A.Finding))),
		turn(10, 5, say("Done.")),
	))
	run, outcome := r.investigate(w.A, "cites")
	if outcome.Status != "done" {
		t.Fatalf("outcome = %+v", outcome)
	}
	results := toolResults(r.router.Requests()[1])
	for _, id := range []string{"b1", "b2", "b3", "b4", "b5", "b6", "b7", "b8"} {
		env := results[id]
		if env["ok"] != false {
			t.Errorf("%s: a bad note was accepted: %v", id, env)
		}
		if msg, _ := env["error"].(string); msg == "" || strings.Contains(msg, "SECRETB") {
			t.Errorf("%s: error %q", id, msg)
		}
	}
	// A citation of another case gets the same words as one that does not exist.
	if results["b1"]["error"] != results["b2"]["error"] {
		t.Errorf("another case's finding and a missing one differ: %v / %v", results["b2"]["error"], results["b1"]["error"])
	}
	notes, _ := w.roles.Owner.AgentNotes(context.Background(), run.ID)
	if len(notes) != 1 || notes[0].Seq != 1 {
		t.Fatalf("notes = %+v, want only the one valid note", notes)
	}
	good := toolResults(r.router.Requests()[2])["g1"]
	if good["ok"] != true {
		t.Errorf("the valid note after the rejected ones: %v", good)
	}
}

func TestBadArgumentsAndUnknownToolsGetAPlainErrorAndTheRunGoesOn(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	r.router.AddFunc("bad", scripted(
		turn(10, 5,
			call("a1", "list_findings", map[string]any{"limit": "ten"}),
			call("a2", "list_findings", map[string]any{"limit": 5000}),
			call("a3", "list_findings", map[string]any{"limit": 1.5}),
			call("a4", "list_findings", map[string]any{"severity": "catastrophic"}),
			call("a5", "get_finding", map[string]any{}),
			call("a6", "get_finding", map[string]any{"id": "F-0001"}),
			call("a7", "get_finding", map[string]any{"id": strings.ToUpper(w.A.Finding)}),
			call("a8", "timeline", map[string]any{"since": "yesterday"})),
		turn(10, 5,
			call("d2", "case_summary", map[string]any{"extra": 1}),
			call("d4", "list_findings", map[string]any{"limit": 3})),
	))
	run, outcome := r.investigate(w.A, "bad")
	if outcome.Status != "done" {
		t.Fatalf("outcome = %+v", outcome)
	}
	first := toolResults(r.router.Requests()[1])
	for _, id := range []string{"a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8"} {
		if first[id]["ok"] != false || first[id]["error"] == "" {
			t.Errorf("%s: %v", id, first[id])
		}
	}
	second := toolResults(r.router.Requests()[2])
	for _, raw := range []string{`[1,2]`, `null`, `"text"`, `7`, ``, `{"limit":`} {
		res := agents.RunTool(context.Background(), agents.Tools(), &agents.Env{Store: w.roles.Agents, CaseID: w.A.Case.ID, RunID: run.ID, Limits: agents.DefaultLimits()}, "list_findings", json.RawMessage(raw), nil)
		if res.OK && raw != `null` && raw != `` {
			t.Errorf("arguments %q were accepted: %s", raw, res.JSON)
		}
	}
	if second["d2"]["ok"] != false || second["d4"]["ok"] != true {
		t.Errorf("second turn results: %v", second)
	}
	if run.Turns != 3 {
		t.Errorf("turns = %d", run.Turns)
	}
}
