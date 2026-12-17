package broker

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	c "github.com/oguzhanf/fartex/internal/containment"
)

// The fixture deliberately accepts arbitrary admissions. The broker must
// independently authenticate each binding before the writer can be used.
type dispatchFixture struct {
	facts                                  c.DispatchFacts
	route                                  ContainmentRoute
	caller                                 string
	callerKey                              ed25519.PublicKey
	writer                                 ed25519.PrivateKey
	borrowed                               crypto.Signer
	challenge, signature                   []byte
	nonce                                  [32]byte
	callerErr, dispatchErr, recordErr      error
	recorded                               c.DispatchReceipt
	records                                atomic.Int32
	blockDelivery                          bool
	peer                                   c.Identity
	receipt                                c.DispatchReceipt
	bound                                  c.DispatchBinding
	sealed, failBegin, failAuth, failClose bool
	started, stopped                       atomic.Bool
	dials, uses, auths, writes, closes     atomic.Int32
	onDial, onAuth                         func(context.Context)
}

var errPrivateSource = errors.New("sensitive fixture detail")

func (f *dispatchFixture) ContainmentDispatchFacts(context.Context, c.Execution) (c.DispatchFacts, error) {
	if f.stopped.Load() {
		return c.DispatchFacts{}, errPrivateSource
	}
	facts := f.facts
	facts.Started = f.started.Load()
	return facts, nil
}

func (f *dispatchFixture) BeginContainmentDispatch(_ context.Context, intent c.Intent, b c.DispatchBinding) error {
	if f.failBegin || f.stopped.Load() || !reflect.DeepEqual(intent, f.facts.Intent) || !f.started.CompareAndSwap(false, true) {
		return errPrivateSource
	}
	f.bound = b
	return nil
}

func (f *dispatchFixture) Caller(context.Context) (string, ed25519.PublicKey, error) {
	return f.caller, f.callerKey, f.callerErr
}

func (f *dispatchFixture) RecordContainmentDispatch(_ context.Context, e c.Execution, r c.DispatchReceipt) error {
	f.records.Add(1)
	if !f.started.Load() || e != f.facts.Intent.Execution || !reflect.DeepEqual(r.Binding, f.bound) {
		return errPrivateSource
	}
	f.recorded = r
	return f.recordErr
}

func (f *dispatchFixture) Resolve(context.Context, string, string, c.TargetRef, c.DefinitionRef) (ContainmentRoute, error) {
	if f.sealed {
		return ContainmentRoute{}, ErrSealed
	}
	return f.route, nil
}

func (f *dispatchFixture) Dial(ctx context.Context, _ ContainmentRoute) (ContainmentPeer, error) {
	f.dials.Add(1)
	if !f.started.Load() {
		return nil, errPrivateSource
	}
	if f.onDial != nil {
		f.onDial(ctx)
	}
	return f, nil
}

func (f *dispatchFixture) WithWriter(_ context.Context, _ ContainmentRoute, use func(crypto.Signer) error) error {
	f.uses.Add(1)
	return use(f.writer)
}

func (f *dispatchFixture) Identity() c.Identity { return f.peer }

func (f *dispatchFixture) Authenticate(ctx context.Context, s ContainmentWriterProof) error {
	f.auths.Add(1)
	f.borrowed = s
	if !reflect.DeepEqual(s.Public(), f.bound.WriterKey) || f.failAuth {
		return errPrivateSource
	}
	sig, err := s.Sign(nil, f.challenge, crypto.Hash(0))
	f.signature = sig
	if err != nil {
		return errPrivateSource
	}
	f.nonce = s.Nonce()
	i := f.facts.Intent
	if !ed25519.Verify(f.bound.WriterKey, fixtureTranscript(i.OperationID, f.peer.PeerID, i.TargetDigest, f.nonce, f.challenge), sig) {
		return errPrivateSource
	}
	if f.onAuth != nil {
		f.onAuth(ctx)
	}
	return nil
}

func (f *dispatchFixture) Dispatch(ctx context.Context, intent c.Intent) (c.DispatchReceipt, error) {
	if f.blockDelivery {
		f.stopped.Store(true)
		select {
		case <-ctx.Done():
			return c.DispatchReceipt{}, errPrivateSource
		case <-time.After(2 * time.Second):
		}
	}
	f.writes.Add(1)
	if !reflect.DeepEqual(intent, f.facts.Intent) || f.auths.Load() != 1 {
		return c.DispatchReceipt{}, errPrivateSource
	}
	return f.receipt, f.dispatchErr
}

func (f *dispatchFixture) Close() error {
	f.closes.Add(1)
	if f.failClose {
		return errPrivateSource
	}
	return nil
}

func fixtureKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func newDispatchFixture(t *testing.T) *dispatchFixture {
	t.Helper()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := now.Add(time.Minute)
	def := c.DefinitionRef{Kind: c.DisableAccount, Platform: c.ADDS, Direction: c.Apply, Version: 1}
	ref := c.TargetRef{Kind: c.Directory, ID: "11111111-1111-4111-8111-111111111111", Revision: 1}
	id := c.Identity{Kind: c.Directory, PeerID: "dc", ConfigDigest: [32]byte{1}, Directory: c.DirectoryIdentity{
		DomainGUID: "22222222-2222-4222-8222-222222222222", ObjectID: ref.ID, SID: "S-1-5-21-1-2-3-1001", ScopeID: "scope"}}
	p, err := c.BuildPreview(c.PreviewInput{
		Proposal: c.ProposalInput{Definition: def, Target: ref, Reason: c.HarmfulPath, EvidenceIDs: []string{"case-ref"}},
		TenantID: "tenant", CaseID: "case", RequestID: "request", RequesterID: "requester", ProposalID: "proposal",
		Revision: 1, ProposalRevision: 1, CredentialRevision: 7, AuthorityRevision: 1,
		Observed: c.ObservedState{Target: ref, Identity: id, Control: "account_enabled", PathID: "path", ObservedAt: now,
			ProtectRevision: 1, ProtectionDigest: [32]byte{2}, StateDigest: [32]byte{3}, EvidenceIDs: []string{"evidence"},
			DependencyIDs: []string{"dependency"}, ReplicaIDs: []string{"replica"}, RelyingServiceIDs: []string{"service"}},
		PolicyDigest: [32]byte{4}, CatalogueDigest: c.CatalogueDigest(), QualificationDigest: [32]byte{5},
		CreatedAt: now, ApprovalExpiresAt: end, DispatchExpiresAt: end, CaseExpiresAt: end, AuthorityExpiresAt: end,
		IdentityExpiresAt: end, CredentialExpiresAt: end})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := p.Digest()
	if err != nil {
		t.Fatal(err)
	}
	decision, writer, caller := fixtureKey(t), fixtureKey(t), fixtureKey(t)
	e := c.Execution{OperationID: c.OperationID(digest), JobID: "job", WorkerID: "executor", LeaseGeneration: 2, Incarnation: "inc", StopGeneration: 3}
	g := c.Grant{Preview: p, Approver: c.Actor{OperatorID: "approver", ReauthenticatedAt: now},
		RequesterDelegationRevision: 1, ApproverDelegationRevision: 1, JobID: e.JobID, OperationID: e.OperationID,
		Incarnation: e.Incarnation, StopGeneration: e.StopGeneration, ExpiresAt: end}
	g.SignedBinding, err = c.SignGrant(decision, g)
	if err != nil {
		t.Fatal(err)
	}
	target, effect := c.IntentDigests(p, digest)
	i := c.Intent{Execution: e, Grant: g, OperationID: e.OperationID, AdmissionEpoch: 2, SourceDeadline: end, TargetDigest: target, EffectDigest: effect}
	b := c.DispatchBinding{WriterID: "writer", ExecutorID: e.WorkerID, WriterKey: writer.Public().(ed25519.PublicKey),
		ExecutorKey: caller.Public().(ed25519.PublicKey), CredentialRevision: 7}
	return &dispatchFixture{
		challenge: bytes.Repeat([]byte{42}, 32),
		facts:     c.DispatchFacts{Intent: i, GrantKey: decision.Public().(ed25519.PublicKey), AdmittedAt: now, Now: now, LeaseUntil: now.Add(30 * time.Second)},
		route: ContainmentRoute{TenantID: "tenant", CaseID: "case", Target: ref, Definition: def, Identity: id,
			Incarnation: e.Incarnation, Binding: b, ExpiresAt: end},
		caller: e.WorkerID, callerKey: caller.Public().(ed25519.PublicKey), writer: writer, peer: id,
		receipt: c.DispatchReceipt{ProviderRef: "provider", EvidenceRef: "evidence", SourceTime: now.Add(time.Second),
			Status: c.ReceiptAcknowledged, PeerID: id.PeerID, OperationID: e.OperationID, AdmissionEpoch: 2, TargetDigest: target, EffectDigest: effect},
	}
}

func (f *dispatchFixture) open() (ContainmentHandle, error) {
	b := &ContainmentBroker{Authority: f, Registry: f}
	return b.OpenContainment(context.Background(), f.facts.Intent.Execution)
}

func (f *dispatchFixture) run(t *testing.T) (c.DispatchReceipt, error) {
	t.Helper()
	h, err := f.open()
	if err != nil {
		return c.DispatchReceipt{}, err
	}
	defer h.Close()
	return h.Dispatch(t.Context(), f.facts.Intent)
}

func TestM6BrokerBindsCallerPeerAndGrant(t *testing.T) {
	t.Run("stop during source delivery", func(t *testing.T) {
		f := newDispatchFixture(t)
		f.blockDelivery = true
		if _, err := f.run(t); err == nil || !f.stopped.Load() || f.writes.Load() != 0 || f.closes.Load() != 1 {
			t.Fatal("watcher did not interrupt pending delivery")
		}
	})
	t.Run("no exported or reusable writer", func(t *testing.T) {
		f := newDispatchFixture(t)
		r, err := f.run(t)
		if err != nil {
			t.Fatal(err)
		}
		if _, raw := f.borrowed.(ed25519.PrivateKey); raw {
			t.Fatal("adapter received exportable writer")
		}
		if _, err = f.borrowed.Sign(nil, f.challenge, crypto.Hash(0)); err == nil {
			t.Fatal("writer survived authentication")
		}
		r.Binding.WriterKey[0] ^= 1
		if !reflect.DeepEqual(f.bound, f.route.Binding) {
			t.Fatal("receipt aliases committed binding")
		}
	})
	t.Run("signed but noncanonical operation", func(t *testing.T) {
		f := newDispatchFixture(t)
		k := fixtureKey(t)
		i := &f.facts.Intent
		i.OperationID = strings.Repeat("0", 64)
		i.Execution.OperationID = i.OperationID
		i.Grant.OperationID = i.OperationID
		i.Grant.SignedBinding = nil
		var err error
		i.Grant.SignedBinding, err = c.SignGrant(k, i.Grant)
		if err != nil {
			t.Fatal(err)
		}
		f.facts.GrantKey = k.Public().(ed25519.PublicKey)
		if _, err = f.run(t); err == nil || f.uses.Load() != 0 {
			t.Fatal("signed operation outside preview domain")
		}
	})
	for name, change := range map[string]func(*dispatchFixture){
		"caller":                              func(f *dispatchFixture) { f.caller = "other" },
		"caller error with matching identity": func(f *dispatchFixture) { f.callerErr = errPrivateSource },
		"caller key":                          func(f *dispatchFixture) { f.callerKey = fixtureKey(t).Public().(ed25519.PublicKey) },
		"shared executor and decision key": func(f *dispatchFixture) {
			f.callerKey = f.facts.GrantKey
			f.route.Binding.ExecutorKey = f.facts.GrantKey
		},
		"wrong public key":       func(f *dispatchFixture) { f.facts.GrantKey = fixtureKey(t).Public().(ed25519.PublicKey) },
		"bad signature":          func(f *dispatchFixture) { f.facts.Intent.Grant.SignedBinding[1] ^= 1 },
		"tenant":                 func(f *dispatchFixture) { f.route.TenantID = "other" },
		"case":                   func(f *dispatchFixture) { f.route.CaseID = "other" },
		"scope":                  func(f *dispatchFixture) { f.route.Target.Revision++ },
		"direction":              func(f *dispatchFixture) { f.route.Definition.Direction = c.Recover },
		"configuration":          func(f *dispatchFixture) { f.route.Identity.ConfigDigest[0]++ },
		"incarnation":            func(f *dispatchFixture) { f.route.Incarnation = "old" },
		"execution incarnation":  func(f *dispatchFixture) { f.facts.Intent.Execution.Incarnation = "old" },
		"execution job":          func(f *dispatchFixture) { f.facts.Intent.Execution.JobID = "other" },
		"execution stop":         func(f *dispatchFixture) { f.facts.Intent.Execution.StopGeneration++ },
		"operation":              func(f *dispatchFixture) { f.facts.Intent.OperationID = "other" },
		"epoch":                  func(f *dispatchFixture) { f.facts.Intent.AdmissionEpoch++ },
		"target digest":          func(f *dispatchFixture) { f.facts.Intent.TargetDigest[0]++ },
		"effect digest":          func(f *dispatchFixture) { f.facts.Intent.EffectDigest[0]++ },
		"lease expiry":           func(f *dispatchFixture) { f.facts.Now = f.facts.LeaseUntil },
		"source expiry":          func(f *dispatchFixture) { f.facts.Intent.SourceDeadline = f.facts.Now },
		"unbounded completion":   func(f *dispatchFixture) { f.facts.Intent.SourceDeadline = f.facts.Now.Add(2 * time.Minute) },
		"no final admission":     func(f *dispatchFixture) { f.facts.AdmittedAt = time.Time{} },
		"expired credential":     func(f *dispatchFixture) { f.route.ExpiresAt = f.facts.Now },
		"rotation":               func(f *dispatchFixture) { f.route.Binding.CredentialRevision++ },
		"shared writer key":      func(f *dispatchFixture) { f.route.Binding.WriterKey = f.callerKey },
		"shared decision key":    func(f *dispatchFixture) { f.route.Binding.WriterKey = f.facts.GrantKey },
		"sealed":                 func(f *dispatchFixture) { f.sealed = true },
		"missing commit":         func(f *dispatchFixture) { f.failBegin = true },
		"peer":                   func(f *dispatchFixture) { f.peer.PeerID = "other" },
		"replaced target":        func(f *dispatchFixture) { f.peer.Directory.ObjectID = "other" },
		"stop during peer check": func(f *dispatchFixture) { f.onDial = func(context.Context) { f.stopped.Store(true) } },
	} {
		t.Run(name, func(t *testing.T) {
			f := newDispatchFixture(t)
			change(f)
			_, err := f.run(t)
			if err == nil || strings.Contains(err.Error(), errPrivateSource.Error()) || f.uses.Load() != 0 || f.auths.Load() != 0 || f.writes.Load() != 0 {
				t.Fatalf("expected redacted denial before writer use, got %v, uses %d, auths %d, writes %d", err, f.uses.Load(), f.auths.Load(), f.writes.Load())
			}
			if f.dials.Load() != f.closes.Load() || (f.failBegin && f.dials.Load() != 0) {
				t.Fatal("uncommitted source I/O or leaked peer")
			}
		})
	}
	t.Run("same revision different signer", func(t *testing.T) {
		f := newDispatchFixture(t)
		f.writer = fixtureKey(t)
		if _, err := f.run(t); err == nil || f.auths.Load() != 0 || f.writes.Load() != 0 {
			t.Fatal("unbound signer reached authentication")
		}
	})
	t.Run("authentication response lost", func(t *testing.T) {
		f := newDispatchFixture(t)
		f.failAuth = true
		if _, err := f.run(t); err == nil || strings.Contains(err.Error(), errPrivateSource.Error()) || !reflect.DeepEqual(f.bound, f.route.Binding) || f.auths.Load() != 1 || f.writes.Load() != 0 {
			t.Fatal("lost authentication response did not preserve exact committed identity")
		}
	})
	t.Run("stop after auth before dispatch", func(t *testing.T) {
		f := newDispatchFixture(t)
		f.onAuth = func(context.Context) { f.stopped.Store(true) }
		if _, err := f.run(t); err == nil || f.auths.Load() != 1 || f.writes.Load() != 0 || f.closes.Load() != 1 {
			t.Fatal("stop failed to synchronously fence delivery")
		}
	})
	t.Run("watcher interrupts blocked auth", func(t *testing.T) {
		f := newDispatchFixture(t)
		f.onAuth = func(ctx context.Context) {
			f.stopped.Store(true)
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
				t.Error("blocked auth survived stop")
			}
		}
		if _, err := f.run(t); err == nil || f.auths.Load() != 1 || f.writes.Load() != 0 || f.closes.Load() != 1 {
			t.Fatal("uncancelled session")
		}
	})
	t.Run("dispatch must match opened capability", func(t *testing.T) {
		f := newDispatchFixture(t)
		h, err := f.open()
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		i := f.facts.Intent
		i.TargetDigest[0]++
		if _, err = h.Dispatch(t.Context(), i); err == nil || f.dials.Load() != 0 || f.started.Load() {
			t.Fatal("caller substituted intent")
		}
	})
	t.Run("rotation after open", func(t *testing.T) {
		f := newDispatchFixture(t)
		h, err := f.open()
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		f.route.Binding.WriterKey = fixtureKey(t).Public().(ed25519.PublicKey)
		if _, err = h.Dispatch(t.Context(), f.facts.Intent); err == nil || f.uses.Load() != 0 {
			t.Fatal("rotation survived open")
		}
	})
	t.Run("single dispatch and receipt identity", func(t *testing.T) {
		f := newDispatchFixture(t)
		h, err := f.open()
		if err != nil {
			t.Fatal(err)
		}
		var successes atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				r, err := h.Dispatch(t.Context(), f.facts.Intent)
				if err == nil {
					successes.Add(1)
					want := f.receipt
					want.Binding = f.route.Binding
					if !reflect.DeepEqual(r, want) || !reflect.DeepEqual(r.Binding, f.bound) {
						t.Error("receipt lost actual identities")
					}
				}
			})
		}
		wg.Wait()
		if h.Close() != nil || h.Close() != nil || f.closes.Load() != 1 || f.uses.Load() != 1 || f.writes.Load() != 1 || successes.Load() != 1 {
			t.Fatal("duplicate, missing or unclosed operation")
		}
		if _, err = f.run(t); err == nil || f.writes.Load() != 1 {
			t.Fatal("reopened durable dispatch")
		}
	})
	t.Run("close before dispatch", func(t *testing.T) {
		f := newDispatchFixture(t)
		h, err := f.open()
		if err != nil {
			t.Fatal(err)
		}
		if h.Close() != nil {
			t.Fatal("unused handle close failed")
		}
		if _, err = h.Dispatch(t.Context(), f.facts.Intent); err == nil || f.dials.Load() != 0 {
			t.Fatal("closed capability reused")
		}
	})
	t.Run("uncertain close", func(t *testing.T) {
		f := newDispatchFixture(t)
		f.failClose = true
		h, err := f.open()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = h.Dispatch(t.Context(), f.facts.Intent); err != nil {
			t.Fatal(err)
		}
		if err = h.Close(); err == nil || strings.Contains(err.Error(), errPrivateSource.Error()) || h.Close() == nil || f.closes.Load() != 1 {
			t.Fatal("lost or leaked close error")
		}
	})
	for name, change := range map[string]func(*c.DispatchReceipt){
		"provider scope":     func(r *c.DispatchReceipt) { r.OperationID = "other" },
		"peer":               func(r *c.DispatchReceipt) { r.PeerID = "other" },
		"target":             func(r *c.DispatchReceipt) { r.TargetDigest[0]++ },
		"effect":             func(r *c.DispatchReceipt) { r.EffectDigest[0]++ },
		"epoch":              func(r *c.DispatchReceipt) { r.AdmissionEpoch++ },
		"provider detail":    func(r *c.DispatchReceipt) { r.ProviderRef = "private detail" },
		"missing evidence":   func(r *c.DispatchReceipt) { r.EvidenceRef = "" },
		"unverified outcome": func(r *c.DispatchReceipt) { r.Status = "contained" },
		"writer spoof":       func(r *c.DispatchReceipt) { r.Binding.WriterID = "other" },
		"timestamp":          func(r *c.DispatchReceipt) { r.SourceTime = time.Time{} },
	} {
		t.Run("bad receipt "+name, func(t *testing.T) {
			f := newDispatchFixture(t)
			change(&f.receipt)
			if r, err := f.run(t); err == nil || !reflect.DeepEqual(r, c.DispatchReceipt{}) || f.writes.Load() != 1 || f.records.Load() != 0 {
				t.Fatal("accepted or leaked unbound receipt")
			}
		})
	}
}

// Encode the peer's expected wire bytes independently of the broker.
func fixtureTranscript(op, peer string, target, nonce [32]byte, challenge []byte) []byte {
	b := []byte("fartex/containment/writer-proof/v1\x00" + op + "\x00" + peer + "\x00")
	b = append(b, target[:]...)
	b = append(b, nonce[:]...)
	return append(b, challenge...)
}

func TestM6BrokerWriterProof(t *testing.T) {
	for name, challenge := range map[string][]byte{
		"missing": nil, "short": {1}, "long": bytes.Repeat([]byte{1}, 33), "zero": make([]byte, 32),
	} {
		t.Run(name, func(t *testing.T) {
			f := newDispatchFixture(t)
			f.challenge = challenge
			if _, err := f.run(t); err == nil || f.auths.Load() != 1 || len(f.signature) != 0 || f.writes.Load() != 0 {
				t.Fatal("malformed challenge received a writer proof")
			}
		})
	}
	f := newDispatchFixture(t)
	_, err := f.run(t)
	if ed25519.Verify(f.bound.WriterKey, f.challenge, f.signature) {
		t.Fatal("writer signed arbitrary peer bytes")
	}
	if err != nil || f.nonce == [32]byte{} {
		t.Fatal("missing canonical proof or nonce", err)
	}
	g := newDispatchFixture(t)
	g.writer, g.route.Binding.WriterKey = f.writer, f.bound.WriterKey
	if _, err := g.run(t); err != nil || g.nonce == f.nonce {
		t.Fatal("broker reused nonce for same operation and challenge", err)
	}
	i := f.facts.Intent
	valid := fixtureTranscript(i.OperationID, f.peer.PeerID, i.TargetDigest, f.nonce, f.challenge)
	if !ed25519.Verify(f.bound.WriterKey, valid, f.signature) {
		t.Fatal("noncanonical transcript")
	}
	for name, msg := range map[string][]byte{
		"prefix":          bytes.Replace(valid, []byte("v1"), []byte("v2"), 1),
		"other peer":      fixtureTranscript(i.OperationID, "dc2", i.TargetDigest, f.nonce, f.challenge),
		"other operation": fixtureTranscript(strings.Repeat("0", 64), f.peer.PeerID, i.TargetDigest, f.nonce, f.challenge),
		"other target":    fixtureTranscript(i.OperationID, f.peer.PeerID, [32]byte{9}, f.nonce, f.challenge),
		"other nonce":     fixtureTranscript(i.OperationID, f.peer.PeerID, i.TargetDigest, g.nonce, f.challenge),
		"other challenge": fixtureTranscript(i.OperationID, f.peer.PeerID, i.TargetDigest, f.nonce, bytes.Repeat([]byte{8}, 32)),
	} {
		if ed25519.Verify(f.bound.WriterKey, msg, f.signature) {
			t.Errorf("proof relayed to %s", name)
		}
	}
}

func TestM4BrokerDispatchErrors(t *testing.T) {
	for _, tc := range []struct {
		name       string
		peer, want error
	}{
		{"unresolved after send", errors.Join(errPrivateSource, c.ErrDispatchUnresolved), c.ErrDispatchUnresolved},
		{"refusal", errPrivateSource, errContainment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchFixture(t)
			f.dispatchErr = tc.peer // Even a plausible receipt must be discarded on error.
			h, err := f.open()
			if err != nil {
				t.Fatal(err)
			}
			defer h.Close()
			r, err := h.Dispatch(t.Context(), f.facts.Intent)
			if err != tc.want || !reflect.DeepEqual(r, c.DispatchReceipt{}) {
				t.Errorf("expected only %v, got %v", tc.want, err)
			}
			if _, err := h.Dispatch(t.Context(), f.facts.Intent); err != errContainment {
				t.Error("reused dispatch handle")
			}
			if _, err := f.run(t); err != errContainment || f.writes.Load() != 1 || f.records.Load() != 0 {
				t.Error("dispatch error permitted retry or acknowledgement")
			}
		})
	}
}

func TestM6BrokerOwnsReceipt(t *testing.T) {
	if _, ok := any((*fileStore)(nil)).(ContainmentRegistry); ok {
		t.Fatal("M2 collection store can serve as writer registry")
	}
	f := newDispatchFixture(t)
	if r, err := f.run(t); err != nil || f.records.Load() != 1 || !reflect.DeepEqual(f.recorded, r) {
		t.Fatal("broker did not commit exact acknowledgement", err)
	}
	f = newDispatchFixture(t)
	f.recordErr = errPrivateSource
	if r, err := f.run(t); err != errContainment || f.records.Load() != 1 || !reflect.DeepEqual(r, c.DispatchReceipt{}) {
		t.Fatal("broker returned uncommitted acknowledgement", err)
	}
	if _, err := f.run(t); err == nil || f.writes.Load() != 1 || f.records.Load() != 1 {
		t.Fatal("failed acknowledgement permitted retry")
	}
}
