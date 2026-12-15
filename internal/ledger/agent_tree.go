package ledger

import "context"

// AgentStepResult contains release codes and run-local evidence references.
// No model prose, evidence text or tool arguments are persisted here.
type AgentStepResult struct {
	RunID, Step, Code string
	Gaps, Children    []string
	Citations         []Citation
}

func (db *DB) PinAgentPlaybook(ctx context.Context, lease AgentRunLease, digest string) error {
	_, err := db.Exec(ctx, "SELECT agent_tree_pin($1,$2)", lease, digest)
	return err
}

// SpawnAgentRun returns true only for the transaction that created the slot.
func (db *DB) SpawnAgentRun(ctx context.Context, parent AgentRunLease, in AgentSpawn) (AgentRun, bool, error) {
	var out struct {
		Run     AgentRun
		Created bool
	}
	if err := db.QueryRow(ctx, "SELECT agent_tree_spawn($1,$2)", parent, in).Scan(&out); err != nil {
		return AgentRun{}, false, err
	}
	return out.Run, out.Created, nil
}

// ClaimAgentChild requires the parent lease even when recovering a lost job.
func (db *DB) ClaimAgentChild(ctx context.Context, parent AgentRunLease, childID string) (AgentRunLease, AgentScope, error) {
	var out struct {
		Lease AgentRunLease
		Scope AgentScope
	}
	if err := db.QueryRow(ctx, "SELECT agent_tree_claim($1,$2)", parent, childID).Scan(&out); err != nil {
		return AgentRunLease{}, AgentScope{}, err
	}
	return out.Lease, out.Scope, nil
}

func (db *DB) SaveAgentStep(ctx context.Context, lease AgentRunLease, result AgentStepResult) error {
	if result.Gaps == nil {
		result.Gaps = []string{}
	}
	if result.Children == nil {
		result.Children = []string{}
	}
	if result.Citations == nil {
		result.Citations = []Citation{}
	}
	_, err := db.Exec(ctx, "SELECT agent_tree_save($1,$2)", lease, result)
	return err
}

func (db *DB) AgentTreeSteps(ctx context.Context, lead AgentRunLease) ([]AgentStepResult, error) {
	var out []AgentStepResult
	if err := db.QueryRow(ctx, "SELECT agent_tree_steps($1)", lead).Scan(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func (db *DB) StopAgentTree(ctx context.Context, caseID, rootRunID, actorID string) error {
	_, err := db.Exec(ctx, "SELECT agent_tree_stop($1,$2,$3)", caseID, rootRunID, actorID)
	return err
}
