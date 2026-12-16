package ledger_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestLegacyInvestigatorRequiresActiveRun(t *testing.T) {
	w := seedAgentWorld(t)
	checkLegacyReaderPrivileges(t, w.roles.Owner)
	db := w.roles.Agents
	ctx := t.Context()
	if _, err := db.AgentCaseSummary(ctx, w.caseA.ID); !errors.Is(err, ledger.ErrNotFound) {
		t.Errorf("unbound case summary returned %v, want not found", err)
	}
	run := claimRun(t, w, w.caseA.ID)
	bound := ledger.WithLegacyRun(ctx, run.ID)
	if summary, err := db.AgentCaseSummary(bound, w.caseA.ID); err != nil || summary.ID != w.caseA.ID {
		t.Fatalf("own case summary = %v, %v", summary.ID, err)
	}
	claimRun(t, w, w.caseB.ID)
	if _, err := db.AgentCaseSummary(bound, w.caseB.ID); !errors.Is(err, ledger.ErrNotFound) {
		t.Errorf("another active case returned %v, want not found", err)
	}
	if _, err := db.FinishAgentRun(ctx, run.ID, ledger.AgentDone, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AgentCaseSummary(bound, w.caseA.ID); !errors.Is(err, ledger.ErrNotFound) {
		t.Errorf("ended run returned %v, want not found", err)
	}
	for _, table := range []string{
		"case_events", "cases", "findings", "evidence", "entities", "finding_occurrences", "finding_entities",
		"finding_evidence", "edges", "endpoints", "collections", "detection_runs",
		"agent_model_cases", "agent_model_findings", "agent_model_evidence", "agent_model_entities",
		"agent_model_occurrences", "agent_model_edges", "agent_model_analyses", "agent_model_collections",
	} {
		if count(t, db, `SELECT count(*) WHERE has_any_column_privilege(current_user,$1,'SELECT')`, table) != 0 {
			t.Errorf("legacy investigator retains direct reads on %s", table)
		}
	}
}

func checkLegacyReaderPrivileges(t *testing.T, owner *ledger.DB) {
	t.Helper()
	// Compare the complete effective list, including PUBLIC and overloads.
	var got []string
	err := owner.QueryRow(t.Context(), `SELECT ARRAY(
		SELECT p.proname || '(' || pg_catalog.oidvectortypes(p.proargtypes) || ')'
		FROM pg_proc p WHERE p.pronamespace=current_schema()::regnamespace
		AND has_function_privilege('fartex_agents',p.oid,'EXECUTE'))`).Scan(&got)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	want := []string{
		"containment_propose(uuid, uuid, uuid, text, integer, jsonb)",
		"legacy_analyses(uuid)",
		"legacy_cases(uuid)",
		"legacy_collections(uuid)",
		"legacy_edges(uuid)",
		"legacy_entities(uuid)",
		"legacy_events(uuid)",
		"legacy_evidence(uuid)",
		"legacy_finding_entities(uuid)",
		"legacy_finding_evidence(uuid)",
		"legacy_findings(uuid)",
		"legacy_lock_case(uuid, uuid)",
		"legacy_note(uuid, text)",
		"legacy_occurrences(uuid)",
		"reach_agent_lease(uuid, uuid, text, integer)",
		"reach_current(jsonb, uuid, uuid, uuid, text, integer)",
		"reach_propose(uuid, jsonb, uuid, uuid, text, integer, text)",
		"reach_read_agent_targets(uuid, uuid, text, integer, text, text)",
	}
	if !slices.Equal(got, want) {
		t.Errorf("legacy executable functions = %v, want %v", got, want)
	}
	if count(t, owner, `SELECT count(*) FROM pg_proc p
		WHERE p.pronamespace=current_schema()::regnamespace AND p.proname LIKE 'legacy\_%'
		AND (NOT p.prosecdef OR p.proconfig IS DISTINCT FROM ARRAY[format('search_path=pg_catalog, %I, pg_temp',current_schema())]
		OR EXISTS (SELECT FROM aclexplode(coalesce(p.proacl,acldefault('f',p.proowner))) a
			WHERE a.grantee NOT IN (p.proowner,'fartex_agents'::regrole) AND a.privilege_type='EXECUTE'))`) != 0 {
		t.Error("legacy reader has an unexpected security mode, search path or grantee")
	}
}

func TestScopedWorkerEffectivePrivileges(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	checkScopedWorkerPrivileges(t, roles.Owner, ledgertest.OpenScopedWorker(t, roles.Owner), ledger.RoleScopedWorker)
}

// Resolve the schema on the owner connection. A worker with no schema access
// must not pass the denial checks by returning an empty current_schema().
func checkScopedWorkerPrivileges(t *testing.T, owner, worker *ledger.DB, role string) {
	t.Helper()
	ctx := t.Context()
	var login, effective string
	if err := worker.QueryRow(ctx, "SELECT session_user, current_user").Scan(&login, &effective); err != nil {
		t.Fatal(err)
	}
	if login != role || effective != role {
		t.Fatalf("expected %s login, got %s acting as %s", role, login, effective)
	}
	var relations int
	var tables, columns, sequences []string
	err := owner.QueryRow(ctx, `WITH objects AS (
		SELECT oid, relname, relkind FROM pg_class WHERE relnamespace=current_schema()::regnamespace
		AND relkind IN ('r','p','v','m','f','S'))
		SELECT count(*) FILTER (WHERE c.relkind <> 'S'),
		ARRAY(SELECT relname FROM objects WHERE relkind <> 'S' AND
			has_table_privilege($1::name,oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') ORDER BY relname),
		ARRAY(SELECT relname FROM objects WHERE relkind <> 'S' AND
			has_any_column_privilege($1::name,oid,'SELECT,INSERT,UPDATE,REFERENCES') ORDER BY relname),
		ARRAY(SELECT relname FROM objects WHERE CASE WHEN relkind = 'S' THEN
			has_sequence_privilege($1::name,oid,'USAGE,SELECT,UPDATE') END ORDER BY relname)
		FROM objects c`, role).Scan(&relations, &tables, &columns, &sequences)
	if err != nil {
		t.Fatal(err)
	}
	if relations == 0 || len(tables)+len(columns)+len(sequences) != 0 {
		t.Errorf("%s checked %d relations, has table privileges on %v, column privileges on %v, sequence privileges on %v",
			role, relations, tables, columns, sequences)
	}
	var got []string
	err = owner.QueryRow(ctx, `SELECT ARRAY(
		SELECT p.proname || '(' || pg_catalog.oidvectortypes(p.proargtypes) || ')'
		FROM pg_proc p WHERE p.pronamespace=current_schema()::regnamespace
		AND has_function_privilege($1::name,p.oid,'EXECUTE'))`, role).Scan(&got)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	want := []string{
		"agent_route_pause(jsonb, jsonb)",
		"agent_tree_claim(jsonb, uuid)",
		"agent_tree_pin(jsonb, text)",
		"agent_tree_save(jsonb, jsonb)",
		"agent_tree_spawn(jsonb, jsonb)",
		"agent_tree_steps(jsonb)",
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s executable functions = %v, want %v", role, got, want)
	}
}
