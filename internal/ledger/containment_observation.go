package ledger

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/reach"
)

// ErrNoContainmentObservation is returned only after session and case authorization.
var ErrNoContainmentObservation = errors.New("no containment observation")

// ErrContainmentBusy allows a retry of the same signed observation.
var ErrContainmentBusy = errors.New("containment busy")

// The final admission supplies the dispatch boundary. Observer trust is
// provisioned independently and never taken from the signed payload.
type observationFacts struct {
	Execution                  c.Execution
	Grant                      c.Grant
	GrantKey, ObserverKey      ed25519.PublicKey
	WriterID, ObserverID       string
	ObserverGeneration         string
	TargetDigest, EffectDigest [32]byte
	AdmissionEpoch             int64
	SourceDeadline, AdmittedAt time.Time
	DispatchedAt               time.Time
	PriorUpper                 int64
	Reconciliation             bool
}

func (f observationFacts) intent(op string) (c.Intent, error) {
	if len(f.ObserverKey) != ed25519.PublicKeySize || bytes.Equal(f.GrantKey, f.ObserverKey) {
		return c.Intent{}, reach.ErrContainmentDenied
	}
	return f.admission(op)
}

func (f observationFacts) admission(op string) (c.Intent, error) {
	g, e := f.Grant, f.Execution
	digest, err := g.Preview.Digest()
	if err != nil || !validExecution(e) || g.JobID != e.JobID || op != e.OperationID ||
		op != g.OperationID || op != containmentOperationID(digest) ||
		e.Incarnation != g.Incarnation || e.StopGeneration != g.StopGeneration ||
		c.VerifyGrant(f.GrantKey, g) != nil || f.AdmissionEpoch != int64(e.LeaseGeneration) ||
		f.AdmittedAt.Before(g.Preview.Input.CreatedAt) || !f.AdmittedAt.Before(g.ExpiresAt) ||
		!f.SourceDeadline.Equal(f.AdmittedAt.Add(g.Preview.Definition.MaxCompletion)) {
		return c.Intent{}, reach.ErrContainmentDenied
	}
	target, effect := containmentIntentDigests(g.Preview, digest)
	if target != f.TargetDigest || effect != f.EffectDigest {
		return c.Intent{}, reach.ErrContainmentDenied
	}
	return c.Intent{Execution: e, Grant: g, OperationID: op, TargetDigest: target, EffectDigest: effect,
		AdmissionEpoch: f.AdmissionEpoch, AdmittedAt: f.AdmittedAt.UTC(), SourceDeadline: f.SourceDeadline.UTC(),
		ObserverKey: f.ObserverKey, ObserverID: f.ObserverID, ObserverGeneration: f.ObserverGeneration,
		WriterID: f.WriterID}, nil
}

func verdictDigest(v c.Verdict) [32]byte {
	return sha256.Sum256(append([]byte("containment/verdict/v1\x00"), mustJSON(v)...))
}

// Collection time does not order source effects. Only an interval strictly
// beyond every previous upper bound can resolve a conflicting observation.
func (f observationFacts) evaluate(i c.Intent, o c.Observation, at time.Time) (c.Verdict, error) {
	// An approval and even a final admission can predate delivery. Never
	// count evidence covering the interval before the broker consumed it.
	if f.DispatchedAt.Before(i.AdmittedAt) || !f.DispatchedAt.Before(i.SourceDeadline) ||
		!o.SourceTime.Add(-o.ClockUncertainty).After(f.DispatchedAt) {
		return c.Verdict{}, reach.ErrContainmentDenied
	}
	v, err := c.EvaluateEffect(i, o, at.UTC())
	v.Reconciliation = f.Reconciliation
	if err != nil || o.SourceTime.Add(-o.ClockUncertainty).UnixMicro() > f.PriorUpper {
		return v, err
	}
	v.State, v.Contained, v.VerifiedRecovery = "unknown", false, false
	v.Effect, v.Coverage, v.ResidualAccess = c.CheckUnknown, c.CheckUnknown, c.CheckUnknown
	v.Issuer, v.RelyingServices, v.Services = c.CheckUnknown, c.CheckUnknown, nil
	v.Gaps = append(v.Gaps, "clock_overlap")
	return v, nil
}

// A complete, independently proven outcome releases both reservations in
// the same transaction. Raw candidates and uncertain reports cannot do so.
func (db *DB) RecordContainmentObservation(ctx context.Context, o c.Observation) (c.Verdict, error) {
	if db == nil || db.Pool == nil || ctx == nil || ctx.Err() != nil || len(o.OperationID) != 64 ||
		c.ValidateObservationSize(o) != nil {
		return c.Verdict{}, reach.ErrContainmentDenied
	}
	var v c.Verdict
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var facts observationFacts
		if err := tx.QueryRow(ctx, "SELECT containment_observation_facts($1)", o.OperationID).Scan(&facts); err != nil {
			return err
		}
		i, err := facts.intent(o.OperationID)
		if err != nil {
			return err
		}
		var at time.Time
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&at); err != nil {
			return err
		}
		v, err = facts.evaluate(i, o, at)
		if err != nil {
			return err
		}
		h := verdictDigest(v)
		var replay *struct {
			At             time.Time
			Digest         string
			PriorUpper     int64
			Reconciliation bool
		}
		err = tx.QueryRow(ctx, "SELECT containment_attest($1,$2)", o, struct {
			At     time.Time
			Digest string
		}{at.UTC(), hex.EncodeToString(h[:])}).Scan(&replay)
		if err != nil {
			return err
		}
		if replay != nil {
			// A retry reproduces the original assessment. It can complete
			// a candidate submitted separately only while that exact report
			// is still current, fresh and independently proven.
			facts.PriorUpper, facts.Reconciliation = replay.PriorUpper, replay.Reconciliation
			v, err = facts.evaluate(i, o, replay.At)
			if err != nil {
				return err
			}
			h = verdictDigest(v)
			if replay.Digest != hex.EncodeToString(h[:]) {
				return reach.ErrContainmentDenied
			}
		}
		if terminal := containmentCompletion(i, o, v); terminal != "" {
			_, err = tx.Exec(ctx, "SELECT containment_release_verified($1,$2,$3)", o.OperationID, h[:], terminal)
		}
		return err
	})
	if err != nil {
		return c.Verdict{}, containmentFailure(err)
	}
	return v, nil
}

// Both individual reads and list pages verify the same signed snapshot.
// The caller must also compare the typed report to the original JSONB so
// extra fields or case aliases cannot change custody references.
type observationSnapshot struct {
	Facts struct {
		observationFacts
		Superseded bool
	}
	Raw    json.RawMessage
	At     *time.Time
	Digest string
}

type verifiedObservation struct {
	snapshot *observationSnapshot
	intent   c.Intent
	report   c.Observation
}

func (s *observationSnapshot) verify(caseID, operationID string) (*verifiedObservation, error) {
	if s == nil || s.At == nil {
		return nil, ErrNoContainmentObservation
	}
	i, err := s.Facts.intent(operationID)
	var o c.Observation
	if err != nil || json.Unmarshal(s.Raw, &o) != nil || o.CaseID != caseID {
		return nil, reach.ErrContainmentDenied
	}
	historical, err := s.Facts.evaluate(i, o, *s.At)
	if err != nil {
		return nil, err
	}
	h := verdictDigest(historical)
	if hex.EncodeToString(h[:]) != s.Digest {
		return nil, reach.ErrContainmentDenied
	}
	return &verifiedObservation{s, i, o}, nil
}

func (o *verifiedObservation) current(stamp time.Time) (c.Verdict, error) {
	v, err := o.snapshot.Facts.evaluate(o.intent, o.report, stamp)
	if err == nil && o.snapshot.Facts.Superseded {
		// A recovery may already have reversed the control. Keep the
		// signed proof in history and disclose no child details.
		v = c.Verdict{State: "unknown", Effect: c.CheckUnknown, Coverage: c.CheckUnknown,
			ResidualAccess: c.CheckUnknown, Gaps: []string{"current_effect_unconfirmed"}}
	}
	return v, err
}

// ContainmentVerdict checks the latest report only. Reproduce the original
// commitment before evaluating freshness again with the database clock.
func (db *DB) ContainmentVerdict(ctx context.Context, caseID, operationID, actorID string) (c.Verdict, error) {
	if db == nil || db.Pool == nil || ctx == nil || ctx.Err() != nil ||
		!ValidID(actorID) || !ValidID(caseID) || len(operationID) != 64 {
		return c.Verdict{}, reach.ErrContainmentDenied
	}
	token, _ := ctx.Value(containmentSessionKey{}).([]byte)
	if len(token) != sha256.Size {
		return c.Verdict{}, reach.ErrContainmentDenied
	}
	var v c.Verdict
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var snapshot observationSnapshot
		var digest []byte
		var stamp time.Time
		err := tx.QueryRow(ctx, "SELECT * FROM containment_observation_view($1,$2,$3,$4)",
			caseID, operationID, actorID, token).Scan(&snapshot.Facts, &snapshot.Raw, &snapshot.At, &digest)
		if err != nil {
			return err
		}
		snapshot.Digest = hex.EncodeToString(digest)
		o, err := snapshot.verify(caseID, operationID)
		if err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp() WHERE $1::jsonb=$2::jsonb", snapshot.Raw, o.report).Scan(&stamp); err != nil {
			return err
		}
		v, err = o.current(stamp)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrNoContainmentObservation) {
			return c.Verdict{}, ErrNoContainmentObservation
		}
		return c.Verdict{}, containmentFailure(err)
	}
	return v, nil
}
