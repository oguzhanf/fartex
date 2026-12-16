package ledger_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
	"github.com/oguzhanf/fartex/internal/reach"
)

func checkAppendPrivileges(t *testing.T, db *ledger.DB) {
	t.Helper()
	for signature, roles := range map[string][]string{
		"custody_json(jsonb)":                                 {},
		"custody_append(uuid,timestamptz,text,text,jsonb)":    {ledger.RoleAPI, ledger.RoleCollector, ledger.RoleDetect},
		"audit_append(timestamptz,text,text,text,text,jsonb)": {ledger.RoleAPI, ledger.RoleCollector, ledger.RoleDetect, ledger.RoleBriefs},
	} {
		var got []string
		err := db.QueryRow(t.Context(), `SELECT ARRAY(SELECT rolname::text FROM pg_roles
			WHERE rolname LIKE 'fartex\_%' AND oid <> p.proowner AND has_function_privilege(oid,p.oid,'EXECUTE') ORDER BY 1)
			FROM pg_proc p WHERE p.oid=$1::regprocedure
			AND p.prosecdef=$2 AND p.proconfig @> ARRAY[format('search_path=pg_catalog, %I, pg_temp', current_schema())]
			AND NOT EXISTS (SELECT FROM aclexplode(coalesce(p.proacl,acldefault('f',p.proowner))) WHERE grantee=0)`,
			signature, len(roles) > 0).Scan(&got)
		slices.Sort(roles)
		if err != nil || !slices.Equal(got, roles) {
			t.Errorf("%s settings or executors: got %v, want %v, err %v", signature, got, roles, err)
		}
	}
}

func checkAnalysisUpgrade(t *testing.T) {
	fresh := ledgertest.Open(t)
	upgraded := ledgertest.OpenUnmigrated(t)
	const previous = 20
	if n, err := ledger.MigrateTo(t.Context(), upgraded.Pool, previous); err != nil || n != previous {
		t.Fatalf("old schema = %d migrations, %v", n, err)
	}
	mustExec(t, upgraded, `INSERT INTO jobs(id,kind,payload) VALUES (gen_random_uuid(),'collector.sync_endpoints','{}')`)
	if _, err := ledger.Migrate(t.Context(), upgraded.Pool); err != nil {
		t.Fatal(err)
	}
	if count(t, upgraded, `SELECT count(*) FROM jobs WHERE kind='collector.sync_endpoints' AND status='queued'`) != 1 {
		t.Fatal("upgrade changed legacy job")
	}
	want := map[string][]string{
		"analysis_protect_job()":                                       {},
		"analysis_protect_scope()":                                     {},
		"analysis_scope_live(uuid, uuid, bigint)":                      {},
		"analysis_dirty(uuid, uuid)":                                   {},
		"analysis_dispatch(text)":                                      {},
		"analysis_live(uuid, uuid, uuid, text, text, text, bigint)":    {},
		"analysis_check_intake(uuid, bigint, bigint, bigint, boolean)": {"fartex_api"},
		"analysis_admit(uuid, uuid, text, text, bigint)":               {"fartex_api"},
		"analysis_progress(uuid, uuid)":                                {"fartex_api"},
		"analysis_claim(text, text, bigint, bigint, boolean)":          {"fartex_normalizer", "fartex_scanner"},
		"analysis_renew(uuid, uuid, uuid, text, text, text, bigint)":   {"fartex_normalizer", "fartex_scanner"},
		"analysis_finish(uuid, uuid, uuid, text, text, text, bigint, text, text, timestamp with time zone)": {"fartex_normalizer", "fartex_scanner"},
		"analysis_fleet_pressure(text, boolean)":                                                            {"fartex_normalizer", "fartex_scanner"},
		"analysis_fleet_ready()":                                                                            {"fartex_normalizer", "fartex_scanner"},
		"analysis_orphan_guard(text)":                                                                       {"fartex_normalizer"},
		"analysis_reconcile(integer, uuid, uuid)":                                                           {"fartex_api", "fartex_collector", "fartex_normalizer"},
		"analysis_reconcile_brokered(uuid, uuid, text)":                                                     {"fartex_custody"},
		"analysis_work_source(uuid, uuid, uuid, text, text, text, bigint)":                                  {"fartex_normalizer", "fartex_scanner"},
		"analysis_policy_get(uuid, uuid)":                                                                   {"fartex_api"},
		"analysis_policy_set(uuid, uuid, text[], uuid[])":                                                   {"fartex_api"},
		"analysis_policy_backfill(uuid, uuid, uuid[])":                                                      {"fartex_api"},
		"analysis_visible_sources(uuid, uuid)":                                                              {"fartex_api"},
		"analysis_commit_source()":                                                                          {},
		"analysis_check_legacy()":                                                                           {},
		"analysis_apply_policy(uuid, uuid, boolean)":                                                        {},
		"analysis_policy_owner(uuid, uuid)":                                                                 {},
		"analysis_brokered_manifest(jsonb)":                                                                 {},
	}
	for name, db := range map[string]*ledger.DB{"fresh": fresh, "upgraded": upgraded} {
		t.Run(name, func(t *testing.T) {
			for _, relation := range []string{"analysis_custody", "analysis_policies", "analysis_originals"} {
				for _, role := range slices.Concat(ledger.ServiceRoles, []string{ledger.RoleConnectors, ledger.RoleCustody, ledger.RoleNormalizer, ledger.RoleScanner}) {
					var access bool
					if err := db.QueryRow(t.Context(), `SELECT has_any_column_privilege($1::name,$2::text,'SELECT,INSERT,UPDATE,REFERENCES')
						OR has_table_privilege($1::name,$2::text,'DELETE,TRUNCATE,TRIGGER')`, role, relation).Scan(&access); err != nil || access {
						t.Errorf("%s direct access to %s = %v, %v", role, relation, access, err)
					}
				}
			}
			rows, err := db.Query(t.Context(), `SELECT p.proname || '(' || pg_catalog.oidvectortypes(p.proargtypes) || ')',p.prosecdef,
				p.proconfig=ARRAY[format('search_path=pg_catalog, %I, pg_temp',current_schema())],
				EXISTS (SELECT FROM aclexplode(COALESCE(p.proacl,acldefault('f',p.proowner))) a
					WHERE a.grantee=0 AND a.privilege_type='EXECUTE'),
				ARRAY(SELECT r.rolname::text FROM pg_roles r
					WHERE r.rolname LIKE 'fartex\_%' AND has_function_privilege(r.oid,p.oid,'EXECUTE') ORDER BY r.rolname)
				FROM pg_proc p WHERE p.pronamespace=current_schema()::regnamespace AND p.proname LIKE 'analysis\_%'`)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			seen := map[string]bool{}
			for rows.Next() {
				var name string
				var definer, pinned, public bool
				var roles []string
				if err := rows.Scan(&name, &definer, &pinned, &public, &roles); err != nil {
					t.Fatal(err)
				}
				allowed, known := want[name]
				if !known || definer != (name != "analysis_protect_job()") || !pinned || public || !slices.Equal(allowed, roles) {
					t.Errorf("%s has definer=%t pinned=%t public=%t executors=%v", name, definer, pinned, public, roles)
				}
				seen[name] = true
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			for name := range want {
				if !seen[name] {
					t.Errorf("required function missing: %s", name)
				}
			}
			passwords := map[string]string{
				ledger.RoleNormalizer: ledgertest.TestRolePassword(ledger.RoleNormalizer),
				ledger.RoleScanner:    ledgertest.TestRolePassword(ledger.RoleScanner),
			}
			if err := ledger.SetRolePasswords(t.Context(), db.Pool, passwords); err != nil {
				t.Fatal(err)
			}
			for role, password := range passwords {
				cfg := db.Pool.Config().Copy()
				cfg.ConnConfig.User = role
				cfg.ConnConfig.Password = password
				pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(pool.Close)
				worker := &ledger.DB{Pool: pool}
				refused(t, worker, "worker reads evidence table", `SELECT * FROM evidence`)
				refused(t, worker, "worker reads jobs table", `SELECT * FROM jobs`)
				refused(t, worker, "worker writes case events", `INSERT INTO case_events(case_id,type) VALUES (gen_random_uuid(),'analysis.progress')`)
				kind, other := "analysis.normalize", "analysis.scan"
				if role == ledger.RoleScanner {
					kind, other = other, kind
				}
				refused(t, worker, "worker claims from another lane", `SELECT analysis_claim($1,'fixture-worker',8589934592,0,true)`, other)
				refused(t, worker, "worker pauses another lane", `SELECT analysis_fleet_pressure($1,true)`, other)
				var lease *queueLease
				if err := worker.QueryRow(t.Context(), `SELECT analysis_claim($1,'fixture-worker',8589934592,0,true)`, kind).Scan(&lease); err != nil || lease != nil {
					t.Errorf("worker could not claim its own empty lane: %+v, %v", lease, err)
				}
			}
		})
	}
}

// An existing deployment has the schema of version 6 and data in it. The next
// start migrates it as the owner and sets the role passwords. Nothing is lost,
// and the service roles work on the old data.
func TestExistingDatabaseUpgradesInPlaceWithoutLosingData(t *testing.T) {
	owner := ledgertest.OpenUnmigrated(t)
	ctx := context.Background()
	if applied, err := ledger.MigrateTo(ctx, owner.Pool, 6); err != nil || applied != 6 {
		t.Fatalf("MigrateTo(6) = %d, %v", applied, err)
	}
	if v, err := owner.SchemaVersion(ctx); err != nil || v != 6 {
		t.Fatalf("version = %d, %v", v, err)
	}
	var tablesBefore int
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE schemaname = current_schema()`).Scan(&tablesBefore); err != nil {
		t.Fatal(err)
	}
	mustExec(t, owner, `INSERT INTO operators (id, name) VALUES ('11111111-1111-4111-8111-111111111111', 'operator')`)
	mustExec(t, owner, `INSERT INTO cases (id, ref, title, created_by) VALUES ('22222222-2222-4222-8222-222222222222', 'C-0001', 'Old case', '11111111-1111-4111-8111-111111111111')`)
	mustExec(t, owner, `INSERT INTO evidence (id, case_id, sha256, size_bytes, kind, original_name, source, stored_at, added_by, custody_format)
		VALUES ('33333333-3333-4333-8333-333333333333', '22222222-2222-4222-8222-222222222222', $1, 12, 'file', 'old.txt', '{"type":"upload"}', 'x/y', 'operator', 2)`, hashOf("old"))
	mustExec(t, owner, `INSERT INTO custody_events (evidence_id, at, actor, action, detail, prev_hash, entry_hash)
		VALUES ('33333333-3333-4333-8333-333333333333', now(), 'operator', 'received', '{}', 'p', 'h')`)
	mustExec(t, owner, `INSERT INTO findings (id, case_id, title, summary, source, created_by) VALUES
		('44444444-4444-4444-8444-444444444444', '22222222-2222-4222-8222-222222222222', 'Old finding', 'by hand', '{}', 'operator')`)
	mustExec(t, owner, `INSERT INTO sessions (id, operator_id, token_hash, expires_at) VALUES
		('55555555-5555-4555-8555-555555555555', '11111111-1111-4111-8111-111111111111', 'tok', now() + interval '1 hour')`)
	counts := func() map[string]int {
		out := map[string]int{}
		for _, table := range []string{"operators", "cases", "evidence", "custody_events", "findings", "sessions", "ledger_meta"} {
			out[table] = count(t, owner, `SELECT count(*) FROM `+table)
		}
		return out
	}
	before := counts()

	// The upgrade: all migrations as the owner, then the passwords.
	if _, err := ledger.Migrate(ctx, owner.Pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if err := ledger.SetRolePasswords(ctx, owner.Pool, ledgertest.TestRolePasswords()); err != nil {
		t.Fatal(err)
	}
	after := counts()
	for table, n := range before {
		if after[table] != n {
			t.Errorf("%s: %d rows before, %d after", table, n, after[table])
		}
	}
	var title string
	if err := owner.QueryRow(ctx, `SELECT title FROM findings WHERE id = '44444444-4444-4444-8444-444444444444'`).Scan(&title); err != nil || title != "Old finding" {
		t.Errorf("old finding = %q, %v", title, err)
	}

	// The roles work on the old data.
	roles := ledgertest.RolesFor(t, owner)
	list, err := roles.API.ListCases(ctx)
	if err != nil || len(list) != 1 || list[0].Title != "Old case" {
		t.Fatalf("api: cases = %+v, %v", list, err)
	}
	items, err := roles.API.ListEvidence(ctx, list[0].ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("api: evidence = %+v, %v", items, err)
	}
	if _, err := roles.Detect.GetEvidence(ctx, items[0].ID); err != nil {
		t.Fatalf("detect: read evidence: %v", err)
	}
	if _, err := roles.Collector.GetEvidence(ctx, items[0].ID); err != nil {
		t.Fatalf("collector: read evidence: %v", err)
	}
	if _, err := roles.API.SessionByTokenHash(ctx, []byte("tok"), time.Now()); err != nil {
		t.Fatalf("api: old session: %v", err)
	}
	refused(t, roles.Detect, "detect reads old sessions", `SELECT token_hash FROM sessions`)
	refused(t, roles.API, "api deletes old custody", `DELETE FROM custody_events`)
}

// The roles migration can run again, for example after an interrupted upgrade, and
// gives the same result.
func TestRolesMigrationCanRunAgain(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	ctx := context.Background()
	files, err := filepath.Glob("migrations/*_roles.sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("roles migration files = %v, %v", files, err)
	}
	sql, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	// Let a grant go missing, then run the migration again: it comes back.
	mustExec(t, roles.Owner, `REVOKE SELECT ON sessions FROM fartex_api`)
	for i := 0; i < 2; i++ {
		if _, err := roles.Owner.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
	}
	if _, err := roles.API.ListCases(ctx); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := roles.Owner.QueryRow(ctx, `SELECT has_table_privilege('fartex_api', 'sessions', 'SELECT')`).Scan(&ok); err != nil || !ok {
		t.Errorf("the grant did not come back: %v %v", ok, err)
	}
	refused(t, roles.Detect, "detect reads sessions after a second run", `SELECT token_hash FROM sessions`)
	if !strings.Contains(string(sql), "fartex_detect") {
		t.Error("the migration does not name the detect role")
	}
}

// Compare the actual bridge definitions alongside the existing trigger,
// function and privilege dumps. Normalize only the disposable schema name.
func bridgeSchemaDump(t *testing.T, db *ledger.DB) string {
	t.Helper()
	var ddl string
	err := db.QueryRow(t.Context(), `WITH relations AS (
		SELECT oid,relname FROM pg_class WHERE relnamespace=current_schema()::regnamespace
			AND relname IN ('analysis_custody','analysis_policies','analysis_sources','analysis_intents',
				'detection_runs','findings','finding_evidence','finding_occurrences','lake_detection_receipts')
	), definitions AS (
		SELECT format('column %I %s %I %s notnull=%s default=%s',r.relname,a.attnum,a.attname,
			format_type(a.atttypid,a.atttypmod),a.attnotnull,pg_get_expr(d.adbin,d.adrelid)) AS entry
			FROM relations r JOIN pg_attribute a ON a.attrelid=r.oid
			LEFT JOIN pg_attrdef d ON d.adrelid=r.oid AND d.adnum=a.attnum
			WHERE a.attnum>0 AND NOT a.attisdropped
		UNION ALL SELECT format('constraint %I %I %s',r.relname,k.conname,pg_get_constraintdef(k.oid))
			FROM relations r JOIN pg_constraint k ON k.conrelid=r.oid
		UNION ALL SELECT pg_get_indexdef(i.indexrelid) FROM relations r JOIN pg_index i ON i.indrelid=r.oid
		UNION ALL SELECT pg_get_viewdef('analysis_originals'::regclass)
	) SELECT replace(string_agg(entry,E'\n' ORDER BY entry),current_schema()::text,'<schema>') FROM definitions`).Scan(&ddl)
	if err != nil {
		t.Fatal(err)
	}
	return ddl
}

func TestM2RolesAndUpgrade(t *testing.T) {
	version, err := ledger.LatestSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	fresh := ledgertest.OpenUnmigrated(t)
	if n, err := ledger.Migrate(ctx, fresh.Pool); err != nil || n != version {
		t.Fatalf("fresh schema %d = %d migrations, %v", version, n, err)
	}
	if v, err := fresh.SchemaVersion(ctx); err != nil || v != version {
		t.Fatalf("fresh schema = %d, %v; want %d", v, err, version)
	}
	dumps := map[string]func(*testing.T, *ledger.DB) string{
		"privileges": privilegeDump, "triggers and functions": triggerDump, "constraints": constraintDump, "projections and grants": projectionDump,
		"analysis bridge DDL": bridgeSchemaDump,
	}
	freshDumps := make(map[string]string, len(dumps))
	for name, dump := range dumps {
		freshDumps[name] = dump(t, fresh)
	}
	t.Run("fresh", func(t *testing.T) {
		checkAppendPrivileges(t, fresh)
		checkGraphPrivileges(t, fresh)
		checkModelProjectionPrivileges(t, fresh)
		checkM5GatewayGrants(t, fresh)
		checkLegacyReaderPrivileges(t, fresh)
		checkScopedWorkerPrivileges(t, fresh, ledgertest.OpenScopedWorker(t, fresh), ledger.RoleScopedWorker)
		checkReachSearchPaths(t, fresh)
		checkKitRegistryPrivileges(t, fresh)
		checkBrokeredPrivileges(t, fresh)
		checkReachRoles(t, ledgertest.RolesFor(t, fresh))
	})
	for start := 9; start < version; start++ {
		t.Run(fmt.Sprintf("upgraded_from_%d", start), func(t *testing.T) {
			ctx := t.Context()
			old := ledgertest.OpenUnmigrated(t)
			if n, err := ledger.MigrateTo(ctx, old.Pool, start); err != nil || n != start {
				t.Fatalf("migrate to %d = %d, %v", start, n, err)
			}
			mustExec(t, old, `INSERT INTO ledger_meta(key,value) VALUES ('fixture_before_upgrade','preserved')`)
			if n, err := ledger.Migrate(ctx, old.Pool); err != nil || n != version-start {
				t.Fatalf("migrate %d -> %d = %d, %v", start, version, n, err)
			}
			if v, err := old.SchemaVersion(ctx); err != nil || v != version {
				t.Fatalf("upgraded schema = %d, %v", v, err)
			}
			if count(t, old, `SELECT count(*) FROM ledger_meta WHERE key='fixture_before_upgrade' AND value='preserved'`) != 1 {
				t.Fatal("upgrade lost old data")
			}
			for name, dump := range dumps {
				if want, got := freshDumps[name], dump(t, old); want != got {
					t.Errorf("%s differ between fresh and upgraded ledger:\n%s", name, firstDifference(want, got))
				}
			}
			checkAppendPrivileges(t, old)
			checkGraphPrivileges(t, old)
			checkModelProjectionPrivileges(t, old)
			checkM5GatewayGrants(t, old)
			checkLegacyReaderPrivileges(t, old)
			checkScopedWorkerPrivileges(t, old, ledgertest.OpenScopedWorker(t, old), ledger.RoleScopedWorker)
			checkReachSearchPaths(t, old)
			checkKitRegistryPrivileges(t, old)
			checkBrokeredPrivileges(t, old)
			checkReachRoles(t, ledgertest.RolesFor(t, old))
		})
	}
}

func checkModelProjectionPrivileges(t *testing.T, db *ledger.DB) {
	t.Helper()
	for name, gateway := range map[string]bool{
		"agent_model_projection(jsonb,jsonb)": true,
		"agent_model_ref(uuid,text,text)":     false,
	} {
		if count(t, db, `SELECT count(*) FROM pg_proc p WHERE p.oid=$1::regprocedure
			AND p.prosecdef=$2 AND p.proconfig=ARRAY[format('search_path=pg_catalog, %I, pg_temp',current_schema())]
			AND has_function_privilege('fartex_gateway',p.oid,'EXECUTE')=$2
			AND NOT EXISTS (SELECT FROM aclexplode(coalesce(p.proacl,acldefault('f',p.proowner))) acl
				WHERE acl.grantee=0 AND acl.privilege_type='EXECUTE')
			AND NOT EXISTS (SELECT FROM pg_roles u WHERE u.rolname LIKE 'fartex\_%' AND u.rolname<>'fartex_gateway'
				AND has_function_privilege(u.oid,p.oid,'EXECUTE'))`, name, gateway) != 1 {
			t.Errorf("unexpected model projection grants for %s", name)
		}
	}
}

func checkGraphPrivileges(t *testing.T, db *ledger.DB) {
	t.Helper()
	type grant struct {
		definer bool
		roles   []string
	}
	api := grant{true, []string{ledger.RoleAPI}}
	want := map[string]grant{
		"identity_change(uuid, text, text, jsonb)":                   api,
		"identity_detect_claims(uuid, bigint, jsonb)":                {true, []string{ledger.RoleDetect}},
		"identity_visible_merges(uuid, text, bigint)":                api,
		"identity_check_claim(uuid, text, jsonb)":                    {},
		"identity_component(uuid, text)":                             {},
		"identity_evidence_visible(uuid, text, jsonb)":               {},
		"graph_visible(uuid, uuid, uuid)":                            api,
		"graph_node_kind(uuid, text)":                                {},
		"graph_direction(text, text, text)":                          {},
		"graph_assertion_direction()":                                {},
		"graph_refs(jsonb)":                                          {},
		"graph_reference(uuid, jsonb)":                               {},
		"graph_assertion_visible(uuid, uuid, jsonb)":                 {},
		"graph_retry(uuid, uuid, jsonb)":                             api,
		"graph_read_assertions(uuid, uuid, bigint)":                  api,
		"graph_head(uuid)":                                           api,
		"graph_history(uuid, uuid, bigint)":                          api,
		"graph_capture_source()":                                     {definer: true},
		"graph_store_assertion(uuid, bigint, text, jsonb)":           {true, []string{ledger.RoleAPI, ledger.RoleDetect}},
		"graph_capture(uuid, text, timestamp with time zone, jsonb)": {true, []string{ledger.RoleAPI, ledger.RoleCollector, ledger.RoleDetect}},
	}
	rows, err := db.Query(t.Context(), `SELECT p.proname || '(' || pg_catalog.oidvectortypes(p.proargtypes) || ')',p.prosecdef,
		coalesce(p.proconfig=ARRAY[format('search_path=pg_catalog, %I, pg_temp',current_schema())],false),
		EXISTS (SELECT FROM aclexplode(COALESCE(p.proacl,acldefault('f',p.proowner))) a
			WHERE a.grantee=0 AND a.privilege_type='EXECUTE'),
		ARRAY(SELECT r.rolname::text FROM pg_roles r
			WHERE r.rolname LIKE 'fartex\_%' AND has_function_privilege(r.oid,p.oid,'EXECUTE') ORDER BY r.rolname)
		FROM pg_proc p WHERE p.pronamespace=current_schema()::regnamespace
		AND (p.proname LIKE 'graph\_%' OR p.proname LIKE 'identity\_%')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var definer, pinned, public bool
		var roles []string
		if err := rows.Scan(&name, &definer, &pinned, &public, &roles); err != nil {
			t.Fatal(err)
		}
		if allowed, ok := want[name]; !ok || definer != allowed.definer || !pinned || public || !slices.Equal(allowed.roles, roles) {
			t.Errorf("%s has definer=%t pinned=%t public=%t executors=%v", name, definer, pinned, public, roles)
		}
		delete(want, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for name := range want {
		t.Errorf("required graph function missing: %s", name)
	}
	if n := count(t, db, `SELECT count(*) FROM pg_class WHERE relnamespace=current_schema()::regnamespace
		AND relname IN ('identity_claims','identity_merges','identity_reversals','identity_lineage') AND relrowsecurity`); n != 4 {
		t.Errorf("%d identity tables have row security, want 4", n)
	}
	if n := count(t, db, `SELECT count(*) FROM pg_class WHERE relnamespace=current_schema()::regnamespace
		AND relname IN ('graph_assertions','graph_revisions','graph_current') AND relrowsecurity`); n != 3 {
		t.Errorf("%d graph tables have row security, want 3", n)
	}
}

func checkKitRegistryPrivileges(t *testing.T, db *ledger.DB) {
	t.Helper()
	for name, api := range map[string]bool{
		"reach_require_registry_admin(uuid)":                                                false,
		"reach_log_registry_change(uuid,uuid,text,text,text,jsonb)":                         false,
		"reach_register_case(uuid,uuid)":                                                    true,
		"reach_register_target(uuid,uuid,jsonb,uuid)":                                       true,
		"reach_grant_membership(uuid,uuid,uuid,text,text,text)":                             true,
		"kit_issue_operator_link(uuid,bytea,timestamptz,timestamptz)":                       true,
		"kit_add_operator(uuid,text,boolean,boolean,boolean,bytea,timestamptz,timestamptz)": true,
		"kit_redeem_operator_link(bytea,bytea,uuid,timestamptz,timestamptz)":                true,
		"kit_disable_operator(uuid,timestamptz)":                                            true,
	} {
		var definer, pinned, public, apiExec, otherService bool
		err := db.QueryRow(t.Context(), `SELECT p.prosecdef,
			p.proconfig=ARRAY[format('search_path=pg_catalog, %I, pg_temp',current_schema())],
			EXISTS (SELECT 1 FROM aclexplode(COALESCE(p.proacl,acldefault('f',p.proowner))) a
				WHERE a.grantee=0 AND a.privilege_type='EXECUTE'),
			has_function_privilege('fartex_api',p.oid,'EXECUTE'),
			EXISTS (SELECT 1 FROM unnest(ARRAY['fartex_agents','fartex_detect','fartex_collector',
				'fartex_connectors','fartex_custody']) AS service_role
				WHERE has_function_privilege(service_role::name,p.oid,'EXECUTE'))
			FROM pg_proc p WHERE p.oid=$1::regprocedure`, name).Scan(&definer, &pinned, &public, &apiExec, &otherService)
		if err != nil || !definer || !pinned || public || apiExec != api || otherService {
			t.Errorf("%s definer=%t pinned=%t public=%t API=%t other service=%t (%v), want true true false %t false",
				name, definer, pinned, public, apiExec, otherService, err, api)
		}
	}
}

func checkBrokeredPrivileges(t *testing.T, db *ledger.DB) {
	t.Helper()
	ctx := t.Context()
	if count(t, db, `SELECT count(*) FROM pg_proc p
		WHERE p.oid IN (to_regprocedure('cancel_restored_approvals()'),to_regprocedure('reach_request_current(uuid)'))
		AND p.pronamespace=current_schema()::regnamespace
		AND p.proconfig=ARRAY[format('search_path=pg_catalog, %I, pg_temp',current_schema())]
		AND NOT EXISTS (SELECT FROM aclexplode(COALESCE(p.proacl,acldefault('f',p.proowner)))
			WHERE grantee<>p.proowner AND privilege_type='EXECUTE')
		AND NOT EXISTS (SELECT FROM pg_roles r WHERE r.rolname LIKE 'fartex\_%' AND r.oid<>p.proowner AND (
			has_function_privilege(r.oid,p.oid,'EXECUTE')
			OR has_any_column_privilege(r.oid,'reach_restore_cancellations','SELECT,INSERT,UPDATE,REFERENCES')
			OR has_table_privilege(r.oid,'reach_restore_cancellations','DELETE,TRUNCATE,TRIGGER,MAINTAIN')))`) != 2 {
		t.Error("restore sweep must have a pinned search path and owner-only access")
	}
	type executors struct{ connector, custody, api bool }
	functions := map[string]executors{
		"brokered_live":           {connector: true, custody: true},
		"brokered_claim":          {connector: true},
		"brokered_operate":        {connector: true},
		"brokered_end":            {connector: true},
		"brokered_record":         {custody: true},
		"brokered_import_receipt": {connector: true},
		"brokered_read_download":  {api: true},
	}
	rows, err := db.Query(ctx, `SELECT p.proname, p.prosecdef, p.proconfig,
			format('search_path=pg_catalog, %I, pg_temp', current_schema()),
			has_function_privilege($1::text, p.oid, 'EXECUTE'), has_function_privilege($2::text, p.oid, 'EXECUTE'),
			has_function_privilege($4::text, p.oid, 'EXECUTE'),
			EXISTS (SELECT FROM unnest($3::text[]) AS role_names(role_name)
				WHERE role_name<>$4::text AND has_function_privilege(role_name, p.oid, 'EXECUTE')),
			EXISTS (SELECT FROM aclexplode(COALESCE(p.proacl, acldefault('f', p.proowner)))
				WHERE grantee=0 AND privilege_type='EXECUTE')
		FROM pg_proc p WHERE p.pronamespace=current_schema()::regnamespace AND p.proname LIKE 'brokered\_%'`,
		ledger.RoleConnectors, ledger.RoleCustody, ledger.ServiceRoles, ledger.RoleAPI)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, wantPath string
		var config []string
		var ran executors
		var definer, legacy, public bool
		if err := rows.Scan(&name, &definer, &config, &wantPath, &ran.connector, &ran.custody, &ran.api, &legacy, &public); err != nil {
			t.Fatal(err)
		}
		if want, known := functions[name]; !known || ran != want || !definer || len(config) != 1 || config[0] != wantPath || legacy || public {
			t.Errorf("unexpected %s privileges or settings: definer=%t config=%q connector=%t custody=%t api=%t other=%t public=%t",
				name, definer, config, ran.connector, ran.custody, ran.api, legacy, public)
		}
		delete(functions, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(functions) > 0 {
		t.Errorf("missing brokered functions: %v", functions)
	}
	for _, role := range []string{ledger.RoleConnectors, ledger.RoleCustody} {
		checkBrokeredRuntimeRole(t, db, role)
	}
}

func checkBrokeredRuntimeRole(t *testing.T, db *ledger.DB, role string) {
	t.Helper()
	ctx := t.Context()
	var limited bool
	err := db.QueryRow(ctx, `SELECT rolcanlogin AND NOT (rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls OR rolinherit)
		AND NOT EXISTS (SELECT FROM pg_auth_members WHERE member=r.oid)
		AND has_schema_privilege(r.oid, current_schema(), 'USAGE')
		AND NOT has_schema_privilege(r.oid, current_schema(), 'CREATE')
		AND has_database_privilege(r.oid, current_database(), 'CONNECT')
		AND NOT has_database_privilege(r.oid, current_database(), 'CREATE')
		FROM pg_roles r WHERE rolname=$1`, role).Scan(&limited)
	if err != nil || !limited {
		t.Errorf("%s is not a limited database login: %v", role, err)
	}
	var extra []string
	err = db.QueryRow(ctx, `SELECT ARRAY(SELECT c.relname::text FROM pg_class c
		WHERE c.relnamespace=current_schema()::regnamespace AND (
			c.relowner=(SELECT oid FROM pg_roles WHERE rolname=$1::text) OR
			CASE WHEN c.relkind='S' THEN has_sequence_privilege($1::text, c.oid, 'USAGE, SELECT, UPDATE')
			WHEN c.relkind IN ('r','p','v','m','f') THEN
				CASE WHEN c.relname='schema_migrations' THEN NOT has_table_privilege($1::text, c.oid, 'SELECT')
				ELSE has_any_column_privilege($1::text, c.oid, 'SELECT') END OR
				has_any_column_privilege($1::text, c.oid, 'INSERT, UPDATE, REFERENCES') OR
				has_table_privilege($1::text, c.oid, 'DELETE, TRUNCATE, TRIGGER, MAINTAIN')
			ELSE FALSE END) ORDER BY 1)`, role).Scan(&extra)
	if err != nil || len(extra) > 0 {
		t.Errorf("%s has unexpected relation privileges on %v: %v", role, extra, err)
	}
}

func checkReachSearchPaths(t *testing.T, db *ledger.DB) {
	t.Helper()
	required := map[string]bool{
		"reach_immutable": true, "reach_bind_run_requester": true, "reach_current": true,
		"reach_require_scope": true, "reach_propose": true, "reach_record_decision": true,
		"reach_protect_job": true, "reach_protect_receipt": true, "reach_legacy_fence": true,
		"reach_read_memberships": true, "reach_case_access": true, "reach_read_targets": true,
		"reach_agent_lease": true, "reach_read_agent_targets": true, "reach_read_requests": true,
		"reach_emit_pending": true, "reach_evidence_visible": true, "agent_model_check_citations": true,
		"reach_import_source": true, "reach_register_import": true, "reach_import_memberships": true,
		"reach_resolve_import": true, "reach_import_is_expired": true, "reach_expired_imports": true,
	}
	rows, err := db.Query(t.Context(), `SELECT p.proname, p.proconfig,
		format('search_path=pg_catalog, %I, pg_temp', current_schema())
		FROM pg_proc p WHERE p.pronamespace=current_schema()::regnamespace
		AND (p.proname LIKE 'reach\_%' OR p.proname='agent_model_check_citations')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, want string
		var config []string
		if err := rows.Scan(&name, &config, &want); err != nil {
			t.Fatal(err)
		}
		if len(config) != 1 || config[0] != want {
			t.Errorf("%s has settings %q, want [%q]", name, config, want)
		}
		delete(required, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for name := range required {
		t.Errorf("required collection function %s is missing", name)
	}
}

func checkReachRoles(t *testing.T, roles *ledgertest.Roles) {
	t.Helper()
	ctx := t.Context()
	f := newReachFixture(t, roles)
	for name, db := range map[string]*ledger.DB{"api": roles.API, "enrolled connector": roles.Collector, "detect": roles.Detect, "agent": roles.Agents} {
		refused(t, db, name+" approver delegation", `UPDATE reach_memberships SET can_approve=true`)
		refused(t, db, name+" rewrite decision", `UPDATE reach_decisions SET kind='approved'`)
		refused(t, db, name+" insert decision", `INSERT INTO reach_decisions (request_id) VALUES (gen_random_uuid())`)
		refused(t, db, name+" delete decision", `DELETE FROM reach_decisions`)
		refused(t, db, name+" rewrite audit", `UPDATE audit_log SET detail='{}'`)
		refused(t, db, name+" rewrite custody", `UPDATE custody_events SET detail='{}'`)
		refused(t, db, name+" rewrite case event", `UPDATE case_events SET payload='{}'`)
		refused(t, db, name+" forge brokered job", `INSERT INTO jobs (id,case_id,kind,payload) VALUES (gen_random_uuid(),$1,'reach.collect','{}')`, f.scope.CaseID)
		refused(t, db, name+" forge reach event", `INSERT INTO case_events(case_id,at,type,payload) VALUES ($1,now(),'reach.approved','{}')`, f.scope.CaseID)
		refused(t, db, name+" read protected staging", `SELECT * FROM reach_staged_imports`)
		refused(t, db, name+" write staging source", `UPDATE reach_import_sources SET classes=ARRAY['extra']`)
		refused(t, db, name+" change download permissions", `DELETE FROM brokered_download_permissions`)
		for function, want := range map[string]bool{
			"reach_current(jsonb,uuid,uuid,uuid,text,integer)":                          name == "api" || name == "agent",
			"reach_propose(uuid,jsonb,uuid,uuid,text,integer,text)":                     name == "api" || name == "agent",
			"reach_record_decision(uuid,uuid,bigint,uuid,text,uuid,uuid,bytea)":         name == "api",
			"reach_require_scope(jsonb,jsonb)":                                          false,
			"reach_import_source(uuid,uuid,text,text[],timestamptz,timestamptz,bigint)": name == "api",
			"reach_register_import(uuid,uuid,jsonb,jsonb,jsonb)":                        name == "api",
			"reach_import_memberships(uuid,uuid)":                                       false,
			"reach_resolve_import(uuid,uuid,text)":                                      name == "api",
			"reach_import_is_expired(uuid,uuid,text)":                                   name == "api",
			"reach_expired_imports(text[])":                                             name == "api",
			"brokered_read_download(uuid,uuid,uuid,boolean)":                            name == "api",
			"brokered_import_receipt(uuid,uuid,text,integer)":                           false,
		} {
			var actual bool
			err := db.QueryRow(ctx, `SELECT has_function_privilege(current_user,$1,'EXECUTE')`, function).Scan(&actual)
			if err != nil || actual != want {
				t.Errorf("%s execute %s = %v, %v, want %v", name, function, actual, err, want)
			}
		}
	}
	for _, action := range []string{"approved", "denied", "revoked"} {
		refused(t, roles.Agents, "agent "+action, `SELECT reach_record_decision($1::uuid,gen_random_uuid(),1,gen_random_uuid(),$2,NULL,NULL,NULL)`, f.scope.CaseID, action)
		refused(t, roles.Collector, "collector "+action, `SELECT reach_record_decision($1::uuid,gen_random_uuid(),1,gen_random_uuid(),$2,NULL,NULL,NULL)`, f.scope.CaseID, action)
	}

	run, _, err := roles.API.StartInvestigation(ctx, f.scope.CaseID, "fixture requester")
	if err != nil {
		t.Fatal(err)
	}
	agent := ledger.NewReach(roles.Agents, reach.GoPolicy{Revision: 1}, f.key)
	proposer := f.requester
	proposer.RunID, proposer.Worker, proposer.LeaseGeneration = run.ID, "fixture-agent", 1
	if _, err := agent.RequestReach(ctx, f.scope, proposer, "queued"); !errors.Is(err, reach.ErrDenied) {
		t.Fatalf("queued agent run proposed: %v", err)
	}
	job, err := roles.Agents.ClaimJob(ctx, []string{ledger.JobInvestigate}, proposer.Worker)
	if err != nil || job == nil {
		t.Fatalf("claim agent job: %+v %v", job, err)
	}
	if _, ok, err := roles.Agents.BeginAgentRun(ctx, run.ID); err != nil || !ok {
		t.Fatalf("begin agent run: %v %v", ok, err)
	}
	for name, change := range map[string]func(*reach.Actor){
		"no run":       func(a *reach.Actor) { a.RunID = "" },
		"wrong lease":  func(a *reach.Actor) { a.LeaseGeneration++ },
		"wrong worker": func(a *reach.Actor) { a.Worker = "other-worker" },
		"wrong actor":  func(a *reach.Actor) { a.ID = f.approver.ID },
	} {
		actor := proposer
		change(&actor)
		if _, err := agent.RequestReach(ctx, f.scope, actor, name); !errors.Is(err, reach.ErrDenied) {
			t.Errorf("agent proposal %s = %v", name, err)
		}
	}
	other, err := roles.API.CreateCase(ctx, f.requester.ID, "fixture requester", "Other run scope")
	if err != nil {
		t.Fatal(err)
	}
	wrongScope := f.scope
	wrongScope.CaseID = other.ID
	if _, err := agent.RequestReach(ctx, wrongScope, proposer, "other case"); !errors.Is(err, reach.ErrDenied) {
		t.Fatalf("agent proposal crossed a case: %v", err)
	}
	p, err := agent.RequestReach(ctx, f.scope, proposer, "fixture proposal")
	if err != nil {
		t.Fatal(err)
	}
	if count(t, roles.Owner, `SELECT count(*) FROM reach_requests WHERE id=$1 AND run_id=$2`, p.ID, run.ID) != 1 ||
		count(t, roles.Owner, `SELECT count(*) FROM reach_decisions`) != 0 ||
		count(t, roles.Owner, `SELECT count(*) FROM jobs WHERE kind='reach.collect'`) != 0 {
		t.Fatal("agent proposal did not stay pending on its own run")
	}
	refused(t, roles.Agents, "agent denies its own pending proposal", `SELECT reach_record_decision($1,$2,$3,$4,'denied',NULL,NULL,NULL)`,
		f.scope.CaseID, p.ID, p.Revision, f.approver.ID)
	if _, err := roles.API.RequestAgentStop(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.RequestReach(ctx, f.scope, proposer, "stopped"); !errors.Is(err, reach.ErrDenied) {
		t.Fatalf("stopped agent proposed: %v", err)
	}
	g := f.approve(t, p)
	refused(t, roles.API, "api claims brokered job", `UPDATE jobs SET status='running',locked_by='fixture-api' WHERE id=$1`, g.JobID)
	refused(t, roles.Collector, "enrolled connector changes brokered job", `UPDATE jobs SET kind='collector.collect' WHERE id=$1`, g.JobID)
	refused(t, roles.API, "api forges audit", `INSERT INTO audit_log (actor, action, object_type, object_id) VALUES ('x','reach.approved','reach_request','x')`)

	endpoint := ledger.NewID()
	mustExec(t, roles.Owner, `INSERT INTO endpoints (id,collector_client_id,first_seen_at,last_seen_at) VALUES ($1,'fixture-client',now(),now())`, endpoint)
	for _, target := range []string{endpoint, f.scope.Target.ID} {
		if _, _, err := roles.API.CreateCollection(ctx, ledger.NewCollection{CaseID: f.scope.CaseID, EndpointID: target,
			Profile: f.scope.Target.ProfileID, Actor: "fixture requester", Limits: []byte("{}")}); err == nil {
			t.Fatal("enrolled route dispatched a brokered profile")
		}
	}
	refused(t, roles.API, "api inserts brokered profile via enrolled table", `INSERT INTO collections
		(id,case_id,endpoint_id,profile,status,limits,requested_by,requested_at)
		VALUES (gen_random_uuid(),$1,$2,$3,'queued','{}','fixture requester',now())`, f.scope.CaseID, endpoint, f.scope.Target.ProfileID)
	legacy := ledger.NewCollection{CaseID: f.scope.CaseID, EndpointID: endpoint, Profile: "triage-linux", Actor: "fixture requester", Limits: []byte("{}")}
	mustExec(t, roles.Owner, `UPDATE reach_targets SET enrolled_endpoint_id=$1`, endpoint)
	if _, _, err := roles.API.CreateCollection(ctx, legacy); err == nil {
		t.Fatal("enrolled route bypassed the target fence")
	}
	mustExec(t, roles.Owner, `UPDATE reach_targets SET enrolled_endpoint_id=NULL`)
	if _, created, err := roles.API.CreateCollection(ctx, legacy); err != nil || !created {
		t.Fatalf("ordinary enrolled collection = %v, %v", created, err)
	}
}
