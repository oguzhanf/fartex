package ledger_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// ---- the model of a run (migration 0013) ----

func modelOf(t *testing.T, db *ledger.DB, table, id string) (family, model *string) {
	t.Helper()
	if err := db.QueryRow(context.Background(), `SELECT model_family, model_id FROM `+table+` WHERE id = $1`, id).Scan(&family, &model); err != nil {
		t.Fatal(err)
	}
	return family, model
}

func TestAgentRunsHaveNullableModelColumnsThatOnlyTheInvestigatorSetsOnce(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	run := claimRun(t, w, w.caseA.ID)
	if f, m := modelOf(t, w.roles.Owner, "agent_runs", run.ID); f != nil || m != nil {
		t.Fatalf("a new run has a model: %v %v", f, m)
	}
	set := `UPDATE agent_runs SET model_family = $2, model_id = $3 WHERE id = $1`

	// No other role may set it. The api has no right on the columns, the others none on the table.
	// (The rule of the trigger for the api is tested in TestTheApiBranchOfTheGuardRefusesAModelChangeEvenWithTheColumnRight.)
	refused(t, w.roles.API, "api sets the model (no column right)", set, run.ID, "anthropic", "claude-x")
	refused(t, w.roles.Collector, "collector sets the model", set, run.ID, "anthropic", "claude-x")
	refused(t, w.roles.Detect, "detect sets the model", set, run.ID, "anthropic", "claude-x")

	// The two columns come together, and are plain text.
	refusedWith(t, w.roles.Agents, "family without model", "23514", `UPDATE agent_runs SET model_family = 'anthropic' WHERE id = $1`, run.ID)
	refusedWith(t, w.roles.Agents, "model without family", "23514", `UPDATE agent_runs SET model_id = 'claude-x' WHERE id = $1`, run.ID)
	refusedWith(t, w.roles.Agents, "an empty model", "23514", set, run.ID, "anthropic", "")
	refusedWith(t, w.roles.Agents, "a model with a line break", "23514", set, run.ID, "anthropic", "claude\nx")
	refusedWith(t, w.roles.Agents, "a family that is not a name", "23514", set, run.ID, "Anth ropic", "claude-x")
	refusedWith(t, w.roles.Agents, "a model that is too long", "23514", set, run.ID, "anthropic", strings.Repeat("m", 201))

	if _, err := w.roles.Agents.Exec(ctx, set, run.ID, "anthropic", "claude-x"); err != nil {
		t.Fatalf("the investigator could not set the model of its run: %v", err)
	}
	if f, m := modelOf(t, w.roles.Owner, "agent_runs", run.ID); f == nil || *f != "anthropic" || m == nil || *m != "claude-x" {
		t.Fatalf("model after set = %v %v", f, m)
	}
	// Set once: never changed, never cleared.
	refusedWith(t, w.roles.Agents, "change the model", "42501", set, run.ID, "openai_compatible", "other")
	refusedWith(t, w.roles.Agents, "change the model id only", "42501", set, run.ID, "anthropic", "other")
	refusedWith(t, w.roles.Agents, "clear the model", "42501", `UPDATE agent_runs SET model_family = NULL, model_id = NULL WHERE id = $1`, run.ID)
	// The same values again change nothing, and are allowed (a run that is told twice).
	if _, err := w.roles.Agents.Exec(ctx, set, run.ID, "anthropic", "claude-x"); err != nil {
		t.Errorf("setting the same model again failed: %v", err)
	}
	// Other updates of the run go on as before.
	if _, err := w.roles.Agents.Exec(ctx, `UPDATE agent_runs SET tokens_in = tokens_in + 5 WHERE id = $1`, run.ID); err != nil {
		t.Errorf("a normal update of the run failed: %v", err)
	}
	if f, m := modelOf(t, w.roles.Owner, "agent_runs", run.ID); f == nil || *f != "anthropic" || m == nil || *m != "claude-x" {
		t.Errorf("the model changed: %v %v", f, m)
	}
}

// A run that has begun a turn has a model or none, and it stays so: a model that came
// late would leave the notes that were written before it without one, and a note must
// agree with its run.
func TestTheModelOfARunCannotBeSetAfterItsFirstTurn(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	run := claimRun(t, w, w.caseA.ID)
	if _, _, err := w.roles.Agents.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{Kind: ledger.StepModelTurn, Summary: "turn", Turn: true}); err != nil {
		t.Fatal(err)
	}
	refusedWith(t, w.roles.Agents, "set the model after a turn", "42501",
		`UPDATE agent_runs SET model_family = 'anthropic', model_id = 'claude-x' WHERE id = $1`, run.ID)
	if f, m := modelOf(t, w.roles.Owner, "agent_runs", run.ID); f != nil || m != nil {
		t.Errorf("a late model was stored: %v %v", f, m)
	}
}

func TestAgentNotesTakeTheModelOfTheirRunInTheDatabase(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	cite := `[{"kind":"finding","id":"` + w.findingA + `"}]`
	insert := `INSERT INTO agent_notes (id, case_id, run_id, seq, call_id, text, certainty, citations, model_family, model_id)
		VALUES ($1, $2, $3, $4, $5, 't', 'observed', $6::jsonb, $7, $8)`

	// A run with no model: its note has none, whatever the statement says.
	bare := claimRun(t, w, w.caseA.ID)
	noteID := ledger.NewID()
	if _, err := w.roles.Agents.Exec(ctx, insert, noteID, w.caseA.ID, bare.ID, 1, "c1", cite, "forged_family", "forged-model"); err != nil {
		t.Fatalf("insert a note: %v", err)
	}
	if f, m := modelOf(t, w.roles.Owner, "agent_notes", noteID); f != nil || m != nil {
		t.Errorf("a note of a run with no model holds %v %v", f, m)
	}
	if _, err := w.roles.Agents.Exec(ctx, `UPDATE agent_runs SET status = 'done', finished_at = now() WHERE id = $1`, bare.ID); err != nil {
		t.Fatal(err)
	}

	// A run with a model: its note has that model, and a forged value is replaced.
	run := claimRun(t, w, w.caseA.ID)
	if _, err := w.roles.Agents.Exec(ctx, `UPDATE agent_runs SET model_family = 'anthropic', model_id = 'claude-x' WHERE id = $1`, run.ID); err != nil {
		t.Fatal(err)
	}
	noteID = ledger.NewID()
	if _, err := w.roles.Agents.Exec(ctx, insert, noteID, w.caseA.ID, run.ID, 1, "c1", cite, "forged_family", "forged-model"); err != nil {
		t.Fatalf("insert a note: %v", err)
	}
	if f, m := modelOf(t, w.roles.Owner, "agent_notes", noteID); f == nil || *f != "anthropic" || m == nil || *m != "claude-x" {
		t.Errorf("a note of a run with a model holds %v %v, want anthropic claude-x", f, m)
	}
	// Notes stay append only.
	refusedWith(t, w.roles.Agents, "change the model of a note", "42501", `UPDATE agent_notes SET model_id = 'x'`)
}

// ---- gateway health (migration 0013) ----

func TestServiceHealthIsWrittenOnlyByTheInvestigatorRoleAndOnlyForTheGateway(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	// The time of the heartbeat is not named: the database clock sets it (0014).
	upsert := `INSERT INTO service_health (service, state, detail) VALUES ($1, $2, $3)
		ON CONFLICT (service) DO UPDATE SET state = EXCLUDED.state, detail = EXCLUDED.detail`

	if _, err := w.roles.Agents.Exec(ctx, upsert, "gateway", "reachable", ""); err != nil {
		t.Fatalf("the investigator could not write the heartbeat of the gateway: %v", err)
	}
	if _, err := w.roles.Agents.Exec(ctx, upsert, "gateway", "unreachable", "gateway_down"); err != nil {
		t.Fatalf("the investigator could not update the heartbeat of the gateway: %v", err)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM service_health WHERE service = 'gateway' AND state = 'unreachable'`); n != 1 {
		t.Fatalf("heartbeat rows = %d, want 1 (one row, updated)", n)
	}

	// Only the row of the gateway.
	refusedWith(t, w.roles.Agents, "write the row of another service", "42501", upsert, "api", "reachable", "")
	// A rename is refused for want of a column right. The rule of the trigger itself is
	// tested in TestTheInvestigatorCannotRenameTheGatewayRowEvenWithTheColumnRight.
	refusedWith(t, w.roles.Agents, "rename the gateway row (no column right)", "42501", `UPDATE service_health SET service = 'api'`)
	refused(t, w.roles.Agents, "delete the row", `DELETE FROM service_health`)
	refused(t, w.roles.Agents, "truncate the table", `TRUNCATE service_health`)
	refusedWith(t, w.roles.Agents, "a state that is not one", "23514", upsert, "gateway", "fine", "")
	refusedWith(t, w.roles.Agents, "a long detail", "23514", upsert, "gateway", "reachable", strings.Repeat("d", 201))

	// The api reads it and cannot write it. Nobody else touches it.
	var state string
	if err := w.roles.API.QueryRow(ctx, `SELECT state FROM service_health WHERE service = 'gateway'`).Scan(&state); err != nil || state != "unreachable" {
		t.Errorf("api read = %q, %v", state, err)
	}
	for name, db := range map[string]*ledger.DB{"api": w.roles.API, "collector": w.roles.Collector, "detect": w.roles.Detect} {
		refused(t, db, name+" writes health", `INSERT INTO service_health (service, state, checked_at) VALUES ('gateway', 'reachable', now())`)
		refused(t, db, name+" updates health", `UPDATE service_health SET state = 'reachable'`)
		refused(t, db, name+" deletes health", `DELETE FROM service_health`)
	}
	refused(t, w.roles.Collector, "collector reads health", `SELECT state FROM service_health`)
	refused(t, w.roles.Detect, "detect reads health", `SELECT state FROM service_health`)
}

func TestGatewayHealthIsUnknownWithoutAFreshHeartbeat(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	health, err := w.roles.API.GatewayHealth(ctx)
	if err != nil || health.State != ledger.HealthUnknown || health.CheckedAt != nil {
		t.Fatalf("no row = %+v, %v", health, err)
	}
	if err := w.roles.Agents.RecordServiceHealth(ctx, ledger.ServiceGateway, ledger.HealthReachable, ""); err != nil {
		t.Fatal(err)
	}
	health, err = w.roles.API.GatewayHealth(ctx)
	if err != nil || health.State != ledger.HealthReachable || health.CheckedAt == nil || time.Since(*health.CheckedAt) > time.Minute {
		t.Fatalf("fresh heartbeat = %+v, %v", health, err)
	}
	if err := w.roles.Agents.RecordServiceHealth(ctx, ledger.ServiceGateway, ledger.HealthUnreachable, "gateway_down"); err != nil {
		t.Fatal(err)
	}
	if health, _ = w.roles.API.GatewayHealth(ctx); health.State != ledger.HealthUnreachable {
		t.Errorf("unreachable heartbeat = %+v", health)
	}
	// A heartbeat older than three intervals is not believed, whatever it says.
	for _, state := range []string{"reachable", "unreachable"} {
		mustExec(t, w.roles.Owner, `UPDATE service_health SET state = $1, checked_at = now() - $2 * interval '1 second' WHERE service = 'gateway'`,
			state, int(ledger.GatewayHealthMaxAge/time.Second)+5)
		stale, err := w.roles.API.GatewayHealth(ctx)
		if err != nil || stale.State != ledger.HealthUnknown {
			t.Errorf("stale %s heartbeat = %+v, %v; want unknown", state, stale, err)
		}
		if stale.CheckedAt == nil {
			t.Errorf("a stale heartbeat should still say when it was checked")
		}
	}
	// A heartbeat from the future is not believed either.
	mustExec(t, w.roles.Owner, `UPDATE service_health SET state = 'reachable', checked_at = now() + interval '10 minutes' WHERE service = 'gateway'`)
	if health, _ = w.roles.API.GatewayHealth(ctx); health.State != ledger.HealthUnknown {
		t.Errorf("future heartbeat = %+v", health)
	}
	if ledger.GatewayHealthMaxAge != 3*ledger.GatewayProbeInterval {
		t.Errorf("the heartbeat lives %v, want three intervals of %v", ledger.GatewayHealthMaxAge, ledger.GatewayProbeInterval)
	}
}

// ---- the ledger code ----

func TestSetAgentRunModelRecordsTheModelOnceAndNotesCopyIt(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	run := claimRun(t, w, w.caseA.ID)
	if run.ModelFamily != nil || run.ModelID != nil {
		t.Fatalf("a begun run has a model: %+v", run)
	}
	updated, err := w.roles.Agents.SetAgentRunModel(ctx, run.ID, "anthropic", "claude-opus-5-5")
	if err != nil || updated.ModelFamily == nil || *updated.ModelFamily != "anthropic" || updated.ModelID == nil || *updated.ModelID != "claude-opus-5-5" {
		t.Fatalf("SetAgentRunModel = %+v, %v", updated, err)
	}
	// A second call (even with another model) keeps the first and says so with no error.
	again, err := w.roles.Agents.SetAgentRunModel(ctx, run.ID, "openai_compatible", "other")
	if err != nil || again.ModelID == nil || *again.ModelID != "claude-opus-5-5" {
		t.Fatalf("second SetAgentRunModel = %+v, %v", again, err)
	}
	// Bad text is refused here, before the database sees it.
	for _, bad := range [][2]string{{"", "m"}, {"f", ""}, {"F f", "m"}, {"f", "m\nx"}, {"f", strings.Repeat("m", 300)}} {
		if _, err := w.roles.Agents.SetAgentRunModel(ctx, run.ID, bad[0], bad[1]); err == nil {
			t.Errorf("accepted family %q model %q", bad[0], bad[1])
		}
	}
	note, created, err := w.roles.Agents.RecordAgentNote(ctx, run.ID, ledger.NoteInput{
		CallID: "call-1", Text: "A claim.", Certainty: "observed", Citations: []ledger.Citation{{Kind: ledger.CiteFinding, ID: w.findingA}}})
	if err != nil || !created {
		t.Fatalf("RecordAgentNote = %+v %v %v", note, created, err)
	}
	if note.ModelFamily == nil || *note.ModelFamily != "anthropic" || note.ModelID == nil || *note.ModelID != "claude-opus-5-5" {
		t.Errorf("the note holds %v %v, want the model of its run", note.ModelFamily, note.ModelID)
	}
	read, err := w.roles.API.AgentRunNotes(ctx, w.caseA.ID, run.ID, 10)
	if err != nil || len(read) != 1 || read[0].ModelID == nil || *read[0].ModelID != "claude-opus-5-5" {
		t.Errorf("notes read back = %+v, %v", read, err)
	}
	got, err := w.roles.API.GetAgentRun(ctx, run.ID)
	if err != nil || got.ModelID == nil || *got.ModelID != "claude-opus-5-5" {
		t.Errorf("run read back = %+v, %v", got, err)
	}
}

func TestARunThatWasNeverToldItsModelAndItsNotesHaveNone(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	run := claimRun(t, w, w.caseA.ID)
	note, _, err := w.roles.Agents.RecordAgentNote(ctx, run.ID, ledger.NoteInput{
		CallID: "call-1", Text: "A claim.", Certainty: "observed", Citations: []ledger.Citation{{Kind: ledger.CiteFinding, ID: w.findingA}}})
	if err != nil {
		t.Fatal(err)
	}
	if note.ModelFamily != nil || note.ModelID != nil {
		t.Errorf("a note of a run with no model holds %v %v", note.ModelFamily, note.ModelID)
	}
}

// A ledger at version 12 holds runs and notes with no model. After the upgrade they are
// whole, and have no model: the portal shows "model not recorded" for them.
func TestUpgradeFromVersion12KeepsOldRunsAndNotesWithNoModel(t *testing.T) {
	ctx := context.Background()
	old := ledgertest.OpenUnmigrated(t)
	if applied, err := ledger.MigrateTo(ctx, old.Pool, 12); err != nil || applied != 12 {
		t.Fatalf("MigrateTo(12) = %d, %v", applied, err)
	}
	const caseID, runID, noteID = "22222222-2222-4222-8222-222222222222", "66666666-6666-4666-8666-666666666666", "77777777-7777-4777-8777-777777777777"
	mustExec(t, old, `INSERT INTO operators (id, name) VALUES ('11111111-1111-4111-8111-111111111111', 'operator')`)
	mustExec(t, old, `INSERT INTO cases (id, ref, title, created_by) VALUES ($1, 'C-0001', 'Old case', '11111111-1111-4111-8111-111111111111')`, caseID)
	mustExec(t, old, `INSERT INTO agent_runs (id, case_id, requested_by, status, started_at, finished_at, tokens_in, turns)
		VALUES ($1, $2, 'operator', 'done', now(), now(), 900, 2)`, runID, caseID)
	mustExec(t, old, `INSERT INTO agent_notes (id, case_id, run_id, seq, call_id, text, certainty, citations)
		VALUES ($1, $2, $3, 1, 'c1', 'An old note.', 'observed', '[{"kind":"finding","id":"44444444-4444-4444-8444-444444444444"}]')`, noteID, caseID, runID)
	if _, err := ledger.Migrate(ctx, old.Pool); err != nil {
		t.Fatal(err)
	}
	if f, m := modelOf(t, old, "agent_runs", runID); f != nil || m != nil {
		t.Errorf("an old run has a model: %v %v", f, m)
	}
	if f, m := modelOf(t, old, "agent_notes", noteID); f != nil || m != nil {
		t.Errorf("an old note has a model: %v %v", f, m)
	}
	run, err := old.GetAgentRun(ctx, runID)
	if err != nil || run.Status != "done" || run.TokensIn != 900 || run.Turns != 2 || run.ModelFamily != nil || run.ModelID != nil {
		t.Errorf("old run = %+v, %v", run, err)
	}
	notes, err := old.AgentNotes(ctx, runID)
	if err != nil || len(notes) != 1 || notes[0].Text != "An old note." || notes[0].ModelID != nil {
		t.Errorf("old notes = %+v, %v", notes, err)
	}
	// An old note stays append only.
	if _, err := old.Exec(ctx, `UPDATE agent_notes SET model_id = 'x' WHERE id = $1`, noteID); err == nil {
		t.Error("a note was changed")
	}
}
