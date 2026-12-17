package ledger

import (
	"context"
	"crypto/sha256"
	"time"

	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/reach"
)

// A failed secondary probe, unknown check or missing control cannot prove
// no effect. Require an explicit independent negative and complete coverage.
func containmentCompletion(i c.Intent, o c.Observation, v c.Verdict) string {
	if v.Contained || v.VerifiedRecovery {
		return "done"
	}
	if v.Effect != c.CheckFail || v.Freshness != c.CheckPass || v.Provenance != c.CheckPass {
		return ""
	}
	controls, effects, err := c.RequiredObservationChecks(i)
	if err != nil || len(o.Controls) != len(controls) || len(o.Effects) != len(effects) {
		return ""
	}
	for _, check := range o.Controls {
		if check.Result != c.CheckPass {
			return ""
		}
	}
	negative := false
	for _, check := range o.Effects {
		if check.Result == c.CheckUnknown {
			return ""
		}
		if check.EffectID == "independent_effect" && check.Result == c.CheckFail {
			negative = true
		}
	}
	if negative {
		return "failed"
	}
	return ""
}

// StageContainmentReleaseProof is for the independent original-evidence
// feed only. No runtime login can use it. PostgreSQL cannot check Ed25519
// itself, so bind the verified report, assessment and outcome in protected
// custody. This grants no authority to dispatch or to modify a reservation.
func (db *DB) StageContainmentReleaseProof(ctx context.Context, o c.Observation) error {
	if db == nil || db.Pool == nil || ctx == nil || ctx.Err() != nil || len(o.OperationID) != 64 ||
		c.ValidateObservationSize(o) != nil {
		return reach.ErrContainmentDenied
	}
	var f observationFacts
	var at time.Time
	if err := db.QueryRow(ctx, "SELECT containment_observation_snapshot($1,$2), clock_timestamp()",
		o.OperationID, o.ObserverGeneration).Scan(&f, &at); err != nil {
		return containmentFailure(err)
	}
	i, err := f.intent(o.OperationID)
	if err != nil {
		return reach.ErrContainmentDenied
	}
	// Source ordering against all previous reports and original custody
	// digests are checked under the admission lock at final ingestion.
	v, err := f.evaluate(i, o, at)
	if err != nil {
		return reach.ErrContainmentDenied
	}
	terminal := containmentCompletion(i, o, v)
	if terminal == "" {
		return nil
	}
	h := verdictDigest(v)
	if _, err = db.Exec(ctx, `INSERT INTO containment_release_proofs(operation_id,generation,report_digest,verdict_digest,terminal)
		VALUES($1,$2,sha256(convert_to($3::jsonb::text,'UTF8')),$4,$5) ON CONFLICT DO NOTHING`,
		o.OperationID, o.ObserverGeneration, o, h[:], terminal); err != nil {
		return containmentFailure(err)
	}
	return nil
}

// ResolveContainmentAdmission proposes a decision when proposalID is empty.
// The second designated human must submit that exact proposal. This never
// establishes effect, grants recovery or rearms a stopped deployment.
func (db *DB) ResolveContainmentAdmission(ctx context.Context, actor c.Actor, operationID string, generation int64, proposalID string) (string, error) {
	if db == nil || db.Pool == nil || ctx == nil || ctx.Err() != nil || !ValidID(actor.OperatorID) ||
		actor.RunID != "" || actor.WorkerID != "" || actor.LeaseGeneration != 0 || actor.ReauthenticatedAt.IsZero() ||
		actor.ReauthenticatedAt.Location() != time.UTC || actor.ReauthenticatedAt.Nanosecond()%1000 != 0 ||
		len(operationID) != 64 || generation <= 0 || (proposalID != "" && !ValidID(proposalID)) {
		return "", reach.ErrContainmentDenied
	}
	token, _ := ctx.Value(containmentSessionKey{}).([]byte)
	if len(token) != sha256.Size {
		return "", reach.ErrContainmentDenied
	}
	var result string
	err := db.QueryRow(ctx, `SELECT containment_release_unresolved($1,$2,$3,$4,$5,nullif($6,'')::uuid)`,
		actor.OperatorID, token, actor.ReauthenticatedAt, operationID, generation, proposalID).Scan(&result)
	if err != nil {
		return "", containmentFailure(err)
	}
	return result, nil
}
