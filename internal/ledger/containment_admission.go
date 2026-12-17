package ledger

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"reflect"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	data "github.com/oguzhanf/fartex/deploy/containment"
	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/reach"
)

var containmentWorker = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)

// The executor has no direct access to the decision tables. These facts are
// scoped by the complete live lease and locked for this transaction only.
type containmentAdmission struct {
	containmentTx
	exec   c.Execution
	grant  c.Grant
	rules  c.PolicyRules
	denied bool
}

func containmentFailure(err error) error {
	var sqlErr *pgconn.PgError
	if errors.As(err, &sqlErr) {
		switch sqlErr.Code {
		case "55P03":
			return ErrContainmentBusy
		case "40001", "40P01":
			return ErrContainmentConflict
		}
	}
	return reach.ErrContainmentDenied
}

// Retiring the queued decision on any failed facts check is provisional,
// awaiting owner. Policy refusal alone releases the lease for another claim.
func (a *containmentAdmission) refuse(drift bool) error {
	a.denied = true
	_, err := a.Exec(a.ctx, "SELECT containment_deny($1,$2)", a.exec, drift)
	return err
}

// Never trust the public key, preview, revisions or grant from an invitation.
// The key is pinned in the current tenant control. The digest comes from the
// immutable decision and the authorizations are independently projected.
func (a *containmentAdmission) load() error {
	var digest []byte
	i, g, e := &a.policy, &a.grant, a.exec
	err := a.QueryRow(a.ctx, `SELECT binding,verification_key,policy,digest FROM containment_facts($1)`, e).
		Scan(g, &a.public, i, &digest)
	if err != nil {
		return err
	}
	if len(digest) != sha256.Size || g.JobID != e.JobID || g.OperationID != e.OperationID ||
		g.StopGeneration != e.StopGeneration || g.Incarnation != e.Incarnation ||
		c.VerifyGrant(ed25519.PublicKey(a.public), *g) != nil {
		return reach.ErrContainmentDenied
	}
	i.ExpectedDigest = [32]byte(digest)
	i.Phase, i.Preview, i.StopGeneration = "dispatch", g.Preview, g.StopGeneration
	i.ApproverID = g.Approver.OperatorID
	i.RequesterRevision, i.ApproverRevision, i.OwnerRevision = g.RequesterDelegationRevision, g.ApproverDelegationRevision, g.OwnerDelegationRevision
	if i.Approver.Actor != g.Approver || e.OperationID != containmentOperationID(i.ExpectedDigest) {
		return reach.ErrContainmentDenied
	}
	if err = a.clock(); err != nil {
		return err
	}
	return a.validate(*i)
}

func (a *containmentAdmission) validate(in c.PolicyInput) error {
	if in.Inventory.ValidUntil.Before(a.grant.ExpiresAt) {
		return reach.ErrContainmentDenied
	}
	return reach.ValidateContainmentFacts(a.ctx, &reach.GoPolicy{Revision: a.rules.Revision}, in, a.rules)
}

func validExecution(e c.Execution) bool {
	return ValidID(e.JobID) && containmentWorker.MatchString(e.WorkerID) && e.LeaseGeneration > 0 &&
		e.Incarnation != "" && e.StopGeneration > 0 && len(e.OperationID) == 2*sha256.Size
}

// Load the signed decision and registry before each use of the lease.
// SQL checks stop, locks tenant, operators, case and target in order, then
// fences final admission at commit. The caller never receives a precommit permit.
func (db *DB) withContainmentLease(ctx context.Context, exec c.Execution, use func(*containmentAdmission) error) error {
	if db == nil || db.Pool == nil || ctx == nil || ctx.Err() != nil || !validExecution(exec) {
		return reach.ErrContainmentDenied
	}
	rules, err := reach.ParseContainmentRules(data.Policy())
	if err != nil {
		return reach.ErrContainmentDenied
	}
	a := &containmentAdmission{exec: exec, rules: rules}
	err = db.inTx(ctx, func(tx pgx.Tx) error {
		a.Tx, a.ctx = tx, ctx
		if err := a.load(); err != nil {
			if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, reach.ErrContainmentDenied) {
				return a.refuse(true)
			}
			return err
		}
		return use(a)
	})
	if err != nil || a.denied {
		return containmentFailure(err)
	}
	return nil
}

// ClaimContainment returns only an opaque lease. End the claim transaction
// before loading facts. Operator disable takes operator locks before jobs.
func (db *DB) ClaimContainment(ctx context.Context, workerID string) (c.Execution, bool, error) {
	if db == nil || db.Pool == nil || ctx == nil || ctx.Err() != nil || !containmentWorker.MatchString(workerID) {
		return c.Execution{}, false, reach.ErrContainmentDenied
	}
	var lease *c.Execution
	if err := db.QueryRow(ctx, "SELECT containment_claim($1)", workerID).Scan(&lease); err != nil {
		return c.Execution{}, false, containmentFailure(err)
	}
	if lease == nil {
		return c.Execution{}, false, nil
	}
	if !validExecution(*lease) || lease.WorkerID != workerID {
		return c.Execution{}, false, reach.ErrContainmentDenied
	}
	return *lease, true, nil
}

func (db *DB) LoadContainmentGrant(ctx context.Context, exec c.Execution) (c.Grant, error) {
	var g c.Grant
	err := db.withContainmentLease(ctx, exec, func(a *containmentAdmission) error {
		g = a.grant
		return nil
	})
	if err != nil {
		return c.Grant{}, err
	}
	return g, nil
}

// AdmitContainment returns a one-use invitation for a deferred endpoint.
// Directory admission is final and its result cannot be redeemed again.
func (db *DB) AdmitContainment(ctx context.Context, exec c.Execution, state c.ObservedState) (c.Intent, error) {
	return db.admitContainment(ctx, exec, state, reach.EvaluateContainment)
}

func (db *DB) admitContainment(ctx context.Context, exec c.Execution, state c.ObservedState, eval containmentEvaluator) (c.Intent, error) {
	return db.containmentIntent(ctx, exec, nil, state, eval)
}

func (db *DB) RedeemContainment(ctx context.Context, intent c.Intent, state c.ObservedState) (c.Intent, error) {
	return db.redeemContainment(ctx, intent, state, reach.EvaluateContainment)
}

func (db *DB) redeemContainment(ctx context.Context, intent c.Intent, state c.ObservedState, eval containmentEvaluator) (c.Intent, error) {
	return db.containmentIntent(ctx, intent.Execution, &intent, state, eval)
}

func containmentIntentDigests(preview c.Preview, digest [32]byte) ([32]byte, [32]byte) {
	// Bind the target to the instance, independently of its display ID.
	// The signed preview digest commits the complete effect and preconditions.
	o := preview.Input.Observed
	target := mustJSON(struct {
		Target   c.TargetRef
		Identity c.Identity
	}{o.Target, o.Identity})
	return sha256.Sum256(append([]byte("containment/target/v1\x00"), target...)),
		sha256.Sum256(append([]byte("containment/effect/v1\x00"), digest[:]...))
}

func (db *DB) containmentIntent(ctx context.Context, exec c.Execution, invite *c.Intent, state c.ObservedState, eval containmentEvaluator) (c.Intent, error) {
	var out c.Intent
	err := db.withContainmentLease(ctx, exec, func(a *containmentAdmission) error {
		out = c.Intent{Execution: exec, Grant: a.grant, OperationID: exec.OperationID}
		out.TargetDigest, out.EffectDigest = containmentIntentDigests(a.grant.Preview, a.policy.ExpectedDigest)
		if invite != nil {
			out.AdmissionEpoch, out.SourceDeadline = invite.AdmissionEpoch, invite.SourceDeadline
			// SQL checks expiry against the recorded deadline. A caller's
			// expired timestamp alone must not release a live invitation.
			if a.grant.Preview.Definition.TargetKind == c.Directory || invite.AdmissionEpoch <= 0 ||
				invite.SourceDeadline.IsZero() || invite.SourceDeadline.After(a.grant.ExpiresAt) ||
				!reflect.DeepEqual(*invite, out) {
				// A malformed invitation cannot consume a valid lease.
				return reach.ErrContainmentDenied
			}
		}
		// Only the recorded observation supplies evidence and freshness.
		// The caller must return that exact independently recorded snapshot.
		in := a.policy
		if !reflect.DeepEqual(state, in.Current) {
			return a.refuse(true)
		}
		p := &reach.GoPolicy{Revision: a.rules.Revision}
		if eval == nil || eval(ctx, p, in, a.rules) != nil {
			return a.refuse(false)
		}
		// The inner transaction lets a late policy refusal roll back all
		// provisional effects while retaining its audit in the outer one.
		err := pgx.BeginFunc(ctx, a.Tx, func(tx pgx.Tx) error {
			err := tx.QueryRow(ctx, `SELECT epoch,deadline FROM containment_admit($1,$2,$3,$4,$5)`,
				exec, state, invite, out.TargetDigest, out.EffectDigest).Scan(&out.AdmissionEpoch, &out.SourceDeadline)
			if errors.Is(err, pgx.ErrNoRows) {
				a.denied = true // SQL already recorded the refusal.
				return nil
			}
			if err != nil {
				return err
			}
			out.SourceDeadline = out.SourceDeadline.UTC()
			if err = a.clock(); err != nil {
				return err
			}
			in.Now = a.policy.Now
			d := a.grant.Preview.Definition
			limit := d.MaxCompletion
			if invite == nil && d.TargetKind != c.Directory {
				limit = d.MaxAdmission
				if out.SourceDeadline.After(a.grant.ExpiresAt) {
					return reach.ErrContainmentDenied
				}
			}
			if out.AdmissionEpoch <= 0 || !in.Now.Before(out.SourceDeadline) || out.SourceDeadline.After(in.Now.Add(limit)) ||
				a.validate(a.policy) != nil || eval(ctx, p, in, a.rules) != nil {
				return reach.ErrContainmentDenied
			}
			return nil
		})
		if errors.Is(err, reach.ErrContainmentDenied) {
			return a.refuse(a.validate(a.policy) != nil)
		}
		return err
	})
	if err != nil {
		return c.Intent{}, err
	}
	return out, nil
}

// SetContainmentStop is the API's only admission control entry point. The
// database verifies the session and designated humans in the transition.
func (db *DB) SetContainmentStop(ctx context.Context, actor c.Actor, in c.StopDecision) (c.StopState, error) {
	if db == nil || db.Pool == nil || ctx == nil || ctx.Err() != nil || !ValidID(actor.OperatorID) ||
		actor.RunID != "" || actor.WorkerID != "" || actor.LeaseGeneration != 0 || actor.ReauthenticatedAt.IsZero() ||
		actor.ReauthenticatedAt.Location() != time.UTC || actor.ReauthenticatedAt.Nanosecond()%1000 != 0 ||
		in.ExpectedGeneration <= 0 || (in.Phase != c.Stop && in.Phase != c.ProposeRearm && in.Phase != c.Rearm) ||
		(in.Phase == c.Rearm && !ValidID(in.ProposalID)) || (in.Phase != c.Rearm && in.ProposalID != "") {
		return c.StopState{}, reach.ErrContainmentDenied
	}
	token, _ := ctx.Value(containmentSessionKey{}).([]byte)
	if len(token) != sha256.Size {
		return c.StopState{}, reach.ErrContainmentDenied
	}
	state := c.StopState{Phase: in.Phase}
	err := db.QueryRow(ctx, `SELECT active,generation,proposal_id FROM containment_stop($1,$2,$3,$4,$5,$6)`,
		actor.OperatorID, token, actor.ReauthenticatedAt, in.ExpectedGeneration, string(in.Phase), in.ProposalID).
		Scan(&state.Active, &state.Generation, &state.ProposalID)
	if err != nil {
		return c.StopState{}, containmentFailure(err)
	}
	return state, nil
}
