package endpoint

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	c "github.com/oguzhanf/fartex/internal/containment"
)

func testKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func testInvite(t *testing.T, kind c.Kind, parent *c.Intent) (c.Intent, ed25519.PublicKey) {
	t.Helper()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := at.Add(5 * time.Minute)
	id := c.Identity{Kind: c.Endpoint, PeerID: "example-peer", ConfigDigest: [32]byte{1},
		Endpoint: c.EndpointIdentity{AssetID: "example-asset", ClientID: "C_0123456789abcdef", OSBuild: "10.0.22631",
			BootID: "example-boot", EnrolmentGeneration: 1, BootGeneration: 2}}
	target := c.TargetRef{Kind: c.Endpoint, ID: id.Endpoint.AssetID, Revision: 1}
	if kind == c.StopProcess {
		id.Kind = c.Process
		id.Process = c.ProcessIdentity{PID: 1234, StartID: "133700000000000000", RecoveryProfileID: "example-service", WorkloadDigest: [32]byte{7}}
		target.Kind, target.ID = c.Process, id.ProcessTargetID()
	}
	ref := c.DefinitionRef{Kind: kind, Direction: c.Apply, Platform: c.Windows, Version: 1}
	if parent != nil {
		ref.Direction = c.Recover
	}
	def, ok := c.Lookup(ref)
	if !ok {
		t.Fatal("missing Windows definition")
	}
	state := c.ObservedState{Target: target, Identity: id, ObservedAt: at, Control: def.Before, PathID: "example-path",
		ProtectRevision: 1, StateDigest: [32]byte{2}, ProtectionDigest: [32]byte{3}, EvidenceIDs: []string{"before"}, DependencyIDs: []string{"agent"}}
	if kind == c.IsolateHost {
		state.ExceptionIDs = []string{"management"}
	}
	in := c.PreviewInput{
		Proposal: c.ProposalInput{Definition: ref, Target: target, Reason: c.HarmfulPath, EvidenceIDs: state.EvidenceIDs},
		Observed: state, TenantID: "tenant", CaseID: "case", RequestID: "request", RequesterID: "requester", ProposalID: "proposal",
		Revision: 1, ProposalRevision: 1, AuthorityRevision: 1, CredentialRevision: 3,
		PolicyDigest: [32]byte{4}, CatalogueDigest: c.CatalogueDigest(), QualificationDigest: [32]byte{5},
		CreatedAt: at, ApprovalExpiresAt: end, DispatchExpiresAt: end, CaseExpiresAt: end, AuthorityExpiresAt: end, IdentityExpiresAt: end, CredentialExpiresAt: end,
	}
	if parent != nil {
		in.RequestID, in.ProposalID = "recovery", "recovery-proposal"
		in.Proposal.ParentOperationID, in.Proposal.Reason = parent.OperationID, c.OwnerClearance
		in.Clearance = c.RecoveryClearance{OwnerID: "asset-owner", ParentOperationID: parent.OperationID,
			ParentEffectDigest: parent.EffectDigest, ParentIdentity: id, IssuedAt: at, ExpiresAt: end}
	}
	p, err := c.BuildPreview(in)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := p.Digest()
	if err != nil {
		t.Fatal(err)
	}
	e := c.Execution{WorkerID: "executor", OperationID: c.OperationID(digest), LeaseGeneration: 1, StopGeneration: 7,
		JobID: "33333333-3333-4333-8333-333333333333", Incarnation: "44444444-4444-4444-8444-444444444444"}
	g := c.Grant{Preview: p, Approver: c.Actor{OperatorID: "approver", ReauthenticatedAt: at},
		RequesterDelegationRevision: 1, ApproverDelegationRevision: 2, OperationID: e.OperationID, JobID: e.JobID,
		Incarnation: e.Incarnation, StopGeneration: e.StopGeneration, ExpiresAt: end}
	if parent != nil {
		g.OwnerDelegationRevision = 3
	}
	key := testKey(t)
	g.SignedBinding, err = c.SignGrant(key, g)
	if err != nil {
		t.Fatal(err)
	}
	i := c.Intent{Execution: e, Grant: g, OperationID: e.OperationID, AdmissionEpoch: 1, SourceDeadline: at.Add(def.MaxAdmission)}
	i.EndpointNonce = [32]byte{42}
	i.TargetDigest, i.EffectDigest = c.IntentDigests(p, digest)
	return i, key.Public().(ed25519.PublicKey)
}

var errFixture = errors.New("synthetic refusal")

// Shared by replacement guards to simulate durable reservation across restart.
type journal struct {
	reserved     string
	owned        c.Intent
	failCommit   bool
	afterReserve func()
}

func (s *journal) Reserve(_ context.Context, i c.Intent) error {
	if s.reserved != "" || i.OperationID == s.owned.OperationID {
		return errFixture
	}
	if i.Grant.Preview.Definition.Ref.Direction == c.Recover {
		clearance := i.Grant.Preview.Input.Clearance
		if clearance.ParentOperationID != s.owned.OperationID || clearance.ParentEffectDigest != s.owned.EffectDigest ||
			clearance.ParentIdentity != s.owned.Grant.Preview.Input.Observed.Identity {
			return errFixture
		}
	} else if s.owned.OperationID != "" {
		return errFixture
	}
	s.reserved = i.OperationID
	if s.afterReserve != nil {
		s.afterReserve()
	}
	return nil
}

func (s *journal) Commit(_ context.Context, i c.Intent) error {
	if s.failCommit || s.reserved != i.OperationID {
		return errFixture
	}
	s.reserved, s.owned = "", i
	return nil
}

type machine struct {
	binding                                                c.DispatchBinding
	brokerCut                                              string
	dispatches, brokerCloses                               int
	beforeIsolate                                          func()
	duringDispatch, beforeAct                              func()
	redeemed                                               c.ObservedState
	guard                                                  Guard
	invite                                                 c.Intent
	local                                                  LocalState
	process                                                c.ProcessIdentity
	store                                                  *journal
	now                                                    time.Time
	afterRedeem                                            func(*c.Intent)
	gates, opens, closes, stops, isolates, removes, starts int
	protectedPID, checked, stopped, partial                bool
}

func fixture(t *testing.T, kind c.Kind, previous *machine) *machine {
	t.Helper()
	m := &machine{store: &journal{}}
	var parent *c.Intent
	if previous != nil {
		parent, m.store = &previous.invite, previous.store
	}
	i, pub := testInvite(t, kind, parent)
	m.invite, m.now = i, i.Grant.Preview.Input.CreatedAt.Add(time.Second)
	m.local = LocalState{Observed: i.Grant.Preview.Input.Observed, Management: true, PolicyPresent: previous != nil && kind == c.IsolateHost}
	m.process = m.local.Observed.Identity.Process
	key := testKey(t)
	m.guard = Guard{GrantKey: pub, Now: func() time.Time { return m.now }, Incarnation: i.Execution.Incarnation,
		Host: m, Store: m.store, Restarter: m, Credential: key,
		Exchange: &Exchange{Gate: m, Broker: m, Key: key.Public().(ed25519.PublicKey), Identity: m.local.Observed.Identity,
			Generation: i.Execution.StopGeneration, Incarnation: i.Execution.Incarnation}}
	m.binding = c.DispatchBinding{WriterID: "writer", ExecutorID: i.Execution.WorkerID, CredentialRevision: i.Grant.Preview.Input.CredentialRevision,
		WriterKey: testKey(t).Public().(ed25519.PublicKey), ExecutorKey: testKey(t).Public().(ed25519.PublicKey)}
	return m
}

type fakeHandle struct{ host *machine }

func (m *machine) OpenContainment(_ context.Context, e c.Execution) (broker.ContainmentHandle, error) {
	if e != m.invite.Execution || m.gates != 1 || m.brokerCut == "open" {
		return nil, errFixture
	}
	return fakeHandle{m}, nil
}

func (h fakeHandle) Dispatch(_ context.Context, i c.Intent) (c.DispatchReceipt, error) {
	m := h.host
	m.dispatches++
	if m.duringDispatch != nil {
		m.duringDispatch()
	}
	if m.brokerCut == "dispatch" || i.OperationID != m.invite.OperationID || i.SourceDeadline == m.invite.SourceDeadline {
		return c.DispatchReceipt{}, errFixture
	}
	r := c.DispatchReceipt{Status: c.ReceiptAcknowledged, ProviderRef: "flow", EvidenceRef: "evidence",
		PeerID: m.local.Observed.Identity.PeerID, SourceTime: m.now, OperationID: i.OperationID,
		TargetDigest: i.TargetDigest, EffectDigest: i.EffectDigest, AdmissionEpoch: i.AdmissionEpoch, Binding: m.binding}
	if m.brokerCut == "bad receipt" {
		r.EffectDigest[0]++
	}
	if m.brokerCut == "old receipt" {
		r.SourceTime = m.now.Add(-time.Microsecond)
	}
	if m.brokerCut == "future receipt" {
		r.SourceTime = m.now.Add(time.Microsecond)
	}
	return r, nil
}

func (h fakeHandle) Close() error {
	h.host.brokerCloses++
	if h.host.brokerCut == "close" {
		return errFixture
	}
	return nil
}

func (m *machine) RedeemContainment(_ context.Context, i c.Intent, local c.ObservedState, signature []byte) (c.Intent, error) {
	m.gates++
	m.redeemed = local
	digest, err := c.EndpointProofDigest(i, local)
	if m.stopped || m.gates > 1 || i.EndpointNonce != m.invite.EndpointNonce || err != nil ||
		!ed25519.Verify(m.guard.Exchange.Key, digest[:], signature) {
		return c.Intent{}, errFixture
	}
	i.EndpointNonce = [32]byte{}
	i.SourceDeadline = m.now.Add(i.Grant.Preview.Definition.MaxCompletion)
	if m.afterRedeem != nil {
		m.afterRedeem(&i)
	}
	return i, nil
}

func (m *machine) Inspect(context.Context) (LocalState, error) { return m.local, nil }
func (m *machine) unchanged(expected LocalState) bool {
	if m.beforeAct != nil {
		m.beforeAct()
	}
	return expected.matches(m.local)
}
func (m *machine) Isolate(_ context.Context, expected LocalState) error {
	if m.beforeIsolate != nil {
		m.beforeIsolate()
	}
	if !m.unchanged(expected) {
		return errFixture
	}
	m.isolates++
	if m.partial {
		return errFixture
	}
	return nil
}
func (m *machine) Remove(_ context.Context, expected LocalState) error {
	if !m.unchanged(expected) {
		return errFixture
	}
	m.removes++
	return nil
}
func (m *machine) Restart(_ context.Context, profile string, expected LocalState) error {
	if !m.unchanged(expected) || profile != m.process.RecoveryProfileID {
		return errFixture
	}
	m.starts++
	return nil
}
func (m *machine) OpenProcess(_ context.Context, pid uint32) (ProcessHandle, error) {
	m.opens++
	if pid != m.invite.Grant.Preview.Input.Observed.Identity.Process.PID {
		return nil, errFixture
	}
	return m, nil
}
func (m *machine) Identity() (c.ProcessIdentity, bool, error) {
	m.checked = true
	return m.process, m.protectedPID, nil
}
func (m *machine) TerminateAndWait(_ context.Context, expected c.ProcessIdentity) error {
	if !m.checked || m.closes != 0 || expected != m.process || m.protectedPID {
		return errFixture
	}
	m.stops++
	return nil
}
func (m *machine) Close() error { m.closes++; return nil }
func (m *machine) writes() int  { return m.isolates + m.removes + m.stops + m.starts }

func (m *machine) refuse(t *testing.T) {
	t.Helper()
	r, err := m.guard.Apply(t.Context(), m.invite)
	if err == nil || r.Status != "" || m.writes() != 0 || m.opens != m.closes {
		t.Fatalf("unsafe delivery status=%q err=%v writes=%d handles=%d/%d", r.Status, err, m.writes(), m.opens, m.closes)
	}
}

func (m *machine) apply(t *testing.T) {
	t.Helper()
	r, err := m.guard.Apply(t.Context(), m.invite)
	if err != nil || r.Status != c.ReceiptAcknowledged || r.OperationID != m.invite.OperationID ||
		m.gates != 1 || m.writes() != 1 || m.store.owned.OperationID != m.invite.OperationID {
		t.Fatalf("bad delivery status=%q err=%v redemptions=%d writes=%d", r.Status, err, m.gates, m.writes())
	}
}

// Present the enrolled public key but sign with a different private key.
type invalidProof struct {
	ed25519.PrivateKey
	claimed ed25519.PublicKey
}

func (p invalidProof) Public() crypto.PublicKey { return p.claimed }

func TestM6EndpointRefusesStaleDelivery(t *testing.T) {
	for _, cut := range []string{"open", "dispatch", "bad receipt", "old receipt", "future receipt", "close"} {
		t.Run("broker "+cut, func(t *testing.T) {
			m := fixture(t, c.IsolateHost, nil)
			m.brokerCut = cut
			m.refuse(t)
			want := 1
			if cut == "open" {
				want = 0
			}
			if m.gates != 1 || m.dispatches != want || m.brokerCloses != want {
				t.Fatalf("unexpected broker lifecycle gates=%d dispatches=%d closes=%d", m.gates, m.dispatches, m.brokerCloses)
			}
		})
	}
	t.Run("direct redemption rechecks protection", func(t *testing.T) {
		m := fixture(t, c.IsolateHost, nil)
		m.local.Protected = true
		echo := m.invite.Grant.Preview.Input.Observed
		final, err := m.guard.Redeem(t.Context(), m.invite, echo)
		if err == nil || final.OperationID != "" || m.gates != 0 || m.writes() != 0 {
			t.Fatal("echoed approval bypassed live host protection")
		}
	})
	t.Run("gate rejects duplicate in same session", func(t *testing.T) {
		m := fixture(t, c.IsolateHost, nil)
		m.apply(t)
		r, err := m.guard.Apply(t.Context(), m.invite)
		if err == nil || r.Status != "" || m.gates != 2 || m.writes() != 1 || m.isolates != 1 {
			t.Fatal("duplicate invitation must fail at the gate without another write")
		}
	})
	for name, change := range map[string]func(*machine){
		"expired":                func(m *machine) { m.now = m.invite.SourceDeadline },
		"bad signature":          func(m *machine) { m.invite.Grant.SignedBinding[0] ^= 1 },
		"wrong grant key":        func(m *machine) { m.guard.GrantKey = m.guard.Exchange.Key },
		"unrelated grant key":    func(m *machine) { m.guard.GrantKey = testKey(t).Public().(ed25519.PublicKey) },
		"missing nonce":          func(m *machine) { m.invite.EndpointNonce = [32]byte{} },
		"foreign incarnation":    func(m *machine) { m.guard.Incarnation = "55555555-5555-4555-8555-555555555555" },
		"foreign exchange":       func(m *machine) { m.guard.Exchange.Incarnation = "55555555-5555-4555-8555-555555555555" },
		"missing credential":     func(m *machine) { m.guard.Credential = nil },
		"invalid credential":     func(m *machine) { m.guard.Credential = testKey(t) },
		"invalid proof":          func(m *machine) { m.guard.Credential = invalidProof{testKey(t), m.guard.Exchange.Key} },
		"unregistered key":       func(m *machine) { m.guard.Exchange.Key = nil },
		"another endpoint":       func(m *machine) { m.guard.Exchange.Identity.Endpoint.ClientID = "other" },
		"old generation":         func(m *machine) { m.guard.Exchange.Generation++ },
		"changed boot":           func(m *machine) { m.local.Observed.Identity.Endpoint.BootGeneration++ },
		"re-enrolled":            func(m *machine) { m.local.Observed.Identity.Endpoint.EnrolmentGeneration++ },
		"changed policy":         func(m *machine) { m.local.Observed.StateDigest[0]++ },
		"changed target":         func(m *machine) { m.local.Observed.Target.Revision++ },
		"changed control":        func(m *machine) { m.local.Observed.Control = "other" },
		"protected endpoint":     func(m *machine) { m.local.Protected = true },
		"pre-existing isolation": func(m *machine) { m.local.PolicyPresent = true },
		"blocked management":     func(m *machine) { m.local.Management = false },
		"missing journal":        func(m *machine) { m.guard.Store = nil },
		"missing broker":         func(m *machine) { m.guard.Exchange.Broker = nil },
		"no authority":           func(m *machine) { m.guard.Exchange = nil },
		"wrong effect":           func(m *machine) { m.invite.EffectDigest[0]++ },
	} {
		t.Run(name, func(t *testing.T) {
			m := fixture(t, c.IsolateHost, nil)
			change(m)
			m.refuse(t)
			if m.gates != 0 {
				t.Fatal("invalid delivery reached final admission")
			}
		})
	}
	for name, change := range map[string]func(*machine){
		"stop won":   func(m *machine) { m.stopped = true },
		"agent lost": func(m *machine) { m.afterRedeem = func(*c.Intent) { m.local.Management = false } },
		"boot changed at gate": func(m *machine) {
			m.afterRedeem = func(*c.Intent) { m.local.Observed.Identity.Endpoint.BootID = "replacement" }
		},
		"policy changed at gate":       func(m *machine) { m.afterRedeem = func(*c.Intent) { m.local.PolicyPresent = true } },
		"policy changed after reserve": func(m *machine) { m.store.afterReserve = func() { m.local.PolicyPresent = true } },
		"substituted admission":        func(m *machine) { m.afterRedeem = func(i *c.Intent) { i.TargetDigest[0]++ } },
		"nonce on final":               func(m *machine) { m.afterRedeem = func(i *c.Intent) { i.EndpointNonce = m.invite.EndpointNonce } },
		"deadline elapsed":             func(m *machine) { m.afterRedeem = func(i *c.Intent) { m.now = i.SourceDeadline } },
	} {
		t.Run(name, func(t *testing.T) {
			m := fixture(t, c.IsolateHost, nil)
			change(m)
			m.refuse(t)
			if m.gates != 1 {
				t.Fatal("did not exercise redemption")
			}
		})
	}
	for _, cut := range []string{"duplicate", "partial isolation", "lost durable receipt"} {
		t.Run(cut, func(t *testing.T) {
			m := fixture(t, c.IsolateHost, nil)
			m.partial, m.store.failCommit = cut == "partial isolation", cut == "lost durable receipt"
			if cut == "duplicate" {
				m.apply(t)
			} else if r, err := m.guard.Apply(t.Context(), m.invite); err == nil || r.Status != "" {
				t.Fatal("uncertain isolation acknowledged")
			}
			if m.isolates != 1 {
				t.Fatal("did not reach provider")
			}
			m.refuseReplay(t)
		})
	}
	m := fixture(t, c.IsolateHost, nil)
	m.apply(t)
	recovery := fixture(t, c.IsolateHost, m)
	recovery.apply(t)
	if recovery.removes != 1 {
		t.Fatal("expected removal of owned isolation")
	}
	foreign := fixture(t, c.IsolateHost, m)
	foreign.store.owned = c.Intent{}
	foreign.refuse(t)
}

func (m *machine) refuseReplay(t *testing.T) {
	t.Helper()
	restarted := fixture(t, m.invite.Grant.Preview.Definition.Ref.Kind, nil)
	restarted.store, restarted.guard.Store = m.store, m.store
	restarted.invite, restarted.guard.GrantKey = m.invite, m.guard.GrantKey
	restarted.refuse(t)
}

func TestM6EndpointStopsExactProcess(t *testing.T) {
	t.Run("replacement before stop", func(t *testing.T) {
		m := fixture(t, c.StopProcess, nil)
		m.local.Replacement = true
		m.refuse(t)
		if m.gates != 0 || m.opens != 0 {
			t.Fatal("replacement reached redemption or process access")
		}
	})
	for name, change := range map[string]func(*machine){
		"PID drift":              func(m *machine) { m.process.PID++ },
		"reused PID":             func(m *machine) { m.process.StartID = "later" },
		"wrong executable":       func(m *machine) { m.process.WorkloadDigest[0]++ },
		"protected PID":          func(m *machine) { m.protectedPID = true },
		"wrong recovery profile": func(m *machine) { m.process.RecoveryProfileID = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			m := fixture(t, c.StopProcess, nil)
			change(m)
			m.refuse(t)
			if m.opens != 1 || !m.checked {
				t.Fatal("did not inspect the process handle")
			}
		})
	}
	m := fixture(t, c.StopProcess, nil)
	m.apply(t)
	if m.opens != 1 || m.closes != 1 || m.stops != 1 {
		t.Fatal("stop must inspect, terminate and wait through one handle")
	}
	m.refuseReplay(t)
	replacement := fixture(t, c.StopProcess, m)
	replacement.local.Replacement = true
	replacement.refuse(t)
	clean := fixture(t, c.StopProcess, m)
	clean.apply(t)
	if clean.starts != 1 || clean.opens != 0 {
		t.Fatal("clean restart requires only the approved recovery capability")
	}
	foreign := fixture(t, c.StopProcess, m)
	foreign.store.owned = c.Intent{}
	foreign.refuse(t)
}

func TestM6EndpointHostObservation(t *testing.T) {
	m := fixture(t, c.IsolateHost, nil)
	preview := m.invite.Grant.Preview.Input.Observed
	// The guard cannot observe the registry's custody or policy metadata.
	m.local.Observed = c.ObservedState{Target: preview.Target, Identity: preview.Identity, Control: preview.Control,
		StateDigest: preview.StateDigest, ObservedAt: m.now, EvidenceIDs: []string{"local-read"}}
	m.apply(t)
	if !reflect.DeepEqual(m.redeemed, m.local.Observed) || m.store.owned.EndpointNonce != [32]byte{} {
		t.Fatal("gate must receive the signed host read and consume the challenge")
	}
}

func TestM6EndpointChallengeLifetime(t *testing.T) {
	m := fixture(t, c.IsolateHost, nil)
	f := c.DispatchFacts{Intent: m.invite, Now: m.now, GrantKey: m.guard.GrantKey, LeaseUntil: m.invite.SourceDeadline}
	validate := func() error { return c.ValidateDispatchFacts(m.invite.Execution, f) }
	wire, err := json.Marshal(f.Intent)
	if err != nil || !bytes.Contains(wire, []byte(`"EndpointNonce":`)) || validate() != nil {
		t.Fatal("valid invitation rejected or omitted the challenge")
	}
	f.Intent.EndpointNonce = [32]byte{}
	if validate() == nil {
		t.Fatal("accepted invitation without server challenge")
	}
	f.AdmittedAt = m.now
	wire, err = json.Marshal(f.Intent)
	if err != nil || bytes.Contains(wire, []byte(`"EndpointNonce":`)) || validate() != nil {
		t.Fatal("final admission must retain the ledger wire shape")
	}
	f.Intent.EndpointNonce = m.invite.EndpointNonce
	if validate() == nil {
		t.Fatal("accepted final admission with reusable challenge")
	}
}

func TestM6EndpointExchangeRefusesDrift(t *testing.T) {
	m := fixture(t, c.IsolateHost, nil)
	for _, scenario := range []string{"changed state", "swapped observation", "swapped nonce"} {
		t.Run(scenario, func(t *testing.T) {
			i, local := m.invite, m.local.Observed
			if scenario == "changed state" {
				local.StateDigest[0]++
			}
			digest, err := c.EndpointProofDigest(i, local)
			if err != nil {
				t.Fatal(err)
			}
			sig := ed25519.Sign(m.guard.Credential.(ed25519.PrivateKey), digest[:])
			switch scenario {
			case "swapped observation":
				local.ObservedAt = m.now
			case "swapped nonce":
				i.EndpointNonce[0]++
			}
			if _, err := m.guard.Exchange.redeem(t.Context(), i, local, sig); err == nil || m.gates != 0 {
				t.Fatal("exchange forwarded an unbound observation")
			}
		})
	}
}

func TestM6EndpointNilContext(t *testing.T) {
	var ctx context.Context
	m := fixture(t, c.IsolateHost, nil)
	h := &countedHandle{}
	final := m.invite
	final.EndpointNonce = [32]byte{}
	if _, err := (&Adapter{Handle: h}).Dispatch(ctx, final); err == nil || h.calls != 0 {
		t.Fatal("nil context reached broker")
	}
	if _, err := m.guard.Redeem(ctx, m.invite, m.local.Observed); err == nil {
		t.Fatal("redeemed with nil context")
	}
	if _, err := m.guard.Apply(ctx, m.invite); err == nil || m.gates != 0 || m.writes() != 0 {
		t.Fatal("nil context reached gate or host mutation")
	}
}

func TestM6EndpointCompareAtAct(t *testing.T) {
	for _, tc := range []struct {
		name     string
		kind     c.Kind
		recovery bool
		change   func(*machine)
	}{
		{"isolate", c.IsolateHost, false, func(m *machine) { m.local.PolicyPresent = true }},
		{"remove", c.IsolateHost, true, func(m *machine) { m.local.Observed.StateDigest[0]++ }},
		{"restart", c.StopProcess, true, func(m *machine) { m.local.Replacement = true }},
		{"protection", c.IsolateHost, false, func(m *machine) { m.local.Protected = true }},
		{"management", c.IsolateHost, false, func(m *machine) { m.local.Management = false }},
	} {
		for _, stage := range []string{"dispatch", "act"} {
			t.Run(tc.name+"/"+stage, func(t *testing.T) {
				m := fixture(t, tc.kind, nil)
				if tc.recovery {
					m.apply(t)
					m = fixture(t, tc.kind, m)
				}
				changed := false
				change := func() { changed = true; tc.change(m) }
				if stage == "dispatch" {
					m.duringDispatch = change
				} else {
					m.beforeAct = change
				}
				m.refuse(t)
				if !changed || m.dispatches != 1 || m.store.reserved != m.invite.OperationID {
					t.Fatal("missing mutation boundary check or lost reservation")
				}
			})
		}
	}
}
