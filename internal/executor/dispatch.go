package executor

import (
	"context"
	"reflect"
	"time"

	c "github.com/oguzhanf/fartex/internal/containment"
)

// The signed grant is independently verified with the current tenant key
// before handing out an invitation, opening a broker handle and using it.
func (w *Worker) current(ctx context.Context, i c.Intent, final bool, state c.ObservedState) bool {
	if ctx.Err() != nil || i.Execution.WorkerID != w.WorkerID {
		return false
	}
	f, err := w.Ledger.ContainmentDispatchFacts(ctx, i.Execution)
	// The registered snapshot must include this exact observation. Match the
	// provisional policy freshness window using post-inspection DB UTC.
	return err == nil && reflect.DeepEqual(state, f.Current) &&
		!state.ObservedAt.After(f.Now) && f.Now.Sub(state.ObservedAt) < 5*time.Minute &&
		ctx.Err() == nil && !f.Started && final == !f.AdmittedAt.IsZero() &&
		c.ValidateDispatchFacts(i.Execution, f) == nil && reflect.DeepEqual(f.Intent, i)
}

func (w *Worker) deliver(ctx context.Context, i c.Intent, state c.ObservedState) error {
	if !w.current(ctx, i, true, state) {
		return ErrDispatch
	}
	called, err := w.dispatch(ctx, i, state)
	if !called {
		return ErrDispatch
	}
	// Even after a lost response, receipt failure or uncertain Close, try
	// the read-only path. Never retry a provider call on those signals.
	_, observationErr := w.Reconcile(ctx, i.Execution)
	if err != nil {
		return ErrDispatch
	}
	return observationErr
}

func (w *Worker) dispatch(ctx context.Context, i c.Intent, state c.ObservedState) (called bool, result error) {
	h, err := w.Broker.OpenContainment(ctx, i.Execution)
	if missing(h) {
		return false, ErrDispatch
	}
	defer func() {
		if h.Close() != nil {
			result = ErrDispatch
		}
	}()
	if err != nil || !w.current(ctx, i, true, state) {
		return false, ErrDispatch
	}
	receipt, err := h.Dispatch(ctx, i)
	if err != nil {
		return true, ErrDispatch
	}
	// The broker has already committed the receipt. Independently correlate
	// against the historical admission even if stop has since won.
	final, ok, err := w.Ledger.LoadContainmentIntent(ctx, i.Execution)
	if err != nil || !ok || final.AdmittedAt.IsZero() || final.Execution != i.Execution ||
		final.OperationID != i.OperationID || final.AdmissionEpoch != i.AdmissionEpoch ||
		final.TargetDigest != i.TargetDigest || final.EffectDigest != i.EffectDigest ||
		final.SourceDeadline != i.SourceDeadline || !reflect.DeepEqual(final.Grant, i.Grant) ||
		final.WriterID != receipt.Binding.WriterID || c.ValidateDispatchReceipt(final, receipt) != nil {
		return true, ErrDispatch
	}
	return true, nil
}
