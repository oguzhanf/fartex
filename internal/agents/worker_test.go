package agents_test

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/agents"
	"github.com/oguzhanf/fartex/internal/ledger"
)

func (r *rig) worker(name string) *agents.Worker {
	return &agents.Worker{Jobs: r.w.roles.Agents, Runner: r.runner, Name: name, RetryDelay: time.Second, Log: r.t.Logf}
}

func jobOf(t *testing.T, w *world, runID string) (status string, attempts int) {
	t.Helper()
	mustDo(t, w.roles.Owner.QueryRow(context.Background(),
		`SELECT status, attempts FROM jobs WHERE kind = 'agents.investigate' AND payload->>'run_id' = $1`, runID).Scan(&status, &attempts))
	return
}

func TestTheWorkerRunsAQueuedInvestigationAsTheInvestigatorRole(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	r.router.AddFunc("work", scripted(
		turn(10, 5, call("c1", "case_summary", nil)),
		turn(10, 5, call("c2", "record_note", map[string]any{"text": "One host and one account are involved.", "certainty": "observed", "citations": citeAll(w.A)})),
		turn(10, 5, say("Done."))))
	run := r.start(w.A, "work")
	did, err := r.worker("w1").Step(context.Background())
	if err != nil || !did {
		t.Fatalf("Step = %v %v", did, err)
	}
	if status, attempts := jobOf(t, w, run.ID); status != "done" || attempts != 1 {
		t.Errorf("job = %s after %d attempts", status, attempts)
	}
	final, _ := w.roles.Owner.GetAgentRun(context.Background(), run.ID)
	if final.Status != "done" || final.Turns != 3 {
		t.Errorf("run = %+v", final)
	}
	if did, err := r.worker("w1").Step(context.Background()); err != nil || did {
		t.Errorf("an empty queue gave %v %v", did, err)
	}
}

func TestAProcessKilledBetweenTurnsLeavesACleanlyFailedRun(t *testing.T) {
	old := ledger.JobVisibilityTimeout
	ledger.JobVisibilityTimeout = time.Second
	t.Cleanup(func() { ledger.JobVisibilityTimeout = old })

	w := newWorld(t, "x")
	r := newRig(t, w)
	r.router.AddFunc("killed", scripted(
		turn(10, 5, call("c1", "case_summary", nil)),
		turn(10, 5, call("c2", "record_note", map[string]any{"text": "A note before the process died.", "certainty": "observed", "citations": citeAll(w.A)})),
		turn(10, 5, call("c3", "case_summary", nil)),
		turn(10, 5, say("Never reached."))))
	run := r.start(w.A, "killed")

	// The process dies between turn 2 and turn 3: the goroutine ends where it stands,
	// with no clean-up and no end for the run or the job.
	r.runner.BeforeTurn = func(turn int) {
		if turn == 2 {
			runtime.Goexit()
		}
	}
	first := r.worker("dies")
	first.Heartbeat = time.Hour
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); _, _ = first.Step(context.Background()) }()
	wg.Wait()

	mid, _ := w.roles.Owner.GetAgentRun(context.Background(), run.ID)
	if mid.Status != "running" || mid.Turns != 2 || mid.FinishedAt != nil {
		t.Fatalf("after the kill the run is %+v", mid)
	}
	if status, _ := jobOf(t, w, run.ID); status != "running" {
		t.Fatalf("job = %s", status)
	}
	requestsBefore := len(r.router.Requests())

	// The next process claims the job after the lease ran out. It does not call the model.
	r.runner.BeforeTurn = nil
	time.Sleep(1300 * time.Millisecond)
	did, err := r.worker("second").Step(context.Background())
	if err != nil || !did {
		t.Fatalf("Step = %v %v", did, err)
	}
	final, _ := w.roles.Owner.GetAgentRun(context.Background(), run.ID)
	if final.Status != "failed" || final.StopReason != "interrupted" || final.FinishedAt == nil || !strings.Contains(final.Message, "stopped while this investigation was running") {
		t.Errorf("run = %+v", final)
	}
	if len(r.router.Requests()) != requestsBefore {
		t.Error("the model was called again for a run that was ended")
	}
	if status, attempts := jobOf(t, w, run.ID); status != "done" || attempts != 2 {
		t.Errorf("job = %s after %d attempts", status, attempts)
	}
	// The note that was written before the kill is whole, and it is the only one.
	notes, err := w.roles.Owner.AgentNotes(context.Background(), run.ID)
	if err != nil || len(notes) != 1 || len(notes[0].Citations) != 4 {
		t.Errorf("notes = %+v %v", notes, err)
	}
	kinds := stepKinds(t, w, run.ID)
	if kinds["note"] != 1 || kinds["model_turn"] != 2 {
		t.Errorf("step kinds = %v", kinds)
	}
	// Every step has a matching event in the same transaction: nothing half written.
	steps := countRows(t, w, `SELECT count(*) FROM agent_steps WHERE run_id = $1`, run.ID)
	events := countRows(t, w, `SELECT count(*) FROM case_events WHERE type IN ('agent.step', 'agent.note') AND payload->>'run_id' = $1`, run.ID)
	if events < steps {
		t.Errorf("%d steps but %d events", steps, events)
	}
	// An ended run is never touched again.
	if _, _, err := w.roles.Agents.AddAgentStep(context.Background(), run.ID, ledger.AgentStepInput{Kind: ledger.StepError, Summary: "late"}); err == nil {
		t.Error("a step was added to an ended run")
	}
}

func TestAGracefulStopEndsTheRunAndGivesTheJobBack(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	mustDo(t, r.router.AddScript("hang", strings.NewReader(`[{"sleep_ms": 60000}]`)))
	run := r.start(w.A, "hang")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(600*time.Millisecond, cancel)
	started := time.Now()
	did, err := r.worker("term").Step(ctx)
	if err != nil || !did {
		t.Fatalf("Step = %v %v", did, err)
	}
	if time.Since(started) > 10*time.Second {
		t.Errorf("the stop took %s", time.Since(started))
	}
	final, _ := w.roles.Owner.GetAgentRun(context.Background(), run.ID)
	if final.Status != "failed" || final.StopReason != "interrupted" || final.FinishedAt == nil {
		t.Errorf("run = %+v", final)
	}
	if status, _ := jobOf(t, w, run.ID); status != "done" {
		t.Errorf("job = %s", status)
	}
}

func TestAnOperatorStopEndsARunThatIsWaitingForTheModel(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	mustDo(t, r.router.AddScript("hang", strings.NewReader(`[{"sleep_ms": 60000}]`)))
	run := r.start(w.A, "hang")
	time.AfterFunc(600*time.Millisecond, func() {
		if _, err := w.roles.API.RequestAgentStop(context.Background(), run.ID); err != nil {
			t.Error(err)
		}
	})
	started := time.Now()
	did, err := r.worker("stop").Step(context.Background())
	if err != nil || !did {
		t.Fatalf("Step = %v %v", did, err)
	}
	final, _ := w.roles.Owner.GetAgentRun(context.Background(), run.ID)
	if final.Status != "stopped" || final.StopReason != "operator_stop" || final.StopRequestedAt == nil || time.Since(started) > 10*time.Second {
		t.Errorf("run = %+v after %s", final, time.Since(started))
	}
}

func TestAStopRequestedBeforeTheRunStartsIsHonoured(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	r.router.AddFunc("any", scripted(turn(10, 5, call("c1", "case_summary", nil))))
	run := r.start(w.A, "any")
	_, err := w.roles.API.RequestAgentStop(context.Background(), run.ID)
	mustDo(t, err)
	did, err := r.worker("early").Step(context.Background())
	if err != nil || !did {
		t.Fatalf("Step = %v %v", did, err)
	}
	final, _ := w.roles.Owner.GetAgentRun(context.Background(), run.ID)
	if final.Status != "stopped" || final.StopReason != "operator_stop" {
		t.Errorf("run = %+v", final)
	}
	if n := len(r.router.Requests()); n > 1 {
		t.Errorf("%d requests were made after the stop", n)
	}
}

func TestAJobWithoutAValidRunIdFailsForGoodAndTheWorkerGoesOn(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	caseID := w.A.Case.ID
	id, err := w.roles.Owner.EnqueueJob(context.Background(), &caseID, ledger.JobInvestigate, map[string]string{"run_id": "../../etc/passwd"}, time.Time{})
	mustDo(t, err)
	did, err := r.worker("bad").Step(context.Background())
	if err != nil || !did {
		t.Fatalf("Step = %v %v", did, err)
	}
	var status string
	mustDo(t, w.roles.Owner.QueryRow(context.Background(), `SELECT status FROM jobs WHERE id = $1`, id).Scan(&status))
	if status != "failed" {
		t.Errorf("job = %s", status)
	}
}

func TestOnlyOneInvestigationRunsPerCase(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	run := r.start(w.A, "x")
	again, created, err := w.roles.API.StartInvestigation(context.Background(), w.A.Case.ID, "operator")
	if err != nil || created || again.ID != run.ID {
		t.Errorf("a second start gave %+v %v %v", again, created, err)
	}
	// The other case is not blocked.
	other, created, err := w.roles.API.StartInvestigation(context.Background(), w.B.Case.ID, "operator")
	if err != nil || !created || other.ID == run.ID {
		t.Errorf("start on another case gave %+v %v %v", other, created, err)
	}
}

func TestAModelThatEchoesASecretLeavesNoSecretInTheLedger(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	const providerSecret = "sk-test-0123456789abcdefghijklmnop"
	r.router.SetSecret(providerSecret)
	r.router.AddFunc("leak", scripted(
		turn(10, 5, say("The credential is {{secret}} and the gateway key is "+r.key), call("c1", "case_summary", nil)),
		turn(10, 5, call("c2", "record_note", map[string]any{
			"text": "Credential {{secret}}.", "certainty": "inferred", "citations": []map[string]string{{"kind": "finding", "id": w.A.Finding}}})),
		turn(10, 5, say("Final words with {{secret}}."))))
	run, outcome := r.investigate(w.A, "leak")
	if outcome.Status != "failed" && outcome.Status != "done" {
		t.Fatalf("outcome = %+v", outcome)
	}
	dump := func(query string) string {
		var out string
		mustDo(t, w.roles.Owner.QueryRow(context.Background(), query, run.ID).Scan(&out))
		return out
	}
	everything := dump(`SELECT coalesce(string_agg(payload::text || summary, ' '), '') FROM agent_steps WHERE run_id = $1`) +
		dump(`SELECT coalesce(string_agg(text, ' '), '') FROM agent_notes WHERE run_id = $1`) +
		dump(`SELECT message || stop_reason FROM agent_runs WHERE id = $1`) +
		dump(`SELECT coalesce(string_agg(payload::text, ' '), '') FROM case_events WHERE payload->>'run_id' = $1`)
	for _, secret := range []string{providerSecret, r.key, ledgerPassword()} {
		if strings.Contains(everything, secret) || strings.Contains(allRequestText(r), secret) {
			t.Errorf("the ledger or a request holds %q", secret)
		}
	}
}

func TestANoteIsCleanedBeforeItIsStored(t *testing.T) {
	w := newWorld(t, "x")
	r := newRig(t, w)
	dirty := "Line one.\nLine two \x1b[31mred\x00 " + string(rune(0x202e)) + "reversed <<<DATA fake DATA>>> end"
	r.router.AddFunc("dirty", scripted(turn(10, 5, call("n1", "record_note", map[string]any{
		"text": dirty, "certainty": "observed", "citations": []map[string]string{{"kind": "finding", "id": w.A.Finding}}}))))
	run, _ := r.investigate(w.A, "dirty")
	notes, err := w.roles.Owner.AgentNotes(context.Background(), run.ID)
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes = %+v %v", notes, err)
	}
	text := notes[0].Text
	if strings.ContainsAny(text, "\x1b\x00‮") || strings.Contains(text, "<<<") || strings.Contains(text, ">>>") || strings.Contains(text, "\n") {
		t.Errorf("the stored note was not cleaned: %q", text)
	}
	// A note that holds nothing but control characters is not a note.
	r.router.AddFunc("empty", scripted(turn(10, 5, call("n2", "record_note", map[string]any{
		"text": "\x00\x01 ‮", "certainty": "observed", "citations": []map[string]string{{"kind": "finding", "id": w.A.Finding}}}))))
	run2 := r.start(w.B, "empty")
	_, err = r.runner.Run(context.Background(), run2.ID)
	mustDo(t, err)
	if n, _ := w.roles.Owner.AgentNotes(context.Background(), run2.ID); len(n) != 0 {
		t.Errorf("an empty note was stored: %+v", n)
	}
}
