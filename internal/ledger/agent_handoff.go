package ledger

import "context"

// AgentRouteBounds is a sizing hint. ReserveAgentTurn rechecks every limit
// under the accounting lock before any attempt can consume a permit.
func (db *DB) AgentRouteBounds(ctx context.Context, lease AgentRunLease, inputTokens int64) (string, int64, error) {
	var out struct {
		RouteID         string
		RemainingOutput int64
	}
	if err := db.QueryRow(ctx, "SELECT agent_route_bounds($1,$2)", lease, inputTokens).Scan(&out); err != nil {
		return "", 0, err
	}
	return out.RouteID, out.RemainingOutput, nil
}

func (db *DB) PauseAgentRun(ctx context.Context, lease AgentRunLease, handoff AgentHandoff) error {
	if handoff.Evidence == nil {
		handoff.Evidence = []Citation{}
	}
	_, err := db.Exec(ctx, "SELECT agent_route_pause($1,$2)", lease, handoff)
	return err
}

func (db *DB) StartAgentFallback(ctx context.Context, lease AgentRunLease, routeID string) (AgentRun, bool, error) {
	var out struct {
		Run     AgentRun
		Created bool
	}
	if err := db.QueryRow(ctx, "SELECT agent_route_fallback($1,$2)", lease, routeID).Scan(&out); err != nil {
		return AgentRun{}, false, err
	}
	return out.Run, out.Created, nil
}

// AgentFallbackActive only authorizes waiting for the scoped gateway call.
// All commits still require the caller's own current lease.
func (db *DB) AgentFallbackActive(ctx context.Context, predecessor AgentRunLease) (bool, error) {
	var active bool
	if err := db.QueryRow(ctx, "SELECT agent_fallback_active($1)", predecessor).Scan(&active); err != nil {
		return false, err
	}
	return active, nil
}

func (db *DB) AgentRunHandoff(ctx context.Context, caseID, actorID, runID string) (AgentHandoff, error) {
	var out AgentHandoff
	if err := db.QueryRow(ctx, "SELECT agent_route_handoff($1,$2,$3)", caseID, actorID, runID).Scan(&out); err != nil {
		return AgentHandoff{}, err
	}
	return out, nil
}
