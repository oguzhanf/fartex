package ledger_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// The three service roles. Each service connects as its own role. The owner (the
// role that created the tables) is used only by the one-shot migration step.

func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

func TestServiceRolesAreNotPowerful(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	ctx := context.Background()
	for _, name := range ledger.ServiceRoles {
		var login, super, createDB, createRole, replication, bypass, inherit bool
		var limit int
		var hasPassword bool
		err := roles.Owner.QueryRow(ctx,
			`SELECT rolcanlogin, rolsuper, rolcreatedb, rolcreaterole, rolreplication, rolbypassrls, rolinherit, rolconnlimit,
			        (SELECT rolpassword IS NOT NULL FROM pg_authid WHERE rolname = r.rolname)
			 FROM pg_roles r WHERE rolname = $1`, name).
			Scan(&login, &super, &createDB, &createRole, &replication, &bypass, &inherit, &limit, &hasPassword)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !login || super || createDB || createRole || replication || bypass || inherit {
			t.Errorf("%s: login=%v super=%v createdb=%v createrole=%v replication=%v bypassrls=%v inherit=%v", name, login, super, createDB, createRole, replication, bypass, inherit)
		}
		if limit <= 0 {
			t.Errorf("%s has no connection limit (%d)", name, limit)
		}
		// The role is a member of no other role (so it holds no pg_* rights).
		var memberships int
		if err := roles.Owner.QueryRow(ctx, `SELECT count(*) FROM pg_auth_members m JOIN pg_roles r ON r.oid = m.member WHERE r.rolname = $1`, name).Scan(&memberships); err != nil || memberships != 0 {
			t.Errorf("%s is a member of %d roles (%v)", name, memberships, err)
		}
		// No service role owns a table, a sequence or a function in the schema.
		var owned int
		if err := roles.Owner.QueryRow(ctx, `SELECT count(*) FROM pg_class c JOIN pg_roles r ON r.oid = c.relowner
			WHERE r.rolname = $1 AND c.relnamespace = current_schema()::regnamespace`, name).Scan(&owned); err != nil || owned != 0 {
			t.Errorf("%s owns %d objects (%v)", name, owned, err)
		}
	}
}

// spec is the set of privileges a role has on a table. ops holds table-level
// letters from S (select), I (insert), U (update), D (delete). cols holds the
// columns for a column-level grant of one letter (only S, I or U). Nothing else
// (truncate, references, trigger) is ever granted.
type spec struct {
	ops  string
	cols map[byte][]string
}

func tbl(ops string) spec { return spec{ops: ops} }
func colU(ops string, update ...string) spec {
	return spec{ops: ops, cols: map[byte][]string{'U': update}}
}
func colSU(sel []string, upd ...string) spec {
	return spec{cols: map[byte][]string{'S': sel, 'U': upd}}
}
func colS(ops string, sel ...string) spec {
	return spec{ops: ops, cols: map[byte][]string{'S': sel}}
}

var none = spec{}

type decision struct{ api, collector, detect, agents spec }

// matrix is the privilege decision for every table of the ledger. A table that is
// not here fails the test, so a future migration cannot add a table without
// deciding who may touch it.
var matrix = map[string]decision{
	"reach_restore_cancellations": {},

	"custody_grants":       {},
	"brief_schedules":      {},
	"brief_slots":          {},
	"brief_audiences":      {},
	"brief_previews":       {},
	"brief_releases":       {},
	"brief_visibility":     {},
	"brief_delivery":       {},
	"brief_clock_choices":  {},
	"brief_triggers":       {},
	"brief_deadlines":      {},
	"brief_sources":        {},
	"brief_work":           {},
	"brief_claims":         {},
	"brief_decisions":      {},
	"brief_judgements":     {},
	"brief_records":        {},
	"schema_migrations":    {api: tbl("S"), collector: tbl("S"), detect: tbl("S")},
	"ledger_meta":          {api: tbl("S"), collector: tbl("SIU"), detect: tbl("SIU")},
	"operators":            {api: tbl("S"), collector: none, detect: none},
	"login_links":          {api: tbl("SD"), collector: none, detect: none},
	"sessions":             {api: tbl("SUD"), collector: none, detect: none},
	"cases":                {api: colU("SI", "updated_at", "status", "title"), collector: colSU([]string{"id", "updated_at"}, "updated_at"), detect: colSU([]string{"id", "updated_at", "finding_seq"}, "updated_at", "finding_seq")},
	"evidence":             {api: colU("SI", "event_log"), collector: colU("SI", "event_log"), detect: tbl("S")},
	"custody_events":       {api: tbl("S"), collector: tbl("S"), detect: tbl("S")},
	"findings":             {api: tbl("S"), collector: none, detect: colU("SI", "occurrence_count", "first_seen", "last_seen")},
	"finding_evidence":     {api: tbl("S"), collector: none, detect: tbl("SI")},
	"jobs":                 {api: tbl("SIU"), collector: tbl("SIUD"), detect: tbl("SIU")}, // the collector clears its own finished sync jobs (EnsurePeriodicJob)
	"case_events":          {api: tbl("SI"), collector: tbl("SI"), detect: tbl("SI")},
	"audit_log":            {api: tbl("S"), collector: tbl("S"), detect: tbl("S")},
	"endpoints":            {api: colS("", "id", "hostname", "os", "last_seen_at", "first_seen_at", "collector_client_id"), collector: colU("SI", "hostname", "os", "last_seen_at", "raw"), detect: colS("", "id", "hostname")},
	"collections":          {api: colU("SI", "status", "flow_id", "message", "stats", "started_at", "finished_at"), collector: colU("S", "status", "flow_id", "stats", "message", "started_at", "finished_at", "start_intent_at"), detect: colS("", "id", "case_id", "endpoint_id")},
	"collection_files":     {api: tbl("S"), collector: colU("SI", "status", "evidence_id", "size_bytes", "reason", "at"), detect: colS("", "collection_id", "evidence_id", "at")},
	"detection_runs":       {api: tbl("S"), collector: none, detect: tbl("SIU")},
	"detection_match_keys": {api: none, collector: none, detect: tbl("SI")},
	"entities":             {api: tbl("S"), collector: none, detect: colU("SI", "first_seen", "last_seen")},
	"finding_occurrences":  {api: tbl("S"), collector: none, detect: tbl("SI")},
	"finding_entities":     {api: tbl("S"), collector: none, detect: tbl("SI")},
	"edges":                {api: tbl("S"), collector: none, detect: colU("SI", "count", "first_seen", "last_seen", "certainty")},
	"edge_sources":         {api: tbl("S"), collector: none, detect: tbl("SI")},
	"graph_events":         {api: none, collector: none, detect: tbl("SI")},
	// M1d: the investigator. It writes only its own run, step and note rows (and the
	// agent.* case events), and cannot write evidence, custody, findings or sessions.
	"agent_runs":  {api: spec{ops: "S", cols: map[byte][]string{'I': {"id", "case_id", "requested_by", "created_at"}, 'U': {"stop_requested_at", "status", "stop_reason", "message", "finished_at"}}}, agents: colSU([]string{"id", "case_id", "role", "status", "stop_reason", "message", "requested_by", "graph_version_read", "tokens_in", "tokens_out", "turns", "model_family", "model_id", "stop_requested_at", "created_at", "started_at", "finished_at"}, "status", "stop_reason", "message", "graph_version_read", "tokens_in", "tokens_out", "turns", "model_family", "model_id", "started_at", "finished_at")},
	"agent_steps": {api: tbl("S"), agents: colS("I", "run_id", "seq")},
	"agent_notes": {api: tbl("S"), agents: colS("I", "run_id", "seq", "call_id")},
	// Fixture admission is available exclusively through guarded functions.
	"agent_exercises":    {},
	"agent_epochs":       {},
	"agent_workers":      {},
	"agent_authorities":  {},
	"agent_permits":      {},
	"agent_turn_audit":   {},
	"agent_tree_pins":    {},
	"agent_tree_jobs":    {},
	"agent_tree_results": {},
	"agent_handoffs":     {},
	// M1d post-fixes: the heartbeat of the gateway. The api reads it. The investigator writes the row of the
	// gateway (a trigger holds it to that row); it reads it too, because an upsert reads the key.
	"service_health":       {api: tbl("S"), collector: none, detect: none, agents: spec{ops: "I", cols: map[byte][]string{'S': {"service", "state", "detail"}, 'U': {"state", "detail"}}}},
	"reach_cases":          {},
	"reach_targets":        {},
	"reach_memberships":    {},
	"reach_requests":       {api: tbl("S")},
	"reach_decisions":      {api: tbl("S")},
	"brokered_execution":   {},
	"brokered_sessions":    {},
	"brokered_artifacts":   {},
	"brokered_objects":     {},
	"brokered_rotation":    {},
	"brokered_checkpoints": {},
	"brokered_outcomes":    {},
	"brokered_audit":       {},

	// Migration 0018 grants service roles guarded functions only.
	"reach_import_sources":          {},
	"reach_staged_imports":          {},
	"brokered_download_permissions": {},

	// Migration 0021 exposes only guarded functions to the analysis lanes.
	"analysis_case_queue":        {},
	"analysis_custody":           {},
	"analysis_intents":           {},
	"analysis_policies":          {},
	"analysis_queue_limits":      {},
	"analysis_readers":           {},
	"analysis_revisions":         {},
	"analysis_sources":           {},
	"lake_generations":           {},
	"lake_segments":              {},
	"lake_detection_rules":       {},
	"lake_detection_legacy_refs": {},
	"lake_detection_receipts":    {},
	// Graph writes and actor-scoped reads go through guarded functions.
	"graph_revisions":    {},
	"graph_current":      {},
	"graph_assertions":   {},
	"identity_claims":    {},
	"identity_merges":    {},
	"identity_reversals": {},
	"identity_lineage":   {},

	// Migration 0047 gives no runtime role direct containment table access.
	"containment_control":     {},
	"containment_members":     {},
	"containment_inventory":   {},
	"containment_targets":     {},
	"containment_delegations": {},
	"containment_parents":     {},
	"containment_clearances":  {},
	"containment_requests":    {},
	"containment_decisions":   {},
	"containment_grants":      {},
	"containment_jobs":        {},

	// Migration 0048 exposes only guarded admission or stop functions.
	"containment_admission_profiles": {},
	"containment_admissions":         {},
	"containment_rearms":             {},
	"containment_reviews":            {},
	"containment_stop_events":        {},
	"containment_stop_operators":     {},
	"containment_stop_state":         {},

	// Migration 0049 keeps observer trust, originals and reports behind guarded functions.
	"containment_observers":            {},
	"containment_observation_evidence": {},
	"containment_observations":         {},
	// Only the broker may consume the operation. Receipts cannot release it.
	"containment_dispatches":        {},
	"containment_dispatch_receipts": {},
	"containment_release_proofs":    {},
	"containment_release_proposals": {},
	"containment_endpoints":         {},
	"containment_recovery_receipts": {},
	"containment_clearance_audit":   {},
	"containment_audit":             {},
	"containment_audit_head":        {},
	"containment_refusal_counts":    {},
}

// agentsMatrix holds what the investigator role may do on the older tables. A
// table that is not here is none for the investigator.
var agentsMatrix = map[string]spec{
	"schema_migrations": colS("", "version"),
	"jobs": colSU([]string{"id", "case_id", "kind", "payload", "attempts", "status", "locked_by", "locked_at", "run_after", "created_at"},
		"status", "attempts", "run_after", "locked_by", "locked_at", "error", "finished_at"),
	"case_events": spec{cols: map[byte][]string{'I': {"case_id", "at", "type", "payload"}}},
}

// The isolated brief ledger has no login or runtime membership.
var briefsMatrix = map[string]spec{
	"case_events":      tbl("I"),
	"brief_previews":   tbl("SI"),
	"brief_releases":   tbl("SI"),
	"brief_delivery":   tbl("SI"),
	"brief_visibility": tbl("SI"),
	"brief_schedules":  colU("SI", "revision", "operator_id", "config", "next_due", "retry_after"),
	"brief_slots":      colU("SI", "generation", "worker", "lease_until", "slot", "draft"),
}

// sequences: which role may call nextval. Nothing may call setval.
var sequences = map[string][]string{
	"containment_clearance_audit_id_seq": {},
	"containment_audit_id_seq":           {},
	"case_ref_seq":                       {ledger.RoleAPI},
	"custody_events_id_seq":              {},
	"case_events_id_seq":                 {ledger.RoleBriefs, ledger.RoleAPI, ledger.RoleCollector, ledger.RoleDetect, ledger.RoleAgents},
	"audit_log_id_seq":                   {},
	"finding_occurrences_id_seq":         {ledger.RoleDetect},
	"brokered_checkpoints_id_seq":        {},
}

func TestRolesHaveExactlyTheDecidedPrivileges(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	ctx := context.Background()
	rows, err := roles.Owner.Query(ctx, `SELECT tablename FROM pg_tables WHERE schemaname = current_schema() ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	for _, table := range tables {
		if _, ok := matrix[table]; !ok {
			t.Errorf("table %q has no privilege decision: add it to the migration and to this matrix", table)
		}
	}
	for table := range matrix {
		found := false
		for _, name := range tables {
			found = found || name == table
		}
		if !found {
			t.Errorf("the matrix names table %q, which does not exist", table)
		}
	}
	perRole := map[string]func(decision) spec{
		ledger.RoleAPI:                 func(d decision) spec { return d.api },
		ledger.RoleCollector:           func(d decision) spec { return d.collector },
		ledger.RoleDetect:              func(d decision) spec { return d.detect },
		ledger.RoleAgents:              func(d decision) spec { return d.agents },
		ledger.RoleNormalizer:          func(decision) spec { return none },
		ledger.RoleScanner:             func(decision) spec { return none },
		ledger.RoleExecutor:            func(decision) spec { return none },
		ledger.RoleContainmentObserver: func(decision) spec { return none },
		ledger.RoleContainmentBroker:   func(decision) spec { return none },
		ledger.RoleContainmentVerifier: func(decision) spec { return none },
		"fartex_gateway":               func(decision) spec { return none },
		ledger.RoleScopedWorker:        func(decision) spec { return none },
		ledger.RoleBriefs:              func(decision) spec { return none },
		"fartex_brief_worker":          func(decision) spec { return none },
	}
	for _, table := range tables {
		decided, ok := matrix[table]
		if !ok {
			continue
		}
		if want, has := agentsMatrix[table]; has {
			decided.agents = want
		}
		columns := columnsOf(t, roles.Owner, table)
		for role, pick := range perRole {
			want := pick(decided)
			if role == ledger.RoleBriefs {
				want = briefsMatrix[table]
			}
			if role == "fartex_brief_worker" {
				switch table {
				case "brief_schedules":
					want = colU("S", "next_due", "retry_after")
				case "brief_slots":
					want = briefsMatrix[table]
				}
			}
			for _, op := range []struct {
				letter byte
				name   string
			}{{'S', "SELECT"}, {'I', "INSERT"}, {'U', "UPDATE"}} {
				for _, column := range columns {
					expected := strings.IndexByte(want.ops, op.letter) >= 0
					for _, c := range want.cols[op.letter] {
						expected = expected || c == column
					}
					var got bool
					if err := roles.Owner.QueryRow(ctx, `SELECT has_column_privilege($1, $2, $3, $4)`, role, table, column, op.name).Scan(&got); err != nil {
						t.Fatal(err)
					}
					if got != expected {
						t.Errorf("%s %s on %s.%s = %v, want %v", role, op.name, table, column, got, expected)
					}
				}
			}
			for _, op := range []struct {
				letter byte
				name   string
			}{{'D', "DELETE"}, {'T', "TRUNCATE"}, {'R', "REFERENCES"}, {'G', "TRIGGER"}} {
				var got bool
				if err := roles.Owner.QueryRow(ctx, `SELECT has_table_privilege($1, $2, $3)`, role, table, op.name).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if expected := op.letter == 'D' && strings.IndexByte(want.ops, 'D') >= 0; got != expected {
					t.Errorf("%s %s on %s = %v, want %v", role, op.name, table, got, expected)
				}
			}
		}
	}
	var seqNames []string
	srows, err := roles.Owner.Query(ctx, `SELECT sequencename FROM pg_sequences WHERE schemaname = current_schema() ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	for srows.Next() {
		var name string
		if err := srows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		seqNames = append(seqNames, name)
	}
	srows.Close()
	for _, name := range seqNames {
		allowed, ok := sequences[name]
		if !ok {
			t.Errorf("sequence %q has no privilege decision", name)
			continue
		}
		for role := range perRole {
			want := false
			for _, a := range allowed {
				want = want || a == role
			}
			var usage, sel, upd bool
			if err := roles.Owner.QueryRow(ctx, `SELECT has_sequence_privilege($1, $2, 'USAGE'), has_sequence_privilege($1, $2, 'SELECT'), has_sequence_privilege($1, $2, 'UPDATE')`, role, name).Scan(&usage, &sel, &upd); err != nil {
				t.Fatal(err)
			}
			// USAGE is nextval and currval. SELECT and UPDATE are never granted by name:
			// USAGE is a separate privilege, and setval needs UPDATE.
			if usage != want || upd {
				t.Errorf("%s on sequence %s: usage=%v update=%v, want usage=%v update=false", role, name, usage, upd, want)
			}
		}
	}
}

func columnsOf(t *testing.T, db *ledger.DB, table string) []string {
	t.Helper()
	rows, err := db.Query(context.Background(),
		`SELECT attname FROM pg_attribute WHERE attrelid = (quote_ident(current_schema()) || '.' || quote_ident($1))::regclass AND attnum > 0 AND NOT attisdropped ORDER BY attnum`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

// refused runs a statement as a role and expects the database to say "permission
// denied" (SQLSTATE 42501). Another error, such as a trigger refusal, does not
// count: the privilege itself must be missing.
func refused(t *testing.T, db *ledger.DB, label, statement string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := db.Exec(ctx, statement, args...)
	if err == nil {
		t.Errorf("%s: the statement was allowed", label)
		return
	}
	if code := sqlState(err); code != "42501" {
		t.Errorf("%s: SQLSTATE %q (%v), want 42501", label, code, err)
	}
}

func TestEveryRoleIsRefusedTheDangerousStatements(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	for name, db := range map[string]*ledger.DB{ledger.RoleAPI: roles.API, ledger.RoleCollector: roles.Collector, ledger.RoleDetect: roles.Detect, ledger.RoleAgents: roles.Agents} {
		refused(t, db, name+" copy to program", `COPY (SELECT 1) TO PROGRAM 'true'`)
		refused(t, db, name+" copy from program", `COPY ledger_meta FROM PROGRAM 'true'`)
		refused(t, db, name+" create role", `CREATE ROLE fxsec_intruder`)
		refused(t, db, name+" create database", `CREATE DATABASE fxsec_intruder`)
		refused(t, db, name+" replica mode", `SET session_replication_role = replica`)
		refused(t, db, name+" disable trigger", `ALTER TABLE custody_events DISABLE TRIGGER ALL`)
		refused(t, db, name+" disable audit trigger", `ALTER TABLE audit_log DISABLE TRIGGER audit_log_append_only`)
		refused(t, db, name+" create table", `CREATE TABLE fxsec_x (a int)`)
		refused(t, db, name+" create temp table", `CREATE TEMP TABLE fxsec_x (a int)`)
		refused(t, db, name+" drop table", `DROP TABLE custody_events`)
		refused(t, db, name+" truncate custody", `TRUNCATE custody_events`)
		refused(t, db, name+" update custody", `UPDATE custody_events SET actor = 'x'`)
		refused(t, db, name+" delete custody", `DELETE FROM custody_events`)
		refused(t, db, name+" update audit", `UPDATE audit_log SET actor = 'x'`)
		refused(t, db, name+" delete audit", `DELETE FROM audit_log`)
		refused(t, db, name+" update case events", `UPDATE case_events SET type = 'x'`)
		refused(t, db, name+" delete case events", `DELETE FROM case_events`)
		refused(t, db, name+" delete evidence", `DELETE FROM evidence`)
		refused(t, db, name+" update evidence hash", `UPDATE evidence SET sha256 = 'x'`)
		refused(t, db, name+" delete findings", `DELETE FROM findings`)
		refused(t, db, name+" delete occurrences", `DELETE FROM finding_occurrences`)
		refused(t, db, name+" write the migrations", `INSERT INTO schema_migrations (version) VALUES (9999)`)
		refused(t, db, name+" setval", `SELECT setval('case_events_id_seq', 1)`)
		refused(t, db, name+" read the password hashes", `SELECT rolpassword FROM pg_authid`)
		refused(t, db, name+" alter another role", `ALTER ROLE fartex_api SUPERUSER`)
		refused(t, db, name+" server file", `SELECT pg_read_file('/etc/passwd')`)
	}
}

func TestRolesCannotReadWhatIsNotTheirs(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	for name, db := range map[string]*ledger.DB{ledger.RoleCollector: roles.Collector, ledger.RoleDetect: roles.Detect} {
		refused(t, db, name+" reads sessions", `SELECT token_hash FROM sessions`)
		refused(t, db, name+" reads login links", `SELECT token_hash FROM login_links`)
		refused(t, db, name+" reads operators", `SELECT name FROM operators`)
		refused(t, db, name+" writes sessions", `INSERT INTO sessions (id, operator_id, token_hash, expires_at) VALUES (gen_random_uuid(), gen_random_uuid(), 'x', now())`)
		refused(t, db, name+" revokes sessions", `UPDATE sessions SET revoked_at = now()`)
	}
	refused(t, roles.Detect, "detect reads raw endpoint data", `SELECT raw FROM endpoints`)
	refused(t, roles.Detect, "detect reads collector client ids", `SELECT collector_client_id FROM endpoints`)
	refused(t, roles.Detect, "detect writes collections", `UPDATE collections SET status = 'done'`)
	refused(t, roles.Detect, "detect writes evidence", `UPDATE evidence SET event_log = true`)
	refused(t, roles.Detect, "detect queues collections", `INSERT INTO collections (id) VALUES (gen_random_uuid())`)
	refused(t, roles.Detect, "detect reads the case title", `SELECT title FROM cases`)
	refused(t, roles.Collector, "collector reads findings", `SELECT id FROM findings`)
	refused(t, roles.Collector, "collector writes findings", `INSERT INTO findings (id) VALUES (gen_random_uuid())`)
	refused(t, roles.Collector, "collector writes entities", `INSERT INTO entities (id) VALUES (gen_random_uuid())`)
	refused(t, roles.API, "api writes entities", `INSERT INTO entities (id) VALUES (gen_random_uuid())`)
	refused(t, roles.API, "api writes detection runs", `UPDATE detection_runs SET status = 'done'`)
	refused(t, roles.API, "api writes findings", `UPDATE findings SET occurrence_count = 1`)

	var super bool
	if err := roles.API.QueryRow(context.Background(), `SELECT current_setting('is_superuser')::boolean`).Scan(&super); err != nil || super {
		t.Errorf("the api role is a superuser (%v, %v)", super, err)
	}
	for name, db := range map[string]*ledger.DB{ledger.RoleAPI: roles.API, ledger.RoleCollector: roles.Collector, ledger.RoleDetect: roles.Detect, ledger.RoleAgents: roles.Agents} {
		var user string
		if err := db.QueryRow(context.Background(), `SELECT current_user`).Scan(&user); err != nil || user != name {
			t.Errorf("%s connected as %q (%v)", name, user, err)
		}
	}
}

// Each service does its real work under its own role.
func TestRolesCanDoTheirJobs(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	ctx := context.Background()

	// The api: sign-in, cases, evidence, an analysis request, reading.
	link := make([]byte, 32)
	copy(link, "fxsec-link")
	now := time.Now().UTC()
	if err := roles.API.CreateLoginLink(ctx, link, now, now.Add(time.Minute)); err != nil {
		t.Fatalf("api: create login link: %v", err)
	}
	session, err := roles.API.RedeemLoginLink(ctx, link, []byte("fxsec-session-token-hash-0000000"), now, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("api: redeem login link: %v", err)
	}
	c, err := roles.API.CreateCase(ctx, session.Operator.ID, session.Operator.Name, "Role test")
	if err != nil {
		t.Fatalf("api: create case: %v", err)
	}
	roles.API.SetEvtxCheck(func(_ context.Context, hash string) (bool, error) { return strings.HasPrefix(hash, "ee"), nil })
	sha := "ee" + hashOf("role log")[2:]
	item, created, err := roles.API.AddEvidence(ctx, c.ID, meta("Security.evtx"), sha, 1000)
	if err != nil || !created || !item.EventLog {
		t.Fatalf("api: add evidence = %+v %v %v", item, created, err)
	}
	if _, err := roles.API.ListCases(ctx); err != nil {
		t.Fatalf("api: list cases: %v", err)
	}
	if _, err := roles.API.AnalyseEvidence(ctx, item.ID, "operator"); err != nil {
		t.Fatalf("api: analyse: %v", err)
	}
	if _, err := roles.API.Graph(ctx, c.ID, 5000); err != nil {
		t.Fatalf("api: graph: %v", err)
	}
	if _, _, err := roles.API.PurgeExpired(ctx, now.Add(2*time.Hour)); err != nil {
		t.Fatalf("api: purge: %v", err)
	}

	// The detection service: claim the job, run, record, finish.
	job, err := roles.Detect.ClaimJob(ctx, []string{ledger.JobDetect}, "detect-test")
	if err != nil || job == nil {
		t.Fatalf("detect: claim = %v %v", job, err)
	}
	if err := roles.Detect.SetDetectVersions(ctx, testEngine, testEngineV, testRules); err != nil {
		t.Fatalf("detect: set versions: %v", err)
	}
	run, finished, err := roles.Detect.BeginDetection(ctx, item.ID, testEngine, testEngineV, testRules)
	if err != nil || finished {
		t.Fatalf("detect: begin = %v %v", finished, err)
	}
	m := match("r1", 1, "host1")
	m.Links = []ledger.EntityLink{{Entity: account("corp\\alice"), Role: "account"}}
	m.Edges = []ledger.EdgeInput{{Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: "corp\\alice"}, Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "host1"}, Kind: ledger.EdgeLoggedOnTo}}
	if _, err := roles.Detect.AddDetectionMatches(ctx, run.ID, []ledger.DetectionMatch{m, match("r1", 2, "host1")}, 50000); err != nil {
		t.Fatalf("detect: add matches: %v", err)
	}
	if _, err := roles.Detect.AppendCustody(ctx, item.ID, "detect", "verify_failed", map[string]any{"reason": "test"}); err != nil {
		t.Fatalf("detect: custody: %v", err)
	}
	if err := roles.Detect.FinishDetection(ctx, run.ID, ledger.RunDone, "", nil); err != nil {
		t.Fatalf("detect: finish: %v", err)
	}
	if err := roles.Detect.CompleteJob(ctx, job.ID, "detect-test"); err != nil {
		t.Fatalf("detect: complete job: %v", err)
	}
	// The api reads what the detection service wrote.
	findings, _, err := roles.API.FindingsPage(ctx, c.ID, ledger.FindingsQuery{Limit: 10})
	if err != nil || len(findings) != 1 || findings[0].OccurrenceCount != 2 {
		t.Fatalf("api: findings = %+v %v", findings, err)
	}
	if _, err := roles.API.GetFindingDetail(ctx, findings[0].ID); err != nil {
		t.Fatalf("api: finding detail: %v", err)
	}
	doc, err := roles.API.Graph(ctx, c.ID, 5000)
	if err != nil || len(doc.Nodes) == 0 {
		t.Fatalf("api: graph = %v %v", len(doc.Nodes), err)
	}

	// The collection service: endpoints, a collection, a stored file, a job.
	if err := roles.Collector.UpsertEndpoints(ctx, []ledger.EndpointInput{{ClientID: "C.1234", Hostname: "WS01", OS: "windows", LastSeen: now}}); err != nil {
		t.Fatalf("collector: upsert endpoints: %v", err)
	}
	endpoints, err := roles.API.ListEndpoints(ctx)
	if err != nil || len(endpoints) != 1 {
		t.Fatalf("api: endpoints = %v %v", endpoints, err)
	}
	collection, _, err := roles.API.CreateCollection(ctx, ledger.NewCollection{CaseID: c.ID, EndpointID: endpoints[0].ID, Profile: "triage-windows",
		Limits: []byte(`{"max_bytes":1000}`), Actor: "operator"})
	if err != nil {
		t.Fatalf("api: create collection: %v", err)
	}
	collectJob, err := roles.Collector.ClaimJob(ctx, []string{ledger.JobCollect, ledger.JobSync}, "collector-test")
	if err != nil || collectJob == nil {
		t.Fatalf("collector: claim = %v %v", collectJob, err)
	}
	change := ledger.CollectionChange{Status: "running", Actor: "collector"}
	if _, _, err := roles.Collector.UpdateCollection(ctx, collection.ID, change); err != nil {
		t.Fatalf("collector: update collection: %v", err)
	}
	if err := roles.Collector.SetMeta(ctx, "velociraptor.version", "0.77.4"); err != nil {
		t.Fatalf("collector: set meta: %v", err)
	}
	if _, _, err := roles.Collector.AddCollectedFile(ctx, collection.ID, "f1", collectedMeta("C:/a.txt"), hashOf("collected"), 9); err != nil {
		t.Fatalf("collector: add collected file: %v", err)
	}
	if err := roles.Collector.CompleteJob(ctx, collectJob.ID, "collector-test"); err != nil {
		t.Fatalf("collector: complete job: %v", err)
	}
	// The monitor keeps the periodic sync job queued. It also removes finished
	// ones, which needs DELETE on jobs: the first real start of the stack found
	// "permission denied for table jobs" here.
	if _, err := roles.Collector.EnsurePeriodicJob(ctx, ledger.JobSync, time.Minute); err != nil {
		t.Fatalf("collector: keep the sync job queued: %v", err)
	}
	// The operator cancels it from the api: the api writes the whole row of the
	// collection and queues the job that cancels the flow.
	cancel := ledger.CollectionChange{Status: "cancelled", Actor: "operator", CancelFlow: true}
	if _, _, err := roles.API.UpdateCollection(ctx, collection.ID, cancel); err != nil {
		t.Fatalf("api: cancel collection: %v", err)
	}
}
