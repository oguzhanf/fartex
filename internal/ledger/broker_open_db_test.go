package ledger_test

import (
	"errors"
	"testing"

	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
	"github.com/oguzhanf/fartex/internal/reach"
)

func TestM2BrokerLedgerOpenAuthority(t *testing.T) {
	ctx := t.Context()
	roles := ledgertest.OpenRoles(t)
	f := brokeredFixtureWithRoles(t, roles)
	request := f.request(t, f.scope)
	f.approve(t, request)
	attempt, err := f.executor.ClaimBrokered(ctx, "fixture-worker")
	if err != nil || attempt == nil {
		t.Fatalf("claim collection: %v", err)
	}
	incarnation, err := f.executor.StoreIncarnation(ctx)
	if err != nil || incarnation == "" {
		t.Fatalf("get incarnation: %v", err)
	}
	authority := f.executor.ForBrokerIncarnation(incarnation)
	assertDenied := func(t *testing.T, authority *ledger.BrokerOpenAuthority, e reach.Execution) {
		t.Helper()
		scope, deadline, err := authority.VerifyBrokerOpen(ctx, e)
		if !errors.Is(err, reach.ErrDenied) || scope != (reach.Scope{}) || !deadline.IsZero() {
			t.Fatalf("unexpected broker authority: %v", err)
		}
	}
	assertDenied(t, authority, attempt.Execution) // No session intent yet.
	if err := f.executor.BeginBrokeredSession(ctx, attempt.CaseID, attempt.Execution, attempt.Scope.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	got, deadline, err := authority.VerifyBrokerOpen(ctx, attempt.Execution)
	if err != nil || got != attempt.Scope || !deadline.Equal(attempt.Deadline) {
		t.Fatalf("verify exact scope and bounded deadline: %v", err)
	}
	for _, tt := range []struct {
		name   string
		change func(*reach.Execution)
	}{
		{"wrong-worker", func(e *reach.Execution) { e.Worker = "fixture-other-worker" }},
		{"wrong-generation", func(e *reach.Execution) { e.LeaseGeneration++ }},
		{"wrong-job", func(e *reach.Execution) { e.JobID = e.CollectionID }},
		{"wrong-collection", func(e *reach.Execution) { e.CollectionID = e.JobID }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := attempt.Execution
			tt.change(&e)
			assertDenied(t, authority, e)
		})
	}
	t.Run("wrong-incarnation", func(t *testing.T) {
		assertDenied(t, f.executor.ForBrokerIncarnation(incarnation+"-stale"), attempt.Execution)
	})
	t.Run("wrong-approval-key", func(t *testing.T) {
		wrongKey := make([]byte, 32)
		bad := ledger.NewBrokered(f.connectorDB, reach.GoPolicy{Revision: attempt.Scope.PolicyRevision}, wrongKey, evidence.CustodyVerificationKey{})
		assertDenied(t, bad.ForBrokerIncarnation(incarnation), attempt.Execution)
	})
	t.Run("roles", func(t *testing.T) {
		for _, signature := range []string{"credential_broker_incarnation()", "credential_broker_open_authority(uuid,uuid,text,integer,text)"} {
			const query = `SELECT p.prosecdef, p.proconfig, format('search_path=pg_catalog, %I, pg_temp', current_schema()),
				has_function_privilege($2::text, p.oid, 'EXECUTE'),
				EXISTS (SELECT FROM aclexplode(COALESCE(p.proacl, acldefault('f', p.proowner)))
					WHERE privilege_type='EXECUTE' AND grantee NOT IN (p.proowner, $2::regrole::oid))
			FROM pg_proc p WHERE p.oid=to_regprocedure($1) AND p.pronamespace=current_schema()::regnamespace`
			var definer, connector, unexpectedExecutor bool
			var paths []string
			var wantPath string
			err := roles.Owner.QueryRow(ctx, query, signature, ledger.RoleConnectors).
				Scan(&definer, &paths, &wantPath, &connector, &unexpectedExecutor)
			if err != nil || !definer || len(paths) != 1 || paths[0] != wantPath || !connector || unexpectedExecutor {
				t.Errorf("unexpected %s grant or settings: definer=%t settings=%q connector=%t other grantee=%t (%v)",
					signature, definer, paths, connector, unexpectedExecutor, err)
			}
		}
		for _, db := range []*ledger.DB{roles.API, roles.Agents, roles.Collector, roles.Detect, f.custodyDB} {
			var got string
			if err := db.QueryRow(ctx, "SELECT credential_broker_incarnation()").Scan(&got); err == nil {
				t.Error("role can read the broker incarnation")
			}
			if err := db.QueryRow(ctx, "SELECT credential_broker_open_authority($1,$2,$3,$4,$5)",
				attempt.Execution.CollectionID, attempt.Execution.JobID, attempt.Execution.Worker, attempt.Execution.LeaseGeneration, incarnation).Scan(&got); err == nil {
				t.Error("role can read broker authority")
			}
		}
	})
	if err := f.executor.EndBrokeredSession(ctx, attempt.CaseID, attempt.Execution); err != nil {
		t.Fatal(err)
	}
	assertDenied(t, authority, attempt.Execution)

	t.Run("recreated-ledger-incarnation", func(t *testing.T) {
		// Preserve migration rows but recreate their physical relation, as a
		// database archive restore does. Keep the approved grant and lease
		// unchanged so the incarnation check alone distinguishes the reset.
		mustExec(t, roles.Owner, "UPDATE brokered_sessions SET closed_at=NULL WHERE collection_id=$1", attempt.Execution.CollectionID)
		mustExec(t, roles.Owner, "ALTER TABLE schema_migrations RENAME TO test_prior_migrations")
		mustExec(t, roles.Owner, "CREATE TABLE schema_migrations AS TABLE test_prior_migrations")
		current, err := f.executor.StoreIncarnation(ctx)
		if err != nil || current == incarnation {
			t.Fatalf("identify recreated ledger: %v", err)
		}
		assertDenied(t, authority, attempt.Execution)
		if _, _, err := f.executor.ForBrokerIncarnation(current).VerifyBrokerOpen(ctx, attempt.Execution); err != nil {
			t.Fatalf("verify current incarnation independently of the restored credential binding: %v", err)
		}
	})
}
