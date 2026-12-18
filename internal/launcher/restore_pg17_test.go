//go:build restorepg17

package launcher

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// Route the launcher's exact exec arguments and streams to local PostgreSQL
// clients. Run the same embedded migrations as ledger-init, without passwords.
type pg17Engine struct {
	*fakeEngine
	dumps, restores int
	history         string
	matchTarget     bool
}

func (e *pg17Engine) Run(ctx context.Context, name string, args ...string) (string, string, int, error) {
	tail := composeTail(args)
	if len(tail) >= 4 && slices.Equal(tail[:3], []string{"exec", "-T", "ledger"}) {
		return (ExecRunner{}).Run(ctx, tail[3], tail[4:]...)
	}
	if slices.Equal(tail, []string{"run", "--rm", "--no-deps", "ledger-init"}) {
		history, err := migratePG17(ctx)
		if err != nil {
			return "", "ledger migration failed", 1, err
		}
		if e.history == "" {
			e.history = history
		}
		return "", "", 0, nil
	}
	return e.fakeEngine.Run(ctx, name, args...)
}

func (e *pg17Engine) RunStream(ctx context.Context, in io.Reader, out io.Writer, name string, args ...string) (string, int, error) {
	tail := composeTail(args)
	if len(tail) >= 4 && slices.Equal(tail[:3], []string{"exec", "-T", "ledger"}) {
		switch tail[3] {
		case "pg_dump":
			e.dumps++
		case "pg_restore":
			e.restores++
		case "psql":
			if e.matchTarget {
				// The destination identity is allocated after the backup. Simulate
				// archive fields equal to it, leaving every SQL command unchanged.
				data, err := io.ReadAll(in)
				if err != nil {
					return "", 1, err
				}
				live, _, code, err := (ExecRunner{}).Run(ctx, "psql", "-XAt", "-d", "fartex", "-c", "SELECT credential_broker_incarnation()")
				marker := []byte("fixture-destination-incarnation")
				if err != nil || code != 0 || strings.TrimSpace(live) == "" || bytes.Count(data, marker) != 4 {
					return "", 1, errors.New("cannot simulate matching archive identity")
				}
				in = bytes.NewReader(bytes.ReplaceAll(data, marker, []byte(strings.TrimSpace(live))))
			}
		}
		return (ExecRunner{}).RunStream(ctx, in, out, tail[3], tail[4:]...)
	}
	return e.fakeEngine.RunStream(ctx, in, out, name, args...)
}

const historyPG17 = "SELECT jsonb_agg(m ORDER BY version)::text FROM schema_migrations m"

func migratePG17(ctx context.Context) (string, error) {
	db, err := ledger.Open(ctx, "dbname=fartex")
	if err != nil {
		return "", err
	}
	defer db.Close()
	if _, err = ledger.Migrate(ctx, db.Pool); err != nil {
		return "", err
	}
	var history string
	err = db.QueryRow(ctx, historyPG17).Scan(&history)
	return history, err
}

func openPG17(t *testing.T, database string) *ledger.DB {
	t.Helper()
	db, err := ledger.Open(t.Context(), "dbname="+database)
	if err != nil {
		t.Fatal("open fixture database")
	}
	t.Cleanup(db.Close)
	return db
}

func execPG17(t *testing.T, db *ledger.DB, sql string) {
	t.Helper()
	if _, err := db.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

func valuePG17(t *testing.T, db *ledger.DB, sql string) string {
	t.Helper()
	var value string
	if err := db.QueryRow(t.Context(), sql).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

// Snapshot cluster-wide roles before restoring. Querying the reference
// database only afterwards would miss changes shared across the cluster.
func catalogPG17(t *testing.T, db *ledger.DB) map[string]string {
	t.Helper()
	catalog := map[string]string{}
	for name, sql := range map[string]string{
		"functions": `SELECT pg_get_functiondef(oid) FROM pg_proc WHERE pronamespace='public'::regnamespace`,
		// PG appends a per-database OID to internal foreign-key trigger names.
		"triggers": `SELECT CASE WHEN tgisinternal THEN
			regexp_replace(pg_get_triggerdef(oid), '(RI_ConstraintTrigger_[ac]_)[0-9]+', '\1')
			ELSE pg_get_triggerdef(oid) END AS definition, tgenabled FROM pg_trigger
			WHERE tgrelid IN (SELECT oid FROM pg_class WHERE relnamespace='public'::regnamespace)`,
		"foreign keys": `SELECT conrelid::regclass, conname, pg_get_constraintdef(oid), convalidated
			FROM pg_constraint WHERE connamespace='public'::regnamespace AND contype='f'`,
		"policies": `SELECT * FROM pg_policies WHERE schemaname='public'`,
		"relations": `SELECT relname, relowner::regrole, relacl, relrowsecurity, relforcerowsecurity
			FROM pg_class WHERE relnamespace='public'::regnamespace`,
		"column grants": `SELECT attrelid::regclass, attname, attacl FROM pg_attribute
			WHERE attacl IS NOT NULL AND attrelid IN (SELECT oid FROM pg_class WHERE relnamespace='public'::regnamespace)`,
		"function grants": `SELECT oid::regprocedure, proowner::regrole, proacl FROM pg_proc WHERE pronamespace='public'::regnamespace`,
		"schema grants":   `SELECT nspowner::regrole, nspacl FROM pg_namespace WHERE nspname='public'`,
		"database grants": `SELECT datdba::regrole, datacl FROM pg_database WHERE datname=current_database()`,
		"default grants":  `SELECT defaclrole::regrole, defaclnamespace, defaclobjtype, defaclacl FROM pg_default_acl`,
		"roles": `SELECT rolname, rolsuper, rolinherit, rolcreaterole, rolcreatedb, rolcanlogin,
			rolreplication, rolconnlimit, rolvaliduntil, rolbypassrls, rolconfig FROM pg_roles`,
		"memberships": `SELECT roleid::regrole, member::regrole, grantor::regrole, admin_option, inherit_option, set_option FROM pg_auth_members`,
		"migrations":  `SELECT version FROM schema_migrations`,
	} {
		catalog[name] = valuePG17(t, db, `SELECT coalesce(jsonb_agg(to_jsonb(s) ORDER BY to_jsonb(s)), '[]')::text FROM (`+sql+`) s`)
	}
	return catalog
}

func countsPG17(t *testing.T, db *ledger.DB) map[string]int64 {
	t.Helper()
	sql := valuePG17(t, db, `SELECT string_agg(format('SELECT %L, count(*) FROM public.%I', tablename, tablename), ' UNION ALL ')
		FROM pg_tables WHERE schemaname='public'`)
	rows, err := db.Query(t.Context(), sql)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counts := map[string]int64{}
	for rows.Next() {
		var table string
		var count int64
		if err := rows.Scan(&table, &count); err != nil {
			t.Fatal(err)
		}
		counts[table] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return counts
}

func seedPG17(t *testing.T, db *ledger.DB) ledger.EvidenceItem {
	t.Helper()
	ctx := t.Context()
	execPG17(t, db, `INSERT INTO operators(id,name) VALUES (gen_random_uuid(),'operator'),(gen_random_uuid(),'approver');
		ALTER SEQUENCE case_ref_seq RESTART WITH 42`)
	operator := valuePG17(t, db, "SELECT id::text FROM operators WHERE name='operator'")
	c, err := db.CreateCase(ctx, operator, "operator", "Restore fixture")
	if err != nil {
		t.Fatal(err)
	}
	meta := ledger.EvidenceMeta{Kind: "file", OriginalName: "a.bin", Source: []byte(`{"type":"upload"}`), Actor: "operator"}
	item, _, err := db.AddEvidence(ctx, c.ID, meta, sha256hex([]byte("evidence one")), 12)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AppendCustody(ctx, item.ID, "operator", "read", map[string]any{"test": true}); err != nil {
		t.Fatal(err)
	}
	execPG17(t, db, `
		UPDATE containment_stop_state SET active=false,generation=17;
		INSERT INTO containment_control(tenant_id,armed,generation,verification_key)
			VALUES ('fixture',true,9,decode(repeat('00',32),'hex'));
		INSERT INTO containment_admission_profiles(receipt) VALUES ('{}');
		INSERT INTO containment_endpoints(tenant_id,target_id,generation,verification_key)
			VALUES ('fixture','fixture-asset',1,sha256('synthetic endpoint'::bytea));
		INSERT INTO containment_observers(tenant_id,observer_id,writer_id,verification_key,writer_key,executor_key,expires_at,incarnation)
			VALUES ('fixture','fixture-observer','fixture-writer',sha256('observer'::bytea),
				sha256('writer'::bytea),sha256('executor'::bytea),clock_timestamp()+interval '1 hour','fixture-destination-incarnation');
		INSERT INTO reach_cases SELECT id,'fixture',1 FROM cases;
		INSERT INTO containment_parents SELECT case_id,'fixture-operation','{}' FROM reach_cases;
		INSERT INTO containment_recovery_receipts(id,case_id,operation_id,receipt)
			SELECT gen_random_uuid(),case_id,operation_id,'{"OwnerRole":"asset"}' FROM containment_parents;
		INSERT INTO containment_clearances(case_id,operation_id,clearance,session_id,recovery_receipt_id)
			SELECT case_id,operation_id,'{}',gen_random_uuid(),id FROM containment_recovery_receipts;
		INSERT INTO containment_requests(id,case_id,proposal,requester_id,session_id,status,preview,requester_revision,stop_generation)
			SELECT gen_random_uuid(),id,'{}',created_by,gen_random_uuid(),'approved','{}',1,9 FROM cases;
		INSERT INTO containment_decisions(request_id,kind,actor_id,at,revision,digest)
			SELECT q.id,'approve',o.id,now(),1,sha256('fixture'::bytea)
			FROM containment_requests q, operators o WHERE o.name='approver';
		INSERT INTO containment_grants(request_id,operation_id,job_id,binding,expires_at)
			SELECT id,'fixture-operation',gen_random_uuid(),
				'{"Preview":{"Input":{"TenantID":"fixture","Proposal":{"target":{"id":"fixture-target"}}}}}',
				now()+interval '5 minutes' FROM containment_requests;
		INSERT INTO containment_jobs(job_id,worker_id,lease_generation,lease_until,epoch)
			SELECT job_id,'fixture-worker',1,now()+interval '30 seconds',1 FROM containment_grants;
		UPDATE containment_jobs SET status='admitted';
		INSERT INTO containment_admissions(job_id,operation_id,tenant_id,case_id,target_id,direction,admitted_at,epoch,
			deadline,execution,target_digest,effect_digest)
			SELECT j.job_id,g.operation_id,j.tenant_id,q.case_id,j.target_id,'apply',now(),j.epoch,now()+interval '1 minute',
				jsonb_build_object('JobID',j.job_id,'OperationID',g.operation_id,'WorkerID',j.worker_id,
					'LeaseGeneration',j.lease_generation,'Incarnation',q.incarnation,'StopGeneration',q.stop_generation),
				'[]','[]' FROM containment_jobs j JOIN containment_grants g USING(job_id)
				JOIN containment_requests q ON q.id=g.request_id;
		INSERT INTO containment_dispatches(operation_id,started_at,binding)
			VALUES ('fixture-operation',now(),'{"WriterID":"fixture-writer","ExecutorID":"fixture-worker"}');
		INSERT INTO containment_dispatch_receipts(operation_id,recorded_at,receipt)
			VALUES ('fixture-operation',now(),'{"Status":"acknowledged","ProviderRef":"fixture-provider"}');
		INSERT INTO reach_requests(id,case_id,requester_id,requester_revision,authority_record,authority_digest,
			source_owner,scope,expires_at,at,reason)
		SELECT gen_random_uuid(),id,created_by,1,'fixture',repeat('a',64),'fixture','{}',now()+interval '1 day',now(),state
			FROM cases CROSS JOIN (VALUES ('pending'), ('approved')) AS fixture(state);
		INSERT INTO jobs(id,case_id,kind,payload) SELECT gen_random_uuid(),id,'reach.collect','{}' FROM cases;
		INSERT INTO reach_decisions(id,request_id,kind,actor_id,approver_revision,at,collection_id,job_id,binding)
		SELECT gen_random_uuid(),q.id,'approved',o.id,1,now(),gen_random_uuid(),j.id,decode(repeat('00',32),'hex')
			FROM reach_requests q, operators o, jobs j WHERE q.reason='approved' AND o.name='approver';`)
	if valuePG17(t, db, "SELECT count(*)::text FROM reach_requests WHERE reach_request_current(id)") != "2" {
		t.Fatal("fixture must have two current requests")
	}
	return item
}

func checkRestoredClearancePG17(t *testing.T, db *ledger.DB) {
	t.Helper()
	if valuePG17(t, db, `SELECT count(*)::text FROM containment_audit
		WHERE operation_id='fixture-operation' AND event='clearance' AND outcome='selected'`) != "1" {
		t.Fatal("restore lost or duplicated the restricted containment receipt")
	}
	if valuePG17(t, db, `SELECT count(*)::text FROM containment_clearance_audit a
		JOIN containment_recovery_receipts r USING(case_id,operation_id)
		JOIN containment_clearances c USING(case_id,operation_id)
		WHERE a.operation_id='fixture-operation' AND a.old_receipt_id IS NULL
			AND a.new_receipt_id=r.id AND c.recovery_receipt_id=r.id AND r.receipt->>'OwnerRole'='asset'`) != "1" {
		t.Fatal("restore lost or duplicated the owner receipt selection")
	}
	for _, stmt := range []string{
		"UPDATE containment_recovery_receipts SET receipt='{}'",
		"DELETE FROM containment_recovery_receipts",
		"UPDATE containment_clearance_audit SET recorded_at=now()",
		"DELETE FROM containment_clearance_audit",
		"TRUNCATE containment_clearance_audit",
		"UPDATE containment_audit SET at=now()",
		"DELETE FROM containment_audit",
		"TRUNCATE containment_audit",
	} {
		var pgErr *pgconn.PgError
		if _, err := db.Exec(t.Context(), stmt); !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("restored immutable guard failed for %s: %v", stmt, err)
		}
	}
	execPG17(t, db, "UPDATE containment_clearances SET recovery_receipt_id=NULL")
	if valuePG17(t, db, `SELECT count(*)::text FROM containment_audit
		WHERE event='clearance' AND outcome='withdrawn' AND operation_id='fixture-operation'
		AND id>(SELECT min(id) FROM containment_audit WHERE event='clearance')`) != "1" {
		t.Fatal("restored audit did not append a new receipt")
	}
	if valuePG17(t, db, `SELECT count(*)::text FROM containment_clearance_audit a
		JOIN containment_recovery_receipts r ON r.id=a.old_receipt_id
		WHERE a.new_receipt_id IS NULL AND a.id>(SELECT min(id) FROM containment_clearance_audit)`) != "1" {
		t.Fatal("restored clearance withdrawal was not recorded")
	}
}

func checkRestoredDispatchPG17(t *testing.T, db *ledger.DB) {
	t.Helper()
	// The archive tests preservation of structural rows. The ledger fixture
	// separately exercises replay with a fully signed, previously live grant.
	if valuePG17(t, db, `SELECT count(*)::text FROM containment_dispatches s
		JOIN containment_dispatch_receipts r USING(operation_id)
		JOIN containment_admissions a USING(operation_id)
		JOIN containment_jobs j USING(job_id)
		JOIN containment_grants g USING(job_id,operation_id)
		JOIN containment_requests q ON q.id=g.request_id
		WHERE s.operation_id='fixture-operation' AND s.binding->>'WriterID'='fixture-writer'
		AND r.receipt->>'ProviderRef'='fixture-provider' AND j.status='admitted' AND q.status='cancelled'`) != "1" {
		t.Fatal("restore lost dispatch history, released its reservation or kept its approval")
	}
	broker, err := ledger.Open(t.Context(), "dbname=fartex user=fartex_containment_broker")
	if err != nil {
		t.Fatal(err)
	}
	defer broker.Close()
	execution := valuePG17(t, db, "SELECT execution::text FROM containment_admissions WHERE operation_id='fixture-operation'")
	var n int
	if err := broker.QueryRow(t.Context(), "SELECT count(*) FROM containment_dispatch_facts($1)", execution).Scan(&n); err != nil || n != 0 {
		t.Fatalf("restored dispatch returned live authority: %d, %v", n, err)
	}
}

// Run with -tags restorepg17 inside a disposable PG17 cluster initialized with
// POSTGRES_DB=postgres, POSTGRES_USER=fartex and local socket trust.
func TestRestorePG17(t *testing.T) {
	if version, err := ledger.LatestSchemaVersion(); err != nil || version != restoreSchemaVersion {
		t.Fatalf("restore schema %d does not match ledger version %d (%v)", restoreSchemaVersion, version, err)
	}
	if os.Getenv("FARTEX_RESTORE_PG17") != "1" {
		t.Skip("requires a disposable PostgreSQL 17 cluster")
	}
	if os.Getenv("PGHOST") != "/var/run/postgresql" || os.Getenv("PGUSER") != "fartex" {
		t.Fatal("expected local disposable cluster")
	}
	admin := openPG17(t, "postgres")
	if valuePG17(t, admin, `SELECT (current_setting('server_version_num')::int / 10000 = 17 AND
		NOT EXISTS (SELECT FROM pg_database WHERE NOT datistemplate AND datname <> 'postgres'))::text`) != "true" {
		t.Fatal("requires an empty disposable PostgreSQL 17 cluster")
	}
	for _, tc := range []struct{ name, change string }{
		{"matching", `UPDATE containment_stop_state SET incarnation='fixture-destination-incarnation';
			UPDATE containment_control SET incarnation='fixture-destination-incarnation';
			UPDATE containment_admission_profiles SET incarnation='fixture-destination-incarnation'`},
		{"missing", "DELETE FROM containment_stop_state"},
		{"broken_chain", `ALTER TABLE containment_audit DISABLE TRIGGER containment_audit_immutable;
			UPDATE containment_audit SET outcome='altered' WHERE event='clearance';
			ALTER TABLE containment_audit ENABLE TRIGGER containment_audit_immutable`},
		{"altered", `CREATE OR REPLACE FUNCTION cancel_restored_approvals() RETURNS bigint LANGUAGE sql AS $$SELECT 0::bigint$$;
			CREATE OR REPLACE FUNCTION custody_json(v jsonb) RETURNS text LANGUAGE sql AS $$SELECT 'changed'::text$$;
			DROP TRIGGER reach_requests_immutable ON reach_requests;
			DROP POLICY lake_legacy_scope ON findings;
			REVOKE SELECT ON schema_migrations FROM fartex_api;
			SELECT setval('case_ref_seq', 123456);
			UPDATE schema_migrations SET applied_at='epoch'`},
		{"newer", `INSERT INTO schema_migrations(version) SELECT max(version)+1 FROM schema_migrations`},
		{"older", `DELETE FROM schema_migrations WHERE version=(SELECT max(version) FROM schema_migrations)`},
		{"unknown", `UPDATE schema_migrations SET version=-1 WHERE version=2`},
		{"extra", `CREATE TABLE extra_fixture(id integer); INSERT INTO extra_fixture VALUES (1)`},
		{"orphan", `ALTER TABLE reach_cases DROP CONSTRAINT reach_cases_case_id_fkey;
			INSERT INTO reach_cases VALUES (gen_random_uuid(),'fixture',1)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			execPG17(t, admin, "CREATE DATABASE fartex")
			defer execPG17(t, admin, "DROP DATABASE fartex WITH (FORCE)")
			if _, err := migratePG17(ctx); err != nil {
				t.Fatal(err)
			}
			db := openPG17(t, "fartex")
			fresh := catalogPG17(t, db)
			item := seedPG17(t, db)
			before, ok, err := db.Custody(ctx, item.ID)
			if err != nil || !ok || len(before) != 2 || !evidence.Verify(item.SHA256, item.CaseID, before) {
				t.Fatal("invalid source custody chain")
			}
			counts := countsPG17(t, db)
			execPG17(t, db, tc.change)
			if tc.name == "altered" {
				modified := catalogPG17(t, db)
				for _, name := range []string{"functions", "triggers", "policies", "relations"} {
					if modified[name] == fresh[name] {
						t.Fatalf("fixture did not change %s", name)
					}
				}
			}
			db.Close()

			f := dataFixture(t)
			engine := &pg17Engine{fakeEngine: f.engine, matchTarget: tc.name == "matching"}
			f.app.runner = engine
			file := filepath.Join(t.TempDir(), "copy.fxbak")
			if f.run("backup", "--out", file) != 0 || engine.dumps != 1 {
				t.Fatal("real ledger backup failed")
			}
			// Start with an unrelated, empty ledger. A refused backup must not
			// leave any source data behind.
			execPG17(t, admin, "DROP DATABASE fartex")
			execPG17(t, admin, "CREATE DATABASE fartex")
			if _, err := migratePG17(ctx); err != nil {
				t.Fatal(err)
			}
			const databaseID = "SELECT oid::text FROM pg_database WHERE datname='fartex'"
			targetID := valuePG17(t, admin, databaseID)
			target := openPG17(t, "fartex")
			emptyCounts := countsPG17(t, target)
			target.Close()
			if err := os.Remove(filepath.Join(f.home, secretsDirName, backupMACKeyFile)); err != nil {
				t.Fatal("could not prepare legacy backup")
			}
			f.app.stdinTTY = func() bool { return true }
			f.app.in = strings.NewReader("restore unauthenticated backup\n")
			code := f.run("restore", file, "--yes", "--allow-unauthenticated")
			if engine.restores == 0 || !strings.Contains(f.out.String(), "restore unauthenticated backup") {
				t.Fatal("did not reach real unauthenticated restore")
			}
			got := openPG17(t, "fartex")
			if valuePG17(t, got, "SELECT (to_regclass('public.extra_fixture') IS NULL)::text") != "true" {
				t.Fatal("unexpected table restored")
			}
			validArchive := tc.name == "altered" || tc.name == "matching" || tc.name == "missing"
			if code != 0 {
				if validArchive {
					t.Fatalf("%s archive should restore successfully (pg_restore calls=%d, migrated=%t)", tc.name, engine.restores, engine.history != "")
				}
				if tc.name == "orphan" || tc.name == "broken_chain" {
					if !strings.Contains(f.out.String(), "ledger row load") || engine.history == "" ||
						!reflect.DeepEqual(countsPG17(t, got), emptyCounts) || !reflect.DeepEqual(catalogPG17(t, got), fresh) {
						t.Fatal("invalid reference or audit chain did not roll back the entire load")
					}
					return
				}
				reason := "schema version"
				if tc.name == "extra" {
					reason = "outside the Fartex backup format"
				}
				if !strings.Contains(f.out.String(), reason) {
					t.Fatalf("expected refusal for %s", reason)
				}
				if valuePG17(t, admin, databaseID) != targetID || !reflect.DeepEqual(countsPG17(t, got), emptyCounts) {
					t.Fatal("target replaced or rows loaded despite refusal")
				}
				return
			}
			if !validArchive {
				t.Fatalf("restore accepted the invalid %s archive", tc.name)
			}
			for name, actual := range catalogPG17(t, got) {
				if actual != fresh[name] {
					t.Errorf("restored %s differ from fresh migrations", name)
				}
			}
			if valuePG17(t, got, historyPG17) != engine.history {
				t.Error("restored migration rows differ from the fresh ledger-init history")
			}
			generation := "18"
			if tc.name == "missing" {
				generation = "1"
			}
			if valuePG17(t, got, `SELECT EXISTS(SELECT FROM containment_stop_state
				WHERE active AND generation=`+generation+` AND incarnation=credential_broker_incarnation())::text`) != "true" {
				t.Error("restore did not fence the global containment generation")
			}
			if valuePG17(t, got, `SELECT (EXISTS(SELECT FROM containment_control
				WHERE NOT armed AND generation=10 AND restored_through_generation=9 AND incarnation=credential_broker_incarnation())
				AND NOT EXISTS(SELECT FROM containment_admission_profiles WHERE incarnation=credential_broker_incarnation()))::text`) != "true" {
				t.Error("restore retained tenant authority or qualification")
			}
			if valuePG17(t, got, `SELECT EXISTS(SELECT FROM containment_observers
				WHERE tenant_id='fixture' AND observer_id='fixture-observer' AND incarnation=''
				AND verification_key=sha256('observer'::bytea))::text`) != "true" {
				t.Error("restore must preserve the observer record and invalidate imported trust")
			}
			if valuePG17(t, got, `SELECT EXISTS(SELECT FROM containment_endpoints
				WHERE tenant_id='fixture' AND target_id='fixture-asset' AND incarnation=''
				AND verification_key=sha256('synthetic endpoint'::bytea))::text`) != "true" {
				t.Error("restore must retain endpoint history without restoring enrolment trust")
			}
			if valuePG17(t, got, `SELECT count(*)::text FROM containment_audit h
				JOIN case_events e ON e.case_id=h.case_id AND e.payload->>'request_id'=h.request_id::text
				WHERE h.event='cancelled_after_restore' AND h.operation_id='fixture-operation'
				AND e.type='containment.updated'`) != "1" {
				t.Error("restore must append exactly one cancellation and a scoped invalidation")
			}
			counts["containment_audit"]++
			counts["case_events"] += 3
			counts["audit_log"] += 3
			counts["reach_restore_cancellations"] += 2
			checkRestoredDispatchPG17(t, got)
			for table, n := range countsPG17(t, got) {
				if counts[table] != n {
					t.Errorf("restored %s has %d rows, want %d", table, n, counts[table])
				}
			}
			if valuePG17(t, got, `SELECT string_agg(q.reason, ',' ORDER BY q.reason)
				FROM reach_requests q JOIN reach_restore_cancellations c ON c.request_id=q.id
				LEFT JOIN reach_decisions d ON d.request_id=q.id LEFT JOIN jobs j ON j.id=d.job_id
				WHERE NOT reach_request_current(q.id) AND (d.id IS NULL OR (d.kind='approved' AND j.status='failed'))`) != "approved,pending" {
				t.Error("pending and approved requests were not both cancelled")
			}
			if valuePG17(t, got, "SELECT nextval('case_ref_seq')::text") != "43" {
				t.Error("case reference sequence did not resume from the restored reference")
			}
			for _, table := range []string{"audit_log", "case_events", "custody_events", "finding_occurrences", "brokered_checkpoints", "containment_audit"} {
				sql := "SELECT (nextval(pg_get_serial_sequence('" + table + "', 'id')) = coalesce(max(id), 0) + 1)::text FROM " + table
				if valuePG17(t, got, sql) != "true" {
					t.Errorf("sequence did not resume after the last %s ID", table)
				}
			}
			checkRestoredClearancePG17(t, got)
			if valuePG17(t, got, "SELECT containment_audit_valid()::text") != "true" {
				t.Error("restored cancellations and new events broke the audit chain")
			}
			after, valid, err := got.Custody(ctx, item.ID)
			if err != nil || !valid || !evidence.Verify(item.SHA256, item.CaseID, after) || !reflect.DeepEqual(before, after) {
				t.Error("restored custody chain changed or failed verification")
			}
		})
	}
}
