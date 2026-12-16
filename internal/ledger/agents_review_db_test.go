package ledger_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// Tests for the findings of the independent review of the investigator (migration
// 0012_agents_review.sql). Each one tries to do what the review showed a role could
// do, through the role itself, and expects the database to refuse.

// refusedWith expects the statement to fail with the SQLSTATE.
func refusedWith(t *testing.T, db *ledger.DB, label, code, statement string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := db.Exec(ctx, statement, args...)
	if err == nil {
		t.Errorf("%s: the statement was allowed", label)
		return
	}
	if got := sqlState(err); got != code {
		t.Errorf("%s: SQLSTATE %q (%v), want %s", label, got, err, code)
	}
}

func insertJob(t *testing.T, db *ledger.DB, kind, status string, finishedAgo time.Duration) string {
	t.Helper()
	id := ledger.NewID()
	if finishedAgo > 0 {
		mustExec(t, db, `INSERT INTO jobs (id, kind, payload, status, finished_at) VALUES ($1, $2, '{}', $3, now() - make_interval(secs => $4))`,
			id, kind, status, finishedAgo.Seconds())
	} else {
		mustExec(t, db, `INSERT INTO jobs (id, kind, payload, status) VALUES ($1, $2, '{}', $3)`, id, kind, status)
	}
	return id
}

// Review item 1: the collector may delete only what EnsurePeriodicJob deletes, a
// finished sync job that is more than an hour old.
func TestCollectorCanDeleteOnlyItsOwnOldFinishedSyncJobs(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	ctx := context.Background()
	collector, owner := roles.Collector, roles.Owner
	cannot := map[string]string{
		"a detect job":                    insertJob(t, owner, ledger.JobDetect, "done", 3*time.Hour),
		"an investigation job":            insertJob(t, owner, ledger.JobInvestigate, "done", 3*time.Hour),
		"a collect job":                   insertJob(t, owner, ledger.JobCollect, "done", 3*time.Hour),
		"a queued sync job":               insertJob(t, owner, ledger.JobSync, "queued", 0),
		"a running sync job":              insertJob(t, owner, ledger.JobSync, "running", 0),
		"a failed sync job":               insertJob(t, owner, ledger.JobSync, "failed", 3*time.Hour),
		"a sync job done a minute ago":    insertJob(t, owner, ledger.JobSync, "done", time.Minute),
		"a sync job done with no time":    insertJob(t, owner, ledger.JobSync, "done", 0),
		"a job of another sync-like kind": insertJob(t, owner, "collector.sync_endpoints_x", "done", 3*time.Hour),
	}
	for label, id := range cannot {
		refusedWith(t, collector, "delete "+label, "42501", `DELETE FROM jobs WHERE id = $1`, id)
	}
	refusedWith(t, collector, "delete every job", "42501", `DELETE FROM jobs`)
	refusedWith(t, collector, "delete by status only", "42501", `DELETE FROM jobs WHERE status = 'done'`)
	if n := count(t, owner, `SELECT count(*) FROM jobs`); n != len(cannot) {
		t.Fatalf("jobs left = %d, want %d: a refused delete removed rows", n, len(cannot))
	}

	// What it must be able to do: clear an old finished sync job, in one statement and
	// through EnsurePeriodicJob (the endpoint list keeps being refreshed).
	old := insertJob(t, owner, ledger.JobSync, "done", 2*time.Hour)
	if _, err := collector.Exec(ctx, `DELETE FROM jobs WHERE id = $1`, old); err != nil {
		t.Errorf("the collector could not delete an old finished sync job: %v", err)
	}
	old = insertJob(t, owner, ledger.JobSync, "done", 2*time.Hour)
	if _, err := collector.EnsurePeriodicJob(ctx, ledger.JobSync, time.Minute); err != nil {
		t.Fatalf("EnsurePeriodicJob: %v", err)
	}
	if n := count(t, owner, `SELECT count(*) FROM jobs WHERE id = $1`, old); n != 0 {
		t.Error("EnsurePeriodicJob did not remove the old finished sync job")
	}
	// Even when it is asked for another kind, the database holds it to its own.
	if _, err := collector.EnsurePeriodicJob(ctx, ledger.JobDetect, time.Minute); err == nil {
		t.Error("EnsurePeriodicJob for the detect kind cleared or queued detect jobs as the collector")
	}
}

// Review item 4: the investigator may change only investigation jobs.
func TestInvestigatorCanUpdateOnlyInvestigationJobs(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	owner, agents := roles.Owner, roles.Agents
	detect := insertJob(t, owner, ledger.JobDetect, "queued", 0)
	sync := insertJob(t, owner, ledger.JobSync, "queued", 0)
	collect := insertJob(t, owner, ledger.JobCollect, "running", 0)
	investigate := insertJob(t, owner, ledger.JobInvestigate, "queued", 0)
	for label, id := range map[string]string{"detect": detect, "sync": sync, "collect": collect} {
		refusedWith(t, agents, "fail a "+label+" job", "42501", `UPDATE jobs SET status = 'failed', finished_at = now() WHERE id = $1`, id)
		refusedWith(t, agents, "claim a "+label+" job", "42501", `UPDATE jobs SET locked_by = 'x', locked_at = now() WHERE id = $1`, id)
		refusedWith(t, agents, "delay a "+label+" job", "42501", `UPDATE jobs SET run_after = now() + interval '1 day' WHERE id = $1`, id)
	}
	refusedWith(t, agents, "change every job", "42501", `UPDATE jobs SET status = 'failed', finished_at = now()`)
	if _, err := agents.Exec(context.Background(), `UPDATE jobs SET locked_by = 'x', locked_at = now(), status = 'running', attempts = attempts + 1 WHERE id = $1`, investigate); err != nil {
		t.Errorf("the investigator could not claim its own job: %v", err)
	}
	// ClaimJob asks only for its kind, and an ask for another kind finds nothing it may touch.
	job, err := agents.ClaimJob(context.Background(), []string{ledger.JobDetect}, "agents-x")
	if err == nil && job != nil {
		t.Errorf("the investigator claimed a detect job: %+v", job)
	}
	if n := count(t, owner, `SELECT count(*) FROM jobs WHERE kind <> $1 AND (status NOT IN ('queued', 'running') OR locked_by IS NOT NULL)`, ledger.JobInvestigate); n != 0 {
		t.Errorf("jobs of other kinds that the investigator changed = %d", n)
	}
}

func claimStepped(t *testing.T, w *agentWorld, caseID string) ledger.AgentRun {
	t.Helper()
	run := claimRun(t, w, caseID)
	updated, _, err := w.roles.Agents.AddAgentStep(context.Background(), run.ID, ledger.AgentStepInput{
		Kind: "model_turn", Summary: "turn", TokensIn: 100, TokensOut: 20, Turn: true})
	if err != nil {
		t.Fatal(err)
	}
	return updated
}

// Review item 4: the run row can only move forward.
func TestInvestigatorRunUpdatesOnlyMoveForward(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	agents := w.roles.Agents
	run := claimStepped(t, w, w.caseA.ID)
	for label, statement := range map[string]string{
		"lower the input tokens":   `UPDATE agent_runs SET tokens_in = tokens_in - 1 WHERE id = $1`,
		"reset the input tokens":   `UPDATE agent_runs SET tokens_in = 0 WHERE id = $1`,
		"reset the output tokens":  `UPDATE agent_runs SET tokens_out = 0 WHERE id = $1`,
		"reset the turns":          `UPDATE agent_runs SET turns = 0 WHERE id = $1`,
		"go back to queued":        `UPDATE agent_runs SET status = 'queued', started_at = NULL WHERE id = $1`,
		"start again":              `UPDATE agent_runs SET started_at = now() WHERE id = $1`,
		"change the graph version": `UPDATE agent_runs SET graph_version_read = 0 WHERE id = $1`,
	} {
		refusedWith(t, agents, label, "42501", statement, run.ID)
	}
	// It cannot move its run to another case: there is no grant, and the trigger holds it too.
	refusedWith(t, agents, "change the case of a run", "42501", `UPDATE agent_runs SET case_id = $2 WHERE id = $1`, run.ID, w.caseB.ID)
	// What it does all the time works.
	if _, _, err := agents.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{Kind: "tool_call", Summary: "call", TokensIn: 5}); err != nil {
		t.Fatalf("a step: %v", err)
	}
	if _, _, err := agents.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{Kind: "tool_call", Summary: "call", TokensIn: -5}); err == nil {
		t.Error("a step with negative tokens was written")
	}
	finished, err := agents.FinishAgentRun(ctx, run.ID, ledger.AgentDone, "finished", "The investigation finished.")
	if err != nil || finished.Status != ledger.AgentDone {
		t.Fatalf("finish = %+v %v", finished, err)
	}
	// A run that ended cannot be revived or edited.
	for label, statement := range map[string]string{
		"revive":               `UPDATE agent_runs SET status = 'running', finished_at = NULL WHERE id = $1`,
		"revive as queued":     `UPDATE agent_runs SET status = 'queued', finished_at = NULL, started_at = NULL WHERE id = $1`,
		"turn done to failed":  `UPDATE agent_runs SET status = 'failed' WHERE id = $1`,
		"add tokens":           `UPDATE agent_runs SET tokens_in = tokens_in + 1 WHERE id = $1`,
		"change the message":   `UPDATE agent_runs SET message = 'x' WHERE id = $1`,
		"change the reason":    `UPDATE agent_runs SET stop_reason = 'x' WHERE id = $1`,
		"move the finish time": `UPDATE agent_runs SET finished_at = now() WHERE id = $1`,
	} {
		refusedWith(t, agents, label, "42501", statement, run.ID)
	}
	if _, _, err := agents.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{Kind: "error", Summary: "late"}); !errors.Is(err, ledger.ErrAgentRunNotActive) {
		t.Errorf("a step of a finished run: %v", err)
	}
	// A run can be revived by nobody who is not the owner: the second start finds a new run.
	again, created, err := w.roles.API.StartInvestigation(ctx, w.caseA.ID, "operator")
	if err != nil || !created || again.ID == run.ID {
		t.Errorf("a new start = %+v %v %v", again, created, err)
	}
}

// Review item 4: an event for a case needs an active run of that case.
func TestInvestigatorEventsNeedAnActiveRunOfTheirCase(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	agents := w.roles.Agents
	insert := func(caseID, kind, runID string) error {
		_, err := agents.Exec(ctx, `INSERT INTO case_events (case_id, at, type, payload) VALUES ($1, now(), $2, jsonb_build_object('run_id', $3::text))`, caseID, kind, runID)
		return err
	}
	runA := claimRun(t, w, w.caseA.ID)
	if err := insert(w.caseA.ID, "agent.step", runA.ID); err != nil {
		t.Fatalf("an event of the active run: %v", err)
	}
	// Case B has no run: it gets no event, and a run id of case A does not help.
	for _, kind := range []string{"agent.step", "agent.note", "agent.run"} {
		if err := insert(w.caseB.ID, kind, runA.ID); err == nil || sqlState(err) != "42501" {
			t.Errorf("an %s event for a case with no active run: %v", kind, err)
		}
		if err := insert(w.caseB.ID, kind, ledger.NewID()); err == nil || sqlState(err) != "42501" {
			t.Errorf("an %s event for a case with no run at all: %v", kind, err)
		}
	}
	// Without a run id, or with the id of a run that does not exist, it is refused too.
	if _, err := agents.Exec(ctx, `INSERT INTO case_events (case_id, at, type, payload) VALUES ($1, now(), 'agent.step', '{}')`, w.caseA.ID); err == nil || sqlState(err) != "42501" {
		t.Errorf("an event with no run id: %v", err)
	}
	if err := insert(w.caseA.ID, "agent.step", ledger.NewID()); err == nil || sqlState(err) != "42501" {
		t.Errorf("an event of a run that does not exist: %v", err)
	}
	// A queued run has not begun: no events of its own either, but the api starts it.
	runB, _, err := w.roles.API.StartInvestigation(ctx, w.caseB.ID, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if err := insert(w.caseB.ID, "agent.step", runB.ID); err != nil {
		t.Errorf("an event of a queued run of the case: %v", err)
	}
	// When the run has ended, the event that ends it is written, and no more after it.
	if _, err := agents.FinishAgentRun(ctx, runA.ID, ledger.AgentDone, "finished", "done"); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = 'agent.run' AND payload->>'status' = 'done'`, w.caseA.ID); n != 1 {
		t.Errorf("the ending agent.run events = %d, want 1", n)
	}
	for _, kind := range []string{"agent.step", "agent.note", "agent.run"} {
		if err := insert(w.caseA.ID, kind, runA.ID); err == nil || sqlState(err) != "42501" {
			t.Errorf("an %s event after the run ended: %v", kind, err)
		}
	}
	// The other roles are not held to this.
	if _, err := w.roles.Detect.Exec(ctx, `INSERT INTO case_events (case_id, at, type, payload) VALUES ($1, now(), 'finding.recorded', '{}')`, w.caseA.ID); err != nil {
		t.Errorf("the detect role lost its events: %v", err)
	}
}

func noteCitations(c ...string) string { return "[" + strings.Join(c, ",") + "]" }

// Review item 5: the database checks the citations of a note, whoever writes it.
func TestNotesAreCheckedByTheDatabase(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	agents := w.roles.Agents
	run := claimRun(t, w, w.caseA.ID)
	insert := func(runID, caseID, call, citations string) error {
		_, err := agents.Exec(ctx, `INSERT INTO agent_notes (id, case_id, run_id, seq, call_id, text, certainty, citations)
			VALUES ($1, $2, $3, (SELECT COALESCE(max(seq), 0) + 1 FROM agent_notes WHERE run_id = $3), $4, 'A note.', 'observed', $5::jsonb)`,
			ledger.NewID(), caseID, runID, call, citations)
		return err
	}
	cite := func(kind, id string) string { return `{"kind":"` + kind + `","id":"` + id + `"}` }
	good := noteCitations(cite("finding", w.findingA), cite("occurrence", strconv.FormatInt(w.occA, 10)), cite("evidence", w.evidenceA), cite("entity", w.entityA))
	refuse := func(label, runID, caseID, citations string) {
		t.Helper()
		err := insert(runID, caseID, label, citations)
		if err == nil {
			t.Errorf("%s: the note was stored", label)
		}
	}
	refuse("an uncited note", run.ID, w.caseA.ID, `[]`)
	refuse("a note with null citations", run.ID, w.caseA.ID, `null`)
	refuse("a note citing a finding of another case", run.ID, w.caseA.ID, noteCitations(cite("finding", w.findingB)))
	refuse("a note citing evidence of another case", run.ID, w.caseA.ID, noteCitations(cite("finding", w.findingA), cite("evidence", w.evidenceB)))
	refuse("a note citing an entity of another case", run.ID, w.caseA.ID, noteCitations(cite("entity", w.entityB)))
	refuse("a note citing an occurrence of another case", run.ID, w.caseA.ID, noteCitations(cite("occurrence", strconv.FormatInt(w.occB, 10))))
	refuse("a note citing nothing that exists", run.ID, w.caseA.ID, noteCitations(cite("finding", ledger.NewID())))
	refuse("a note citing an unknown kind", run.ID, w.caseA.ID, noteCitations(cite("custody", w.findingA)))
	refuse("a note with a citation that is not an object", run.ID, w.caseA.ID, `["x"]`)
	refuse("a note with a malformed id", run.ID, w.caseA.ID, noteCitations(cite("finding", "not-an-id")))
	refuse("a note with an occurrence that is not a number", run.ID, w.caseA.ID, noteCitations(cite("occurrence", "1e3")))
	refuse("a note for a run of another case", run.ID, w.caseB.ID, noteCitations(cite("finding", w.findingB)))
	refuse("a note for a run that does not exist", ledger.NewID(), w.caseA.ID, good)
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM agent_notes`); n != 0 {
		t.Fatalf("notes stored = %d, want 0", n)
	}
	// A note that is right is stored, and shows in the same way as before.
	if err := insert(run.ID, w.caseA.ID, "good", good); err != nil {
		t.Fatalf("a valid note was refused: %v", err)
	}
	// A run that is not running takes no note.
	if _, err := agents.FinishAgentRun(ctx, run.ID, ledger.AgentStopped, "operator_stop", "stopped"); err != nil {
		t.Fatal(err)
	}
	if err := insert(run.ID, w.caseA.ID, "late", good); err == nil {
		t.Error("a note was stored for a run that ended")
	}
	queued, _, err := w.roles.API.StartInvestigation(ctx, w.caseB.ID, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if err := insert(queued.ID, w.caseB.ID, "queued", noteCitations(cite("finding", w.findingB))); err == nil {
		t.Error("a note was stored for a run that did not begin")
	}
}

// Review item 6: the entity at the other end of an edge must be of the case too.
func TestAgentNeighboursNeverReturnAnEntityOfAnotherCase(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	// An edge of case A whose other end is an entity of case B.
	mustExec(t, w.roles.Owner, `INSERT INTO edges (id, case_id, src_entity_id, dst_entity_id, kind, certainty, first_seen, last_seen, count)
		VALUES ($1, $2, $3, $4, 'ran_on', 'observed', now(), now(), 1)`, ledger.NewID(), w.caseA.ID, w.entityA, w.entityB)
	ctx = ledger.WithLegacyRun(ctx, claimRun(t, w, w.caseA.ID).ID)
	got, _, err := w.roles.Agents.AgentNeighbours(ctx, w.caseA.ID, w.entityA, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range got {
		if n.Other.ID == w.entityB {
			t.Errorf("a neighbour of another case was returned: %+v", n)
		}
	}
	if len(got) != 1 {
		t.Errorf("neighbours = %d, want the one edge to the host of case A", len(got))
	}
}

// Review item 9: what the model chooses is cleaned and bounded before it is stored.
func TestModelChosenStringsAreCleanedBeforeTheyAreStored(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	run := claimRun(t, w, w.caseA.ID)
	cites := []ledger.Citation{{Kind: ledger.CiteFinding, ID: w.findingA}}
	nasty := "call\x00id\x01\x1b[31m‮\u0085" + strings.Repeat("x", 600)
	first, created, err := w.roles.Agents.RecordAgentNote(ctx, run.ID, ledger.NoteInput{CallID: nasty, Text: "A note with a\x00 NUL and \x1b controls.", Certainty: "observed", Citations: cites})
	if err != nil || !created {
		t.Fatalf("a note with a hostile call id: %v created=%v", err, created)
	}
	var stored string
	if err := w.roles.Owner.QueryRow(ctx, `SELECT call_id FROM agent_notes WHERE id = $1`, first.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) > 128 || strings.ContainsAny(stored, "\x00\x01\x1b\u0085") || strings.ContainsRune(stored, '‮') {
		t.Errorf("the stored call id is not clean and bounded: %q (%d bytes)", stored, len(stored))
	}
	if strings.ContainsAny(first.Text, "\x00\x1b") {
		t.Errorf("the stored text holds control characters: %q", first.Text)
	}
	// The same call again is the same note; a different long id is a different note.
	again, created, err := w.roles.Agents.RecordAgentNote(ctx, run.ID, ledger.NoteInput{CallID: nasty, Text: "Other words.", Certainty: "observed", Citations: cites})
	if err != nil || created || again.ID != first.ID {
		t.Errorf("the repeated call = %+v created=%v err=%v, want the first note", again, created, err)
	}
	other, created, err := w.roles.Agents.RecordAgentNote(ctx, run.ID, ledger.NoteInput{CallID: nasty[:len(nasty)-1] + "y", Text: "Another note.", Certainty: "observed", Citations: cites})
	if err != nil || !created || other.ID == first.ID {
		t.Errorf("a call id that differs at the end = %+v created=%v err=%v, want a new note", other, created, err)
	}
	if _, _, err := w.roles.Agents.RecordAgentNote(ctx, run.ID, ledger.NoteInput{CallID: "", Text: "x", Certainty: "observed", Citations: cites}); err == nil {
		t.Error("a note with no call id was stored")
	}
	// A step payload with a NUL in a string is stored without it (jsonb cannot hold it).
	if _, _, err := w.roles.Agents.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{Kind: "tool_call", Summary: "x\x00y", Payload: map[string]any{"text": "a\x00b"}}); err != nil {
		t.Errorf("a payload with a NUL was refused: %v", err)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM agent_steps WHERE run_id = $1 AND position(chr(92) || 'u0000' in payload::text) > 0`, run.ID); n != 0 {
		t.Errorf("a step holds a NUL escape: %d", n)
	}
}

// Review item 8: a run that no process works on must be ended without it.
func TestCancelEndsAQueuedRunAtOnce(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	run, _, err := w.roles.API.StartInvestigation(ctx, w.caseA.ID, "operator")
	if err != nil {
		t.Fatal(err)
	}
	stopped, err := w.roles.API.RequestAgentStop(ctx, run.ID)
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if stopped.Status != ledger.AgentStopped || stopped.StopReason != "operator_stop" || stopped.FinishedAt == nil || stopped.StopRequestedAt == nil ||
		!strings.Contains(stopped.Message, "cancel") {
		t.Errorf("a queued run after the cancel = %+v", stopped)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = 'agent.run' AND payload->>'status' = 'stopped'`, w.caseA.ID); n != 1 {
		t.Errorf("stopped events = %d, want 1", n)
	}
	if _, err := w.roles.API.RequestAgentStop(ctx, run.ID); !errors.Is(err, ledger.ErrAgentRunNotActive) {
		t.Errorf("a second cancel: %v", err)
	}
	// The case is free again for a new run, and the dead run's job does no harm: when
	// a worker takes it, the run is already over.
	if _, created, err := w.roles.API.StartInvestigation(ctx, w.caseA.ID, "operator"); err != nil || !created {
		t.Errorf("a new start after the cancel: created=%v err=%v", created, err)
	}
}

func TestCancelEndsARunWhoseLeaseRanOutButNotOneThatIsAlive(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	run := claimRun(t, w, w.caseA.ID)
	// The worker is alive (its lease is fresh): the cancel only asks, the worker ends the run.
	asked, err := w.roles.API.RequestAgentStop(ctx, run.ID)
	if err != nil || asked.Status != ledger.AgentRunning || asked.StopRequestedAt == nil || asked.FinishedAt != nil {
		t.Fatalf("cancel of a live run = %+v %v", asked, err)
	}
	// The service died: its lease ran out. The next cancel ends the run itself.
	mustExec(t, w.roles.Owner, `UPDATE jobs SET locked_at = now() - interval '10 minutes' WHERE payload->>'run_id' = $1`, run.ID)
	ended, err := w.roles.API.RequestAgentStop(ctx, run.ID)
	if err != nil || ended.Status != ledger.AgentStopped || ended.StopReason != "operator_stop" || ended.FinishedAt == nil || ended.Message == "" {
		t.Fatalf("cancel of a run with no live lease = %+v %v", ended, err)
	}
}

func TestApiCannotEndARunAnyOtherWay(t *testing.T) {
	w := seedAgentWorld(t)
	api := w.roles.API
	run := claimRun(t, w, w.caseA.ID)
	for label, statement := range map[string]string{
		"finish a live run as done": `UPDATE agent_runs SET status = 'done', finished_at = now() WHERE id = $1`,
		"stop a live run":           `UPDATE agent_runs SET status = 'stopped', stop_reason = 'operator_stop', finished_at = now(), stop_requested_at = now() WHERE id = $1`,
		"change tokens":             `UPDATE agent_runs SET tokens_in = 0 WHERE id = $1`,
		"clear the stop request":    `UPDATE agent_runs SET stop_requested_at = NULL WHERE id = $1`,
	} {
		refusedWith(t, api, label, "42501", statement, run.ID)
	}
	queued, _, err := api.StartInvestigation(context.Background(), w.caseB.ID, "operator")
	if err != nil {
		t.Fatal(err)
	}
	refusedWith(t, api, "finish a queued run as failed", "42501", `UPDATE agent_runs SET status = 'failed', stop_reason = 'x', finished_at = now() WHERE id = $1`, queued.ID)
	refusedWith(t, api, "stop a queued run with another reason", "42501", `UPDATE agent_runs SET status = 'stopped', stop_reason = 'finished', finished_at = now() WHERE id = $1`, queued.ID)
}

func TestStaleRunsAreFailedAtStart(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	stale := claimRun(t, w, w.caseA.ID)
	// A live run of case B: it holds a fresh lease.
	live := claimRun(t, w, w.caseB.ID)
	mustExec(t, w.roles.Owner, `UPDATE jobs SET locked_at = now() - interval '10 minutes' WHERE payload->>'run_id' = $1`, stale.ID)
	// A queued run is left alone: its job is still to be taken.
	third := seedWorldCaseFor(t, w)
	queued, _, err := w.roles.API.StartInvestigation(ctx, third, "operator")
	if err != nil {
		t.Fatal(err)
	}
	n, err := w.roles.Agents.FailStaleAgentRuns(ctx)
	if err != nil || n != 1 {
		t.Fatalf("FailStaleAgentRuns = %d, %v; want 1", n, err)
	}
	for id, want := range map[string]string{stale.ID: ledger.AgentFailed, live.ID: ledger.AgentRunning, queued.ID: ledger.AgentQueued} {
		got, err := w.roles.Owner.GetAgentRun(ctx, id)
		if err != nil || got.Status != want {
			t.Errorf("run %s = %q %v, want %q", id, got.Status, err, want)
		}
	}
	got, _ := w.roles.Owner.GetAgentRun(ctx, stale.ID)
	if got.StopReason != "interrupted" || got.Message == "" || got.FinishedAt == nil {
		t.Errorf("the stale run = %+v", got)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = 'agent.run' AND payload->>'status' = 'failed'`, w.caseA.ID); n != 1 {
		t.Errorf("failed events = %d, want 1", n)
	}
	// A second sweep finds nothing.
	if n, err := w.roles.Agents.FailStaleAgentRuns(ctx); err != nil || n != 0 {
		t.Errorf("second sweep = %d, %v", n, err)
	}
}

func seedWorldCaseFor(t *testing.T, w *agentWorld) string {
	t.Helper()
	c, err := w.roles.Owner.CreateCase(context.Background(), w.operatorID, w.operatorName, "Case C")
	if err != nil {
		t.Fatal(err)
	}
	return c.ID
}

// Review item 4: grants that nothing uses are gone.
func TestInvestigatorLostTheGrantsNothingUses(t *testing.T) {
	w := seedAgentWorld(t)
	refusedWith(t, w.roles.Agents, "read edge sources", "42501", `SELECT count(*) FROM edge_sources`)
	refusedWith(t, w.roles.Agents, "read an entity key", "42501", `SELECT key FROM entities`)
	refusedWith(t, w.roles.Agents, "unscoped entity display", "42501", `SELECT id, kind, display, attrs FROM entities`)
	run := claimRun(t, w, w.caseA.ID)
	if _, err := w.roles.Agents.AgentEntity(ledger.WithLegacyRun(t.Context(), run.ID), w.caseA.ID, w.entityA); err != nil {
		t.Errorf("the running investigator cannot read its entity: %v", err)
	}
}

// triggerDump lists every trigger and every function of the schema, as the
// database holds them. The schema name is replaced, because two test schemas
// differ in it and nothing else.
func triggerDump(t *testing.T, db *ledger.DB) string {
	t.Helper()
	ctx := context.Background()
	var schema string
	if err := db.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	rows, err := db.Query(ctx, `SELECT c.relname, t.tgname, t.tgenabled::text, pg_get_triggerdef(t.oid)
		FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid
		WHERE c.relnamespace = current_schema()::regnamespace AND NOT t.tgisinternal ORDER BY 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var table, name, enabled, def string
		if err := rows.Scan(&table, &name, &enabled, &def); err != nil {
			t.Fatal(err)
		}
		out.WriteString("trigger " + table + " " + name + " " + enabled + " " + strings.ReplaceAll(def, schema, "<schema>") + "\n")
	}
	rows.Close()
	rows, err = db.Query(ctx, `SELECT p.proname, p.prosecdef, COALESCE(p.proconfig::text, ''), p.prosrc
		FROM pg_proc p WHERE p.pronamespace = current_schema()::regnamespace ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name, config, src string
		var definer bool
		if err := rows.Scan(&name, &definer, &config, &src); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "function %s definer=%t %s %s\n", name, definer,
			strings.ReplaceAll(config, schema, "<schema>"), strings.ReplaceAll(src, schema, "<schema>"))
	}
	rows.Close()
	return out.String()
}

func upgradedFrom(t *testing.T, version int) *ledger.DB {
	t.Helper()
	ctx := context.Background()
	old := ledgertest.OpenUnmigrated(t)
	if applied, err := ledger.MigrateTo(ctx, old.Pool, version); err != nil || applied != version {
		t.Fatalf("MigrateTo(%d) = %d, %v", version, applied, err)
	}
	mustExec(t, old, `INSERT INTO operators (id, name) VALUES ('11111111-1111-4111-8111-111111111111', 'operator')`)
	mustExec(t, old, `INSERT INTO cases (id, ref, title, created_by) VALUES ('22222222-2222-4222-8222-222222222222', 'C-0001', 'Old case', '11111111-1111-4111-8111-111111111111')`)
	if _, err := ledger.Migrate(ctx, old.Pool); err != nil {
		t.Fatalf("the upgrade from %d: %v", version, err)
	}
	return old
}

// A new ledger and a ledger upgraded from version 9, 10, 11, 12 or 13 (the real dev stack is at 13
// before migration 0014) hold the same rights, the same triggers and the same functions.
func TestFreshAndUpgradedLedgersHoldTheSameRightsAndTriggers(t *testing.T) {
	latest, err := ledger.LatestSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	fresh := ledgertest.Open(t)
	freshRights, freshTriggers := privilegeDump(t, fresh), triggerDump(t, fresh)
	freshConstraints := constraintDump(t, fresh)
	for _, from := range []int{9, 10, 11, 12, 13} {
		t.Run(fmt.Sprintf("from version %d", from), func(t *testing.T) {
			old := upgradedFrom(t, from)
			if v, err := old.SchemaVersion(t.Context()); err != nil || v != latest {
				t.Fatalf("version after the upgrade = %d, %v; want %d", v, err, latest)
			}
			rights, triggers := privilegeDump(t, old), triggerDump(t, old)
			if freshRights != rights {
				t.Errorf("the rights differ:\n%s", firstDifference(freshRights, rights))
			}
			if freshTriggers != triggers {
				t.Errorf("the triggers differ:\n%s", firstDifference(freshTriggers, triggers))
			}
			if upgradedConstraints := constraintDump(t, old); freshConstraints != upgradedConstraints {
				t.Errorf("the constraints differ:\n%s", firstDifference(freshConstraints, upgradedConstraints))
			}
			for _, db := range []*ledger.DB{fresh, old} {
				for _, role := range []string{ledger.RoleAgents, ledger.RoleAPI} {
					var temporary, create bool
					if err := db.QueryRow(t.Context(), `SELECT has_database_privilege($1::name, current_database(), 'TEMPORARY'),
						has_schema_privilege($1::name, current_schema(), 'CREATE')`, role).Scan(&temporary, &create); err != nil {
						t.Fatal(err)
					}
					if temporary || create {
						t.Errorf("%s can create a table: temporary=%v, schema create=%v", role, temporary, create)
					}
				}
			}
			for _, name := range []string{"jobs_collector_deletes", "jobs_agents_updates", "agent_runs_guard", "agent_notes_citations", "case_events_agents_types", "agent_notes_model", "service_health_writes"} {
				if !strings.Contains(triggers, name) {
					t.Errorf("the ledger has no trigger or function %s", name)
				}
			}
			// The rights that the review took away are gone in both, and the new ones are in both.
			for _, dump := range []string{freshRights, rights} {
				for _, line := range strings.Split(dump, "\n") {
					if strings.HasPrefix(line, "fartex_agents col edge_sources|") && strings.Contains(line, "|true") {
						t.Errorf("the investigator still has a right on edge_sources: %s", line)
					}
				}
				if !strings.Contains(dump, "fartex_agents col entities|key|false|false|false|") {
					t.Error("the investigator still reads entities.key")
				}
				if !strings.Contains(dump, "fartex_agents col entities|display|false|false|false|") {
					t.Error("the investigator has direct rights on entities.display")
				}
				if !strings.Contains(dump, "fartex_agents col agent_runs|model_id|true|false|true|") {
					t.Error("the investigator cannot read and update agent_runs.model_id")
				}
				if !strings.Contains(dump, "fartex_api col agent_runs|model_id|true|false|false|") {
					t.Error("the api does not only read agent_runs.model_id")
				}
				if !strings.Contains(dump, "fartex_api col service_health|state|true|false|false|") {
					t.Error("the api cannot read service_health")
				}
				// The heartbeat timestamp is stamped by the database, never read or updated by this role.
				if !strings.Contains(dump, "fartex_agents col service_health|checked_at|false|true|false|") {
					t.Error("the investigator needs insert-only access to service_health.checked_at")
				}
				if !strings.Contains(dump, "fartex_agents col service_health|state|true|true|true|") {
					t.Error("the investigator cannot update service_health.state")
				}
			}
		})
	}
}
