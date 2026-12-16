package ledger_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// agentWorld is two cases with findings, occurrences, entities, edges, evidence and
// a collection each, so that a test can try to read the other case.
type agentWorld struct {
	roles                          *ledgertest.Roles
	caseA, caseB                   ledger.Case
	findingA, findingB             string
	occA, occB                     int64
	evidenceA, evidenceB           string
	entityA, entityB               string
	hostA, hostB                   string
	collectionA, collectionB       string
	operatorID, operatorName       string
	secondFindingA, secondEntityA  string
	eventLogA, eventLogB, plainTxt string
}

func seedWorldCase(t *testing.T, roles *ledgertest.Roles, operatorID, operatorName, title, tag string) (c ledger.Case, finding string, occ int64, evidence, entity, host, collection string) {
	t.Helper()
	ctx := context.Background()
	owner := roles.Owner
	c, err := owner.CreateCase(ctx, operatorID, operatorName, title)
	if err != nil {
		t.Fatal(err)
	}
	owner.SetEvtxCheck(func(_ context.Context, hash string) (bool, error) { return strings.HasPrefix(hash, "ee"), nil })
	item, _, err := owner.AddEvidence(ctx, c.ID, meta(tag+".evtx"), "ee"+hashOf("log " + tag)[2:], 1000)
	if err != nil {
		t.Fatal(err)
	}
	run := begin(t, owner, item.ID)
	m := match("rule-"+tag, 1, "host-"+tag)
	m.Links = []ledger.EntityLink{{Entity: account("corp\\" + tag), Role: "account"}}
	m.Edges = []ledger.EdgeInput{{Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: "corp\\" + tag},
		Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "host-" + tag}, Kind: ledger.EdgeLoggedOnTo}}
	m2 := match("rule-"+tag, 2, "host-"+tag)
	m2.Links, m2.Edges = m.Links, m.Edges
	add(t, owner, run.ID, m, m2)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(owner.QueryRow(ctx, `SELECT id::text FROM findings WHERE case_id = $1`, c.ID).Scan(&finding))
	must(owner.QueryRow(ctx, `SELECT min(id) FROM finding_occurrences WHERE case_id = $1`, c.ID).Scan(&occ))
	must(owner.QueryRow(ctx, `SELECT id::text FROM entities WHERE case_id = $1 AND kind = 'account'`, c.ID).Scan(&entity))
	must(owner.QueryRow(ctx, `SELECT id::text FROM entities WHERE case_id = $1 AND kind = 'host'`, c.ID).Scan(&host))
	evidence = item.ID
	endpoint := seedEndpoint(t, owner, "C.fxag"+tag, "WS-"+tag)
	coll := newCollection(t, owner, c.ID, endpoint.ID)
	return c, finding, occ, evidence, entity, host, coll.ID
}

func seedAgentWorld(t *testing.T) *agentWorld {
	t.Helper()
	roles := ledgertest.OpenRoles(t)
	w := &agentWorld{roles: roles}
	op := seedOperator(t, roles.Owner)
	w.operatorID, w.operatorName = op.ID, op.Name
	w.caseA, w.findingA, w.occA, w.evidenceA, w.entityA, w.hostA, w.collectionA = seedWorldCase(t, roles, op.ID, op.Name, "Case A", "aaaa")
	w.caseB, w.findingB, w.occB, w.evidenceB, w.entityB, w.hostB, w.collectionB = seedWorldCase(t, roles, op.ID, op.Name, "Case B", "bbbb")
	return w
}

func TestStartInvestigationMakesOneActiveRunAndOneJob(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	first, created, err := w.roles.API.StartInvestigation(ctx, w.caseA.ID, "operator")
	if err != nil || !created || first.Status != "queued" || first.Role != "lead_investigator" {
		t.Fatalf("first start = %+v created=%v err=%v", first, created, err)
	}
	second, created, err := w.roles.API.StartInvestigation(ctx, w.caseA.ID, "operator")
	if err != nil || created || second.ID != first.ID {
		t.Fatalf("second start = %+v created=%v err=%v, want the first run", second, created, err)
	}
	other, created, err := w.roles.API.StartInvestigation(ctx, w.caseB.ID, "operator")
	if err != nil || !created || other.ID == first.ID {
		t.Fatalf("another case = %+v created=%v err=%v", other, created, err)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM jobs WHERE kind = $1 AND payload->>'run_id' = $2 AND case_id = $3`, ledger.JobInvestigate, first.ID, w.caseA.ID); n != 1 {
		t.Errorf("jobs for the first run = %d, want 1", n)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM jobs WHERE kind = $1`, ledger.JobInvestigate); n != 2 {
		t.Errorf("investigation jobs = %d, want 2", n)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = 'agent.run'`, w.caseA.ID); n != 1 {
		t.Errorf("agent.run events = %d, want 1", n)
	}
	if _, _, err := w.roles.API.StartInvestigation(ctx, ledger.NewID(), "operator"); !errors.Is(err, ledger.ErrNotFound) {
		t.Errorf("start on an unknown case: %v", err)
	}
	// Two starts at the same moment still give one run.
	done := make(chan ledger.AgentRun, 8)
	for i := 0; i < 8; i++ {
		go func() {
			r, _, err := w.roles.API.StartInvestigation(ctx, w.caseA.ID, "operator")
			if err != nil {
				t.Error(err)
			}
			done <- r
		}()
	}
	for i := 0; i < 8; i++ {
		if r := <-done; r.ID != first.ID {
			t.Errorf("a concurrent start made run %s, want %s", r.ID, first.ID)
		}
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM agent_runs WHERE case_id = $1`, w.caseA.ID); n != 1 {
		t.Errorf("runs of case A = %d", n)
	}
}

func claimRun(t *testing.T, w *agentWorld, caseID string) ledger.AgentRun {
	t.Helper()
	ctx := context.Background()
	run, _, err := w.roles.API.StartInvestigation(ctx, caseID, "operator")
	if err != nil {
		t.Fatal(err)
	}
	job, err := w.roles.Agents.ClaimJob(ctx, []string{ledger.JobInvestigate}, "agents-test")
	if err != nil || job == nil {
		t.Fatalf("ClaimJob = %v %v", job, err)
	}
	var payload struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(job.Payload, &payload); err != nil || payload.RunID != run.ID {
		t.Fatalf("job payload = %s, want run %s", job.Payload, run.ID)
	}
	begun, started, err := w.roles.Agents.BeginAgentRun(ctx, run.ID)
	if err != nil || !started || begun.Status != "running" || begun.StartedAt == nil || begun.GraphVersionRead == nil {
		t.Fatalf("BeginAgentRun = %+v started=%v err=%v", begun, started, err)
	}
	return begun
}

func TestAgentRunStepsNotesAndEventsAreWrittenTogether(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	run := claimRun(t, w, w.caseA.ID)
	var maxEvent int64
	if err := w.roles.Owner.QueryRow(ctx, `SELECT max(id) FROM case_events WHERE case_id = $1 AND type NOT LIKE 'agent.%'`, w.caseA.ID).Scan(&maxEvent); err != nil {
		t.Fatal(err)
	}
	if *run.GraphVersionRead < maxEvent {
		t.Errorf("graph version read = %d, older than the newest case event %d", *run.GraphVersionRead, maxEvent)
	}
	// Beginning a run that is running does not start it again.
	if _, started, err := w.roles.Agents.BeginAgentRun(ctx, run.ID); err != nil || started {
		t.Errorf("second begin: started=%v err=%v", started, err)
	}

	updated, seq, err := w.roles.Agents.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{Kind: "model_turn", Summary: "turn 1", Payload: map[string]any{"a": 1}, TokensIn: 100, TokensOut: 20, Turn: true})
	if err != nil || seq != 1 || updated.TokensIn != 100 || updated.TokensOut != 20 || updated.Turns != 1 {
		t.Fatalf("AddAgentStep = %+v seq=%d err=%v", updated, seq, err)
	}
	updated, seq, err = w.roles.Agents.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{Kind: "tool_call", Summary: "list_findings", Payload: map[string]any{}})
	if err != nil || seq != 2 || updated.Turns != 1 || updated.TokensIn != 100 {
		t.Fatalf("second step = %+v seq=%d err=%v", updated, seq, err)
	}
	if _, _, err := w.roles.Agents.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{Kind: "nonsense", Summary: "x"}); err == nil {
		t.Error("a step of an unknown kind was accepted")
	}

	// A note with real citations of its own case.
	note, created, err := w.roles.Agents.RecordAgentNote(ctx, run.ID, ledger.NoteInput{
		CallID: "call-1", Text: "A command ran on the host.", Certainty: "observed",
		Citations: []ledger.Citation{{Kind: "finding", ID: w.findingA}, {Kind: "occurrence", ID: strconv.FormatInt(w.occA, 10)},
			{Kind: "evidence", ID: w.evidenceA}, {Kind: "entity", ID: w.entityA}}})
	if err != nil || !created || note.Seq != 1 || len(note.Citations) != 4 {
		t.Fatalf("RecordAgentNote = %+v created=%v err=%v", note, created, err)
	}
	// The same call again stores nothing twice.
	again, created, err := w.roles.Agents.RecordAgentNote(ctx, run.ID, ledger.NoteInput{
		CallID: "call-1", Text: "A command ran on the host.", Certainty: "observed", Citations: []ledger.Citation{{Kind: "finding", ID: w.findingA}}})
	if err != nil || created || again.ID != note.ID {
		t.Fatalf("repeat = %+v created=%v err=%v", again, created, err)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM agent_notes WHERE run_id = $1`, run.ID); n != 1 {
		t.Errorf("notes = %d, want 1", n)
	}
	// The note, its step and its event are all there.
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM agent_steps WHERE run_id = $1 AND kind = 'note'`, run.ID); n != 1 {
		t.Errorf("note steps = %d, want 1", n)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = 'agent.note'`, w.caseA.ID); n != 1 {
		t.Errorf("agent.note events = %d, want 1", n)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = 'agent.step'`, w.caseA.ID); n < 3 {
		t.Errorf("agent.step events = %d, want at least 3", n)
	}

	// The run ends once, and nothing is written after the end.
	ended, err := w.roles.Agents.FinishAgentRun(ctx, run.ID, "done", "finished", "The investigation finished.")
	if err != nil || ended.Status != "done" || ended.FinishedAt == nil {
		t.Fatalf("FinishAgentRun = %+v %v", ended, err)
	}
	if _, err := w.roles.Agents.FinishAgentRun(ctx, run.ID, "failed", "internal", "x"); !errors.Is(err, ledger.ErrAgentRunNotActive) {
		t.Errorf("second finish: %v", err)
	}
	if _, _, err := w.roles.Agents.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{Kind: "error", Summary: "late"}); !errors.Is(err, ledger.ErrAgentRunNotActive) {
		t.Errorf("step after the end: %v", err)
	}
	if _, _, err := w.roles.Agents.RecordAgentNote(ctx, run.ID, ledger.NoteInput{CallID: "call-9", Text: "late", Certainty: "observed",
		Citations: []ledger.Citation{{Kind: "finding", ID: w.findingA}}}); !errors.Is(err, ledger.ErrAgentRunNotActive) {
		t.Errorf("note after the end: %v", err)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = 'agent.run'`, w.caseA.ID); n != 3 {
		t.Errorf("agent.run events = %d, want queued, running and done", n)
	}
	// With the run over, a new one may start.
	if _, created, err := w.roles.API.StartInvestigation(ctx, w.caseA.ID, "operator"); err != nil || !created {
		t.Errorf("a new run after the end: created=%v err=%v", created, err)
	}
}

func TestANoteWithABadCitationIsRejectedAndNothingIsWritten(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	run := claimRun(t, w, w.caseA.ID)
	stepsBefore := count(t, w.roles.Owner, `SELECT count(*) FROM agent_steps WHERE run_id = $1`, run.ID)
	eventsBefore := count(t, w.roles.Owner, `SELECT count(*) FROM case_events WHERE case_id = $1`, w.caseA.ID)
	good := ledger.Citation{Kind: "finding", ID: w.findingA}
	bad := map[string][]ledger.Citation{
		"none":                  nil,
		"unknown finding":       {good, {Kind: "finding", ID: ledger.NewID()}},
		"finding of case B":     {{Kind: "finding", ID: w.findingB}},
		"evidence of case B":    {good, {Kind: "evidence", ID: w.evidenceB}},
		"entity of case B":      {good, {Kind: "entity", ID: w.entityB}},
		"occurrence of case B":  {good, {Kind: "occurrence", ID: strconv.FormatInt(w.occB, 10)}},
		"unknown occurrence":    {good, {Kind: "occurrence", ID: "99999999"}},
		"occurrence not number": {good, {Kind: "occurrence", ID: "1; DROP TABLE findings"}},
		"id is not an id":       {{Kind: "finding", ID: "F-0001"}},
		"unknown kind":          {good, {Kind: "case", ID: w.caseA.ID}},
		"collection is no kind": {good, {Kind: "collection", ID: w.collectionA}},
		"too many":              repeatCitation(good, 21),
		"the kind is wrong":     {{Kind: "evidence", ID: w.findingA}},
	}
	for name, citations := range bad {
		t.Run(name, func(t *testing.T) {
			_, _, err := w.roles.Agents.RecordAgentNote(ctx, run.ID, ledger.NoteInput{CallID: "call-bad-" + strings.ReplaceAll(name, " ", "-"), Text: "claim", Certainty: "observed", Citations: citations})
			var cite *ledger.CitationError
			if !errors.As(err, &cite) {
				t.Fatalf("err = %v, want a CitationError", err)
			}
		})
	}
	if _, _, err := w.roles.Agents.RecordAgentNote(ctx, run.ID, ledger.NoteInput{CallID: "c", Text: "x", Certainty: "certain", Citations: []ledger.Citation{good}}); err == nil {
		t.Error("an unknown certainty was accepted")
	}
	if _, _, err := w.roles.Agents.RecordAgentNote(ctx, run.ID, ledger.NoteInput{CallID: "c", Text: "  ", Certainty: "observed", Citations: []ledger.Citation{good}}); err == nil {
		t.Error("an empty note was accepted")
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM agent_notes WHERE run_id = $1`, run.ID); n != 0 {
		t.Errorf("notes after rejections = %d", n)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM agent_steps WHERE run_id = $1`, run.ID); n != stepsBefore {
		t.Errorf("rejections wrote %d steps", n-stepsBefore)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM case_events WHERE case_id = $1`, w.caseA.ID); n != eventsBefore {
		t.Errorf("rejections wrote %d events", n-eventsBefore)
	}
}

func repeatCitation(c ledger.Citation, n int) []ledger.Citation {
	out := make([]ledger.Citation, n)
	for i := range out {
		out[i] = c
	}
	return out
}

// Every read is scoped to the case that the run belongs to. An id of another case
// is "not found", the same as an id that does not exist.
func TestAgentReadsAreScopedToTheCase(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	db := w.roles.Agents

	ctx = ledger.WithLegacyRun(ctx, claimRun(t, w, w.caseA.ID).ID)
	summary, err := db.AgentCaseSummary(ctx, w.caseA.ID)
	if err != nil || summary.Ref != w.caseA.Ref || summary.Findings != 1 || summary.Evidence != 1 || summary.Collections != 1 {
		t.Fatalf("summary = %+v %v", summary, err)
	}
	if _, err := db.AgentCaseSummary(ctx, ledger.NewID()); !errors.Is(err, ledger.ErrNotFound) {
		t.Errorf("summary of an unknown case: %v", err)
	}

	findings, more, err := db.AgentFindings(ctx, w.caseA.ID, ledger.AgentFindingsQuery{Limit: 10})
	if err != nil || more || len(findings) != 1 || findings[0].ID != w.findingA {
		t.Fatalf("findings = %+v more=%v err=%v", findings, more, err)
	}
	if _, _, err := db.AgentFindings(ctx, w.caseA.ID, ledger.AgentFindingsQuery{After: w.findingB, Limit: 10}); !errors.Is(err, ledger.ErrBadCursor) {
		t.Errorf("a cursor from case B: %v", err)
	}
	if _, _, err := db.AgentFindings(ctx, w.caseA.ID, ledger.AgentFindingsQuery{Severity: "catastrophic", Limit: 10}); err == nil {
		t.Error("an unknown severity was accepted")
	}

	if f, err := db.AgentFinding(ctx, w.caseA.ID, w.findingA); err != nil || f.ID != w.findingA || len(f.Evidence) != 1 || len(f.Entities) < 2 {
		t.Fatalf("finding = %+v %v", f, err)
	}
	if _, err := db.AgentFinding(ctx, w.caseA.ID, w.findingB); !errors.Is(err, ledger.ErrNotFound) {
		t.Errorf("finding of case B: %v", err)
	}
	if _, err := db.AgentFinding(ctx, w.caseA.ID, ledger.NewID()); !errors.Is(err, ledger.ErrNotFound) {
		t.Errorf("unknown finding: %v", err)
	}

	occ, more, err := db.AgentOccurrences(ctx, w.caseA.ID, w.findingA, 0, 1)
	if err != nil || !more || len(occ) != 1 || occ[0].ID != w.occA {
		t.Fatalf("occurrences = %+v more=%v err=%v", occ, more, err)
	}
	if _, _, err := db.AgentOccurrences(ctx, w.caseA.ID, w.findingB, 0, 10); !errors.Is(err, ledger.ErrNotFound) {
		t.Errorf("occurrences of a finding of case B: %v", err)
	}

	if e, err := db.AgentEntity(ctx, w.caseA.ID, w.entityA); err != nil || e.ID != w.entityA || e.Findings != 1 {
		t.Fatalf("entity = %+v %v", e, err)
	}
	if _, err := db.AgentEntity(ctx, w.caseA.ID, w.entityB); !errors.Is(err, ledger.ErrNotFound) {
		t.Errorf("entity of case B: %v", err)
	}

	neighbours, _, err := db.AgentNeighbours(ctx, w.caseA.ID, w.entityA, "", 10)
	if err != nil || len(neighbours) != 1 || neighbours[0].Other.ID != w.hostA || neighbours[0].Direction != "out" {
		t.Fatalf("neighbours = %+v %v", neighbours, err)
	}
	if _, _, err := db.AgentNeighbours(ctx, w.caseA.ID, w.entityB, "", 10); !errors.Is(err, ledger.ErrNotFound) {
		t.Errorf("neighbours of an entity of case B: %v", err)
	}

	timeline, _, err := db.AgentTimeline(ctx, w.caseA.ID, ledger.AgentTimelineQuery{Limit: 10})
	if err != nil || len(timeline) != 2 {
		t.Fatalf("timeline = %+v %v", timeline, err)
	}
	for _, o := range timeline {
		if o.FindingID != w.findingA {
			t.Errorf("the timeline of case A holds an occurrence of finding %s", o.FindingID)
		}
	}
	page, more, err := db.AgentTimeline(ctx, w.caseA.ID, ledger.AgentTimelineQuery{Limit: 1})
	if err != nil || !more || len(page) != 1 {
		t.Fatalf("page 1 = %+v more=%v %v", page, more, err)
	}
	rest, more, err := db.AgentTimeline(ctx, w.caseA.ID, ledger.AgentTimelineQuery{After: page[0].ID, Limit: 5})
	if err != nil || more || len(rest) != 1 || rest[0].ID == page[0].ID {
		t.Fatalf("page 2 = %+v more=%v %v", rest, more, err)
	}
	if _, _, err := db.AgentTimeline(ctx, w.caseA.ID, ledger.AgentTimelineQuery{After: w.occB, Limit: 5}); !errors.Is(err, ledger.ErrBadCursor) {
		t.Errorf("a timeline cursor from case B: %v", err)
	}

	ev, _, err := db.AgentEvidenceList(ctx, w.caseA.ID, "", 10)
	if err != nil || len(ev) != 1 || ev[0].ID != w.evidenceA || !ev[0].EventLog {
		t.Fatalf("evidence = %+v %v", ev, err)
	}
	if _, _, err := db.AgentEvidenceList(ctx, w.caseA.ID, w.evidenceB, 10); !errors.Is(err, ledger.ErrBadCursor) {
		t.Errorf("an evidence cursor from case B: %v", err)
	}
	cols, _, err := db.AgentCollectionList(ctx, w.caseA.ID, "", 10)
	if err != nil || len(cols) != 1 || cols[0].ID != w.collectionA || cols[0].EndpointHostname != "WS-aaaa" {
		t.Fatalf("collections = %+v %v", cols, err)
	}
	if _, _, err := db.AgentCollectionList(ctx, w.caseA.ID, w.collectionB, 10); !errors.Is(err, ledger.ErrBadCursor) {
		t.Errorf("a collection cursor from case B: %v", err)
	}
}

func TestAgentCaseChangedIgnoresItsOwnEvents(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	run := claimRun(t, w, w.caseA.ID)
	if _, _, err := w.roles.Agents.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{Kind: "tool_call", Summary: "x"}); err != nil {
		t.Fatal(err)
	}
	changed, _, err := w.roles.Agents.AgentCaseChanged(ledger.WithLegacyRun(ctx, run.ID), w.caseA.ID, *run.GraphVersionRead)
	if err != nil || changed {
		t.Fatalf("changed = %v %v after only agent events", changed, err)
	}
	// A new finding in the case is a change.
	mustExec(t, w.roles.Owner, `INSERT INTO case_events (case_id, at, type, payload) VALUES ($1, now(), 'finding.recorded', '{}')`, w.caseA.ID)
	changed, now, err := w.roles.Agents.AgentCaseChanged(ledger.WithLegacyRun(ctx, run.ID), w.caseA.ID, *run.GraphVersionRead)
	if err != nil || !changed || now <= *run.GraphVersionRead {
		t.Fatalf("changed = %v now=%d %v after a finding", changed, now, err)
	}
}

func TestOperatorStopIsRecordedByTheApi(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	run := claimRun(t, w, w.caseA.ID)
	stopped, err := w.roles.API.RequestAgentStop(ctx, run.ID)
	if err != nil || stopped.StopRequestedAt == nil {
		t.Fatalf("RequestAgentStop = %+v %v", stopped, err)
	}
	seen, err := w.roles.Agents.GetAgentRun(ctx, run.ID)
	if err != nil || seen.StopRequestedAt == nil {
		t.Fatalf("the investigator does not see the stop: %+v %v", seen, err)
	}
	if _, err := w.roles.Agents.FinishAgentRun(ctx, run.ID, "stopped", "operator_stop", "An operator stopped the investigation."); err != nil {
		t.Fatal(err)
	}
	if _, err := w.roles.API.RequestAgentStop(ctx, run.ID); !errors.Is(err, ledger.ErrAgentRunNotActive) {
		t.Errorf("a stop for a run that ended: %v", err)
	}
	if _, err := w.roles.API.RequestAgentStop(ctx, ledger.NewID()); !errors.Is(err, ledger.ErrNotFound) {
		t.Errorf("a stop for an unknown run: %v", err)
	}
}

func TestAPoisonInvestigationJobFailsItsRun(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	run, _, err := w.roles.API.StartInvestigation(ctx, w.caseA.ID, "operator")
	if err != nil {
		t.Fatal(err)
	}
	oldTimeout, oldAttempts := ledger.JobVisibilityTimeout, ledger.MaxJobAttempts
	ledger.JobVisibilityTimeout, ledger.MaxJobAttempts = 50*time.Millisecond, 2
	defer func() { ledger.JobVisibilityTimeout, ledger.MaxJobAttempts = oldTimeout, oldAttempts }()
	for i := 0; i < 2; i++ {
		job, err := w.roles.Agents.ClaimJob(ctx, []string{ledger.JobInvestigate}, "agents-test")
		if err != nil || job == nil {
			t.Fatalf("claim %d = %v %v", i+1, job, err)
		}
		time.Sleep(80 * time.Millisecond)
	}
	if job, err := w.roles.Agents.ClaimJob(ctx, []string{ledger.JobInvestigate}, "agents-test"); err != nil || job != nil {
		t.Fatalf("a job past its attempts was claimed: %v %v", job, err)
	}
	got, err := w.roles.Agents.GetAgentRun(ctx, run.ID)
	if err != nil || got.Status != "failed" || got.StopReason == "" || got.Message == "" {
		t.Fatalf("run = %+v %v", got, err)
	}
	if _, created, err := w.roles.API.StartInvestigation(ctx, w.caseA.ID, "operator"); err != nil || !created {
		t.Errorf("a new run after the poison one: created=%v %v", created, err)
	}
}

// A note, its step and its event are written in one transaction. If the last of
// the three fails, the first two are not left behind, and the run goes on.
func TestANoteIsWrittenWholeOrNotAtAll(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	run := claimRun(t, w, w.caseA.ID)
	if _, err := w.roles.Owner.Exec(ctx, `CREATE FUNCTION fx_fail_note() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.type = 'agent.note' THEN RAISE EXCEPTION 'injected failure'; END IF; RETURN NEW; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.roles.Owner.Exec(ctx, `CREATE TRIGGER fx_fail_note BEFORE INSERT ON case_events FOR EACH ROW EXECUTE FUNCTION fx_fail_note()`); err != nil {
		t.Fatal(err)
	}
	counts := func() [3]int {
		return [3]int{
			count(t, w.roles.Owner, `SELECT count(*) FROM agent_notes WHERE run_id = $1`, run.ID),
			count(t, w.roles.Owner, `SELECT count(*) FROM agent_steps WHERE run_id = $1`, run.ID),
			count(t, w.roles.Owner, `SELECT count(*) FROM case_events WHERE case_id = $1`, w.caseA.ID),
		}
	}
	before := counts()
	in := ledger.NoteInput{CallID: "call-whole", Text: "A claim.", Certainty: "observed", Citations: []ledger.Citation{{Kind: "finding", ID: w.findingA}}}
	if _, _, err := w.roles.Agents.RecordAgentNote(ctx, run.ID, in); err == nil {
		t.Fatal("the note was stored although its event failed")
	}
	if after := counts(); after != before {
		t.Fatalf("a failed note left rows behind: before %v, after %v", before, after)
	}
	// With the fault gone, the same call stores the note, once, even when it is repeated.
	if _, err := w.roles.Owner.Exec(ctx, `DROP TRIGGER fx_fail_note ON case_events`); err != nil {
		t.Fatal(err)
	}
	first, created, err := w.roles.Agents.RecordAgentNote(ctx, run.ID, in)
	if err != nil || !created {
		t.Fatalf("RecordAgentNote = %v %v", created, err)
	}
	again, created, err := w.roles.Agents.RecordAgentNote(ctx, run.ID, in)
	if err != nil || created || again.Seq != first.Seq {
		t.Fatalf("a repeated call gave %+v created=%v err=%v", again, created, err)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM agent_notes WHERE run_id = $1`, run.ID); n != 1 {
		t.Errorf("%d notes", n)
	}
}
