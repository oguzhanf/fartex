package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
)

func TestInvestigationStartAndStopAndLiveCaseEvent(t *testing.T) {
	fastStream(t)
	f := newDBFixture(t)
	f.server.backend.ModelStatusDir = t.TempDir()
	f.start(10*time.Second, 10*time.Second)
	caseID := f.createCase("Investigate")["id"].(string)
	collection := "/api/v1/cases/" + caseID + "/investigations"
	unknown := "/api/v1/cases/" + ledger.NewID()
	assertError(t, f.postJSON(unknown+"/investigations", ""), http.StatusNotFound, "not_found")
	assertError(t, f.do("GET", unknown+"/investigations", nil, ""), http.StatusNotFound, "not_found")
	assertError(t, f.do("GET", unknown+"/notes", nil, ""), http.StatusNotFound, "not_found")
	publicRun := "/api/v1/investigations/" + ledger.NewID()
	assertError(t, f.do("GET", publicRun, nil, ""), http.StatusNotFound, "not_found")
	assertError(t, f.postJSON(publicRun+"/stop", ""), http.StatusNotFound, "not_found")
	assertError(t, f.postJSON(collection, ""), http.StatusConflict, "model_not_configured")
	if page := mustJSON(t, f, collection); len(list(t, page, "items")) != 0 || page["next_cursor"] != nil {
		t.Fatalf("empty investigation list = %v", page)
	}
	if page := mustJSON(t, f, "/api/v1/cases/"+caseID+"/notes"); len(list(t, page, "items")) != 0 || page["next_cursor"] != nil {
		t.Fatalf("empty note list = %v", page)
	}
	putModelStatus(t, f.server.backend.ModelStatusDir, modelStatusFixture)
	for _, invalid := range []string{`{"extra":null}`, "null", "[]", "{} {}", "{", strings.Repeat(" ", (64<<10)+1)} {
		assertError(t, f.postJSON(collection, invalid), http.StatusBadRequest, "bad_request")
	}
	if n := f.count(`SELECT count(*) FROM agent_runs`); n != 0 {
		t.Fatalf("refused requests wrote %d runs", n)
	}
	if n := f.count(`SELECT count(*) FROM jobs WHERE kind = 'agents.investigate'`); n != 0 {
		t.Fatalf("refused requests queued %d jobs", n)
	}

	stream := f.openStream(caseID, "")
	defer stream.cancel()
	if event, ok := stream.next(t, 3*time.Second); !ok || event.Type != "case.created" {
		t.Fatalf("first stream event = %+v (%v)", event, ok)
	}
	response := f.postJSON(collection, `{ }`)
	if response.Code != http.StatusCreated {
		t.Fatalf("start = %d %s", response.Code, response.Body)
	}
	run := decodeJSON(t, response)
	id := run["id"].(string)
	if len(run) != 18 || run["model_family"] != nil || run["model_id"] != nil || run["case_id"] != caseID || run["status"] != "queued" || run["active"] != true ||
		run["role"] != "lead_investigator" || run["requested_by"] != "operator" || run["stop_requested_at"] != nil ||
		run["graph_version_read"] != nil || run["turns"] != float64(0) || run["tokens_in"] != float64(0) ||
		run["tokens_out"] != float64(0) || run["started_at"] != nil || run["finished_at"] != nil {
		t.Fatalf("queued run = %v", run)
	}
	event, ok := stream.next(t, 3*time.Second)
	var data map[string]any
	if !ok || event.Type != "agent.run" || event.ID <= 0 || json.Unmarshal([]byte(event.Data), &data) != nil ||
		len(data) != 6 || data["run_id"] != id || data["status"] != "queued" || data["stop_reason"] != "" ||
		data["turns"] != float64(0) || data["tokens_in"] != float64(0) || data["tokens_out"] != float64(0) {
		t.Fatalf("live event = %+v (%v), data = %v", event, ok, data)
	}
	response = f.postJSON(collection, "")
	if response.Code != http.StatusOK || decodeJSON(t, response)["id"] != id ||
		f.count(`SELECT count(*) FROM jobs WHERE kind = 'agents.investigate'`) != 1 ||
		f.count(`SELECT count(*) FROM case_events WHERE type = 'agent.run'`) != 1 {
		t.Fatalf("repeat start = %d %s", response.Code, response.Body)
	}

	path := "/api/v1/investigations/" + id
	detail := mustJSON(t, f, path)
	steps := detail["steps"].(map[string]any)
	if detail["run"].(map[string]any)["id"] != id || len(list(t, detail, "notes")) != 0 ||
		len(list(t, steps, "items")) != 0 || steps["next_cursor"] != nil {
		t.Fatalf("empty detail = %v", detail)
	}
	response = f.postJSON(path+"/stop", "")
	if response.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", response.Code, response.Body)
	}
	// No worker has taken the run (the investigation service is not running in this
	// test), so the cancel ends it at once: stopped, with the reason operator_stop.
	stopped := decodeJSON(t, response)
	if stopped["active"] != false || stopped["stop_requested_at"] == nil || stopped["status"] != "stopped" || stopped["stop_reason"] != "operator_stop" ||
		stopped["finished_at"] == nil || stopped["message"] != ledger.MessageCancelledBeforeStart {
		t.Fatalf("stop request = %v", stopped)
	}
	if f.count(`SELECT count(*) FROM case_events WHERE type = 'agent.run' AND payload->>'status' = 'stopped'`) != 1 {
		t.Fatal("the cancel wrote no agent.run event for the stopped run")
	}
	response = f.postJSON(path+"/stop", "")
	assertError(t, response, http.StatusConflict, "investigation_not_active")
	if message := decodeJSON(t, response)["message"]; message != "This investigation has already ended." {
		t.Errorf("stop message = %q", message)
	}
}

func TestInvestigationPagesAndCaseScopedCitationLabels(t *testing.T) {
	f := newDBFixture(t)
	oldRuns, oldSteps, oldNotes := investigationsPageSize, stepsPageSize, investigationNotesPageSize
	investigationsPageSize, stepsPageSize, investigationNotesPageSize = 1, 1, 1
	t.Cleanup(func() {
		investigationsPageSize, stepsPageSize, investigationNotesPageSize = oldRuns, oldSteps, oldNotes
	})
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.db.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	caseID := f.createCase("Investigation pages")["id"].(string)
	otherID := f.createCase("Another case")["id"].(string)
	evidence := f.logEvidence(caseID, "Security\u202e.evtx")
	foreign := f.logEvidence(otherID, "Other case file.evtx")
	detection := f.beginRun(evidence.ID)
	f.addMatches(detection.ID, match("one", "Finding\u202e title", "high", 1, "host1"))
	base := "/api/v1/cases/" + caseID
	finding := list(t, mustJSON(t, f, base+"/findings"), "items")[0].(map[string]any)
	findingID, ref := finding["id"].(string), finding["ref"].(string)
	entityID := finding["host"].(map[string]any)["id"].(string)
	findingPath := "/api/v1/findings/" + findingID
	occ := list(t, mustJSON(t, f, findingPath+"/occurrences"), "items")[0].(map[string]any)
	occurrenceID := strconv.FormatInt(int64(occ["id"].(float64)), 10)

	const (
		runA  = "11111111-1111-4111-8111-111111111111"
		runB  = "22222222-2222-4222-8222-222222222222"
		noteA = "33333333-3333-4333-8333-333333333333"
		noteB = "44444444-4444-4444-8444-444444444444"
	)
	// Run A records its model. Run B is an old run: it has none (null), and so does its note.
	for _, seed := range []struct{ id, family, model any }{{runA, "anthropic", "claude-opus-5-5"}, {runB, nil, nil}} {
		exec(`INSERT INTO agent_runs (id, case_id, requested_by, status, created_at, finished_at, message, model_family, model_id)
			VALUES ($1, $2, 'operator', 'done', $3, $3, $4, $5, $6)`, seed.id, caseID, t0, "Ended\u202e.", seed.family, seed.model)
	}
	exec(`INSERT INTO agent_steps (run_id, seq, kind, summary, payload, tokens_in, tokens_out, at)
		VALUES ($1, 1, 'tool_result', $2, $3, 3, 0, $5), ($1, 2, 'error', 'Large payload', $4, 0, 1, $5)`,
		runA, "Trace\u202e.", `{"nested":["value\u202e",9007199254740993]}`, jsonString(strings.Repeat("x", 33<<10)), t0)
	missing := ledger.NewID()
	citations, err := json.Marshal([]ledger.Citation{
		{Kind: ledger.CiteFinding, ID: findingID},
		{Kind: ledger.CiteEntity, ID: entityID},
		{Kind: ledger.CiteEvidence, ID: evidence.ID},
		{Kind: ledger.CiteOccurrence, ID: occurrenceID},
		{Kind: ledger.CiteEvidence, ID: foreign.ID},
		{Kind: ledger.CiteFinding, ID: missing},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Seed the unresolved cases directly. The note writer refuses them.
	for _, note := range []struct{ id, run string }{{noteA, runA}, {noteB, runB}} {
		exec(`INSERT INTO agent_notes (id, case_id, run_id, seq, call_id, text, certainty, citations, created_at)
			VALUES ($1, $2, $3, 1, 'call', $4, 'observed', $5, $6)`,
			note.id, caseID, note.run, "Note\u202e.", citations, t0)
	}
	next := func(body map[string]any) string {
		t.Helper()
		cursor, _ := body["next_cursor"].(string)
		if cursor == "" {
			t.Fatalf("missing cursor in %v", body)
		}
		return "?cursor=" + url.QueryEscape(cursor)
	}

	runPath := base + "/investigations"
	first := mustJSON(t, f, runPath)
	if latest := list(t, first, "items")[0].(map[string]any); latest["id"] != runB || latest["model_family"] != nil || latest["model_id"] != nil || latest["active"] != false || latest["message"] != `Ended\u202e.` {
		t.Fatalf("first run = %v", latest)
	}
	runCursor := next(first)
	second := mustJSON(t, f, runPath+runCursor)
	if oldest := list(t, second, "items")[0].(map[string]any); oldest["id"] != runA || oldest["model_family"] != "anthropic" || oldest["model_id"] != "claude-opus-5-5" || second["next_cursor"] != nil {
		t.Fatalf("last run page = %v", second)
	}
	assertError(t, f.do("GET", "/api/v1/cases/"+otherID+"/investigations"+runCursor, nil, ""), 400, "bad_request")

	notePath := base + "/notes"
	first = mustJSON(t, f, notePath)
	note := list(t, first, "items")[0].(map[string]any)
	if len(note) != 10 || note["model_family"] != "anthropic" || note["model_id"] != "claude-opus-5-5" || note["id"] != noteA || note["case_id"] != caseID || note["run_id"] != runA ||
		note["text"] != `Note\u202e.` || note["seq"] != float64(1) || note["certainty"] != "observed" || note["created_at"] == nil {
		t.Fatalf("first note = %v", note)
	}
	links := list(t, note, "citations")
	if len(links) != 6 {
		t.Fatalf("citations = %v", links)
	}
	for i, want := range []map[string]any{
		{"kind": "finding", "id": findingID, "label": ref + ` Finding\u202e title`, "href": findingPath, "ref": ref},
		{"kind": "entity", "id": entityID, "label": "HOST1", "href": "/api/v1/entities/" + entityID, "entity_kind": "host"},
		{"kind": "evidence", "id": evidence.ID, "label": `Security\u202e.evtx`, "href": "/api/v1/evidence/" + evidence.ID},
		{"kind": "occurrence", "id": occurrenceID, "label": ref + " occurrence", "href": findingPath + "/occurrences", "finding_id": findingID, "finding_ref": ref},
		{"kind": "evidence", "id": foreign.ID, "label": "Item no longer available", "href": nil},
		{"kind": "finding", "id": missing, "label": "Item no longer available", "href": nil},
	} {
		got := links[i].(map[string]any)
		for key, value := range want {
			if got[key] != value {
				t.Errorf("citation %d %s = %v, want %v", i, key, got[key], value)
			}
		}
		if len(got) != len(want) {
			t.Errorf("citation %d = %v, want exactly %v", i, got, want)
		}
	}
	noteCursor := next(first)
	second = mustJSON(t, f, notePath+noteCursor)
	if last := list(t, second, "items")[0].(map[string]any); last["id"] != noteB || last["run_id"] != runB || last["model_family"] != nil || last["model_id"] != nil || second["next_cursor"] != nil {
		t.Fatalf("last note page = %v", second)
	}
	assertError(t, f.do("GET", notePath+runCursor, nil, ""), 400, "bad_request")
	assertError(t, f.do("GET", "/api/v1/cases/"+otherID+"/notes"+noteCursor, nil, ""), 400, "bad_request")
	response := f.do("GET", notePath+"?cursor=broken", nil, "")
	assertError(t, response, 400, "bad_request")
	if message := decodeJSON(t, response)["message"]; message != cursorMessage {
		t.Errorf("cursor message = %q", message)
	}
	assertError(t, f.do("GET", runPath+"?cursor=x&cursor=y", nil, ""), 400, "bad_request")

	detailPath := "/api/v1/investigations/" + runA
	detail := mustJSON(t, f, detailPath)
	if notes := list(t, detail, "notes"); len(notes) != 1 || notes[0].(map[string]any)["id"] != noteA || notes[0].(map[string]any)["model_id"] != "claude-opus-5-5" || detail["run"].(map[string]any)["model_id"] != "claude-opus-5-5" {
		t.Fatalf("detail notes = %v", notes)
	}
	stepPage := detail["steps"].(map[string]any)
	step := list(t, stepPage, "items")[0].(map[string]any)
	if len(step) != 9 || step["seq"] != float64(1) || step["run_id"] != runA || step["summary"] != `Trace\u202e.` ||
		step["kind"] != "tool_result" || step["tokens_in"] != float64(3) || step["at"] == nil ||
		step["payload"].(map[string]any)["nested"].([]any)[0] != `value\u202e` {
		t.Fatalf("first step = %v", step)
	}
	stepCursor := next(stepPage)
	detail = mustJSON(t, f, detailPath+stepCursor)
	stepPage = detail["steps"].(map[string]any)
	step = list(t, stepPage, "items")[0].(map[string]any)
	truncated := step["payload"].(map[string]any)
	if stepPage["next_cursor"] != nil || step["seq"] != float64(2) || step["payload_bytes"] != float64((33<<10)+2) ||
		len(truncated) != 2 || truncated["truncated"] != true || truncated["bytes"] != step["payload_bytes"] {
		t.Fatalf("last step = %v, cursor = %v", step, stepPage["next_cursor"])
	}
	assertError(t, f.do("GET", "/api/v1/investigations/"+runB+stepCursor, nil, ""), 400, "bad_request")
	assertError(t, f.do("GET", detailPath+"?cursor="+encodeCursor(runA, "2147483648"), nil, ""), 400, "bad_request")
}

func TestInvestigationDetailCapsNotesAtFiveHundred(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Many notes")["id"].(string)
	evidence := f.logEvidence(caseID, "Security.evtx")
	run, _, err := f.db.StartInvestigation(t.Context(), caseID, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(t.Context(), `INSERT INTO agent_notes (id, case_id, run_id, seq, call_id, text, certainty, citations)
		SELECT gen_random_uuid(), $1, $2, n, 'call-' || n, 'Note ' || n, 'possible',
			jsonb_build_array(jsonb_build_object('kind', 'evidence', 'id', $3::text))
		FROM generate_series(1, 501) n`, caseID, run.ID, evidence.ID); err != nil {
		t.Fatal(err)
	}
	notes := list(t, mustJSON(t, f, "/api/v1/investigations/"+run.ID), "notes")
	if len(notes) != 500 || notes[0].(map[string]any)["seq"] != float64(1) || notes[499].(map[string]any)["seq"] != float64(500) {
		t.Fatalf("detail has %d notes, want the first 500", len(notes))
	}
}
