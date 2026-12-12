package ledger_test

import (
	"reflect"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestAPIAgentRunPrivilegesRefuseWrites(t *testing.T) {
	w := seedAgentWorld(t)
	refuseNonRequestAgentWrites(t, w.roles.API, w.caseA.ID)

	run, created, err := w.roles.API.StartInvestigation(t.Context(), w.caseA.ID, "operator")
	if err != nil || !created || run.Status != ledger.AgentQueued || run.StartedAt != nil || run.FinishedAt != nil {
		t.Fatalf("start as API = %+v, created %v, %v", run, created, err)
	}
	// A queued run has no worker, so the cancel ends it at once (stopped, operator_stop).
	stopped, err := w.roles.API.RequestAgentStop(t.Context(), run.ID)
	if err != nil || stopped.StopRequestedAt == nil || stopped.Status != ledger.AgentStopped || stopped.StopReason != "operator_stop" || stopped.FinishedAt == nil {
		t.Fatalf("request stop as API = %+v, %v", stopped, err)
	}
}

func refuseNonRequestAgentWrites(t *testing.T, api *ledger.DB, caseID string) {
	t.Helper()
	refused(t, api, "api inserts a finished run", `INSERT INTO agent_runs (id, case_id, requested_by, status, finished_at)
		VALUES (gen_random_uuid(), $1, 'operator', 'done', now())`, caseID)
	refused(t, api, "api inserts tokens", `INSERT INTO agent_runs (id, case_id, requested_by, tokens_in)
		VALUES (gen_random_uuid(), $1, 'operator', 1)`, caseID)
	refused(t, api, "api inserts a message", `INSERT INTO agent_runs (id, case_id, requested_by, message)
		VALUES (gen_random_uuid(), $1, 'operator', 'message')`, caseID)
	refused(t, api, "api inserts a start time", `INSERT INTO agent_runs (id, case_id, requested_by, started_at)
		VALUES (gen_random_uuid(), $1, 'operator', now())`, caseID)
	refused(t, api, "api seeds a stop request", `INSERT INTO agent_runs (id, case_id, requested_by, stop_requested_at)
		VALUES (gen_random_uuid(), $1, 'operator', now())`, caseID)
	for label, statement := range map[string]string{
		"api updates tokens": `UPDATE agent_runs SET tokens_in = 1, tokens_out = 1`,
		"api inserts steps":  `INSERT INTO agent_steps (run_id, seq, kind, summary) VALUES (gen_random_uuid(), 1, 'error', 'x')`,
		"api updates steps":  `UPDATE agent_steps SET summary = 'x'`,
		"api inserts notes": `INSERT INTO agent_notes (id, case_id, run_id, seq, call_id, text, certainty, citations)
			VALUES (gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), 1, 'c', 't', 'observed', '[{}]')`,
		"api updates notes": `UPDATE agent_notes SET text = 'x'`,
		"api deletes runs":  `DELETE FROM agent_runs`,
		"api deletes steps": `DELETE FROM agent_steps`,
		"api deletes notes": `DELETE FROM agent_notes`,
	} {
		refused(t, api, label, statement)
	}
}

func TestVersionTenAgentRunUpgradeKeepsRunsAndMatchesFreshPrivileges(t *testing.T) {
	ctx := t.Context()
	fresh := ledgertest.Open(t)
	old := ledgertest.OpenUnmigrated(t)
	if applied, err := ledger.MigrateTo(ctx, old.Pool, 10); err != nil || applied != 10 {
		t.Fatalf("MigrateTo(10) = %d, %v", applied, err)
	}
	const caseID = "22222222-2222-4222-8222-222222222222"
	mustExec(t, old, `INSERT INTO operators (id, name) VALUES ('11111111-1111-4111-8111-111111111111', 'operator')`)
	mustExec(t, old, `INSERT INTO cases (id, ref, title, created_by)
		VALUES ($1, 'C-0001', 'Old case', '11111111-1111-4111-8111-111111111111')`, caseID)
	var canInsertTable bool
	if err := old.QueryRow(ctx, `SELECT has_table_privilege('fartex_api', 'agent_runs', 'INSERT')`).Scan(&canInsertTable); err != nil || !canInsertTable {
		t.Fatalf("version 10 table INSERT = %v, %v", canInsertTable, err)
	}
	roles := ledgertest.RolesFor(t, old)
	// The ledger is at version 10 here and has no model columns: the run is made, and read before the
	// upgrade, with the columns of that version.
	run := ledger.AgentRun{ID: ledger.NewID()}
	mustExec(t, old, `INSERT INTO agent_runs (id, case_id, requested_by) VALUES ($1, $2, 'operator')`, run.ID, caseID)
	before := run
	if err := old.QueryRow(ctx, `SELECT case_id::text, role, status, stop_reason, message, requested_by, graph_version_read,
		tokens_in, tokens_out, turns, stop_requested_at, created_at, started_at, finished_at FROM agent_runs WHERE id = $1`, run.ID).Scan(
		&before.CaseID, &before.Role, &before.Status, &before.StopReason, &before.Message, &before.RequestedBy, &before.GraphVersionRead,
		&before.TokensIn, &before.TokensOut, &before.Turns, &before.StopRequestedAt, &before.CreatedAt, &before.StartedAt, &before.FinishedAt); err != nil {
		t.Fatal(err)
	}
	before.CreatedAt = before.CreatedAt.UTC()

	if applied, err := ledger.Migrate(ctx, old.Pool); err != nil || applied < 1 {
		t.Fatalf("upgrade from 10 applied %d migrations, %v", applied, err)
	}
	if version, err := old.SchemaVersion(ctx); err != nil || version < 11 {
		t.Fatalf("schema version after the upgrade = %d, %v", version, err)
	}
	if a, b := privilegeDump(t, fresh), privilegeDump(t, old); a != b {
		t.Fatalf("fresh and upgraded rights differ\n%s", firstDifference(a, b))
	}
	if err := old.QueryRow(ctx, `SELECT has_table_privilege('fartex_api', 'agent_runs', 'INSERT')`).Scan(&canInsertTable); err != nil || canInsertTable {
		t.Fatalf("upgraded table INSERT = %v, %v", canInsertTable, err)
	}
	after, err := roles.API.GetAgentRun(ctx, run.ID)
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("run after upgrade = %+v, %v; before = %+v", after, err, before)
	}
	refuseNonRequestAgentWrites(t, roles.API, caseID)
}
