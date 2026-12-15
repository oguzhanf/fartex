package ledger

import (
	"context"
	"encoding/hex"
	"errors"
)

// Each operation is a single committed statement on the pool. Never return a
// dispatchable result from an application transaction that could roll back.
func (db *DB) AgentLease(ctx context.Context, runID string, generation int64) (AgentRunLease, AgentScope, error) {
	var out struct {
		Lease AgentRunLease
		Scope AgentScope
	}
	if err := db.QueryRow(ctx, "SELECT agent_lease($1,$2)", runID, generation).Scan(&out); err != nil {
		return AgentRunLease{}, AgentScope{}, err
	}
	return out.Lease, out.Scope, nil
}

func (db *DB) ReserveAgentTurn(ctx context.Context, in AgentTurnAdmission) (AgentTurnPermit, error) {
	// Hex makes the exact digest length unambiguous to the SQL admission gate.
	request := struct {
		AgentTurnAdmission
		Digest string
	}{in, hex.EncodeToString(in.Digest[:])}
	var permit AgentTurnPermit
	if err := db.QueryRow(ctx, "SELECT agent_reserve_turn($1)", request).Scan(&permit); err != nil {
		return AgentTurnPermit{}, err
	}
	return permit, nil
}

func (db *DB) ConsumeAgentTurn(ctx context.Context, permitID string, digest [32]byte) error {
	_, err := db.Exec(ctx, "SELECT agent_consume_turn($1,$2)", permitID, digest[:])
	return err
}

// SettleAgentTurn reports an overrun only after the ledger has committed the
// actual charge, audit and tree pause. Raising inside SQL would lose all three.
func (db *DB) SettleAgentTurn(ctx context.Context, permitID string, receipt AgentTurnReceipt) error {
	var anomaly bool
	if err := db.QueryRow(ctx, "SELECT agent_settle_turn($1,$2)", permitID, receipt).Scan(&anomaly); err != nil {
		return err
	}
	if anomaly {
		return errors.New("agent accounting exceeded reservation, tree paused")
	}
	return nil
}
