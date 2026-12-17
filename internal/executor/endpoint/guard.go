package endpoint

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"reflect"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/executor"
)

var errGuard = errors.New("endpoint containment unavailable")

// These capabilities have fixture implementations only. Inspect must fail on
// unknown protection, ownership, policy, management or workload facts.
// Isolate and Remove must compare expected with the live state at the
// point of change and refuse drift without writing.
type Host interface {
	Inspect(context.Context) (LocalState, error)
	OpenProcess(context.Context, uint32) (ProcessHandle, error)
	Isolate(context.Context, LocalState) error
	Remove(context.Context, LocalState) error
}

type LocalState struct {
	Observed                                          c.ObservedState
	Management, Protected, Replacement, PolicyPresent bool
}

func (expected LocalState) matches(current LocalState) bool {
	return expected.Management == current.Management && expected.Protected == current.Protected &&
		expected.Replacement == current.Replacement && expected.PolicyPresent == current.PolicyPresent &&
		c.EndpointFactsMatch(current.Observed, expected.Observed)
}

type ProcessHandle interface {
	Identity() (identity c.ProcessIdentity, protected bool, err error)
	TerminateAndWait(context.Context, c.ProcessIdentity) error
	Close() error
}

// Restarter can only start a preconfigured, independently registered service
// with unchanged dependencies and no replacement instance or arguments.
// It must compare expected with the live state at the point of restart.
type Restarter interface {
	Restart(context.Context, string, LocalState) error
}

// Reserve must durably exclude repeats and conflicts before any mutation.
// Recovery requires the exact committed parent, identity and effect digest.
// Commit records ownership across restarts. A failed action or commit leaves
// the reservation in place for independent reconciliation.
type Store interface {
	Reserve(context.Context, c.Intent) error
	Commit(context.Context, c.Intent) error
}

type Guard struct {
	Now         func() time.Time
	GrantKey    ed25519.PublicKey
	Incarnation string
	Credential  crypto.Signer
	Exchange    *Exchange
	Host        Host
	Store       Store
	Restarter   Restarter
}

// Exchange models the management service. Its enrolment comes from the
// registry, never the request. Gate must atomically consume this exact invite
// against current locked authority and the authenticated observation.
type Exchange struct {
	Gate        executor.EndpointGate
	Broker      broker.ContainmentOpener
	Key         ed25519.PublicKey
	Identity    c.Identity
	Generation  int64
	Incarnation string
}

func guardMissing(v any) bool {
	switch x := reflect.ValueOf(v); x.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Pointer, reflect.Map, reflect.Func, reflect.Slice, reflect.Chan, reflect.Interface:
		return x.IsNil()
	}
	return false
}

func (x *Exchange) redeem(ctx context.Context, i c.Intent, local c.ObservedState, signature []byte) (c.Intent, error) {
	digest, err := c.EndpointProofDigest(i, local)
	if err != nil || x == nil || guardMissing(x.Gate) || ctx == nil || ctx.Err() != nil ||
		len(x.Key) != ed25519.PublicKeySize || [32]byte(x.Key) == [32]byte{} ||
		x.Generation <= 0 || x.Generation != i.Execution.StopGeneration || x.Generation != i.Grant.StopGeneration ||
		x.Incarnation == "" || x.Incarnation != i.Execution.Incarnation || x.Incarnation != i.Grant.Incarnation ||
		x.Identity != local.Identity || !c.EndpointFactsMatch(local, i.Grant.Preview.Input.Observed) ||
		!ed25519.Verify(x.Key, digest[:], signature) {
		return c.Intent{}, errGuard
	}
	return x.Gate.RedeemContainment(ctx, i, local, signature)
}

func (g *Guard) validInvite(ctx context.Context, i c.Intent) bool {
	ref := i.Grant.Preview.Definition.Ref
	if g == nil || ctx == nil || ctx.Err() != nil || g.Now == nil || g.Exchange == nil ||
		guardMissing(g.Host) || guardMissing(g.Store) || guardMissing(g.Credential) ||
		g.Incarnation != i.Execution.Incarnation || bytes.Equal(g.GrantKey, g.Exchange.Key) ||
		len(g.GrantKey) != ed25519.PublicKeySize || [32]byte(g.GrantKey) == [32]byte{} ||
		ref.Platform != c.Windows || (ref.Kind != c.IsolateHost && ref.Kind != c.StopProcess) ||
		(ref.Kind == c.StopProcess && i.Grant.Preview.Input.Observed.Identity.Process.PID <= 4) ||
		(ref.Kind == c.StopProcess && ref.Direction == c.Recover && guardMissing(g.Restarter)) {
		return false
	}
	now := g.Now()
	// The invitation is the tightest local upper bound. The service checks
	// the actual lease, policy and stop under lock at redemption.
	return now.Before(i.Grant.Preview.Input.Observed.ObservedAt.Add(c.ObservationFreshness)) &&
		c.ValidateDispatchFacts(i.Execution, c.DispatchFacts{Intent: i, Now: now, GrantKey: g.GrantKey, LeaseUntil: i.SourceDeadline}) == nil
}

func (g *Guard) inspect(ctx context.Context, i c.Intent) (LocalState, error) {
	s, err := g.Host.Inspect(ctx)
	ref := i.Grant.Preview.Definition.Ref
	if err != nil || !s.Management || s.Protected || s.Replacement ||
		(ref.Kind == c.IsolateHost && s.PolicyPresent != (ref.Direction == c.Recover)) ||
		!c.EndpointFactsMatch(s.Observed, i.Grant.Preview.Input.Observed) {
		return LocalState{}, errGuard
	}
	return s, nil
}

func (g *Guard) Redeem(ctx context.Context, i c.Intent, local c.ObservedState) (c.Intent, error) {
	if !c.EndpointFactsMatch(local, i.Grant.Preview.Input.Observed) {
		return c.Intent{}, errGuard
	}
	return g.redeem(ctx, i)
}

// Always sign a fresh host read. Neither caller input nor a preview is a
// substitute for the guard's own inspection.
func (g *Guard) redeem(ctx context.Context, i c.Intent) (c.Intent, error) {
	if !g.validInvite(ctx, i) {
		return c.Intent{}, errGuard
	}
	// Ed25519.Sign panics for malformed software keys.
	switch k := g.Credential.(type) {
	case ed25519.PrivateKey:
		if len(k) != ed25519.PrivateKeySize {
			return c.Intent{}, errGuard
		}
	case *ed25519.PrivateKey:
		if len(*k) != ed25519.PrivateKeySize {
			return c.Intent{}, errGuard
		}
	}
	local, err := g.inspect(ctx, i)
	if err != nil {
		return c.Intent{}, errGuard
	}
	digest, err := c.EndpointProofDigest(i, local.Observed)
	if err != nil {
		return c.Intent{}, errGuard
	}
	sig, err := g.Credential.Sign(rand.Reader, digest[:], crypto.Hash(0))
	if err != nil {
		return c.Intent{}, errGuard
	}
	current, err := g.inspect(ctx, i)
	if err != nil || !local.matches(current) || !g.validInvite(ctx, i) {
		return c.Intent{}, errGuard
	}
	final, err := g.Exchange.redeem(ctx, i, local.Observed, sig)
	if err != nil || !g.validInvite(ctx, i) || !final.SourceDeadline.After(i.SourceDeadline) ||
		final.SourceDeadline.Location() != time.UTC || final.SourceDeadline.Nanosecond()%1000 != 0 ||
		final.SourceDeadline.After(g.Now().Add(i.Grant.Preview.Definition.MaxCompletion)) {
		return c.Intent{}, errGuard
	}
	i.SourceDeadline = final.SourceDeadline
	i.EndpointNonce = [32]byte{}
	if !reflect.DeepEqual(final, i) {
		return c.Intent{}, errGuard
	}
	return final, nil
}

// dispatch runs on the management side. The broker independently requires
// the exact committed final admission, consumes the single dispatch start
// and records the bound acknowledgement. No handle crosses to the host.
func (x *Exchange) dispatch(ctx context.Context, final c.Intent) (c.DispatchReceipt, error) {
	if x == nil || guardMissing(x.Broker) || ctx == nil || ctx.Err() != nil ||
		x.Identity != final.Grant.Preview.Input.Observed.Identity ||
		x.Generation != final.Execution.StopGeneration || x.Incarnation != final.Execution.Incarnation {
		return c.DispatchReceipt{}, errGuard
	}
	h, err := x.Broker.OpenContainment(ctx, final.Execution)
	if err != nil || guardMissing(h) {
		return c.DispatchReceipt{}, errGuard
	}
	a := Adapter{Handle: h}
	ack, err := a.Dispatch(ctx, final)
	if a.Close() != nil || err != nil || ctx.Err() != nil {
		return c.DispatchReceipt{}, errGuard
	}
	return ack, nil
}

// Apply models one fixture handshake. Standalone redemption cannot actuate
// the host. Any uncertainty after reservation requires reconciliation.
func (g *Guard) Apply(ctx context.Context, invite c.Intent) (c.DispatchReceipt, error) {
	var none c.DispatchReceipt
	if g == nil || g.Exchange == nil || guardMissing(g.Exchange.Broker) || g.Now == nil {
		return none, errGuard
	}
	final, err := g.redeem(ctx, invite)
	if err != nil {
		return none, errGuard
	}
	ctx, cancel := context.WithTimeout(ctx, final.SourceDeadline.Sub(g.Now()))
	defer cancel()
	if ctx.Err() != nil || g.Store.Reserve(ctx, final) != nil || !g.validInvite(ctx, invite) {
		return none, errGuard
	}
	if _, err := g.inspect(ctx, invite); err != nil || !g.validInvite(ctx, invite) {
		return none, errGuard
	}
	start := g.Now()
	ack, err := g.Exchange.dispatch(ctx, final)
	if err != nil || ack.SourceTime.Before(start) || ack.SourceTime.After(g.Now()) ||
		!g.validInvite(ctx, invite) || g.mutate(ctx, invite) != nil ||
		ctx.Err() != nil || !g.Now().Before(final.SourceDeadline) || g.Store.Commit(ctx, final) != nil {
		return none, errGuard
	}
	at := g.Now()
	if ctx.Err() != nil || !at.Before(final.SourceDeadline) {
		return none, errGuard
	}
	// Forward only the original broker acknowledgement. Independent evidence
	// remains necessary to establish effect.
	return ack, nil
}

func (g *Guard) mutate(ctx context.Context, invite c.Intent) (err error) {
	p := invite.Grant.Preview
	ref := p.Definition.Ref
	proc := p.Input.Observed.Identity.Process
	var handle ProcessHandle
	if ref.Kind == c.StopProcess && ref.Direction == c.Apply {
		handle, err = g.Host.OpenProcess(ctx, proc.PID)
		if err != nil || guardMissing(handle) {
			return errGuard
		}
		defer func() {
			if handle.Close() != nil {
				err = errGuard
			}
		}()
		current, protected, err := handle.Identity()
		if err != nil || protected || current != proc {
			return errGuard
		}
	}
	expected, err := g.inspect(ctx, invite)
	if err != nil || !g.validInvite(ctx, invite) {
		return errGuard
	}
	switch {
	case ref.Kind == c.IsolateHost && ref.Direction == c.Apply:
		return g.Host.Isolate(ctx, expected)
	case ref.Kind == c.IsolateHost && ref.Direction == c.Recover:
		return g.Host.Remove(ctx, expected)
	case ref.Kind == c.StopProcess && ref.Direction == c.Apply:
		return handle.TerminateAndWait(ctx, proc)
	case ref.Kind == c.StopProcess && ref.Direction == c.Recover:
		return g.Restarter.Restart(ctx, proc.RecoveryProfileID, expected)
	}
	return errGuard
}
