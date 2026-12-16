package ledger_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/oguzhanf/fartex/internal/ledger"
)

func TestDeniedRequestsBeforeRowLocks(t *testing.T) {
	f, roles, lead, _ := treeFixture(t)
	ctx := t.Context()
	for _, tc := range []struct {
		name, lock, id, query string
		db                    *ledger.DB
		args                  []any
	}{
		{"reach", "SELECT FROM cases WHERE id=$1 FOR UPDATE", f.caseID,
			"SELECT reach_current(jsonb_build_object('case_id',$1::uuid),$2,NULL,$3,'fixture',1)",
			roles.Agents, []any{f.caseID, f.actor, ledger.NewID()}},
		{"stop", "SELECT FROM agent_epochs WHERE id=$1 FOR UPDATE", f.epoch,
			"SELECT agent_roster_stop($1,$2,$3)", roles.API, []any{f.caseID, lead.RunID, ledger.NewID()}},
		{"redirect", "SELECT FROM agent_epochs WHERE id=$1 FOR UPDATE", f.epoch,
			"SELECT agent_roster_redirect($1,$2,$3,'{}')", roles.API, []any{f.caseID, lead.RunID, ledger.NewID()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Hold the protected row first. An unauthorized call must never
			// contend for it, even when the row is already busy.
			holder, err := f.admin.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if tag, err := holder.Exec(ctx, tc.lock, tc.id); err != nil || tag.RowsAffected() != 1 {
				t.Fatal(tag, err)
			}
			tx, err := tc.db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout='250ms'"); err != nil {
				t.Fatal(err)
			}
			_, err = tx.Exec(ctx, tc.query, tc.args...)
			var pg *pgconn.PgError
			if !errors.As(err, &pg) || pg.Code != "42501" {
				t.Fatalf("want immediate denial, got %v", err)
			}
		})
	}
}

func TestRosterCumulativeStarts(t *testing.T) {
	for _, scenario := range []string{"replace-second", "replace-first", "fork-lead"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			f, roles, lead, first := treeFixture(t)
			second := first
			second.Role, second.Slot, second.PlaybookStep = "bulk_extraction", "chronology", "chronology"
			redirect := func(id, step string) (ledger.AgentRun, error) {
				row, err := roles.API.AgentRosterRun(ctx, id, f.actor)
				if err != nil {
					t.Fatal(err)
				}
				return roles.API.RedirectAgentRun(ctx, f.caseID, id, f.actor,
					ledger.AgentRedirect{PlaybookStep: step, ExpectedRevision: row.Revision})
			}
			child, _, err := roles.Scoped.SpawnAgentRun(ctx, lead, first)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "replace-first" {
				child, err = redirect(child.ID, "identity")
				if err != nil {
					t.Fatal(err)
				}
			}
			finish := func(id, step, code, gap string) {
				lease, _, err := roles.Scoped.ClaimAgentChild(ctx, lead, id)
				if err != nil {
					t.Fatal(err)
				}
				if err := roles.Scoped.SaveAgentStep(ctx, lease, ledger.AgentStepResult{
					RunID: id, Step: step, Code: code, Gaps: []string{gap}}); err != nil {
					t.Fatal(err)
				}
			}
			finish(child.ID, "identity", "identity_uncertain", "source_gap")
			other, _, err := roles.Scoped.SpawnAgentRun(ctx, lead, second)
			switch scenario {
			case "replace-first":
				if err == nil {
					t.Fatal("third child start after replacement")
				}
			case "replace-second":
				if err != nil {
					t.Fatal(err)
				}
				if _, err := redirect(other.ID, "chronology"); err == nil {
					t.Fatal("third child start by replacement")
				}
			case "fork-lead":
				if err != nil {
					t.Fatal(err)
				}
				finish(other.ID, "chronology", "clock_uncertain", "clock_uncertain")
				next, err := redirect(lead.RunID, "triage")
				if err != nil {
					t.Fatal(err)
				}
				fork := f.turn(t, next.ID).Lease
				if _, _, err := roles.Scoped.SpawnAgentRun(ctx, fork, first); err == nil {
					t.Fatal("lead fork reset epoch capacity")
				}
				if err := roles.Scoped.SaveAgentStep(ctx, fork, ledger.AgentStepResult{
					RunID: next.ID, Step: "review", Code: "review_blocked", Children: []string{child.ID, other.ID},
					Gaps: []string{"source_gap", "clock_uncertain"}}); err == nil {
					t.Fatal("fork inherited another root's reviews")
				}
			}
		})
	}
}
