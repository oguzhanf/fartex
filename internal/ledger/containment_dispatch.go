package ledger

import (
	"context"
	"reflect"

	"github.com/jackc/pgx/v5"

	data "github.com/oguzhanf/fartex/deploy/containment"
	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/reach"
)

// Each service reads the live lease and pinned grant independently. The
// executor and broker also authenticate the signed binding in their own code.
func (db *DB) ContainmentDispatchFacts(ctx context.Context, exec c.Execution) (c.DispatchFacts, error) {
	return db.containmentDispatchFacts(ctx, exec, reach.EvaluateContainment)
}

func (db *DB) containmentDispatchFacts(ctx context.Context, exec c.Execution, eval containmentEvaluator) (c.DispatchFacts, error) {
	var out c.DispatchFacts
	err := db.withDispatch(ctx, exec, eval, false, func(_ pgx.Tx, facts c.DispatchFacts) error {
		out = facts
		return nil
	})
	if err != nil {
		return c.DispatchFacts{}, err
	}
	return out, nil
}

// BeginContainmentDispatch commits the single delivery right before any
// source I/O. Any error, including a lost commit reply, forbids delivery.
func (db *DB) BeginContainmentDispatch(ctx context.Context, intent c.Intent, binding c.DispatchBinding) error {
	return db.beginContainmentDispatch(ctx, intent, binding, reach.EvaluateContainment)
}

func (db *DB) beginContainmentDispatch(ctx context.Context, intent c.Intent, binding c.DispatchBinding, eval containmentEvaluator) error {
	if !binding.ValidFor(intent) {
		return reach.ErrContainmentDenied
	}
	return db.withDispatch(ctx, intent.Execution, eval, true, func(tx pgx.Tx, facts c.DispatchFacts) error {
		if facts.Started || facts.AdmittedAt.IsZero() || !reflect.DeepEqual(intent, facts.Intent) {
			return reach.ErrContainmentDenied
		}
		_, err := tx.Exec(ctx, "SELECT containment_dispatch_begin($1,$2)", intent, binding)
		return err
	})
}

// Only a start takes admission locks. Polls evaluate the same Go policy
// against a statement snapshot and cannot authorize delivery.
func (db *DB) withDispatch(ctx context.Context, exec c.Execution, eval containmentEvaluator, lock bool, use func(pgx.Tx, c.DispatchFacts) error) error {
	if db == nil || db.Pool == nil || ctx == nil || ctx.Err() != nil || !validExecution(exec) || eval == nil {
		return reach.ErrContainmentDenied
	}
	rules, err := reach.ParseContainmentRules(data.Policy())
	if err != nil {
		return reach.ErrContainmentDenied
	}
	err = db.inTx(ctx, func(tx pgx.Tx) error {
		var facts c.DispatchFacts
		var digest []byte
		a := containmentAdmission{exec: exec, rules: rules}
		a.Tx, a.ctx = tx, ctx
		query := "SELECT * FROM containment_dispatch_facts($1)"
		if lock {
			query = "SELECT * FROM containment_locked_dispatch($1)"
		}
		if err := tx.QueryRow(ctx, query, exec).Scan(&facts, &a.policy, &digest); err != nil {
			return err
		}
		a.public, a.grant = facts.GrantKey, facts.Intent.Grant
		if err := a.verify(digest); err != nil {
			return err
		}
		facts.Now = a.policy.Now
		facts.Current = a.policy.Current
		facts.LeaseUntil = facts.LeaseUntil.UTC()
		facts.AdmittedAt = facts.AdmittedAt.UTC()
		facts.Intent.SourceDeadline = facts.Intent.SourceDeadline.UTC()
		if eval(ctx, &reach.GoPolicy{Revision: rules.Revision}, a.policy, rules) != nil || c.ValidateDispatchGrant(exec, facts) != nil {
			return reach.ErrContainmentDenied
		}
		if (facts.Intent.AdmissionEpoch != 0 || !facts.AdmittedAt.IsZero()) && c.ValidateDispatchFacts(exec, facts) != nil {
			return reach.ErrContainmentDenied
		}
		return use(tx, facts)
	})
	if err != nil {
		return containmentFailure(err)
	}
	return nil
}

// LoadContainmentIntent is exclusively a historical read. It is deliberately
// available after stop, lease expiry and restore. An unredeemed invitation
// has no final intent. Missing observer trust cannot establish an effect.
func (db *DB) LoadContainmentIntent(ctx context.Context, exec c.Execution) (c.Intent, bool, error) {
	if db == nil || db.Pool == nil || ctx == nil || ctx.Err() != nil || !validExecution(exec) {
		return c.Intent{}, false, reach.ErrContainmentDenied
	}
	var facts *observationFacts
	if err := db.QueryRow(ctx, "SELECT containment_intent($1)", exec).Scan(&facts); err != nil {
		return c.Intent{}, false, containmentFailure(err)
	}
	if facts == nil {
		return c.Intent{}, false, nil
	}
	i, err := facts.admission(exec.OperationID)
	if err != nil || i.Execution != exec {
		return c.Intent{}, false, reach.ErrContainmentDenied
	}
	return i, true, nil
}

// A late acknowledgement is evidence only. SQL checks its exact match
// against the immutable broker binding and deduplicates identical retries.
// Neither recording nor observing it updates the job or the admission.
func (db *DB) RecordContainmentDispatch(ctx context.Context, exec c.Execution, receipt c.DispatchReceipt) error {
	if db == nil || db.Pool == nil || ctx == nil || ctx.Err() != nil || !validExecution(exec) {
		return reach.ErrContainmentDenied
	}
	// Only a matching receipt returns the historical facts for validation.
	// Roll back both the receipt and audit if the signed grant fails to verify.
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var facts observationFacts
		if err := tx.QueryRow(ctx, "SELECT containment_dispatch_record($1,$2)", exec, receipt).Scan(&facts); err != nil {
			return err
		}
		i, err := facts.admission(exec.OperationID)
		if err != nil || i.Execution != exec || c.ValidateDispatchReceipt(i, receipt) != nil {
			return reach.ErrContainmentDenied
		}
		return nil
	})
	if err != nil {
		return containmentFailure(err)
	}
	return nil
}
