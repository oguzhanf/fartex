package executor

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	c "github.com/oguzhanf/fartex/internal/containment"
)

var (
	ErrDispatch       = errors.New("containment dispatch unavailable")
	ErrReconciliation = errors.New("containment reconciliation unavailable")
)

// Ledger deliberately omits observer attestation and broker consumption.
type Ledger interface {
	ClaimContainment(context.Context, string) (c.Execution, bool, error)
	LoadContainmentGrant(context.Context, c.Execution) (c.Grant, error)
	ContainmentDispatchFacts(context.Context, c.Execution) (c.DispatchFacts, error)
	AdmitContainment(context.Context, c.Execution, c.ObservedState) (c.Intent, error)
	LoadContainmentIntent(context.Context, c.Execution) (c.Intent, bool, error)
}

// EndpointGate delivers only an inert invitation. The enrolled endpoint must
// authenticate, check its local state and call the one-use RedeemContainment
// guard. Sending an invitation or echoing it back grants no write authority.
type EndpointGate interface {
	Redeem(context.Context, c.Intent) (c.Intent, error)
}

// Reconciler is the independent observation service boundary. Production
// workers must have only a client, without observer credentials.
type Reconciler interface {
	Reconcile(context.Context, c.Execution) (c.Verdict, error)
}

type Worker struct {
	WorkerID   string
	Ledger     Ledger
	Inspector  Inspector
	Endpoint   EndpointGate
	Broker     broker.ContainmentOpener
	Reconciler Reconciler
}

// A typed nil service inside a non-nil interface is still unavailable.
func missing(v any) bool {
	switch x := reflect.ValueOf(v); x.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Pointer, reflect.Map, reflect.Func, reflect.Slice, reflect.Chan, reflect.Interface:
		return x.IsNil()
	default:
		return false
	}
}

func (w *Worker) ready(ctx context.Context) bool {
	return ctx != nil && ctx.Err() == nil && w != nil && w.WorkerID != "" &&
		!missing(w.Ledger) && !missing(w.Inspector) && !missing(w.Broker) && !missing(w.Reconciler)
}

// RunOne returns true once a lease was claimed, even if the outcome is
// uncertain. Neither a successful run nor an acknowledgement proves effect.
func (w *Worker) RunOne(ctx context.Context) (bool, error) {
	if !w.ready(ctx) {
		return false, ErrDispatch
	}
	e, claimed, err := w.Ledger.ClaimContainment(ctx, w.WorkerID)
	if err != nil {
		return false, ErrDispatch
	}
	if !claimed {
		return false, nil
	}
	if e.WorkerID != w.WorkerID || ctx.Err() != nil {
		return true, ErrDispatch
	}
	g, err := w.Ledger.LoadContainmentGrant(ctx, e)
	if err != nil {
		return true, ErrDispatch
	}
	f, err := w.Ledger.ContainmentDispatchFacts(ctx, e)
	if err != nil || f.Started || f.Intent.AdmissionEpoch != 0 || c.ValidateDispatchGrant(e, f) != nil ||
		!reflect.DeepEqual(g, f.Intent.Grant) || ctx.Err() != nil {
		return true, ErrDispatch
	}
	p := g.Preview
	state, err := w.Inspector.Current(ctx, p.Input.Proposal.Target, p.Definition.Ref)
	if err != nil || ctx.Err() != nil {
		return true, ErrDispatch
	}
	// The ledger sees even drifted observations so it can retire the
	// approval under lock and audit the refusal.
	i, err := w.Ledger.AdmitContainment(ctx, e, state)
	if err != nil || i.Execution != e || !reflect.DeepEqual(i.Grant, g) || !matchesPreview(p, state) {
		return true, ErrDispatch
	}
	if p.Definition.TargetKind != c.Directory {
		if missing(w.Endpoint) || !w.current(ctx, i, false, state) {
			return true, ErrDispatch
		}
		final, err := w.Endpoint.Redeem(ctx, i)
		// Redemption replaces the invitation deadline with a completion
		// deadline. Every other field must still describe this operation.
		i.SourceDeadline = final.SourceDeadline
		if err != nil || !reflect.DeepEqual(i, final) {
			return true, ErrDispatch
		}
	}
	return true, w.deliver(ctx, i, state)
}

// ResumeUndelivered is for a lost admission reply or crash before broker
// consumption. The same live lease and a durable negative dispatch check are
// required. A missing receipt, failed probe or expired lease is never proof.
// A concurrent Begin can still win, so the broker must consume atomically.
func (w *Worker) ResumeUndelivered(ctx context.Context, e c.Execution) error {
	if !w.ready(ctx) || e.WorkerID != w.WorkerID {
		return ErrDispatch
	}
	f, err := w.Ledger.ContainmentDispatchFacts(ctx, e)
	if err != nil || f.Started || f.AdmittedAt.IsZero() || c.ValidateDispatchFacts(e, f) != nil || ctx.Err() != nil {
		return ErrDispatch
	}
	p := f.Intent.Grant.Preview
	state, err := w.Inspector.Current(ctx, p.Input.Proposal.Target, p.Definition.Ref)
	if err != nil || !matchesPreview(p, state) {
		return ErrDispatch
	}
	return w.deliver(ctx, f.Intent, state)
}

// As in policy, a later observation may refresh evidence and time only.
func matchesPreview(p c.Preview, state c.ObservedState) bool {
	before := p.Input.Observed
	if state.ObservedAt.Before(before.ObservedAt) || state.ObservedAt.Location() != time.UTC ||
		state.ObservedAt.Nanosecond()%1000 != 0 || !(c.PolicyInput{Current: state}).ValidCurrentRefs() {
		return false
	}
	before.ObservedAt, before.EvidenceIDs = state.ObservedAt, state.EvidenceIDs
	// Registry JSON may use [] for an optional list the canonical preview
	// stores as nil. Retain strict ordering and every nonempty value.
	if len(state.ExceptionIDs) == 0 {
		state.ExceptionIDs = nil
	}
	if len(state.ReplicaIDs) == 0 {
		state.ReplicaIDs = nil
	}
	if len(state.RelyingServiceIDs) == 0 {
		state.RelyingServiceIDs = nil
	}
	return reflect.DeepEqual(before, state)
}

// Reconcile is read-only at the source. It needs no live writer lease and
// remains usable after stop, expiry and restore. Only the ledger decides
// whether independent evidence permits a terminal transition.
func (w *Worker) Reconcile(ctx context.Context, e c.Execution) (c.Verdict, error) {
	if ctx == nil || ctx.Err() != nil || w == nil || missing(w.Reconciler) {
		return c.Verdict{}, ErrReconciliation
	}
	v, err := w.Reconciler.Reconcile(ctx, e)
	if err != nil {
		return c.Verdict{}, ErrReconciliation
	}
	return v, nil
}

// ObservationService runs on the observer side. It reloads the exact final
// admission with the observer login instead of taking targets, keys or
// evidence from the writer. The ledger verifies trust, time and custody.
type ObservationService struct {
	Observer Observer
	Ledger   interface {
		LoadContainmentIntent(context.Context, c.Execution) (c.Intent, bool, error)
		RecordContainmentObservation(context.Context, c.Observation) (c.Verdict, error)
	}
}

func (s *ObservationService) Reconcile(ctx context.Context, e c.Execution) (c.Verdict, error) {
	if ctx == nil || ctx.Err() != nil || s == nil || missing(s.Ledger) || missing(s.Observer) {
		return c.Verdict{}, ErrReconciliation
	}
	i, ok, err := s.Ledger.LoadContainmentIntent(ctx, e)
	if err != nil || !ok || i.Execution != e || i.OperationID != e.OperationID ||
		i.AdmittedAt.IsZero() || i.WriterID == "" || i.ObserverID == "" || ctx.Err() != nil {
		return c.Verdict{}, ErrReconciliation
	}
	o, err := s.Observer.Observe(ctx, i)
	if err != nil || o.OperationID != e.OperationID || o.AdmissionEpoch != i.AdmissionEpoch ||
		o.TargetDigest != i.TargetDigest || o.EffectDigest != i.EffectDigest ||
		o.ObserverID != i.ObserverID || o.ObserverGeneration != i.ObserverGeneration ||
		!c.VerifyObservation(o, i.ObserverKey) || ctx.Err() != nil {
		return c.Verdict{}, ErrReconciliation
	}
	v, err := s.Ledger.RecordContainmentObservation(ctx, o)
	if err != nil {
		return c.Verdict{}, ErrReconciliation
	}
	return v, nil
}
