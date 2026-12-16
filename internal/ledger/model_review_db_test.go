package ledger_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// These tests came out of the independent review of migration 0013. Each rule is
// tested at the trigger or the constraint itself: where a role has no column right,
// the test gives it the right first, so the statement reaches the rule under test
// and the message that comes back is the rule's own and not "permission denied".

// refusedBy runs a statement and wants the rule that refuses it: the SQLSTATE and a
// part of the message of the rule.
func refusedBy(t *testing.T, db *ledger.DB, label, code, message, statement string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := db.Exec(ctx, statement, args...)
	if err == nil {
		t.Errorf("%s: the statement was allowed", label)
		return
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Errorf("%s: not a database error: %v", label, err)
		return
	}
	if pgErr.Code != code || !strings.Contains(pgErr.Message, message) {
		t.Errorf("%s: SQLSTATE %s %q; want %s and a message with %q", label, pgErr.Code, pgErr.Message, code, message)
	}
}

// grantFor gives a role a right for the length of one test, so that a statement of
// that role reaches the trigger and not the check of column rights.
func grantFor(t *testing.T, owner *ledger.DB, grant, revoke string) {
	t.Helper()
	mustExec(t, owner, grant)
	t.Cleanup(func() { _, _ = owner.Exec(context.Background(), revoke) })
}

func agentNoteInsert() string {
	return `INSERT INTO agent_notes (id, case_id, run_id, seq, call_id, text, certainty, citations)
		VALUES ($1, $2, $3, $4, $5, 't', 'observed', $6::jsonb)`
}

// ---- the guard of the run row, at the trigger ----

func TestTheApiBranchOfTheGuardRefusesAModelChangeEvenWithTheColumnRight(t *testing.T) {
	w := seedAgentWorld(t)
	run, _, err := w.roles.API.StartInvestigation(context.Background(), w.caseA.ID, "operator")
	if err != nil {
		t.Fatal(err)
	}
	// Without the column right the statement never reaches the trigger. Give the right.
	grantFor(t, w.roles.Owner, `GRANT UPDATE (model_family, model_id) ON TABLE agent_runs TO fartex_api`,
		`REVOKE UPDATE (model_family, model_id) ON TABLE agent_runs FROM fartex_api`)
	refusedBy(t, w.roles.API, "api sets the model with a stop request", "42501", "the api may not change the model of a run",
		`UPDATE agent_runs SET model_family = 'anthropic', model_id = 'claude-x', stop_requested_at = now() WHERE id = $1`, run.ID)
	refusedBy(t, w.roles.API, "api sets the model alone", "42501", "the api may not change the model of a run",
		`UPDATE agent_runs SET model_family = 'anthropic', model_id = 'claude-x' WHERE id = $1`, run.ID)
	refusedBy(t, w.roles.API, "api sets the model on conflict", "42501", "the api may not change the model of a run",
		`INSERT INTO agent_runs (id, case_id, requested_by) VALUES ($1, $2, 'operator')
		 ON CONFLICT (id) DO UPDATE SET model_family = 'anthropic', model_id = 'claude-x'`, run.ID, run.CaseID)
	if f, m := modelOf(t, w.roles.Owner, "agent_runs", run.ID); f != nil || m != nil {
		t.Errorf("the api stored a model: %v %v", f, m)
	}
	// The same right does not stop the api from asking for a stop.
	if _, err := w.roles.API.Exec(context.Background(), `UPDATE agent_runs SET stop_requested_at = now() WHERE id = $1`, run.ID); err != nil {
		t.Errorf("the api could not ask for a stop: %v", err)
	}
	// The api cannot change a model that is set either.
	mustExec(t, w.roles.Owner, `UPDATE agent_runs SET model_family = 'anthropic', model_id = 'claude-x' WHERE id = $1`, run.ID)
	refusedBy(t, w.roles.API, "api changes the model", "42501", "the api may not change the model of a run",
		`UPDATE agent_runs SET model_family = 'other', model_id = 'other-x' WHERE id = $1`, run.ID)
	refusedBy(t, w.roles.API, "api clears the model", "42501", "the api may not change the model of a run",
		`UPDATE agent_runs SET model_family = NULL, model_id = NULL WHERE id = $1`, run.ID)
}

func TestTheModelOfAQueuedRunCannotBeSet(t *testing.T) {
	w := seedAgentWorld(t)
	run, _, err := w.roles.API.StartInvestigation(context.Background(), w.caseA.ID, "operator")
	if err != nil || run.Status != "queued" {
		t.Fatalf("run = %+v, %v", run, err)
	}
	refusedBy(t, w.roles.Agents, "set the model of a queued run", "42501", "recorded while it runs",
		`UPDATE agent_runs SET model_family = 'anthropic', model_id = 'claude-x' WHERE id = $1`, run.ID)
	if f, m := modelOf(t, w.roles.Owner, "agent_runs", run.ID); f != nil || m != nil {
		t.Errorf("a queued run has a model: %v %v", f, m)
	}
}

func TestTheModelMustBeSetInItsOwnPreTurnRunState(t *testing.T) {
	w := seedAgentWorld(t)
	run := claimRun(t, w, w.caseA.ID)
	for _, extra := range []string{`turns = 1`, `status = 'done', finished_at = now()`} {
		refusedBy(t, w.roles.Agents, "set the model with "+extra, "42501", "recorded while it runs",
			`UPDATE agent_runs SET model_family = 'anthropic', model_id = 'claude-x', `+extra+` WHERE id = $1`, run.ID)
	}
}

// The model of a run and the model of its notes must agree. A note takes the model of
// its run when it is written (the trigger of 0013), so the model of a run may be set
// only while the run has no note: a note that was written first would keep NULL beside a
// run that has a model.
func TestTheModelOfARunCannotBeSetWhenItAlreadyHasANote(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	cite := `[{"kind":"finding","id":"` + w.findingA + `"}]`
	run := claimRun(t, w, w.caseA.ID)
	// The run has not begun a turn and has no model yet: the database lets the role write a note.
	if _, err := w.roles.Agents.Exec(ctx, agentNoteInsert(), ledger.NewID(), w.caseA.ID, run.ID, 1, "c1", cite); err != nil {
		t.Fatalf("a note before the model is set: %v", err)
	}
	refusedBy(t, w.roles.Agents, "set the model after a note", "42501", "has a note",
		`UPDATE agent_runs SET model_family = 'anthropic', model_id = 'claude-x' WHERE id = $1`, run.ID)
	if f, m := modelOf(t, w.roles.Owner, "agent_runs", run.ID); f != nil || m != nil {
		t.Errorf("the run got a model: %v %v", f, m)
	}
	// So a note and its run always agree.
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM agent_notes n JOIN agent_runs r ON r.id = n.run_id
		WHERE n.model_family IS DISTINCT FROM r.model_family OR n.model_id IS DISTINCT FROM r.model_id`); n != 0 {
		t.Errorf("%d notes disagree with the model of their run", n)
	}

	// A run whose model is set first: its notes carry that model, and nothing else changes.
	second := w.caseB.ID
	run2 := claimRun(t, w, second)
	mustExec(t, w.roles.Agents, `UPDATE agent_runs SET model_family = 'anthropic', model_id = 'claude-x' WHERE id = $1`, run2.ID)
	cite2 := `[{"kind":"finding","id":"` + w.findingB + `"}]`
	if _, err := w.roles.Agents.Exec(ctx, agentNoteInsert(), ledger.NewID(), second, run2.ID, 1, "c1", cite2); err != nil {
		t.Fatalf("a note after the model is set: %v", err)
	}
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM agent_notes n JOIN agent_runs r ON r.id = n.run_id
		WHERE n.model_family IS DISTINCT FROM r.model_family OR n.model_id IS DISTINCT FROM r.model_id`); n != 0 {
		t.Errorf("%d notes disagree with the model of their run", n)
	}
}

func TestConcurrentNoteAndModelWritesAgree(t *testing.T) {
	for _, tc := range []struct {
		name       string
		noteFirst  bool
		modelLevel pgx.TxIsoLevel
		wantCode   string
	}{
		{name: "model first", modelLevel: pgx.ReadCommitted},
		{name: "note first", noteFirst: true, modelLevel: pgx.ReadCommitted, wantCode: "42501"},
		{name: "note first with a repeatable snapshot", noteFirst: true, modelLevel: pgx.RepeatableRead, wantCode: "40001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := seedAgentWorld(t)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			run := claimRun(t, w, w.caseA.ID)
			note, err := w.roles.Agents.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
			if err != nil {
				t.Fatal(err)
			}
			defer note.Rollback(ctx)
			model, err := w.roles.Agents.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: tc.modelLevel})
			if err != nil {
				t.Fatal(err)
			}
			defer model.Rollback(ctx)
			// Establish the model writer's snapshot before the note exists.
			var status string
			if err := model.QueryRow(ctx, `SELECT status FROM agent_runs WHERE id = $1`, run.ID).Scan(&status); err != nil {
				t.Fatal(err)
			}
			cite := `[{"kind":"finding","id":"` + w.findingA + `"}]`
			writeNote := func(ctx context.Context) error {
				_, err := note.Exec(ctx, agentNoteInsert()+` ON CONFLICT (run_id, call_id) DO NOTHING`,
					ledger.NewID(), w.caseA.ID, run.ID, 1, "c1", cite)
				return err
			}
			setModel := func(ctx context.Context) error {
				_, err := model.Exec(ctx, `UPDATE agent_runs SET model_family = 'anthropic', model_id = 'claude-x' WHERE id = $1`, run.ID)
				return err
			}
			first, second := model, note
			start, finish := setModel, writeNote
			if tc.noteFirst {
				first, second = note, model
				start, finish = writeNote, setModel
			}
			if err := start(ctx); err != nil {
				t.Fatal(err)
			}
			blocked, err := completeOverlappingAgentWrite(t, ctx, w.roles.Owner, first, second, finish)
			if err == nil {
				if err := second.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if tc.wantCode == "" {
				if err != nil {
					t.Errorf("second write: %v", err)
				}
			} else {
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != tc.wantCode {
					t.Errorf("second write = %v, want SQLSTATE %s", err, tc.wantCode)
				}
			}
			if !blocked {
				t.Error("second session did not wait for the first session's run row lock")
			}
			if n := count(t, w.roles.Owner, `SELECT count(*) FROM agent_notes n JOIN agent_runs r ON r.id = n.run_id
				WHERE r.id = $1 AND n.model_family IS NOT DISTINCT FROM r.model_family
				AND n.model_id IS NOT DISTINCT FROM r.model_id`, run.ID); n != 1 {
				t.Errorf("got %d notes matching the model of the run, want 1", n)
			}
		})
	}
}

func completeOverlappingAgentWrite(t *testing.T, ctx context.Context, observer *ledger.DB, first, second pgx.Tx, write func(context.Context) error) (bool, error) {
	t.Helper()
	firstPID, secondPID := first.Conn().PgConn().PID(), second.Conn().PgConn().PID()
	writeCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- write(writeCtx)
	}()
	defer func() {
		cancel()
		<-finished
	}()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			if commitErr := first.Commit(ctx); commitErr != nil {
				t.Fatal(commitErr)
			}
			return false, err
		case <-tick.C:
			var blocked bool
			if err := observer.QueryRow(ctx, `SELECT $1 = ANY(pg_blocking_pids($2))`, int32(firstPID), int32(secondPID)).Scan(&blocked); err != nil {
				t.Fatal(err)
			}
			if blocked {
				if err := first.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				return true, <-done
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestNoteAndModelWritesInOneStatementAgree(t *testing.T) {
	const setModel = `UPDATE agent_runs SET model_family = 'anthropic', model_id = 'claude-x'`
	const addNote = `INSERT INTO agent_notes (id, case_id, run_id, seq, call_id, text, certainty, citations)`
	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"model first", `WITH model AS (` + setModel + ` WHERE id = $1 RETURNING id)
			` + addNote + ` SELECT gen_random_uuid(), $2::uuid, id, 1, 'c1', 'note', 'observed', $3::jsonb FROM model`},
		{"note first", `WITH note AS (` + addNote + ` VALUES (gen_random_uuid(), $2, $1, 1, 'c1', 'note', 'observed', $3) RETURNING run_id)
			` + setModel + ` FROM note WHERE agent_runs.id = note.run_id`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := seedAgentWorld(t)
			run := claimRun(t, w, w.caseA.ID)
			cite := `[{"kind":"finding","id":"` + w.findingA + `"}]`
			_, err := w.roles.Agents.Exec(t.Context(), tc.sql, run.ID, w.caseA.ID, cite)
			if tc.name == "model first" && err != nil {
				t.Fatalf("model followed by a note: %v", err)
			}
			if err != nil {
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || (pgErr.Code != "42501" && pgErr.Code != "27000") {
					t.Fatalf("note followed by a model failed unexpectedly: %v", err)
				}
			}
			if n := count(t, w.roles.Owner, `SELECT count(*) FROM agent_notes n JOIN agent_runs r ON r.id = n.run_id
				WHERE r.id = $1 AND (n.model_family IS DISTINCT FROM r.model_family
				OR n.model_id IS DISTINCT FROM r.model_id)`, run.ID); n != 0 {
				t.Errorf("got %d notes with a model that differs from the run", n)
			}
		})
	}
}

func TestNoteWaitsForConcurrentAPIStop(t *testing.T) {
	w := seedAgentWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	run := claimRun(t, w, w.caseA.ID)
	mustExec(t, w.roles.Owner, `UPDATE jobs SET locked_at = now() - interval '1 minute' WHERE payload ->> 'run_id' = $1`, run.ID)
	stop, err := w.roles.API.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stop.Rollback(ctx)
	if _, err := stop.Exec(ctx, `UPDATE agent_runs SET status = 'stopped', stop_reason = 'operator_stop',
		finished_at = now(), stop_requested_at = now() WHERE id = $1`, run.ID); err != nil {
		t.Fatal(err)
	}
	note, err := w.roles.Agents.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer note.Rollback(ctx)
	blocked, err := completeOverlappingAgentWrite(t, ctx, w.roles.Owner, stop, note, func(ctx context.Context) error {
		cite := `[{"kind":"finding","id":"` + w.findingA + `"}]`
		_, err := note.Exec(ctx, agentNoteInsert(), ledger.NewID(), w.caseA.ID, run.ID, 1, "c1", cite)
		return err
	})
	var pgErr *pgconn.PgError
	if !blocked || !errors.As(err, &pgErr) || pgErr.Code != "23514" || !strings.Contains(pgErr.Message, "running investigation") {
		t.Errorf("the note did not wait and reject the stopped run: blocked=%v, error=%v", blocked, err)
	}
}

// ---- the heartbeat, at the trigger ----

func TestTheInvestigatorCannotRenameTheGatewayRowEvenWithTheColumnRight(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	grantFor(t, w.roles.Owner, `GRANT UPDATE (service) ON TABLE service_health TO fartex_agents`,
		`REVOKE UPDATE (service) ON TABLE service_health FROM fartex_agents`)
	if err := w.roles.Agents.RecordServiceHealth(ctx, ledger.ServiceGateway, ledger.HealthReachable, ""); err != nil {
		t.Fatal(err)
	}
	refusedBy(t, w.roles.Agents, "rename the gateway row", "42501", "only the heartbeat of the gateway",
		`UPDATE service_health SET service = 'api' WHERE service = 'gateway'`)
	// A row of another service is not the investigator's to take, by rename or by change.
	mustExec(t, w.roles.Owner, `DELETE FROM service_health`)
	mustExec(t, w.roles.Owner, `INSERT INTO service_health (service, state) VALUES ('other', 'reachable')`)
	refusedBy(t, w.roles.Agents, "rename another row to the gateway", "42501", "only the heartbeat of the gateway",
		`UPDATE service_health SET service = 'gateway' WHERE service = 'other'`)
	refusedBy(t, w.roles.Agents, "change another row", "42501", "only the heartbeat of the gateway",
		`UPDATE service_health SET state = 'unreachable' WHERE service = 'other'`)
	if n := count(t, w.roles.Owner, `SELECT count(*) FROM service_health WHERE service = 'other' AND state = 'reachable'`); n != 1 {
		t.Errorf("the other row changed")
	}
}

// The investigator cannot choose the time of the heartbeat: the database clock sets it.
func TestTheInvestigatorCannotForgeTheTimeOfTheHeartbeat(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	age := func() float64 {
		var seconds float64
		if err := w.roles.Owner.QueryRow(ctx, `SELECT extract(epoch FROM now() - checked_at)::float8 FROM service_health WHERE service = 'gateway'`).Scan(&seconds); err != nil {
			t.Fatal(err)
		}
		return seconds
	}
	insert := `INSERT INTO service_health (service, state, checked_at, detail) VALUES ('gateway', 'reachable', $1::timestamptz, '')`

	// An insert with a time of its own: the row gets the time of the database.
	for name, forged := range map[string]string{"a day ago": "now() - interval '1 day'", "in a day": "now() + interval '1 day'"} {
		mustExec(t, w.roles.Owner, `DELETE FROM service_health`)
		if _, err := w.roles.Agents.Exec(ctx, strings.Replace(insert, "$1::timestamptz", forged, 1)); err != nil {
			t.Fatalf("insert (%s): %v", name, err)
		}
		if a := age(); a < -2 || a > 5 {
			t.Errorf("insert with a time %s: the heartbeat is %.1f seconds old, want about 0", name, a)
		}
	}
	// An update cannot name the time.
	refusedBy(t, w.roles.Agents, "update checked_at", "42501", "permission denied",
		`UPDATE service_health SET checked_at = now() + interval '1 hour' WHERE service = 'gateway'`)
	refusedBy(t, w.roles.Agents, "upsert with checked_at", "42501", "permission denied",
		`INSERT INTO service_health (service, state, checked_at) VALUES ('gateway', 'reachable', now() + interval '1 hour')
		 ON CONFLICT (service) DO UPDATE SET state = EXCLUDED.state, checked_at = EXCLUDED.checked_at`)
	// An update of the state renews the time, from the database clock: a probe that found
	// the gateway is a heartbeat, and the code that writes it does not pass a time.
	mustExec(t, w.roles.Owner, `UPDATE service_health SET checked_at = now() - interval '1 hour'`)
	if _, err := w.roles.Agents.Exec(ctx, `UPDATE service_health SET state = 'unreachable', detail = 'gateway_down' WHERE service = 'gateway'`); err != nil {
		t.Fatal(err)
	}
	if a := age(); a < -2 || a > 5 {
		t.Errorf("after an update of the state the heartbeat is %.1f seconds old", a)
	}
	// The ledger code writes it the same way, and the api believes it.
	mustExec(t, w.roles.Owner, `UPDATE service_health SET checked_at = now() - interval '1 hour'`)
	if err := w.roles.Agents.RecordServiceHealth(ctx, ledger.ServiceGateway, ledger.HealthReachable, ""); err != nil {
		t.Fatal(err)
	}
	if health, err := w.roles.API.GatewayHealth(ctx); err != nil || health.State != ledger.HealthReachable {
		t.Errorf("health after RecordServiceHealth = %+v, %v", health, err)
	}
	// The owner is not held to the rule: it writes any time (a repair, a test).
	mustExec(t, w.roles.Owner, `UPDATE service_health SET checked_at = now() - interval '1 hour'`)
	if a := age(); a < 3500 {
		t.Errorf("the owner could not set the time: %.0f seconds", a)
	}
}

func TestHeartbeatUsesTheClockAtTheWrite(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := t.Context()
	tx, err := w.roles.Agents.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var transactionStart, beforeWrite time.Time
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&transactionStart); err != nil {
		t.Fatal(err)
	}
	if err := w.roles.Owner.QueryRow(ctx, `INSERT INTO service_health (service, state, checked_at)
		VALUES ('gateway', 'unreachable', clock_timestamp()) RETURNING checked_at`).Scan(&beforeWrite); err != nil {
		t.Fatal(err)
	}
	if !beforeWrite.After(transactionStart) {
		t.Fatal("the heartbeat fixture did not establish a later write")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO service_health (service, state) VALUES ('gateway', 'reachable')
		ON CONFLICT (service) DO UPDATE SET state = EXCLUDED.state`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// The writer cannot read checked_at. Verify the committed update independently.
	var checked time.Time
	if err := w.roles.Owner.QueryRow(ctx, `SELECT checked_at FROM service_health
		WHERE service='gateway' AND state='reachable'`).Scan(&checked); err != nil {
		t.Fatal(err)
	}
	if checked.Before(beforeWrite) {
		t.Error("the upsert wrote a heartbeat from before the preceding write")
	}
}

// The edges of the time rules of GatewayHealth: three intervals old at most, and a
// small allowance for a heartbeat that is a little ahead of the database clock.
func TestGatewayHealthBelievesAHeartbeatOnlyInsideItsTimeWindow(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	maxAge := int(ledger.GatewayHealthMaxAge / time.Second)
	for _, tc := range []struct {
		name    string
		offset  int // seconds: positive is in the past
		want    string
		checked bool
	}{
		{"fresh", 0, ledger.HealthReachable, true},
		{"a little ahead (inside the allowance)", -3, ledger.HealthReachable, true},
		{"too far ahead", -9, ledger.HealthUnknown, true},
		{"nearly too old", maxAge - 3, ledger.HealthReachable, true},
		{"too old", maxAge + 3, ledger.HealthUnknown, true},
	} {
		for _, state := range []string{"reachable", "unreachable"} {
			mustExec(t, w.roles.Owner, `DELETE FROM service_health`)
			mustExec(t, w.roles.Owner, `INSERT INTO service_health (service, state, checked_at) VALUES ('gateway', $1, now() - $2 * interval '1 second')`, state, tc.offset)
			got, err := w.roles.API.GatewayHealth(ctx)
			want := tc.want
			if want == ledger.HealthReachable {
				want = state
			}
			if err != nil || got.State != want || got.CheckedAt == nil {
				t.Errorf("%s, stored %s: health = %+v, %v; want %s", tc.name, state, got, err, want)
			}
		}
	}
}

// ---- model id: the database and the code state the same rule ----

func TestTheModelIdRuleOfTheDatabaseIsTheRuleOfTheCode(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	cases := []string{
		"claude-opus-5-5", "gpt-4o", "meta/llama-3.1-70b:free", "model@2025+beta_1.x", "a", "9lives",
		strings.Repeat("m", 128), strings.Repeat("m", 129), strings.Repeat("m", 200),
		"with space", " leading", "trailing ", "-starts-with-dash", ".dot", "_under", "café", "日本",
		"semi;colon", "quote'x", "back\\slash", "pct%", "tab\tx", "new\nline", "trailing-newline\n", "nul-free‮flip", "​zero",
		"<b>", "a=b", "a,b", "a b", "ok-until-\x7f",
	}
	for i, model := range cases {
		if strings.ContainsRune(model, 0) {
			continue
		}
		ref := fmt.Sprintf("model-%d", i)
		err := insertEndedRunWithModel(w, ctx, ref, "anthropic", model)
		accepted := err == nil
		if want := ledger.ValidModel("anthropic", model); accepted != want {
			t.Errorf("model id %q: the database accepts it = %v, the code says %v (%v)", model, accepted, want, err)
		}
		if err != nil {
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
				t.Errorf("model id %q: refused with %v, want a check violation", model, err)
			}
		}
	}
	// The two tables hold the same rule.
	var runs, notes string
	if err := w.roles.Owner.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'agent_runs_model_ck' AND conrelid = 'agent_runs'::regclass`).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if err := w.roles.Owner.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'agent_notes_model_ck' AND conrelid = 'agent_notes'::regclass`).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if runs != notes || !strings.Contains(runs, "{0,127}") {
		t.Errorf("the constraints differ or do not hold the code's rule:\nruns:  %s\nnotes: %s", runs, notes)
	}
}

func insertEndedRunWithModel(w *agentWorld, ctx context.Context, tag, family, model string) error {
	_, err := w.roles.Owner.Exec(ctx, `INSERT INTO agent_runs (id, case_id, requested_by, status, finished_at, model_family, model_id)
		VALUES ($1, $2, $3, 'done', now(), $4, $5)`, ledger.NewID(), w.caseA.ID, "operator "+tag, family, model)
	return err
}

// A ledger at version 13 can hold a model id that 0014 does not allow (0013 let through
// 200 characters and spaces). The upgrade does not fail on it and does not rewrite it. A run
// that is still active keeps no model it cannot be updated with.
func TestUpgradeFromVersion13HandlesModelIdsThatTheNewRuleRefuses(t *testing.T) {
	ctx := context.Background()
	old := ledgertest.OpenUnmigrated(t)
	if applied, err := ledger.MigrateTo(ctx, old.Pool, 13); err != nil || applied != 13 {
		t.Fatalf("MigrateTo(13) = %d, %v", applied, err)
	}
	const caseA, caseB, caseC = "22222222-2222-4222-8222-222222222222", "22222222-2222-4222-8222-222222222223", "22222222-2222-4222-8222-222222222224"
	const runDone, runActive, runGood, runWithNote = "66666666-6666-4666-8666-666666666661", "66666666-6666-4666-8666-666666666662",
		"66666666-6666-4666-8666-666666666663", "66666666-6666-4666-8666-666666666664"
	const noteID, activeNote = "77777777-7777-4777-8777-777777777777", "77777777-7777-4777-8777-777777777778"
	mustExec(t, old, `INSERT INTO operators (id, name) VALUES ('11111111-1111-4111-8111-111111111111', 'operator')`)
	for ref, id := range map[string]string{"C-0001": caseA, "C-0002": caseB, "C-0003": caseC} {
		mustExec(t, old, `INSERT INTO cases (id, ref, title, created_by) VALUES ($1, $2, 'Old case', '11111111-1111-4111-8111-111111111111')`, id, ref)
	}
	long := strings.Repeat("x", 150)
	mustExec(t, old, `INSERT INTO agent_runs (id, case_id, requested_by, status, started_at, finished_at, model_family, model_id)
		VALUES ($1, $2, 'operator', 'done', now(), now(), 'anthropic', 'a model with spaces')`, runDone, caseA)
	mustExec(t, old, `INSERT INTO agent_notes (id, case_id, run_id, seq, call_id, text, certainty, citations)
		VALUES ($1, $2, $3, 1, 'c1', 'An old note.', 'observed', '[{"kind":"finding","id":"44444444-4444-4444-8444-444444444444"}]')`, noteID, caseA, runDone)
	mustExec(t, old, `INSERT INTO agent_runs (id, case_id, requested_by, status, started_at, model_family, model_id)
		VALUES ($1, $2, 'operator', 'running', now(), 'anthropic', $3)`, runActive, caseB, long)
	mustExec(t, old, `INSERT INTO agent_runs (id, case_id, requested_by, status, started_at, model_family, model_id)
		VALUES ($1, $2, 'operator', 'running', now(), 'anthropic', $3)`, runWithNote, caseC, long)
	mustExec(t, old, `INSERT INTO agent_notes (id, case_id, run_id, seq, call_id, text, certainty, citations)
		VALUES ($1, $2, $3, 1, 'c1', 'An old note.', 'observed', '[{"kind":"finding","id":"44444444-4444-4444-8444-444444444444"}]')`, activeNote, caseC, runWithNote)
	if _, err := ledger.Migrate(ctx, old.Pool); err != nil {
		t.Fatalf("the upgrade failed on a model id of the old rule: %v", err)
	}
	// A run that ended keeps what it wrote, and so does its note.
	if f, m := modelOf(t, old, "agent_runs", runDone); f == nil || m == nil || *m != "a model with spaces" {
		t.Errorf("the ended run lost its model: %v %v", f, m)
	}
	if f, m := modelOf(t, old, "agent_notes", noteID); f == nil || m == nil || *m != "a model with spaces" {
		t.Errorf("the note lost its model: %v %v", f, m)
	}
	// A run that is active cannot be updated with a model that the rule refuses, so the
	// upgrade clears it: "model not recorded" is what the portal shows then.
	if f, m := modelOf(t, old, "agent_runs", runActive); f != nil || m != nil {
		t.Errorf("the active run keeps a model that the rule refuses: %v %v", f, m)
	}
	mustExec(t, old, `UPDATE agent_runs SET tokens_in = 5 WHERE id = $1`, runActive)
	// An active run that already wrote a note keeps its historical attribution.
	if n := count(t, old, `SELECT count(*) FROM agent_runs r JOIN agent_notes n ON r.id = n.run_id
		WHERE r.id = $1 AND r.status = 'stopped' AND r.stop_reason = 'interrupted'
		AND r.model_id = $2 AND n.model_id = r.model_id AND n.model_family = r.model_family`, runWithNote, long); n != 1 {
		t.Error("the legacy run with a note was not stopped with its attribution intact")
	}

	// From now on the rule holds for every new row and every changed row.
	_, err := old.Exec(ctx, `INSERT INTO agent_runs (id, case_id, requested_by, status, finished_at, model_family, model_id)
		VALUES ($1, $2, 'operator', 'done', now(), 'anthropic', 'a model with spaces')`, runGood, caseA)
	if err == nil {
		t.Error("a new run with a model id that has spaces was stored")
	}
	if _, err := old.Exec(ctx, `INSERT INTO agent_runs (id, case_id, requested_by, status, finished_at, model_family, model_id)
		VALUES ($1, $2, 'operator', 'done', now(), 'anthropic', 'claude-x')`, runGood, caseA); err != nil {
		t.Errorf("a new run with a good model id was refused: %v", err)
	}
	// The constraint could not be checked against the old rows, and says so.
	for _, name := range []string{"agent_runs_model_ck", "agent_notes_model_ck"} {
		var validated bool
		if err := old.QueryRow(ctx, `SELECT convalidated FROM pg_constraint WHERE conname = $1
			AND connamespace = current_schema()::regnamespace`, name).Scan(&validated); err != nil || validated {
			t.Errorf("%s validated = %v, %v; want false with a legacy row", name, validated, err)
		}
	}
}

// With nothing in the way the upgrade checks the old rows too, so the constraint is validated.
func TestUpgradeFromVersion13WithCleanRowsValidatesTheModelRule(t *testing.T) {
	ctx := context.Background()
	old := ledgertest.OpenUnmigrated(t)
	if applied, err := ledger.MigrateTo(ctx, old.Pool, 13); err != nil || applied != 13 {
		t.Fatalf("MigrateTo(13) = %d, %v", applied, err)
	}
	mustExec(t, old, `INSERT INTO operators (id, name) VALUES ('11111111-1111-4111-8111-111111111111', 'operator')`)
	mustExec(t, old, `INSERT INTO cases (id, ref, title, created_by) VALUES ('22222222-2222-4222-8222-222222222222', 'C-0001', 'Old case', '11111111-1111-4111-8111-111111111111')`)
	mustExec(t, old, `INSERT INTO agent_runs (id, case_id, requested_by, status, finished_at, model_family, model_id)
		VALUES ('66666666-6666-4666-8666-666666666661', '22222222-2222-4222-8222-222222222222', 'operator', 'done', now(), 'anthropic', 'claude-opus-5-5')`)
	if _, err := ledger.Migrate(ctx, old.Pool); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"agent_runs_model_ck", "agent_notes_model_ck"} {
		var validated bool
		if err := old.QueryRow(ctx, `SELECT convalidated FROM pg_constraint WHERE conname = $1`, name).Scan(&validated); err != nil || !validated {
			t.Errorf("%s validated = %v, %v; want true", name, validated, err)
		}
	}
}

// constraintDump lists every CHECK constraint of the schema with its definition and
// whether it is validated, so that the parity test compares constraints as well as
// rights and triggers.
func constraintDump(t *testing.T, db *ledger.DB) string {
	t.Helper()
	rows, err := db.Query(context.Background(), `SELECT c.relname, k.conname, k.convalidated, pg_get_constraintdef(k.oid)
		FROM pg_constraint k JOIN pg_class c ON c.oid = k.conrelid
		WHERE c.relnamespace = current_schema()::regnamespace AND k.contype = 'c' ORDER BY 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out strings.Builder
	for rows.Next() {
		var table, name, def string
		var validated bool
		if err := rows.Scan(&table, &name, &validated, &def); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "constraint %s %s validated=%v %s\n", table, name, validated, def)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}
