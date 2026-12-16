package ledger_test

import (
	"crypto/sha256"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

type m5World struct {
	admin, db                  *ledger.DB
	lead, epoch, actor, caseID string
}

func m5Fixture(t *testing.T) m5World {
	t.Helper()
	return m5WithExercise(t, nil)
}

func m5WithExercise(t *testing.T, exercise *string) m5World {
	t.Helper()
	admin := ledgertest.Open(t)
	config := admin.Pool.Config().Copy()
	config.ConnConfig.RuntimeParams["role"] = "fartex_gateway"
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	f := m5World{admin, &ledger.DB{Pool: pool}, ledger.NewID(), ledger.NewID(), ledger.NewID(), ledger.NewID()}
	mustExec(t, admin, `INSERT INTO operators(id,name,investigator) VALUES ($1,'operator',true)`, f.actor)
	mustExec(t, admin, `INSERT INTO cases(id,ref,title,created_by) VALUES ($1,'C-0001','Fixture',$2)`, f.caseID, f.actor)
	if exercise != nil {
		mustExec(t, admin, `INSERT INTO agent_exercises(id,max_spend) VALUES ($1,100)`, exercise)
	}
	mustExec(t, admin, `SELECT agent_fixture_epoch($1,$2,$3,$4,$5)`, f.epoch, f.caseID, f.actor, exercise, f.lead)
	if count(t, f.db, `SELECT count(*) WHERE current_user='fartex_gateway'`) != 1 {
		t.Fatal("fixture gateway did not assume the private role")
	}
	return f
}

func (f m5World) child(t *testing.T) string {
	t.Helper()
	id := ledger.NewID()
	mustExec(t, f.admin, `SELECT agent_fixture_spawn($1,1,$2,'analysis')`, f.lead, id)
	return id
}

func (f m5World) turn(t *testing.T, id string) ledger.AgentTurnAdmission {
	t.Helper()
	lease, scope, err := f.db.AgentLease(t.Context(), id, 1)
	if err != nil {
		t.Fatal(err)
	}
	turn := ledger.NewID()
	return ledger.AgentTurnAdmission{
		Lease: lease, Scope: scope, RouteID: "fixture", TurnID: turn, Attempt: 1,
		Digest: sha256.Sum256([]byte(turn)), InputTokens: 80, OutputTokens: 20,
		SpendMicros: 100, Deadline: lease.Deadline.Add(-time.Second),
	}
}

func (f m5World) reserve(t *testing.T, in ledger.AgentTurnAdmission) string {
	t.Helper()
	p, err := f.db.ReserveAgentTurn(t.Context(), in)
	if err != nil || p.ID == "" {
		t.Fatalf("reservation = %+v, %v", p, err)
	}
	return p.ID
}

func TestM5BudgetConcurrentAdmission(t *testing.T) {
	t.Run("shared exercise", func(t *testing.T) {
		ctx := t.Context()
		exercise := ledger.NewID()
		f := m5WithExercise(t, &exercise)
		otherCase, otherLead := ledger.NewID(), ledger.NewID()
		mustExec(t, f.admin, `INSERT INTO cases(id,ref,title,created_by) VALUES ($1,'C-0002','Other',$2)`, otherCase, f.actor)
		mustExec(t, f.admin, `SELECT agent_fixture_epoch($1,$2,$3,$4,$5)`, ledger.NewID(), otherCase, f.actor, exercise, otherLead)
		start := make(chan struct{})
		done := make(chan error, 2)
		for _, lead := range []string{f.lead, otherLead} {
			in := f.turn(t, lead)
			go func() {
				<-start
				_, err := f.db.ReserveAgentTurn(ctx, in)
				done <- err
			}()
		}
		close(start)
		a, b := <-done, <-done
		if (a == nil) == (b == nil) || count(t, f.admin, `SELECT count(*) FROM agent_permits`) != 1 {
			t.Fatalf("exercise did not admit exactly one case: %v and %v", a, b)
		}
	})
	for label, limit := range map[string]string{
		"root":     "UPDATE agent_workers SET max_input=80 WHERE id=root_id",
		"case":     "UPDATE agent_epochs SET max_output=20",
		"attempts": "UPDATE agent_epochs SET max_attempts=1",
		"spend":    "UPDATE agent_epochs SET max_spend=100",
	} {
		t.Run(label, func(t *testing.T) {
			f := m5Fixture(t)
			ctx := t.Context()
			child := f.child(t)
			mustExec(t, f.admin, limit)
			start := make(chan struct{})
			done := make(chan string, 8)
			for i := range 8 {
				in := f.turn(t, []string{child, f.lead}[i%2])
				go func() {
					<-start
					p, err := f.db.ReserveAgentTurn(ctx, in)
					if err != nil {
						t.Logf("reservation refused for %s: %v", in.Lease.Role, err)
						done <- ""
						return
					}
					done <- p.ID
				}()
			}
			close(start)
			var winners []string
			for range 8 {
				if id := <-done; id != "" {
					winners = append(winners, id)
				}
			}
			if len(winners) != 1 || count(t, f.admin, `SELECT count(*) FROM agent_permits`) != 1 {
				t.Fatalf("expected exactly one committed reservation, got %v", winners)
			}
		})
	}
	f := m5Fixture(t)
	ctx := t.Context()
	in := f.turn(t, f.lead)
	id := f.reserve(t, in)
	if f.db.ConsumeAgentTurn(ctx, id, [32]byte{1}) == nil {
		t.Fatal("accepted a different request digest")
	}
	if err := f.db.ConsumeAgentTurn(ctx, id, in.Digest); err != nil {
		t.Fatal(err)
	}
	if f.db.ConsumeAgentTurn(ctx, id, in.Digest) == nil {
		t.Fatal("dispatched twice")
	}
	done := make(chan error, 2)
	for _, actual := range []int64{25, 35} {
		go func() {
			done <- f.db.SettleAgentTurn(ctx, id, ledger.AgentTurnReceipt{
				Disposition: "settled", InputTokens: actual, OutputTokens: 5, SpendMicros: actual + 5,
			})
		}()
	}
	a, b := <-done, <-done
	if (a == nil) == (b == nil) || count(t, f.admin, `SELECT count(*) FROM agent_permits
		WHERE state='settled' AND input_tokens IN (25,35) AND output_tokens=5 AND spend_micros=input_tokens+5`) != 1 {
		t.Fatalf("expected one settlement, got %v and %v", a, b)
	}
}

func TestM5BudgetScopeAndClock(t *testing.T) {
	t.Run("membership lost before dispatch", func(t *testing.T) {
		f := m5Fixture(t)
		in := f.turn(t, f.lead)
		id := f.reserve(t, in)
		mustExec(t, f.admin, `UPDATE operators SET disabled_at=clock_timestamp() WHERE id=$1`, f.actor)
		if f.db.ConsumeAgentTurn(t.Context(), id, in.Digest) == nil {
			t.Fatal("dispatched after actor was disabled")
		}
	})
	t.Run("cumulative children", func(t *testing.T) {
		f := m5Fixture(t)
		first := f.child(t)
		second := ledger.NewID()
		mustExec(t, f.admin, `UPDATE agent_workers SET active=false WHERE id=$1`, first)
		mustExec(t, f.admin, `SELECT agent_fixture_spawn($1,1,$2,'second')`, f.lead, second)
		mustExec(t, f.admin, `UPDATE agent_workers SET active=false WHERE id=$1`, second)
		if _, err := f.admin.Exec(t.Context(), `SELECT agent_fixture_spawn($1,1,$2,'third')`, f.lead, ledger.NewID()); err == nil {
			t.Fatal("inactive children refunded cumulative fan-out")
		}
	})
	f := m5Fixture(t)
	ctx := t.Context()
	child := f.child(t)
	if _, err := f.admin.Exec(ctx, `SELECT agent_fixture_spawn($1,1,$2,'second')`, f.lead, ledger.NewID()); err == nil {
		t.Fatal("exceeded case active-run limit")
	}
	for name, change := range map[string]func(*ledger.AgentTurnAdmission){
		"tenant":   func(in *ledger.AgentTurnAdmission) { in.Scope.TenantID = ledger.NewID() },
		"case":     func(in *ledger.AgentTurnAdmission) { in.Scope.CaseID = ledger.NewID() },
		"actor":    func(in *ledger.AgentTurnAdmission) { in.Lease.ActorID = ledger.NewID() },
		"scope":    func(in *ledger.AgentTurnAdmission) { in.Scope.Sources = append(in.Scope.Sources, "extra") },
		"entities": func(in *ledger.AgentTurnAdmission) { in.Scope.Entities = append(in.Scope.Entities, ledger.NewID()) },
		"window":   func(in *ledger.AgentTurnAdmission) { in.Scope.Start = in.Scope.Start.Add(-time.Second) },
		"revision": func(in *ledger.AgentTurnAdmission) { in.Scope.AuthorityRevision++ },
		"tools":    func(in *ledger.AgentTurnAdmission) { in.Scope.Tools = append(in.Scope.Tools, "extra") },
		"lease":    func(in *ledger.AgentTurnAdmission) { in.Lease.Generation++ },
		"clock":    func(in *ledger.AgentTurnAdmission) { in.Deadline = in.Lease.Deadline.Add(time.Hour) },
		"live":     func(in *ledger.AgentTurnAdmission) { in.RouteID = "live" },
	} {
		in := f.turn(t, child)
		change(&in)
		if _, err := f.db.ReserveAgentTurn(ctx, in); err == nil {
			t.Fatalf("admitted invalid %s", name)
		}
	}
	in := f.turn(t, child)
	id := f.reserve(t, in)
	mustExec(t, f.admin, `UPDATE agent_workers SET generation=generation+1 WHERE id=$1`, child)
	if f.db.ConsumeAgentTurn(ctx, id, in.Digest) == nil {
		t.Fatal("old worker consumed after restart")
	}
	lease, _, err := f.db.AgentLease(ctx, child, 2)
	if err != nil || !lease.Deadline.Equal(in.Lease.Deadline) {
		t.Fatalf("restart changed deadline: %+v, %v", lease, err)
	}
	if _, err := f.admin.Exec(ctx, `UPDATE agent_epochs SET deadline=deadline+interval '1 hour'`); err == nil {
		t.Fatal("extended epoch")
	}
	lead := f.turn(t, f.lead)
	mustExec(t, f.admin, `UPDATE agent_authorities SET revoked=true`)
	if _, err := f.db.ReserveAgentTurn(ctx, lead); err == nil {
		t.Fatal("admitted revoked grant")
	}
	g := m5Fixture(t)
	mustExec(t, g.admin, `UPDATE agent_epochs SET deadline=clock_timestamp()-interval '1 second'`)
	if _, _, err := g.db.AgentLease(ctx, g.lead, 1); err == nil {
		t.Fatal("leased expired epoch")
	}
}

func TestM5BudgetLostReceipt(t *testing.T) {
	for _, missing := range []string{"unknown", "consumed past deadline"} {
		t.Run(missing, func(t *testing.T) {
			ctx := t.Context()
			f := m5Fixture(t)
			child := f.turn(t, f.child(t))
			lead := f.turn(t, f.lead)
			childID := f.reserve(t, child)
			leadID := f.reserve(t, lead)
			if err := f.db.ConsumeAgentTurn(ctx, childID, child.Digest); err != nil {
				t.Fatal(err)
			}
			if missing == "unknown" {
				if err := f.db.SettleAgentTurn(ctx, childID, ledger.AgentTurnReceipt{Disposition: "unknown"}); err != nil {
					t.Fatal(err)
				}
			} else {
				mustExec(t, f.admin, `UPDATE agent_permits SET deadline=clock_timestamp()-interval '1 second' WHERE id=$1`, childID)
			}
			if f.db.ConsumeAgentTurn(ctx, leadID, lead.Digest) == nil {
				t.Fatal("dispatched a previously reserved turn with unresolved child usage")
			}
			if count(t, f.admin, `SELECT count(*) FROM agent_permits WHERE id=$1 AND state IN ('unknown','consumed')
				AND input_tokens=80 AND output_tokens=20 AND spend_micros=100`, childID) != 1 {
				t.Fatal("unresolved child did not retain its full charge")
			}
			if err := f.db.SettleAgentTurn(ctx, childID, ledger.AgentTurnReceipt{
				Disposition: "settled", InputTokens: 30, OutputTokens: 10, SpendMicros: 40,
			}); err != nil {
				t.Fatal(err)
			}
			if err := f.db.ConsumeAgentTurn(ctx, leadID, lead.Digest); err != nil {
				t.Fatalf("valid lead permit remained blocked after reconciliation: %v", err)
			}
		})
	}
	t.Run("unused permits", func(t *testing.T) {
		ctx := t.Context()
		f := m5Fixture(t)
		mustExec(t, f.admin, `UPDATE agent_epochs SET max_spend=100`)
		in := f.turn(t, f.lead)
		id := f.reserve(t, in)
		if err := f.db.SettleAgentTurn(ctx, id, ledger.AgentTurnReceipt{Disposition: "cancelled"}); err != nil {
			t.Fatal(err)
		}
		if f.db.ConsumeAgentTurn(ctx, id, in.Digest) == nil {
			t.Fatal("cancelled permit dispatched")
		}
		in = f.turn(t, f.lead)
		id = f.reserve(t, in)
		mustExec(t, f.admin, `UPDATE agent_permits SET deadline=clock_timestamp()-interval '1 second' WHERE id=$1`, id)
		if f.db.ConsumeAgentTurn(ctx, id, in.Digest) == nil {
			t.Fatal("expired permit dispatched")
		}
		f.reserve(t, f.turn(t, f.lead))
	})
	t.Run("excess pauses tree", func(t *testing.T) {
		f := m5Fixture(t)
		ctx := t.Context()
		lead := f.turn(t, f.lead)
		in := f.turn(t, f.child(t))
		id := f.reserve(t, in)
		if err := f.db.ConsumeAgentTurn(ctx, id, in.Digest); err != nil {
			t.Fatal(err)
		}
		err := f.db.SettleAgentTurn(ctx, id, ledger.AgentTurnReceipt{
			Disposition: "settled", InputTokens: 81, OutputTokens: 20, SpendMicros: 101,
		})
		if err == nil || count(t, f.admin, `SELECT count(*) FROM agent_permits WHERE id=$1 AND state='anomaly' AND input_tokens=81`, id) != 1 {
			t.Fatalf("missing accounting anomaly: %v", err)
		}
		if _, err := f.db.ReserveAgentTurn(ctx, lead); err == nil {
			t.Fatal("lead continued after child overrun")
		}
	})
	f := m5Fixture(t)
	ctx := t.Context()
	in := f.turn(t, f.lead)
	id := f.reserve(t, in)
	mustExec(t, f.admin, `ALTER TABLE agent_turn_audit ADD CONSTRAINT audit_failure CHECK(false) NOT VALID`)
	if f.db.ConsumeAgentTurn(ctx, id, in.Digest) == nil {
		t.Fatal("dispatched without audit")
	}
	mustExec(t, f.admin, `ALTER TABLE agent_turn_audit DROP CONSTRAINT audit_failure`)
	if err := f.db.ConsumeAgentTurn(ctx, id, in.Digest); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SettleAgentTurn(ctx, id, ledger.AgentTurnReceipt{Disposition: "unknown"}); err != nil {
		t.Fatal(err)
	}
	if count(t, f.admin, `SELECT count(*) FROM agent_permits WHERE id=$1 AND state='unknown'
		AND input_tokens=80 AND output_tokens=20 AND spend_micros=100`, id) != 1 {
		t.Fatal("lost receipt refunded usage")
	}
	if _, err := f.db.ReserveAgentTurn(ctx, f.turn(t, f.lead)); err == nil {
		t.Fatal("unaccounted usage did not block admission")
	}
	if err := f.db.SettleAgentTurn(ctx, id, ledger.AgentTurnReceipt{
		Disposition: "settled", InputTokens: 30, OutputTokens: 10, SpendMicros: 40,
	}); err != nil {
		t.Fatal(err)
	}
	if count(t, f.admin, `SELECT count(*) FROM agent_permits WHERE id=$1 AND state='settled' AND spend_micros=40`, id) != 1 {
		t.Fatal("known receipt failed to reconcile")
	}
	f.reserve(t, f.turn(t, f.lead))
}

func TestM5BudgetUpgrade(t *testing.T) {
	ctx := t.Context()
	db := ledgertest.OpenUnmigrated(t)
	if n, err := ledger.MigrateTo(ctx, db.Pool, 27); err != nil || n != 27 {
		t.Fatalf("pre-upgrade schema = %d, %v", n, err)
	}
	actor, caseID, run, note := ledger.NewID(), ledger.NewID(), ledger.NewID(), ledger.NewID()
	mustExec(t, db, `INSERT INTO operators(id,name,investigator) VALUES ($1,'operator',true)`, actor)
	mustExec(t, db, `INSERT INTO cases(id,ref,title,created_by) VALUES ($1,'C-0001','History',$2)`, caseID, actor)
	mustExec(t, db, `INSERT INTO agent_runs(id,case_id,requested_by,status,started_at,finished_at,model_family,model_id)
		VALUES ($1,$2,'operator','done',now(),now(),'anthropic','claude-x')`, run, caseID)
	mustExec(t, db, `INSERT INTO agent_notes(id,case_id,run_id,seq,call_id,text,certainty,citations)
		VALUES ($1,$2,$3,1,'c','Historical note','observed','[{"kind":"finding","id":"44444444-4444-4444-8444-444444444444"}]')`, note, caseID, run)
	active := ledger.NewID()
	mustExec(t, db, `INSERT INTO agent_runs(id,case_id,requested_by,status,started_at)
		VALUES ($1,$2,'operator','running',now())`, active, caseID)
	if n, err := ledger.Migrate(ctx, db.Pool); err != nil || n < 1 {
		t.Fatalf("upgrade = %d, %v", n, err)
	}
	for table, id := range map[string]string{"agent_runs": run, "agent_notes": note} {
		family, model := modelOf(t, db, table, id)
		if family == nil || *family != "anthropic" || model == nil || *model != "claude-x" {
			t.Errorf("lost %s attribution", table)
		}
	}
	if count(t, db, `SELECT count(*) FROM agent_workers`) != 0 {
		t.Fatal("legacy runs inherited new authority")
	}
	if count(t, db, `SELECT count(*) FROM agent_runs WHERE id=$1 AND status='running'`, active) != 1 {
		t.Fatal("migration interrupted legacy work before switch")
	}
	mustExec(t, db, `SELECT agent_fixture_epoch($1,$2,$3,NULL,$4)`, ledger.NewID(), caseID, actor, ledger.NewID())
	if count(t, db, `SELECT count(*) FROM agent_runs WHERE id=$1 AND status='stopped' AND stop_reason='interrupted'`, active) != 1 ||
		count(t, db, `SELECT count(*) FROM audit_log WHERE action='agent.fixture_stop' AND object_id=$1`, active) != 1 {
		t.Fatal("fixture switch did not stop and audit legacy work")
	}
	checkM5GatewayGrants(t, db)
	for _, role := range []string{"fartex_gateway", ledger.RoleAgents, ledger.RoleScopedWorker} {
		if count(t, db, `SELECT count(*) FROM pg_roles WHERE rolname=$1 AND (
			has_column_privilege(oid,'evidence','source','SELECT') OR has_column_privilege(oid,'endpoints','raw','SELECT')
			OR has_any_column_privilege(oid,'brokered_sessions','SELECT') OR has_any_column_privilege(oid,'reach_targets','INSERT,UPDATE')
			OR has_table_privilege(oid,'reach_targets','DELETE,TRUNCATE')
			OR has_function_privilege(oid,'credential_broker_open_authority(uuid,uuid,text,integer,text)','EXECUTE'))`, role) != 0 {
			t.Errorf("%s has raw, broker or target access", role)
		}
	}
}

func checkM5GatewayGrants(t *testing.T, db *ledger.DB) {
	t.Helper()
	if count(t, db, `SELECT count(*) FROM pg_roles r WHERE rolname='fartex_gateway'
		AND NOT (rolcanlogin OR rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls)
		AND NOT EXISTS (SELECT FROM pg_auth_members m WHERE m.member=r.oid)`) != 1 {
		t.Fatal("missing or privileged fixture role")
	}
	if count(t, db, `SELECT count(*) FROM pg_class c
		WHERE c.relnamespace=current_schema()::regnamespace AND c.relkind='r'
		AND c.relname LIKE 'agent\_%' AND (
			has_any_column_privilege('fartex_gateway',c.oid,'SELECT,INSERT,UPDATE,REFERENCES')
			OR has_table_privilege('fartex_gateway',c.oid,'DELETE,TRUNCATE,TRIGGER'))`) != 0 {
		t.Fatal("gateway has direct agent table access")
	}
	want := map[string]bool{
		"agent_roster_fanout()":                 false,
		"agent_roster_event()":                  false,
		"agent_roster_revision(uuid)":           false,
		"agent_roster_base_spawn(jsonb, jsonb)": false,
		"agent_roster_access(uuid, uuid)":       false,
		"agent_roster_page(uuid, uuid, uuid, timestamp with time zone, uuid, integer)": false,
		"agent_roster_stop(uuid, uuid, uuid)":                                          false,
		"agent_roster_redirect(uuid, uuid, uuid, jsonb)":                               false,
		"agent_lease(uuid, bigint)":                                                    true,
		"agent_reserve_turn(jsonb)":                                                    true,
		"agent_consume_turn(uuid, bytea)":                                              true,
		"agent_settle_turn(uuid, jsonb)":                                               true,
		"agent_fixture_epoch(uuid, uuid, uuid, uuid, uuid)":                            false,
		"agent_fixture_spawn(uuid, bigint, uuid, text)":                                false,
		"agent_guard_limits()":                                                         false,
		"agent_lock_tree(uuid)":                                                        false,
		"agent_utc(timestamp with time zone)":                                          false,
		"agent_legacy_fence()":                                                         false,
		"agent_tree_binding(uuid, bigint)":                                             false,
		"agent_tree_pin(jsonb, text)":                                                  false,
		"agent_tree_spawn(jsonb, jsonb)":                                               false,
		"agent_tree_claim(jsonb, uuid)":                                                false,
		"agent_tree_save(jsonb, jsonb)":                                                false,
		"agent_tree_steps(jsonb)":                                                      false,
		"agent_tree_stop(uuid, uuid, uuid)":                                            false,
		"agent_route_bounds(jsonb, bigint)":                                            true,
		"agent_route_pause(jsonb, jsonb)":                                              true,
		"agent_route_fallback(jsonb, text)":                                            true,
		"agent_fallback_active(jsonb)":                                                 true,
		"agent_route_handoff(uuid, uuid, uuid)":                                        false,
		"agent_reserve_budget(jsonb)":                                                  false,
		"agent_settle_budget(uuid, jsonb)":                                             false,
	}
	service := map[string]string{
		"agent_roster_access(uuid, uuid)":                                              ledger.RoleAPI,
		"agent_roster_page(uuid, uuid, uuid, timestamp with time zone, uuid, integer)": ledger.RoleAPI,
		"agent_roster_stop(uuid, uuid, uuid)":                                          ledger.RoleAPI,
		"agent_roster_redirect(uuid, uuid, uuid, jsonb)":                               ledger.RoleAPI,
		"agent_tree_pin(jsonb, text)":                                                  ledger.RoleScopedWorker,
		"agent_tree_spawn(jsonb, jsonb)":                                               ledger.RoleScopedWorker,
		"agent_tree_claim(jsonb, uuid)":                                                ledger.RoleScopedWorker,
		"agent_tree_save(jsonb, jsonb)":                                                ledger.RoleScopedWorker,
		"agent_tree_steps(jsonb)":                                                      ledger.RoleScopedWorker,
		"agent_tree_stop(uuid, uuid, uuid)":                                            ledger.RoleAPI,
		"agent_route_pause(jsonb, jsonb)":                                              ledger.RoleScopedWorker,
		"agent_route_handoff(uuid, uuid, uuid)":                                        ledger.RoleAPI,
	}
	rows, err := db.Query(t.Context(), `SELECT p.proname || '(' || pg_catalog.oidvectortypes(p.proargtypes) || ')',
		p.prosecdef, coalesce(p.proconfig=ARRAY[format('search_path=pg_catalog, %I, pg_temp',current_schema())],false),
		has_function_privilege('fartex_gateway',p.oid,'EXECUTE'),
		coalesce((SELECT string_agg(r.rolname,',' ORDER BY r.rolname) FROM pg_roles r
			WHERE r.rolname LIKE 'fartex\_%' AND r.rolname<>'fartex_gateway'
			AND has_function_privilege(r.oid,p.oid,'EXECUTE')),''),
		EXISTS (SELECT FROM aclexplode(coalesce(p.proacl,acldefault('f',p.proowner))) acl
			WHERE acl.grantee=0 AND acl.privilege_type='EXECUTE')
		FROM pg_proc p WHERE p.pronamespace=current_schema()::regnamespace
		AND p.proname LIKE 'agent\_%' AND p.proname NOT LIKE 'agent\_model\_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, other string
		var definer, pinned, gateway, public bool
		if err := rows.Scan(&name, &definer, &pinned, &gateway, &other, &public); err != nil {
			t.Fatal(err)
		}
		if allowed, known := want[name]; !known || gateway != allowed || other != service[name] || public || !pinned || definer != (name != "agent_utc(timestamp with time zone)") {
			t.Errorf("%s definer=%t pinned=%t gateway=%t other roles=%s public=%t", name, definer, pinned, gateway, other, public)
		}
		delete(want, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(want) > 0 {
		t.Errorf("missing functions %v", want)
	}
}
