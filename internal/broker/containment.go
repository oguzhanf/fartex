package broker

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"reflect"
	"slices"
	"sync"
	"time"

	c "github.com/oguzhanf/fartex/internal/containment"
)

type ContainmentOpener interface {
	OpenContainment(context.Context, c.Execution) (ContainmentHandle, error)
}

// The worker receives only this one-operation capability.
type ContainmentHandle interface {
	Dispatch(context.Context, c.Intent) (c.DispatchReceipt, error)
	Close() error
}

type ContainmentAuthority interface {
	// Watcher reads must not lock the admission or contend with stop.
	ContainmentDispatchFacts(context.Context, c.Execution) (c.DispatchFacts, error)
	BeginContainmentDispatch(context.Context, c.Intent, c.DispatchBinding) error
	RecordContainmentDispatch(context.Context, c.Execution, c.DispatchReceipt) error
}

// ContainmentRoute is trusted registry metadata, never supplied by the
// worker. Binding identifies the pinned executor and the current writer lease.
type ContainmentRoute struct {
	TenantID, CaseID, Incarnation string
	Target                        c.TargetRef
	Definition                    c.DefinitionRef
	Identity                      c.Identity
	Binding                       c.DispatchBinding
	ExpiresAt                     time.Time
}

// ContainmentRegistry is private to the writer broker. Caller authenticates
// the transport independently of the claimed worker ID. Resolve uses only
// local metadata and fails on a sealed, revoked or stale writer lease. Dial
// verifies the registered peer without credentials. WithWriter lends only
// the exact short-lived, revision-pinned signer to a synchronous callback.
// Caller and Resolve must remain available during the callback.
// The M2 collection store and credential APIs cannot satisfy this interface.
type ContainmentRegistry interface {
	Caller(context.Context) (string, ed25519.PublicKey, error)
	Resolve(context.Context, string, string, c.TargetRef, c.DefinitionRef) (ContainmentRoute, error)
	Dial(context.Context, ContainmentRoute) (ContainmentPeer, error)
	WithWriter(context.Context, ContainmentRoute, func(crypto.Signer) error) error
}

// ContainmentWriterProof lends a single Ed25519 proof. Sign accepts a
// nonzero 32-byte challenge and crypto.Hash(0). The peer verifies the
// transcript below against its own trusted bindings.
type ContainmentWriterProof interface {
	crypto.Signer
	Nonce() [32]byte
}

// Authentication must use the same connection as Identity, never retain
// the borrowed signer, and honor cancellation and concurrent Close. Dispatch
// receives only a final admission and never automatically retries.
type ContainmentPeer interface {
	Identity() c.Identity
	Authenticate(context.Context, ContainmentWriterProof) error
	Dispatch(context.Context, c.Intent) (c.DispatchReceipt, error)
	Close() error
}

type ContainmentBroker struct {
	Authority ContainmentAuthority
	Registry  ContainmentRegistry
}

var _ ContainmentOpener = (*ContainmentBroker)(nil)
var errContainment = errors.New("containment dispatch unavailable")

type containmentHandle struct {
	broker   ContainmentBroker
	facts    c.DispatchFacts
	route    ContainmentRoute
	parent   context.Context
	deadline time.Time
	mu       sync.Mutex
	used     bool
	cancel   context.CancelFunc
	closed   chan struct{}
	closeErr error // published by closing closed
}

func unavailable(v any) bool {
	switch x := reflect.ValueOf(v); x.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Pointer, reflect.Map, reflect.Func, reflect.Slice, reflect.Chan, reflect.Interface:
		return x.IsNil()
	}
	return false
}

// resolve rechecks the trusted tenant key, full lease, signed grant, peer
// registration and actual authenticated executor on every use.
func (b ContainmentBroker) resolve(ctx context.Context, e c.Execution, started bool) (c.DispatchFacts, ContainmentRoute, error) {
	ctx, cancel := context.WithTimeout(ctx, authorityTimeout)
	defer cancel()
	deny := func() (c.DispatchFacts, ContainmentRoute, error) {
		return c.DispatchFacts{}, ContainmentRoute{}, errContainment
	}
	caller, key, err := b.Registry.Caller(ctx)
	if err != nil || caller != e.WorkerID {
		return deny()
	}
	f, err := b.Authority.ContainmentDispatchFacts(ctx, e)
	if err != nil || f.Started != started || f.AdmittedAt.IsZero() || c.ValidateDispatchFacts(e, f) != nil {
		return deny()
	}
	in := f.Intent.Grant.Preview.Input
	r, err := b.Registry.Resolve(ctx, in.TenantID, in.CaseID, in.Proposal.Target, in.Proposal.Definition)
	if err != nil || ctx.Err() != nil || r.TenantID != in.TenantID || r.CaseID != in.CaseID ||
		r.Incarnation != e.Incarnation || r.Target != in.Proposal.Target || r.Definition != in.Proposal.Definition ||
		r.Identity != in.Observed.Identity || !r.ExpiresAt.After(f.Now) || !r.Binding.ValidFor(f.Intent) ||
		!bytes.Equal(key, r.Binding.ExecutorKey) || bytes.Equal(key, f.GrantKey) || bytes.Equal(r.Binding.WriterKey, f.GrantKey) {
		return deny()
	}
	return f, r, nil
}

func (b *ContainmentBroker) OpenContainment(ctx context.Context, e c.Execution) (ContainmentHandle, error) {
	if b == nil || unavailable(b.Authority) || unavailable(b.Registry) || ctx == nil || ctx.Err() != nil {
		return nil, errContainment
	}
	start := time.Now()
	f, r, err := b.resolve(ctx, e, false)
	if err != nil {
		return nil, errContainment
	}
	// Retain private snapshots, including the slices inside the signed grant.
	f.GrantKey = slices.Clone(f.GrantKey)
	f.Intent.Grant.SignedBinding = slices.Clone(f.Intent.Grant.SignedBinding)
	f.Intent.Grant.Preview, err = c.BuildPreview(f.Intent.Grant.Preview.Input)
	if err != nil {
		return nil, errContainment
	}
	r.Binding.WriterKey = slices.Clone(r.Binding.WriterKey)
	r.Binding.ExecutorKey = slices.Clone(r.Binding.ExecutorKey)
	// Database UTC decides. Use a monotonic local timer only to shorten the
	// lifetime, charging for the authority round trip as well.
	limit := minTime(minTime(f.LeaseUntil, f.Intent.Grant.ExpiresAt), minTime(f.Intent.SourceDeadline, r.ExpiresAt))
	deadline := start.Add(limit.Sub(f.Now))
	if !time.Now().Before(deadline) {
		return nil, errContainment
	}
	return &containmentHandle{broker: *b, facts: f, route: r, parent: ctx, deadline: deadline, closed: make(chan struct{})}, nil
}

func (h *containmentHandle) current(ctx context.Context, started bool) bool {
	if ctx.Err() != nil || h.parent.Err() != nil {
		return false
	}
	f, r, err := h.broker.resolve(ctx, h.facts.Intent.Execution, started)
	return err == nil && ctx.Err() == nil && h.parent.Err() == nil &&
		!f.Now.Before(h.facts.Now) && f.LeaseUntil == h.facts.LeaseUntil && f.AdmittedAt == h.facts.AdmittedAt &&
		bytes.Equal(f.GrantKey, h.facts.GrantKey) && reflect.DeepEqual(r, h.route) && reflect.DeepEqual(f.Intent, h.facts.Intent)
}

// Cancellation covers blocked source calls. Synchronous rechecks at credential
// use and delivery also fence a stop between two watcher ticks.
func (h *containmentHandle) watch(ctx context.Context, cancel context.CancelFunc, dialed <-chan ContainmentPeer) {
	defer close(h.closed)
	ticker := time.NewTicker(authorityPoll)
	defer ticker.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-ticker.C:
			if !h.current(ctx, true) {
				cancel()
			}
		}
	}
	peer := <-dialed
	if !unavailable(peer) && peer.Close() != nil {
		h.closeErr = errBrokerClosure
	}
}

// Passing the underlying signer through would expose even an exportable
// private key by type assertion. Lend one proof on the verified connection
// and detach the signing callback when authentication ends.
type writerProof struct {
	key                 ed25519.PublicKey
	operationID, peerID string
	target, nonce       [32]byte
	mu                  sync.Mutex
	sign                func([]byte) ([]byte, error)
	signed              bool
}

func (p *writerProof) Public() crypto.PublicKey { return slices.Clone(p.key) }

func (p *writerProof) Nonce() [32]byte { return p.nonce }

func (p *writerProof) Sign(_ io.Reader, challenge []byte, opts crypto.SignerOpts) ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	sign := p.sign
	p.sign = nil
	if sign == nil || opts != crypto.Hash(0) || len(challenge) != 32 || [32]byte(challenge) == [32]byte{} {
		return nil, errContainment
	}
	// Grant verification restricts both IDs to NUL-free ASCII. The three
	// trailing fields are fixed-width, in target, nonce, challenge order.
	msg := []byte("fartex/containment/writer-proof/v1\x00" + p.operationID + "\x00" + p.peerID + "\x00")
	msg = append(msg, p.target[:]...)
	msg = append(msg, p.nonce[:]...)
	msg = append(msg, challenge...)
	sig, err := sign(msg)
	if err != nil || !ed25519.Verify(p.key, msg, sig) {
		return nil, errContainment
	}
	p.signed = true
	return sig, nil
}

func (p *writerProof) finish() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sign = nil
	return p.signed
}

func (h *containmentHandle) authenticate(ctx context.Context, peer ContainmentPeer) bool {
	if peer.Identity() != h.route.Identity || !h.current(ctx, true) {
		return false
	}
	called, ok := false, false
	err := h.broker.Registry.WithWriter(ctx, h.route, func(s crypto.Signer) error {
		if called || unavailable(s) {
			return errContainment
		}
		called = true
		key, isEd := s.Public().(ed25519.PublicKey)
		if !isEd || !bytes.Equal(key, h.route.Binding.WriterKey) || peer.Identity() != h.route.Identity || !h.current(ctx, true) {
			return errContainment
		}
		proof := &writerProof{key: slices.Clone(key), operationID: h.facts.Intent.OperationID,
			peerID: h.route.Identity.PeerID, target: h.facts.Intent.TargetDigest}
		rand.Read(proof.nonce[:])
		proof.sign = func(msg []byte) ([]byte, error) {
			if peer.Identity() != h.route.Identity || !h.current(ctx, true) {
				return nil, errContainment
			}
			return s.Sign(rand.Reader, msg, crypto.Hash(0))
		}
		authErr := peer.Authenticate(ctx, proof)
		if !proof.finish() || authErr != nil {
			return errContainment
		}
		ok = true
		return nil
	})
	return err == nil && ok
}

func (h *containmentHandle) Dispatch(ctx context.Context, intent c.Intent) (c.DispatchReceipt, error) {
	var empty c.DispatchReceipt
	h.mu.Lock()
	if h.used || ctx == nil || ctx.Err() != nil || h.parent.Err() != nil || !reflect.DeepEqual(intent, h.facts.Intent) {
		h.mu.Unlock()
		return empty, errContainment
	}
	ctx, cancel := context.WithDeadline(ctx, h.deadline)
	h.used, h.cancel = true, cancel
	h.mu.Unlock()
	stop := context.AfterFunc(h.parent, cancel)
	defer stop()
	defer cancel()
	i := h.facts.Intent
	if !h.current(ctx, false) || h.broker.Authority.BeginContainmentDispatch(ctx, i, h.route.Binding) != nil || !h.current(ctx, true) {
		close(h.closed)
		return empty, errContainment
	}
	dialed := make(chan ContainmentPeer, 1)
	go h.watch(ctx, cancel, dialed)
	peer, err := h.broker.Registry.Dial(ctx, h.route)
	dialed <- peer
	if err != nil || unavailable(peer) || !h.authenticate(ctx, peer) || peer.Identity() != h.route.Identity || !h.current(ctx, true) {
		return empty, errContainment
	}
	receipt, err := peer.Dispatch(ctx, i)
	if errors.Is(err, c.ErrDispatchUnresolved) {
		// Preserve only the outcome classification, never peer diagnostics.
		return empty, c.ErrDispatchUnresolved
	}
	if err != nil || !reflect.DeepEqual(receipt.Binding, c.DispatchBinding{}) {
		return empty, errContainment
	}
	// Only the broker supplies these identities. A peer acknowledgement
	// cannot choose them or assert containment.
	receipt.Binding = h.route.Binding
	receipt.Binding.WriterKey = slices.Clone(receipt.Binding.WriterKey)
	receipt.Binding.ExecutorKey = slices.Clone(receipt.Binding.ExecutorKey)
	i.AdmittedAt = h.facts.AdmittedAt
	if c.ValidateDispatchReceipt(i, receipt) != nil {
		return empty, errContainment
	}
	// A stop may cancel the source call while its reply is in flight.
	// Preserve that historical acknowledgement under the broker login,
	// with a separate bound and no further source access.
	cancel()
	recordCtx, done := context.WithTimeout(context.WithoutCancel(ctx), authorityTimeout)
	defer done()
	if h.broker.Authority.RecordContainmentDispatch(recordCtx, i.Execution, receipt) != nil {
		return empty, errContainment
	}
	return receipt, nil
}

func (h *containmentHandle) Close() error {
	h.mu.Lock()
	if !h.used {
		h.used = true
		close(h.closed)
	}
	if h.cancel != nil {
		h.cancel()
	}
	h.mu.Unlock()
	select {
	case <-h.closed:
		return h.closeErr
	case <-time.After(closeTimeout):
		return errBrokerClosure
	}
}
