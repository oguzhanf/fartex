package ledger

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// AnalysisPolicy applies to future custody. Historical evidence requires a
// separate, itemized approval by the case owner.
type AnalysisPolicy struct {
	Sources []string `json:"sources"`
	Readers []string `json:"readers"`
}

type AnalysisBackfill struct {
	Approved int `json:"approved"`
}

var ErrAnalysisPolicy = errors.New("invalid analysis policy or approval")

func policyError(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "42501":
			return ErrNotFound
		case "22023", "22P02":
			return ErrAnalysisPolicy
		}
	}
	return err
}

func (db *DB) GetAnalysisPolicy(ctx context.Context, caseID, actorID string) (AnalysisPolicy, error) {
	var result AnalysisPolicy
	err := db.QueryRow(ctx, "SELECT analysis_policy_get($1,$2)", caseID, actorID).Scan(&result)
	return result, policyError(err)
}

func (db *DB) SetAnalysisPolicy(ctx context.Context, caseID, actorID string, policy AnalysisPolicy) (AnalysisPolicy, error) {
	var result AnalysisPolicy
	err := db.QueryRow(ctx, "SELECT analysis_policy_set($1,$2,$3,$4::text[]::uuid[])",
		caseID, actorID, policy.Sources, policy.Readers).Scan(&result)
	return result, policyError(err)
}

func (db *DB) BackfillAnalysis(ctx context.Context, caseID, actorID string, ids []string) (AnalysisBackfill, error) {
	var result AnalysisBackfill
	err := db.QueryRow(ctx, "SELECT analysis_policy_backfill($1,$2,$3::text[]::uuid[])", caseID, actorID, ids).Scan(&result)
	return result, policyError(err)
}
