package ledger

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type AgentRosterRow struct {
	ID, CaseID, RootID, ParentID, PredecessorID string
	Role, Objective, Status, Why, Found         string
	Provider, Model, Qualification, Revision    string
	CreatedAt, Deadline                         time.Time
	TokensIn, TokensOut, Attempts               int64
	Handoff                                     *AgentHandoff
	Citations                                   []Citation
}

type AgentRedirect struct {
	PlaybookStep, ExpectedRevision string
	Sources, Entities, Tools       []string
}

var ErrAgentRevision = errors.New("stale agent revision")

type rosterActorKey struct{}

// WithAgentRosterActor binds the authenticated operator for AgentRosterPage.
func WithAgentRosterActor(ctx context.Context, actorID string) context.Context {
	return context.WithValue(ctx, rosterActorKey{}, actorID)
}

func (db *DB) AgentRosterPage(ctx context.Context, caseID string, after *PageKey, limit int) ([]AgentRosterRow, bool, error) {
	actorID, _ := ctx.Value(rosterActorKey{}).(string)
	if !ValidID(actorID) || !ValidID(caseID) {
		return nil, false, errors.New("case and roster actor required")
	}
	var at, id any
	if after != nil {
		at, id = after.At, after.ID
	}
	limit = clampPage(limit)
	rows, err := db.Query(ctx, "SELECT agent_roster_page($1,$2,NULL,$3,$4,$5)", caseID, actorID, at, id, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	page := make([]AgentRosterRow, 0, limit)
	for rows.Next() {
		var row AgentRosterRow
		if err := rows.Scan(&row); err != nil {
			return nil, false, err
		}
		page = append(page, row)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return page[:min(len(page), limit)], len(page) > limit, nil
}

func (db *DB) AgentRosterPageForActor(ctx context.Context, caseID, actorID string, after *PageKey, limit int) ([]AgentRosterRow, bool, error) {
	return db.AgentRosterPage(WithAgentRosterActor(ctx, actorID), caseID, after, limit)
}

func (db *DB) AgentRosterRun(ctx context.Context, runID, actorID string) (AgentRosterRow, error) {
	var row AgentRosterRow
	err := db.QueryRow(ctx, "SELECT agent_roster_page(NULL,$1,$2,NULL,NULL,1)", actorID, runID).Scan(&row)
	return row, err
}

func (db *DB) AgentRosterStreamAccess(ctx context.Context, caseID, actorID string) (bool, error) {
	var ok bool
	err := db.QueryRow(ctx, "SELECT agent_roster_access($1,$2)", caseID, actorID).Scan(&ok)
	return ok, err
}

func (db *DB) StopAgentBranch(ctx context.Context, caseID, runID, actorID string) error {
	_, err := db.Exec(ctx, "SELECT agent_roster_stop($1,$2,$3)", caseID, runID, actorID)
	return err
}

func (db *DB) RedirectAgentRun(ctx context.Context, caseID, runID, actorID string, in AgentRedirect) (AgentRun, error) {
	var run AgentRun
	err := db.QueryRow(ctx, "SELECT agent_roster_redirect($1,$2,$3,$4)", caseID, runID, actorID, in).Scan(&run)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "FX409" {
		return AgentRun{}, ErrAgentRevision
	}
	return run, err
}
