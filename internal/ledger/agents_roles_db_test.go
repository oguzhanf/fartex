package ledger_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// The investigator role (fartex_agents) reads what its tools show and writes its
// own rows. Every other statement is refused by the database itself: the rule does
// not depend on the code that runs as the role.
func TestInvestigatorRoleIsRefusedEverythingOutsideItsTables(t *testing.T) {
	w := seedAgentWorld(t)
	db := w.roles.Agents
	for label, statement := range map[string]string{
		// Evidence, custody, findings, the graph: no writes.
		"insert a finding":       `INSERT INTO findings (id, case_id, title, summary, source, created_by) VALUES (gen_random_uuid(), gen_random_uuid(), 't', 's', '{}', 'x')`,
		"change a finding count": `UPDATE findings SET occurrence_count = 99`,
		"change a finding title": `UPDATE findings SET title = 'changed'`,
		"delete a finding":       `DELETE FROM findings`,
		"insert an occurrence":   `INSERT INTO finding_occurrences (finding_id, case_id, evidence_id, channel, event_id, record_id) VALUES (gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), 'c', 1, 1)`,
		"insert an entity":       `INSERT INTO entities (id, case_id, kind, key, display) VALUES (gen_random_uuid(), gen_random_uuid(), 'host', 'k', 'd')`,
		"change an entity":       `UPDATE entities SET display = 'changed'`,
		"insert an edge":         `INSERT INTO edges (id, case_id, src_entity_id, dst_entity_id, kind) VALUES (gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), 'ran_on')`,
		"insert evidence":        `INSERT INTO evidence (id, case_id, sha256, size_bytes, kind, original_name, source, stored_at, added_by) VALUES (gen_random_uuid(), gen_random_uuid(), 'h', 1, 'file', 'n', '{}', 's', 'x')`,
		"change evidence":        `UPDATE evidence SET event_log = true`,
		"delete evidence":        `DELETE FROM evidence`,
		"insert custody":         `INSERT INTO custody_events (evidence_id, at, actor, action, prev_hash, entry_hash) VALUES (gen_random_uuid(), now(), 'x', 'read', 'p', 'h')`,
		"read custody":           `SELECT entry_hash FROM custody_events`,
		"insert audit":           `INSERT INTO audit_log (actor, action, object_type, object_id) VALUES ('x', 'y', 'z', 'w')`,
		"read audit":             `SELECT actor FROM audit_log`,
		"change a collection":    `UPDATE collections SET status = 'done'`,
		"insert a collection":    `INSERT INTO collections (id) VALUES (gen_random_uuid())`,
		"change an endpoint":     `UPDATE endpoints SET hostname = 'x'`,
		"change a case title":    `UPDATE cases SET title = 'x'`,
		"change a case status":   `UPDATE cases SET status = 'closed'`,
		"insert a case":          `INSERT INTO cases (id, ref, title, created_by) VALUES (gen_random_uuid(), 'C-9', 't', gen_random_uuid())`,
		"insert a detection run": `INSERT INTO detection_runs (id) VALUES (gen_random_uuid())`,
		"change a detection run": `UPDATE detection_runs SET status = 'done'`,
		"read sessions":          `SELECT token_hash FROM sessions`,
		"write sessions":         `UPDATE sessions SET revoked_at = now()`,
		"read login links":       `SELECT token_hash FROM login_links`,
		"read operators":         `SELECT name FROM operators`,
		"read ledger meta":       `SELECT value FROM ledger_meta`,
		"write ledger meta":      `INSERT INTO ledger_meta (key, value) VALUES ('x', 'y')`,
		// Columns that its tools do not need.
		"read where evidence is stored": `SELECT stored_at FROM evidence`,
		"read the source of evidence":   `SELECT source FROM evidence`,
		"read who added evidence":       `SELECT added_by FROM evidence`,
		"read the source of a finding":  `SELECT source FROM findings`,
		"read who made a finding":       `SELECT created_by FROM findings`,
		"read rule authors":             `SELECT rule_authors FROM findings`,
		"read a flow id":                `SELECT flow_id FROM collections`,
		"read collection limits":        `SELECT limits FROM collections`,
		"read who requested":            `SELECT requested_by FROM collections`,
		"read raw endpoint data":        `SELECT raw FROM endpoints`,
		"read the collector client id":  `SELECT collector_client_id FROM endpoints`,
		"read who made a case":          `SELECT created_by FROM cases`,
		"read detection messages":       `SELECT message FROM detection_runs`,
		"read the collection files":     `SELECT original_path FROM collection_files`,
		"read the match keys":           `SELECT rule_id FROM detection_match_keys`,
		"read the graph events":         `SELECT record_id FROM graph_events`,
		// Its own tables: no more than it needs.
		"start a run":                `INSERT INTO agent_runs (id, case_id, requested_by) VALUES (gen_random_uuid(), gen_random_uuid(), 'x')`,
		"ask for a stop":             `UPDATE agent_runs SET stop_requested_at = now()`,
		"move a run to another case": `UPDATE agent_runs SET case_id = gen_random_uuid()`,
		"change the role of a run":   `UPDATE agent_runs SET role = 'lead_investigator'`,
		"delete a run":               `DELETE FROM agent_runs`,
		"change a step":              `UPDATE agent_steps SET summary = 'x'`,
		"delete a step":              `DELETE FROM agent_steps`,
		"truncate steps":             `TRUNCATE agent_steps`,
		"change a note":              `UPDATE agent_notes SET text = 'x'`,
		"delete a note":              `DELETE FROM agent_notes`,
		"truncate notes":             `TRUNCATE agent_notes`,
		// The job queue: it may claim and end a job, not rewrite what a job is.
		"rewrite a job payload": `UPDATE jobs SET payload = '{}'`,
		"rewrite a job kind":    `UPDATE jobs SET kind = 'collector.collect'`,
		"move a job to a case":  `UPDATE jobs SET case_id = gen_random_uuid()`,
		"queue a job":           `INSERT INTO jobs (id, kind, payload) VALUES (gen_random_uuid(), 'agents.investigate', '{}')`,
		"delete a job":          `DELETE FROM jobs`,
		// Events: its own types only (the trigger answers with the same code).
		"write a finding event":    `INSERT INTO case_events (case_id, at, type, payload) VALUES (gen_random_uuid(), now(), 'finding.recorded', '{}')`,
		"write a custody event":    `INSERT INTO case_events (case_id, at, type, payload) VALUES (gen_random_uuid(), now(), 'custody.added', '{}')`,
		"write a look-alike event": `INSERT INTO case_events (case_id, at, type, payload) VALUES (gen_random_uuid(), now(), 'agent.stepx', '{}')`,
		"change an event":          `UPDATE case_events SET type = 'agent.step'`,
		"delete an event":          `DELETE FROM case_events`,
		"read event payloads":      `SELECT payload FROM case_events`,
		// The server.
		"set a sequence":       `SELECT setval('case_events_id_seq', 1)`,
		"make a table":         `CREATE TABLE fxag_x (a int)`,
		"make a temp table":    `CREATE TEMP TABLE fxag_x (a int)`,
		"drop the trigger":     `DROP TRIGGER case_events_agents_types ON case_events`,
		"disable the trigger":  `ALTER TABLE case_events DISABLE TRIGGER ALL`,
		"change the role":      `ALTER ROLE fartex_agents SUPERUSER`,
		"become another role":  `SET ROLE fartex_api`,
		"copy to a program":    `COPY (SELECT 1) TO PROGRAM 'true'`,
		"read a server file":   `SELECT pg_read_file('/etc/passwd')`,
		"replica mode":         `SET session_replication_role = replica`,
		"read password hashes": `SELECT rolpassword FROM pg_authid`,
	} {
		refused(t, db, label, statement)
	}
}

func TestInvestigatorEventTypesAreHeldByTheDatabase(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := context.Background()
	// The case has an active run: the events name it. (Events of a case with no run are
	// refused: TestInvestigatorEventsNeedAnActiveRunOfTheirCase.)
	run, _, err := w.roles.API.StartInvestigation(ctx, w.caseA.ID, "operator")
	if err != nil {
		t.Fatal(err)
	}
	payload := `{"run_id":"` + run.ID + `"}`
	for _, kind := range []string{"agent.step", "agent.note", "agent.run"} {
		if _, err := w.roles.Agents.Exec(ctx, `INSERT INTO case_events (case_id, at, type, payload) VALUES ($1, now(), $2, $3::jsonb)`, w.caseA.ID, kind, payload); err != nil {
			t.Errorf("the investigator could not write %s: %v", kind, err)
		}
	}
	for _, kind := range []string{"finding.recorded", "graph.updated", "evidence.added", "AGENT.step", "agent.", "agent.run ", ""} {
		if _, err := w.roles.Agents.Exec(ctx, `INSERT INTO case_events (case_id, at, type, payload) VALUES ($1, now(), $2, $3::jsonb)`, w.caseA.ID, kind, payload); err == nil {
			t.Errorf("the investigator wrote an event of type %q", kind)
		}
	}
	// The other roles are not held to those types.
	if _, err := w.roles.Detect.Exec(ctx, `INSERT INTO case_events (case_id, at, type, payload) VALUES ($1, now(), 'finding.recorded', '{}')`, w.caseA.ID); err != nil {
		t.Errorf("the detect role lost its event types: %v", err)
	}
}

func TestOtherRolesCannotTouchTheAgentTables(t *testing.T) {
	w := seedAgentWorld(t)
	for name, db := range map[string]*ledger.DB{ledger.RoleCollector: w.roles.Collector, ledger.RoleDetect: w.roles.Detect} {
		for _, table := range []string{"agent_runs", "agent_steps", "agent_notes"} {
			refused(t, db, name+" reads "+table, `SELECT count(*) FROM `+table)
			refused(t, db, name+" writes "+table, `DELETE FROM `+table)
		}
	}
	// The api reads the trace and the notes, starts a run and asks for a stop, and no more.
	refused(t, w.roles.API, "api writes a step", `INSERT INTO agent_steps (run_id, seq, kind, summary) VALUES (gen_random_uuid(), 1, 'error', 'x')`)
	refused(t, w.roles.API, "api writes a note", `INSERT INTO agent_notes (id, case_id, run_id, seq, call_id, text, certainty, citations) VALUES (gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), 1, 'c', 't', 'observed', '[{}]')`)
	queued, _, err := w.roles.API.StartInvestigation(context.Background(), w.caseA.ID, "operator")
	if err != nil {
		t.Fatal(err)
	}
	refused(t, w.roles.API, "api ends a run", `UPDATE agent_runs SET status = 'done', finished_at = now() WHERE id = $1`, queued.ID)
	refused(t, w.roles.API, "api edits a run total", `UPDATE agent_runs SET tokens_in = 0`)
}

func TestAgentNotesAreTiedToTheCaseOfTheirRun(t *testing.T) {
	w := seedAgentWorld(t)
	run := claimRun(t, w, w.caseA.ID)
	// The owner writes a note that names case B for a run of case A: the foreign key refuses it.
	_, err := w.roles.Owner.Exec(context.Background(),
		`INSERT INTO agent_notes (id, case_id, run_id, seq, call_id, text, certainty, citations) VALUES ($1, $2, $3, 1, 'c', 't', 'observed', '[{"kind":"finding","id":"x"}]')`,
		ledger.NewID(), w.caseB.ID, run.ID)
	if err == nil {
		t.Fatal("a note of case B was stored for a run of case A")
	}
	// A note without a citation is refused by the table too.
	_, err = w.roles.Owner.Exec(context.Background(),
		`INSERT INTO agent_notes (id, case_id, run_id, seq, call_id, text, certainty, citations) VALUES ($1, $2, $3, 1, 'c', 't', 'observed', '[]')`,
		ledger.NewID(), w.caseA.ID, run.ID)
	if err == nil {
		t.Fatal("a note without a citation was stored")
	}
}

// privilegeDump lists, for every service role, what it may do with every table,
// column, sequence, the schema and the database. Two ledgers with the same dump
// give the roles the same rights.
func privilegeDump(t *testing.T, db *ledger.DB) string {
	t.Helper()
	ctx := context.Background()
	var out strings.Builder
	query := func(sql string, args ...any) [][]string {
		rows, err := db.Query(ctx, sql, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var all [][]string
		for rows.Next() {
			values, err := rows.Values()
			if err != nil {
				t.Fatal(err)
			}
			line := make([]string, len(values))
			for i, v := range values {
				line[i] = fmt.Sprint(v)
			}
			all = append(all, line)
		}
		return all
	}
	for _, role := range ledger.ServiceRoles {
		for _, r := range query(`SELECT c.relname, a.attname,
			has_column_privilege($1, c.oid, a.attnum, 'SELECT'), has_column_privilege($1, c.oid, a.attnum, 'INSERT'),
			has_column_privilege($1, c.oid, a.attnum, 'UPDATE'), has_column_privilege($1, c.oid, a.attnum, 'REFERENCES')
			FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid
			WHERE c.relnamespace = current_schema()::regnamespace AND c.relkind = 'r' AND a.attnum > 0 AND NOT a.attisdropped
			ORDER BY 1, 2`, role) {
			fmt.Fprintf(&out, "%s col %s\n", role, strings.Join(r, "|"))
		}
		for _, r := range query(`SELECT c.relname, has_table_privilege($1, c.oid, 'DELETE'), has_table_privilege($1, c.oid, 'TRUNCATE'),
			has_table_privilege($1, c.oid, 'TRIGGER') FROM pg_class c
			WHERE c.relnamespace = current_schema()::regnamespace AND c.relkind = 'r' ORDER BY 1`, role) {
			fmt.Fprintf(&out, "%s tbl %s\n", role, strings.Join(r, "|"))
		}
		for _, r := range query(`SELECT c.relname, has_sequence_privilege($1, c.oid, 'USAGE'), has_sequence_privilege($1, c.oid, 'SELECT'),
			has_sequence_privilege($1, c.oid, 'UPDATE') FROM pg_class c
			WHERE c.relnamespace = current_schema()::regnamespace AND c.relkind = 'S' ORDER BY 1`, role) {
			fmt.Fprintf(&out, "%s seq %s\n", role, strings.Join(r, "|"))
		}
		for _, r := range query(`SELECT has_schema_privilege($1, current_schema(), 'USAGE'), has_schema_privilege($1, current_schema(), 'CREATE'),
			has_database_privilege($1, current_database(), 'CONNECT'), has_database_privilege($1, current_database(), 'CREATE'),
			has_database_privilege($1, current_database(), 'TEMPORARY')`, role) {
			fmt.Fprintf(&out, "%s db %s\n", role, strings.Join(r, "|"))
		}
	}
	return out.String()
}

// A new ledger and a ledger that is upgraded from version 9 give the roles the same
// rights, and the upgrade keeps the data that the old ledger held.
func TestFreshAndUpgradedLedgersGiveTheRolesTheSameRights(t *testing.T) {
	ctx := context.Background()
	fresh := ledgertest.Open(t)

	old := ledgertest.OpenUnmigrated(t)
	if applied, err := ledger.MigrateTo(ctx, old.Pool, 9); err != nil || applied != 9 {
		t.Fatalf("MigrateTo(9) = %d, %v", applied, err)
	}
	mustExec(t, old, `INSERT INTO operators (id, name) VALUES ('11111111-1111-4111-8111-111111111111', 'operator')`)
	mustExec(t, old, `INSERT INTO cases (id, ref, title, created_by) VALUES ('22222222-2222-4222-8222-222222222222', 'C-0001', 'Old case', '11111111-1111-4111-8111-111111111111')`)
	mustExec(t, old, `INSERT INTO findings (id, case_id, title, summary, source, created_by) VALUES
		('44444444-4444-4444-8444-444444444444', '22222222-2222-4222-8222-222222222222', 'Old finding', 'by hand', '{}', 'operator')`)
	latest, err := ledger.LatestSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	if applied, err := ledger.Migrate(ctx, old.Pool); err != nil || applied != latest-9 {
		t.Fatalf("the upgrade applied %d migrations, %v; want %d", applied, err, latest-9)
	}
	if v, err := old.SchemaVersion(ctx); err != nil || v != latest {
		t.Fatalf("version after the upgrade = %d, %v", v, err)
	}

	if a, b := privilegeDump(t, fresh), privilegeDump(t, old); a != b {
		t.Errorf("the rights differ between a new ledger and an upgraded one:\n%s", firstDifference(a, b))
	}
	if a, b := triggerDump(t, fresh), triggerDump(t, old); a != b {
		t.Errorf("the triggers differ between a new ledger and an upgraded one:\n%s", firstDifference(a, b))
	}
	if !strings.Contains(privilegeDump(t, old), "fartex_agents col agent_runs|id|true") {
		t.Error("the upgraded ledger gives the investigator no rights on agent_runs")
	}

	// The investigator works on the old data after the upgrade.
	roles := ledgertest.RolesFor(t, old)
	run := claimRun(t, &agentWorld{roles: roles}, "22222222-2222-4222-8222-222222222222")
	summary, err := roles.Agents.AgentCaseSummary(ledger.WithLegacyRun(ctx, run.ID), run.CaseID)
	if err != nil || summary.Ref != "C-0001" || summary.Findings != 1 {
		t.Fatalf("summary of the old case = %+v %v", summary, err)
	}
	if n := count(t, old, `SELECT count(*) FROM findings`); n != 1 {
		t.Errorf("findings after the upgrade = %d", n)
	}
}

func firstDifference(a, b string) string {
	la, lb := strings.Split(a, "\n"), strings.Split(b, "\n")
	var out []string
	for i := 0; i < len(la) && i < len(lb) && len(out) < 12; i++ {
		if la[i] != lb[i] {
			out = append(out, "new:      "+la[i], "upgraded: "+lb[i])
		}
	}
	if len(la) != len(lb) {
		out = append(out, fmt.Sprintf("line counts differ: %d and %d", len(la), len(lb)))
	}
	return strings.Join(out, "\n")
}
