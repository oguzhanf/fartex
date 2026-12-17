package executor

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	c "github.com/oguzhanf/fartex/internal/containment"
)

var errCut = errors.New("provider diagnostic canary")

// Restart drops the worker. The ledger, single-effect source and independent
// signed observations survive in separate fixture state.
type dispatchFixture struct {
	mu                                                       sync.Mutex
	cut                                                      string
	exec                                                     c.Execution
	grant                                                    c.Grant
	public                                                   ed25519.PublicKey
	observer                                                 ed25519.PrivateKey
	binding                                                  c.DispatchBinding
	now                                                      time.Time
	claimed, stopped, started, ambiguous                     bool
	applied                                                  string
	control                                                  bool
	intent, final                                            c.Intent
	receipt                                                  c.DispatchReceipt
	verdict                                                  c.Verdict
	inspections, opens, deliveries, changes, closes, reports int
	hold, resume                                             chan struct{}
}

func fixtureKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func newDispatchFixture(t *testing.T, windows bool) *dispatchFixture {
	t.Helper()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := at.Add(5 * time.Minute)
	ref := c.DefinitionRef{Kind: c.DisableAccount, Direction: c.Apply, Platform: c.ADDS, Version: 1}
	target := c.TargetRef{ID: "11111111-1111-4111-8111-111111111111", Revision: 1, Kind: c.Directory}
	id := c.Identity{Kind: c.Directory, PeerID: "peer", ConfigDigest: [32]byte{1}, Directory: c.DirectoryIdentity{
		ObjectID: target.ID, DomainGUID: "22222222-2222-4222-8222-222222222222", SID: "S-1-5-21-1-2-3-1001", ScopeID: "scope"}}
	state := c.ObservedState{Control: "account_enabled", ReplicaIDs: []string{"replica"}, RelyingServiceIDs: []string{"service"}}
	if windows {
		ref.Kind, ref.Platform = c.IsolateHost, c.Windows
		target.Kind, target.ID = c.Endpoint, "asset"
		id.Kind, id.Directory = c.Endpoint, c.DirectoryIdentity{}
		id.Endpoint = c.EndpointIdentity{AssetID: target.ID, ClientID: "client", OSBuild: "build", BootID: "boot", EnrolmentGeneration: 1, BootGeneration: 1}
		state = c.ObservedState{Control: "path_reachable", ExceptionIDs: []string{"management"}}
	}
	state.Target, state.Identity, state.ObservedAt = target, id, at
	state.StateDigest, state.ProtectionDigest = [32]byte{2}, [32]byte{3}
	state.PathID, state.ProtectRevision = "path", 1
	state.EvidenceIDs, state.DependencyIDs = []string{"before"}, []string{"dependency"}
	p, err := c.BuildPreview(c.PreviewInput{
		Proposal: c.ProposalInput{Definition: ref, Target: target, Reason: c.HarmfulPath, EvidenceIDs: state.EvidenceIDs},
		Observed: state, TenantID: "tenant", CaseID: "case", RequestID: "request", RequesterID: "requester", ProposalID: "proposal",
		Revision: 1, ProposalRevision: 1, AuthorityRevision: 1, CredentialRevision: 3,
		PolicyDigest: [32]byte{4}, CatalogueDigest: c.CatalogueDigest(), QualificationDigest: [32]byte{5},
		CreatedAt: at, ApprovalExpiresAt: end, DispatchExpiresAt: end, CaseExpiresAt: end, AuthorityExpiresAt: end, IdentityExpiresAt: end, CredentialExpiresAt: end,
	})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := p.Digest()
	if err != nil {
		t.Fatal(err)
	}
	e := c.Execution{OperationID: c.OperationID(digest), JobID: "33333333-3333-4333-8333-333333333333", WorkerID: "executor",
		LeaseGeneration: 1, Incarnation: "44444444-4444-4444-8444-444444444444", StopGeneration: 7}
	pub, key := fixtureKey(t)
	g := c.Grant{Preview: p, Approver: c.Actor{OperatorID: "approver", ReauthenticatedAt: at},
		RequesterDelegationRevision: 1, ApproverDelegationRevision: 2, OperationID: e.OperationID, JobID: e.JobID,
		Incarnation: e.Incarnation, StopGeneration: e.StopGeneration, ExpiresAt: end}
	g.SignedBinding, err = c.SignGrant(key, g)
	if err != nil {
		t.Fatal(err)
	}
	writer, _ := fixtureKey(t)
	executor, _ := fixtureKey(t)
	_, observer := fixtureKey(t)
	return &dispatchFixture{exec: e, grant: g, public: pub, observer: observer, now: at.Add(time.Second),
		binding: c.DispatchBinding{WriterID: "writer", ExecutorID: e.WorkerID, WriterKey: writer, ExecutorKey: executor, CredentialRevision: 3}}
}

func (f *dispatchFixture) worker() *Worker {
	return &Worker{WorkerID: "executor", Ledger: f, Inspector: f, Broker: f,
		Reconciler: &ObservationService{Ledger: f, Observer: f}}
}

func (f *dispatchFixture) ClaimContainment(_ context.Context, _ string) (c.Execution, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.claimed || f.stopped {
		return c.Execution{}, false, nil
	}
	f.claimed = true
	return f.exec, true, nil
}

func (f *dispatchFixture) LoadContainmentGrant(_ context.Context, _ c.Execution) (c.Grant, error) {
	return f.grant, nil
}

func (f *dispatchFixture) ContainmentDispatchFacts(_ context.Context, e c.Execution) (c.DispatchFacts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopped || e != f.exec {
		return c.DispatchFacts{}, errCut
	}
	i := f.intent
	if i.OperationID == "" {
		i = c.Intent{Execution: e, Grant: f.grant, OperationID: e.OperationID}
	}
	out := c.DispatchFacts{Intent: i, GrantKey: f.public, Now: f.now, LeaseUntil: f.grant.Preview.Input.CreatedAt.Add(30 * time.Second),
		AdmittedAt: f.final.AdmittedAt, Started: f.started, Current: f.grant.Preview.Input.Observed}
	if f.cut == "empty optional refs" {
		out.Current.ExceptionIDs = []string{}
	}
	if f.cut == "rotation" && f.opens > 0 || f.cut == "after admission key" && f.intent.OperationID != "" {
		out.GrantKey = f.binding.WriterKey
	}
	if f.cut == "after admission signature" && f.intent.OperationID != "" {
		out.Intent.Grant.SignedBinding = make([]byte, ed25519.SignatureSize)
	}
	if f.cut == "stop before delivery" && f.opens > 0 {
		f.stopped = true
		return c.DispatchFacts{}, errCut
	}
	return out, nil
}

func (f *dispatchFixture) Current(_ context.Context, ref c.TargetRef, def c.DefinitionRef) (c.ObservedState, error) {
	f.mu.Lock()
	f.inspections++
	block := f.cut == "old lease" && f.inspections == 1
	f.mu.Unlock()
	if block {
		close(f.hold)
		<-f.resume
	}
	o := f.grant.Preview.Input.Observed
	if ref != o.Target || def != f.grant.Preview.Definition.Ref || f.cut == "before intent" {
		return c.ObservedState{}, errCut
	}
	if f.cut == "stale" {
		o.Identity.PeerID = "replacement"
	}
	if f.cut == "future" {
		o.ObservedAt = f.now.Add(time.Microsecond)
	}
	if f.cut == "unregistered evidence" {
		o.EvidenceIDs = []string{"different-record"}
	}
	if f.cut == "empty optional refs" {
		o.ExceptionIDs = []string{}
	}
	return o, nil
}

func (f *dispatchFixture) AdmitContainment(_ context.Context, e c.Execution, _ c.ObservedState) (c.Intent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e != f.exec || f.stopped || f.intent.OperationID != "" {
		return c.Intent{}, errCut
	}
	p := f.grant.Preview
	d, _ := p.Digest()
	i := c.Intent{Grant: f.grant, Execution: e, OperationID: e.OperationID, AdmissionEpoch: int64(e.LeaseGeneration)}
	i.TargetDigest, i.EffectDigest = c.IntentDigests(p, d)
	if p.Definition.TargetKind == c.Directory {
		i.SourceDeadline = f.now.Add(p.Definition.MaxCompletion)
		f.final = i
		f.final.AdmittedAt = f.now
	} else {
		i.EndpointNonce = [32]byte{1}
		i.SourceDeadline = f.now.Add(p.Definition.MaxAdmission)
	}
	f.intent = i
	switch f.cut {
	case "after intent":
		return c.Intent{}, errCut
	case "effect":
		i.EffectDigest[0] ^= 1
	case "target":
		i.TargetDigest[0] ^= 1
	case "deadline":
		i.SourceDeadline = i.SourceDeadline.Add(time.Second)
	case "incarnation":
		i.Execution.Incarnation = "other"
	}
	return i, nil
}

func (f *dispatchFixture) LoadContainmentIntent(_ context.Context, e c.Execution) (c.Intent, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.final, e == f.exec && f.final.OperationID != "", nil
}

func (f *dispatchFixture) OpenContainment(_ context.Context, e c.Execution) (broker.ContainmentHandle, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opens++
	if f.cut == "nil handle" {
		return (*dispatchFixture)(nil), errCut
	}
	if e != f.exec || f.cut == "failed open" {
		return f, errCut
	}
	return f, nil
}

func (f *dispatchFixture) Dispatch(_ context.Context, i c.Intent) (c.DispatchReceipt, error) {
	f.mu.Lock()
	f.deliveries++
	block := f.cut == "duplicate" && f.deliveries == 1
	f.mu.Unlock()
	if block {
		close(f.hold)
		<-f.resume
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !reflect.DeepEqual(i, f.intent) || f.started || f.stopped {
		return c.DispatchReceipt{}, errCut
	}
	if f.final.AdmittedAt.IsZero() {
		return c.DispatchReceipt{}, errCut
	}
	f.begin()
	r, err := f.sourceReceipt(i)
	if err != nil || f.cut == "receipt failure" {
		return c.DispatchReceipt{}, errCut
	}
	if c.ValidateDispatchReceipt(f.final, r) == nil && reflect.DeepEqual(r.Binding, f.binding) {
		f.receipt = r // broker commits before returning to the worker
	}
	return r, nil
}

func (f *dispatchFixture) begin() {
	f.started = true // broker's durable, unique consumption
	f.final.WriterID = f.binding.WriterID
	f.final.ObserverID = "observer"
	f.final.ObserverGeneration = "55555555-5555-4555-8555-555555555555"
	f.final.ObserverKey = f.observer.Public().(ed25519.PublicKey)
}

func (f *dispatchFixture) sourceReceipt(i c.Intent) (c.DispatchReceipt, error) {
	f.sourceApply(i.OperationID)
	if f.cut == "stop during dispatch" {
		f.stopped = true
	}
	if f.cut == "after write" {
		return c.DispatchReceipt{}, errCut
	}
	r := c.DispatchReceipt{ProviderRef: "source", EvidenceRef: "receipt", OperationID: i.OperationID,
		Status: c.ReceiptAcknowledged, SourceTime: f.now.Add(time.Second), TargetDigest: i.TargetDigest, EffectDigest: i.EffectDigest,
		AdmissionEpoch: i.AdmissionEpoch, PeerID: i.Grant.Preview.Input.Observed.Identity.PeerID, Binding: f.binding}
	switch f.cut {
	case "foreign receipt":
		r.OperationID = "other"
	case "foreign executor":
		r.Binding.ExecutorID = "other"
	case "writer substitution":
		r.Binding.WriterID = "other"
	case "shared key":
		r.Binding.WriterKey = r.Binding.ExecutorKey
	}
	return r, nil
}

// The synthetic provider remembers its operation key even across an
// out-of-band administrative change. This is independent of broker Begin.
func (f *dispatchFixture) sourceApply(op string) {
	if !f.ambiguous && op == f.applied {
		return
	}
	f.applied, f.control = op, true
	f.changes++
}

func (f *dispatchFixture) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closes++
	if f.cut == "during close" {
		return errCut
	}
	return nil
}

func (f *dispatchFixture) RecordContainmentDispatch(_ context.Context, e c.Execution, r c.DispatchReceipt) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e != f.exec || f.cut == "receipt failure" {
		return errCut
	}
	f.receipt = r
	return nil
}

func (f *dispatchFixture) Observe(_ context.Context, i c.Intent) (c.Observation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cut == "after receipt" || !f.started || !reflect.DeepEqual(i, f.final) {
		return c.Observation{}, errCut
	}
	p := i.Grant.Preview.Input
	at := f.now.Add(2 * time.Second)
	o := c.Observation{TenantID: p.TenantID, CaseID: p.CaseID, PathID: p.Observed.PathID, OperationID: i.OperationID,
		AdmissionEpoch: i.AdmissionEpoch, TargetDigest: i.TargetDigest, EffectDigest: i.EffectDigest, Identity: p.Observed.Identity,
		ObserverID: i.ObserverID, ObserverGeneration: i.ObserverGeneration, ArtifactRevision: 1, ProfileRevision: 1,
		SourceTime: at, ObservedAt: at, EvidenceIDs: []string{"independent"}, EvidenceDigests: [][32]byte{{9}}}
	o.Controls, o.Effects, _ = c.RequiredObservationChecks(i)
	if f.changes == 1 && f.control && !f.ambiguous {
		for j := range o.Controls {
			o.Controls[j].Result = c.CheckPass
		}
		for j := range o.Effects {
			o.Effects[j].Result = c.CheckPass
		}
	}
	if f.cut == "cross operation" {
		o.OperationID = "other"
	}
	return c.SignObservation(o, f.observer)
}

func (f *dispatchFixture) RecordContainmentObservation(_ context.Context, o c.Observation) (c.Verdict, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reports++
	v, err := c.EvaluateEffect(f.final, o, o.ObservedAt)
	f.verdict = v
	return v, err
}

func TestM6EndpointWorkerCannotRedeemOrResume(t *testing.T) {
	f := newDispatchFixture(t, true)
	w := f.worker()
	if claimed, err := w.RunOne(t.Context()); !claimed || !errors.Is(err, ErrDispatch) ||
		f.inspections != 0 || f.intent.OperationID != "" || f.final.OperationID != "" ||
		f.started || f.opens != 0 || f.deliveries != 0 || f.changes != 0 {
		t.Fatal("worker redeemed or dispatched without a proof from the enrolled endpoint")
	}

	// Even a committed final admission cannot stand in for the live guard,
	// its local reservation and last host check.
	f = newDispatchFixture(t, true)
	i, err := f.AdmitContainment(t.Context(), f.exec, f.grant.Preview.Input.Observed)
	if err != nil {
		t.Fatal(err)
	}
	i.EndpointNonce = [32]byte{}
	i.SourceDeadline = f.now.Add(i.Grant.Preview.Definition.MaxCompletion)
	f.intent, f.final = i, i
	f.final.AdmittedAt = f.now
	facts, err := f.ContainmentDispatchFacts(t.Context(), f.exec)
	if err != nil || c.ValidateDispatchFacts(f.exec, facts) != nil {
		t.Fatal("fixture must supply a valid final admission")
	}
	if err := f.worker().ResumeUndelivered(t.Context(), f.exec); !errors.Is(err, ErrDispatch) ||
		f.started || f.opens != 0 || f.deliveries != 0 || f.changes != 0 {
		t.Fatal("worker resumed endpoint dispatch outside the enrolled guard")
	}
}

func TestM6DispatchInvalidDependenciesAndResume(t *testing.T) {
	t.Run("empty optional refs", func(t *testing.T) {
		f := newDispatchFixture(t, false)
		f.cut = "empty optional refs"
		if _, err := f.worker().RunOne(t.Context()); err != nil || !f.verdict.Contained {
			t.Fatal("empty optional registry list changed the canonical preview", err)
		}
	})
	for _, cut := range []string{"stale", "future", "expired lease", "wrong key", "unregistered evidence"} {
		t.Run(cut, func(t *testing.T) {
			f := newDispatchFixture(t, false)
			f.cut = "after intent"
			if _, err := f.worker().RunOne(t.Context()); err == nil || f.final.AdmittedAt.IsZero() {
				t.Fatal("expected lost final admission")
			}
			f.cut = cut
			switch cut {
			case "expired lease":
				f.now = f.grant.Preview.Input.CreatedAt.Add(30 * time.Second)
			case "wrong key":
				f.public = f.binding.WriterKey
			}
			if err := f.worker().ResumeUndelivered(t.Context(), f.exec); err == nil || f.opens != 0 || f.started {
				t.Fatal("resumed despite invalid preflight or authority")
			}
		})
	}
	for _, cut := range []string{"ledger", "inspector", "broker", "reconciler", "nil handle"} {
		t.Run(cut, func(t *testing.T) {
			f := newDispatchFixture(t, false)
			f.cut = cut
			w := f.worker()
			var missing *dispatchFixture
			switch cut {
			case "ledger":
				w.Ledger = missing
			case "inspector":
				w.Inspector = missing
			case "broker":
				w.Broker = missing
			case "reconciler":
				w.Reconciler = (*ObservationService)(nil)
			}
			if _, err := w.RunOne(t.Context()); err == nil || f.started || f.changes != 0 {
				t.Fatal("unavailable dependency allowed dispatch")
			}
		})
	}
}

func TestM6DispatchCrashAndRetry(t *testing.T) {
	for _, cut := range []string{"before intent", "after intent", "after write", "receipt failure", "after receipt", "during close"} {
		t.Run(cut, func(t *testing.T) {
			f := newDispatchFixture(t, false)
			f.cut = cut
			ctx := t.Context()
			worked, err := f.worker().RunOne(ctx)
			if !worked || err == nil || strings.Contains(err.Error(), errCut.Error()) {
				t.Fatalf("lost or leaked failure: worked=%v err=%v", worked, err)
			}
			f.cut = ""
			restart := f.worker()
			switch cut {
			case "before intent":
				if f.opens != 0 || f.intent.OperationID != "" {
					t.Fatal("dispatch before admission")
				}
				f.exec.LeaseGeneration++
				f.claimed = false
				if worked, err := restart.RunOne(ctx); !worked || err != nil {
					t.Fatal("replacement claim", worked, err)
				}
			case "after intent":
				if f.opens != 0 || f.final.OperationID == "" || f.started {
					t.Fatal("lost admission was already sent")
				}
				if err := restart.ResumeUndelivered(ctx, f.exec); err != nil {
					t.Fatal("could not resume proven unstarted admission", err)
				}
			default:
				if f.changes != 1 || f.closes != 1 || (f.receipt.OperationID == "") != (cut == "after write" || cut == "receipt failure") {
					t.Fatalf("wrong crash cut: changes=%d closes=%d receipt=%q", f.changes, f.closes, f.receipt.OperationID)
				}
				if v, err := restart.Reconcile(ctx, f.exec); err != nil || !v.Contained {
					t.Fatal("existing effect not independently verified", v, err)
				}
			}
			if err := restart.ResumeUndelivered(ctx, f.exec); err == nil {
				t.Fatal("accepted second delivery")
			}
			if worked, err := restart.RunOne(ctx); worked || err != nil || f.opens != 1 || f.changes != 1 ||
				f.deliveries != 1 || f.closes != 1 || f.reports == 0 || !f.verdict.Contained {
				t.Fatalf("expected one independent transition: worked=%v err=%v opens=%d changes=%d deliveries=%d reports=%d", worked, err, f.opens, f.changes, f.deliveries, f.reports)
			}
		})
	}
	for _, cut := range []string{"wrong key", "bad signature", "stale", "rotation", "after admission key", "after admission signature",
		"effect", "target", "deadline", "incarnation", "failed open", "expired", "wrong worker"} {
		t.Run(cut, func(t *testing.T) {
			f := newDispatchFixture(t, false)
			f.cut = cut
			switch cut {
			case "wrong key":
				f.public = f.binding.WriterKey
			case "bad signature":
				f.grant.SignedBinding[0] ^= 1
			case "expired":
				f.now = f.grant.ExpiresAt
			case "wrong worker":
				f.exec.WorkerID = "other"
			}
			expected := 0
			if cut == "rotation" || cut == "failed open" {
				expected = 1
			}
			if _, err := f.worker().RunOne(t.Context()); err == nil || f.opens != expected || f.closes != expected || f.deliveries != 0 {
				t.Fatalf("invalid authority reached source: err=%v opens=%d closes=%d calls=%d", err, f.opens, f.closes, f.deliveries)
			}
			if (cut == "wrong key" || cut == "bad signature" || cut == "expired") && f.inspections != 0 {
				t.Fatal("inspected before validating grant")
			}
		})
	}

	for _, cut := range []string{"old lease", "duplicate"} {
		t.Run(cut, func(t *testing.T) {
			f := newDispatchFixture(t, false)
			f.cut, f.hold, f.resume = cut, make(chan struct{}), make(chan struct{})
			done := make(chan error, 1)
			ctx := t.Context()
			go func() { _, err := f.worker().RunOne(ctx); done <- err }()
			select {
			case <-f.hold:
			case err := <-done:
				t.Fatal("missed race cut", err)
			}
			var err error
			if cut == "old lease" {
				f.exec.LeaseGeneration++
				f.claimed = false
				_, err = f.worker().RunOne(ctx)
			} else {
				err = f.worker().ResumeUndelivered(ctx, f.exec)
			}
			close(f.resume)
			loser := <-done
			if err != nil || loser == nil || f.changes != 1 || !f.verdict.Contained || f.opens != f.closes {
				t.Fatalf("race result: winner=%v loser=%v changes=%d closes=%d opens=%d", err, loser, f.changes, f.closes, f.opens)
			}
		})
	}
}

func TestM6DispatchReconcilesWithoutSecondEffect(t *testing.T) {
	t.Run("provider key survives intervening change", func(t *testing.T) {
		f := newDispatchFixture(t, false)
		if _, err := f.worker().RunOne(t.Context()); err != nil || !f.verdict.Contained {
			t.Fatal(err)
		}
		f.control = false
		f.sourceApply(f.exec.OperationID)
		v, err := f.worker().Reconcile(t.Context(), f.exec)
		if f.control || f.changes != 1 || err != nil || v.Contained || len(v.Gaps) == 0 {
			t.Fatal("replay undid administrative change", v, err)
		}
	})
	for _, cut := range []string{"acknowledged", "after write"} {
		t.Run("ambiguous "+cut, func(t *testing.T) {
			f := newDispatchFixture(t, false)
			f.cut, f.ambiguous = cut, true
			ctx := t.Context()
			_, _ = f.worker().RunOne(ctx)
			if f.verdict.State != "unknown" || f.verdict.Contained || len(f.verdict.Gaps) == 0 || !reflect.DeepEqual(f.verdict.EvidenceIDs, []string{"independent"}) {
				t.Fatal("missing independently recorded gap", f.verdict)
			}
			f.now = f.grant.ExpiresAt
			f.stopped = true
			v, err := f.worker().Reconcile(ctx, f.exec)
			if err != nil || v.Contained || v.State != "unknown" || f.worker().ResumeUndelivered(ctx, f.exec) == nil || f.changes != 1 || f.opens != 1 || f.deliveries != 1 {
				t.Fatal("ambiguous retry escaped the fence", v, err)
			}
		})
	}
	for _, cut := range []string{"stop before delivery", "stop during dispatch", "foreign receipt", "foreign executor", "writer substitution", "shared key", "cross operation"} {
		t.Run(cut, func(t *testing.T) {
			f := newDispatchFixture(t, false)
			f.cut = cut
			_, err := f.worker().RunOne(t.Context())
			if cut == "stop during dispatch" {
				if err != nil || !f.stopped || !f.verdict.Contained || f.changes != 1 || !reflect.DeepEqual(f.receipt.Binding, f.binding) {
					t.Fatal("lost admitted receipt or independent evidence at stop", err, f.verdict)
				}
				return
			}
			if err == nil || f.closes != f.opens {
				t.Fatal("invalid outcome accepted", err)
			}
			if cut == "cross operation" {
				if f.reports != 0 || f.verdict.Contained {
					t.Fatal("foreign report sent for attestation")
				}
				return
			}
			if f.receipt.OperationID != "" || (strings.HasPrefix(cut, "stop before") && (!f.stopped || f.deliveries != 0 || f.changes != 0 || f.reports != 0)) {
				t.Fatal("accepted wrong receipt or treated invitation as authority")
			}
		})
	}
}

// Exercise the actual worker and broker together. Only the authority,
// transport, enrolled source and independent observer feed are synthetic.
type composedFixture struct {
	*dispatchFixture
	writer        ed25519.PrivateKey
	authenticated bool
}

func (f *composedFixture) BeginContainmentDispatch(_ context.Context, i c.Intent, binding c.DispatchBinding) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.started || f.stopped || f.final.AdmittedAt.IsZero() ||
		!reflect.DeepEqual(i, f.intent) || !reflect.DeepEqual(binding, f.binding) {
		return errCut
	}
	f.begin()
	if f.cut == "lost begin" {
		return errCut
	}
	return nil
}

func (f *composedFixture) Caller(context.Context) (string, ed25519.PublicKey, error) {
	return f.exec.WorkerID, f.binding.ExecutorKey, nil
}

func (f *composedFixture) Resolve(_ context.Context, tenant, caseID string, target c.TargetRef, def c.DefinitionRef) (broker.ContainmentRoute, error) {
	return broker.ContainmentRoute{TenantID: tenant, CaseID: caseID, Target: target, Definition: def, Identity: f.Identity(),
		Binding: f.binding, Incarnation: f.exec.Incarnation, ExpiresAt: f.grant.ExpiresAt}, nil
}

func (f *composedFixture) Dial(context.Context, broker.ContainmentRoute) (broker.ContainmentPeer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.started {
		return nil, errCut
	}
	f.opens++
	return f, nil
}

func (f *composedFixture) WithWriter(_ context.Context, _ broker.ContainmentRoute, use func(crypto.Signer) error) error {
	return use(f.writer)
}

func (f *composedFixture) Identity() c.Identity {
	return f.grant.Preview.Input.Observed.Identity
}

func (f *composedFixture) Authenticate(_ context.Context, key broker.ContainmentWriterProof) error {
	challenge := make([]byte, 32)
	rand.Read(challenge)
	signature, err := key.Sign(nil, challenge, crypto.Hash(0))
	if err != nil {
		return errCut
	}
	nonce := key.Nonce()
	b := []byte("fartex/containment/writer-proof/v1\x00" + f.exec.OperationID + "\x00" + f.Identity().PeerID + "\x00")
	b = append(b, f.intent.TargetDigest[:]...)
	b = append(b, nonce[:]...)
	f.authenticated = ed25519.Verify(f.binding.WriterKey, append(b, challenge...), signature)
	if !f.authenticated {
		return errCut
	}
	return nil
}

func (f *composedFixture) Dispatch(_ context.Context, i c.Intent) (c.DispatchReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.authenticated || !f.started || !reflect.DeepEqual(i, f.intent) {
		return c.DispatchReceipt{}, errCut
	}
	f.deliveries++
	r, err := f.sourceReceipt(i)
	// The provider cannot supply a trusted writer or executor identity.
	r.Binding = c.DispatchBinding{}
	return r, err
}

func TestM6DispatchWithBroker(t *testing.T) {
	if _, ok := reflect.TypeFor[Ledger]().MethodByName("RecordContainmentDispatch"); ok {
		t.Error("worker ledger still requires broker acknowledgement authority")
	}
	for _, cut := range []string{"after intent", "lost begin", "after write", "receipt failure", "stop during dispatch"} {
		t.Run(cut, func(t *testing.T) {
			f := &composedFixture{dispatchFixture: newDispatchFixture(t, false)}
			f.cut = cut
			f.binding.WriterKey, f.writer = fixtureKey(t)
			restart := func() *Worker {
				w := f.worker()
				w.Broker = &broker.ContainmentBroker{Authority: f, Registry: f}
				return w
			}
			ctx := t.Context()
			did, err := restart().RunOne(ctx)
			if !did || (err == nil) != (cut == "stop during dispatch") {
				t.Fatal("unexpected initial dispatch", did, err)
			}
			retry := restart()
			if cut == "after intent" {
				if f.started || f.opens != 0 || f.inspections != 1 {
					t.Fatal("source contacted before recovery")
				}
				f.cut = ""
				if err := retry.ResumeUndelivered(ctx, f.exec); err != nil || f.inspections != 2 {
					t.Fatal("missing fresh preflight on resume", err)
				}
			}
			v, err := retry.Reconcile(ctx, f.exec)
			if err != nil || !f.started || retry.ResumeUndelivered(ctx, f.exec) == nil || f.opens != f.closes {
				t.Fatal("unsafe recovery", v, err)
			}
			if cut == "lost begin" {
				if f.opens != 0 || f.changes != 0 || v.State != "unknown" || !reflect.DeepEqual(v.EvidenceIDs, []string{"independent"}) {
					t.Fatal("uncertain commit replayed or claimed", v)
				}
				return
			}
			if !v.Contained || f.changes != 1 || f.deliveries != 1 || f.opens != 1 || f.closes != 1 {
				t.Fatalf("expected one verified effect, got %+v changes=%d deliveries=%d", v, f.changes, f.deliveries)
			}
			if cut == "after write" || cut == "receipt failure" {
				if f.receipt.OperationID != "" {
					t.Fatal("invented acknowledgement")
				}
			} else if !reflect.DeepEqual(f.receipt.Binding, f.binding) {
				t.Fatal("missing authenticated writer and executor")
			}
		})
	}
}
