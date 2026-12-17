package directory

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/executor"
)

type graphRecording struct {
	Tenant, Issuer, Object, UserURL, DisableBody, Ack, Throttle string
	Before                                                      time.Time
}

type graphReadback struct {
	Cutoff                                                  time.Time
	OldRejected, CookieRejected, TokenRejected, FreshSignIn bool
}

// The read lane holds its own trust and recording. It has no broker handle,
// writer key, writer transport, acknowledgement or access to the fake's change log.
type graphReader struct {
	key        ed25519.PrivateKey
	identity   c.Identity
	target     c.TargetRef
	definition c.DefinitionRef
	baseline   map[c.Direction]string
	readbacks  map[string]graphReadback
	sample     string
	reads      int
	protection [32]byte
	at         time.Time
}

var _ executor.Inspector = (*graphReader)(nil)
var _ executor.Observer = (*graphReader)(nil)

// The observer only accepts the registered object and the selected v1
// property. Application checks arrive separately from the service fixture.
func (r *graphReader) RoundTrip(req *http.Request) (*http.Response, error) {
	r.reads++
	if req.Method != "GET" || req.URL.String() != "https://graph.example.invalid/v1.0/users/"+r.target.ID+"?$select=id,signInSessionsValidFromDateTime" ||
		req.Body != nil || len(req.Header) != 0 || r.reads > 2 {
		return nil, errGraphFixture
	}
	cutoff := r.at
	if r.reads == 2 {
		cutoff = r.readbacks[r.sample].Cutoff
	}
	raw, err := json.Marshal(map[string]any{"id": r.target.ID, "signInSessionsValidFromDateTime": cutoff})
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(raw)), Request: req}, nil
}
func (r *graphReader) cutoff(ctx context.Context) (time.Time, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, graphOrigin+"/v1.0/users/"+r.identity.Directory.ObjectID+"?$select=id,signInSessionsValidFromDateTime", nil)
	if err != nil {
		return time.Time{}, errGraphFixture
	}
	client := http.Client{Transport: r, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return time.Time{}, errGraphFixture
	}
	defer resp.Body.Close()
	var user struct {
		ID                              string
		SignInSessionsValidFromDateTime time.Time
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&user) != nil || user.ID != r.target.ID || user.SignInSessionsValidFromDateTime.IsZero() {
		return time.Time{}, errGraphFixture
	}
	return user.SignInSessionsValidFromDateTime, nil
}

func (r *graphReader) Current(ctx context.Context, target c.TargetRef, def c.DefinitionRef) (c.ObservedState, error) {
	if ctx.Err() != nil || target != r.target || def != r.definition || r.baseline[def.Direction] == "" {
		return c.ObservedState{}, errGraphFixture
	}
	before, err := r.cutoff(ctx)
	if err != nil {
		return c.ObservedState{}, err
	}
	return c.ObservedState{Target: target, Identity: r.identity, Control: r.baseline[def.Direction], PathID: "path", ObservedAt: r.at,
		ProtectRevision: 1, ProtectionDigest: r.protection, StateDigest: sha256.Sum256([]byte(before.Format(time.RFC3339) + "|" + r.baseline[def.Direction])), EvidenceIDs: []string{"baseline"},
		DependencyIDs: []string{"issuer"}, RelyingServiceIDs: []string{"app"}}, nil
}

func (r *graphReader) Observe(ctx context.Context, i c.Intent) (c.Observation, error) {
	in := i.Grant.Preview.Input
	sample, ok := r.readbacks[r.sample]
	if ctx.Err() != nil || !ok || in.Observed.Identity != r.identity || in.Proposal.Target != r.target || in.Proposal.Definition != r.definition {
		return c.Observation{}, errGraphFixture
	}
	after, err := r.cutoff(ctx)
	if err != nil {
		return c.Observation{}, err
	}
	sample.Cutoff = after
	raw, err := json.Marshal(sample)
	if err != nil {
		return c.Observation{}, err
	}
	o := c.Observation{TenantID: in.TenantID, CaseID: in.CaseID, OperationID: i.OperationID, AdmissionEpoch: i.AdmissionEpoch,
		Identity: r.identity, PathID: in.Observed.PathID, ObserverID: "observer", ObserverGeneration: "44444444-4444-4444-8444-444444444444",
		TargetDigest: i.TargetDigest, EffectDigest: i.EffectDigest, SourceTime: i.AdmittedAt.Add(2 * time.Second), ObservedAt: i.AdmittedAt.Add(3 * time.Second),
		ArtifactRevision: 1, ProfileRevision: 1, EvidenceIDs: []string{"independent"}, EvidenceDigests: [][32]byte{sha256.Sum256(raw)}}
	o.Controls, o.Effects, err = c.RequiredObservationChecks(i)
	if err != nil {
		return c.Observation{}, err
	}
	for j := range o.Controls {
		switch o.Controls[j].ControlID {
		case "management_survival", "evidence_collection", "actuator_state", "dependency:issuer", "unrelated_state_preserved":
			o.Controls[j].Result = c.CheckPass
		default:
			return c.Observation{}, errGraphFixture
		}
	}
	advanced := sample.Cutoff.After(i.AdmittedAt) && !sample.Cutoff.After(o.SourceTime)
	effect := advanced && sample.OldRejected
	if r.definition.Direction == c.Recover {
		effect = sample.FreshSignIn && sample.OldRejected
	}
	for j, e := range o.Effects {
		var pass bool
		switch e.EffectID {
		case "independent_effect":
			pass = effect
		case "issuer_cutoff_advanced":
			pass = advanced
		case "old_sessions_rejected":
			pass = sample.OldRejected
		case "application_access", "residual_access":
			pass = sample.CookieRejected && sample.TokenRejected
		case "relying_service:app", "survival:application_sessions":
			pass = sample.CookieRejected
		case "access_token:app", "survival:access_tokens":
			pass = sample.TokenRejected
		case "survival:fresh_sign_in":
			pass = sample.FreshSignIn
		case "survival:other_issuers":
			pass = true // No other issuer is in the synthetic harmful path.
		case "new_sign_in_and_old_sessions_rejected":
			pass = sample.FreshSignIn && sample.OldRejected
		default:
			return c.Observation{}, errGraphFixture
		}
		o.Effects[j].Result = c.CheckPass
		if !pass {
			o.Effects[j].Result = c.CheckFail
		}
	}
	return c.SignObservation(o, r.key)
}

// Only this test registry can dial the recording. Exercise the real Task 5
// broker, including proof of writer possession and the committed start.
type graphFixture struct {
	rec                    graphRecording
	facts                  c.DispatchFacts
	route                  broker.ContainmentRoute
	scope                  graphScope
	writer                 ed25519.PrivateKey
	started, authenticated atomic.Bool
	records, calls         int
	deadline               time.Time
	status                 int
	body                   string
	changed                []string
	t                      *testing.T
}

var errGraphFixture = errors.New("private fixture diagnostic")

func (f *graphFixture) ContainmentDispatchFacts(context.Context, c.Execution) (c.DispatchFacts, error) {
	facts := f.facts
	facts.Started = f.started.Load()
	return facts, nil
}
func (f *graphFixture) BeginContainmentDispatch(_ context.Context, i c.Intent, b c.DispatchBinding) error {
	if !reflect.DeepEqual(i, f.facts.Intent) || !reflect.DeepEqual(b, f.route.Binding) || !f.started.CompareAndSwap(false, true) {
		return errGraphFixture
	}
	return nil
}
func (f *graphFixture) RecordContainmentDispatch(_ context.Context, e c.Execution, r c.DispatchReceipt) error {
	f.records++
	if e != f.facts.Intent.Execution || !reflect.DeepEqual(r.Binding, f.route.Binding) {
		return errGraphFixture
	}
	return c.ValidateDispatchReceipt(f.facts.Intent, r)
}
func (f *graphFixture) Caller(context.Context) (string, ed25519.PublicKey, error) {
	return f.route.Binding.ExecutorID, f.route.Binding.ExecutorKey, nil
}
func (f *graphFixture) Resolve(context.Context, string, string, c.TargetRef, c.DefinitionRef) (broker.ContainmentRoute, error) {
	return f.route, nil
}
func (f *graphFixture) Dial(context.Context, broker.ContainmentRoute) (broker.ContainmentPeer, error) {
	return f, nil
}
func (f *graphFixture) WithWriter(_ context.Context, _ broker.ContainmentRoute, use func(crypto.Signer) error) error {
	return use(f.writer)
}
func (f *graphFixture) Identity() c.Identity { return f.route.Identity }
func (f *graphFixture) Authenticate(_ context.Context, p broker.ContainmentWriterProof) error {
	challenge := [32]byte{1}
	signature, err := p.Sign(nil, challenge[:], crypto.Hash(0))
	i := f.facts.Intent
	nonce := p.Nonce()
	msg := []byte("fartex/containment/writer-proof/v1\x00" + i.OperationID + "\x00" + f.Identity().PeerID + "\x00")
	msg = append(msg, i.TargetDigest[:]...)
	msg = append(msg, nonce[:]...)
	msg = append(msg, challenge[:]...)
	if err != nil || !f.started.Load() || !ed25519.Verify(f.route.Binding.WriterKey, msg, signature) {
		return errGraphFixture
	}
	f.authenticated.Store(true)
	return nil
}
func (f *graphFixture) Close() error { f.authenticated.Store(false); return nil }
func (f *graphFixture) Dispatch(ctx context.Context, i c.Intent) (c.DispatchReceipt, error) {
	if !f.authenticated.Load() {
		return c.DispatchReceipt{}, errGraphFixture
	}
	return dispatchGraph(ctx, i, f.scope, f)
}

const syntheticMarker = "example-invalid-fixture-only"

// Only the broker-authenticated transport attaches a synthetic marker to
// a private copy. Simulate a provider error containing that entire header.
func (f *graphFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	f.calls++
	f.deadline, _ = r.Context().Deadline()
	if f.calls > 1 {
		return nil, errGraphFixture
	}
	if !f.authenticated.Load() {
		return nil, errGraphFixture
	}
	if r.Method != "POST" || r.URL.String() != f.rec.UserURL+"/revokeSignInSessions" ||
		r.Body != nil || r.GetBody != nil || r.ContentLength != 0 || len(r.Header) != 0 {
		f.t.Error("unexpected Graph request or ambient credentials")
	}
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+syntheticMarker)
	if f.status == 200 || f.status == 0 {
		f.changed = append(f.changed, strings.Split(r.URL.Path, "/")[3])
	}
	if f.status == 0 {
		return nil, errors.New(r.Header.Get("Authorization"))
	}
	header := http.Header{}
	if f.status == 307 || f.status == 302 {
		header.Set("Location", "https://other.example.invalid/")
	}
	if f.status == 429 {
		header.Set("Retry-After", "0")
	}
	return &http.Response{StatusCode: f.status, Header: header, Body: io.NopCloser(strings.NewReader(f.body)), Request: r}, nil
}

func graphKey(t *testing.T) ed25519.PrivateKey {
	_, k, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func newGraphFixture(t *testing.T, direction c.Direction) *graphFixture {
	t.Helper()
	f, _, _ := graphTrial(t, direction)
	return f
}

func graphTrial(t *testing.T, direction c.Direction) (*graphFixture, *graphReader, c.Intent) {
	t.Helper()
	f := &graphFixture{t: t, writer: graphKey(t), status: 200}
	data, err := os.ReadFile("testdata/entra-graph-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &f.rec); err != nil {
		t.Fatal(err)
	}
	f.body = f.rec.Ack
	at := f.rec.Before
	end := at.Add(5 * time.Minute)
	target := c.TargetRef{ID: f.rec.Object, Kind: c.Directory, Revision: 1}
	id := c.Identity{Kind: c.Directory, PeerID: "graph-fixture", ConfigDigest: [32]byte{1},
		Directory: c.DirectoryIdentity{ObjectID: target.ID, IssuerID: f.rec.Tenant, ScopeID: "enrolled"}}
	inv := c.Protection{TenantID: "tenant", CaseID: "case", Identity: id, Target: target, Class: "ordinary_user", Revision: 1,
		Independent: true, OwnerEnrolled: true, GroupsComplete: true, DependenciesClear: true,
		TransitivePrivilege: c.Clear, PrimaryGroupPrivilege: c.Clear, DomainController: c.Clear, FartexHost: c.Clear,
		ControlPlane: c.Clear, EndpointAgent: c.Clear, Responder: c.Clear, EmergencyAccess: c.Clear, Privileged: c.Clear,
		ServiceIdentity: c.Clear, ObservedAt: at, ValidUntil: end}
	protection, err := inv.Digest()
	if err != nil {
		t.Fatal(err)
	}
	def := c.DefinitionRef{Kind: c.RevokeSessions, Direction: direction, Platform: c.Entra, Version: 1}
	var evidence struct {
		Baseline  map[c.Direction]string
		Readbacks map[string]graphReadback
	}
	if err := json.Unmarshal(data, &evidence); err != nil {
		t.Fatal(err)
	}
	reader := &graphReader{key: graphKey(t), identity: id, target: target, definition: def, baseline: evidence.Baseline, readbacks: evidence.Readbacks, protection: protection, at: at}
	var inspector executor.Inspector = reader
	observed, err := inspector.Current(t.Context(), target, def)
	if err != nil {
		t.Fatal(err)
	}
	in := c.PreviewInput{Proposal: c.ProposalInput{Definition: def, Target: target, Reason: c.HarmfulPath, EvidenceIDs: []string{"case-ref"}},
		TenantID: inv.TenantID, CaseID: inv.CaseID, RequestID: "request", RequesterID: "requester", ProposalID: "proposal",
		Revision: 1, ProposalRevision: 1, CredentialRevision: 1, AuthorityRevision: 1,
		Observed:     observed,
		PolicyDigest: [32]byte{4}, CatalogueDigest: c.CatalogueDigest(), QualificationDigest: [32]byte{5},
		CreatedAt: at, ApprovalExpiresAt: end, DispatchExpiresAt: end, CaseExpiresAt: end, AuthorityExpiresAt: end, IdentityExpiresAt: end, CredentialExpiresAt: end}
	if direction == c.Recover {

		in.Proposal.Reason = c.OwnerClearance
		in.Proposal.ParentOperationID = "parent"
		in.Clearance = c.RecoveryClearance{ParentOperationID: "parent", OwnerID: "owner", ParentIdentity: id, ParentEffectDigest: [32]byte{6}, IssuedAt: at, ExpiresAt: end}
	}
	p, err := c.BuildPreview(in)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := p.Digest()
	if err != nil {
		t.Fatal(err)
	}
	op := c.OperationID(digest)
	g := c.Grant{Preview: p, Approver: c.Actor{OperatorID: "approver", ReauthenticatedAt: at}, RequesterDelegationRevision: 1, ApproverDelegationRevision: 1,
		OperationID: op, JobID: "job", Incarnation: "store", StopGeneration: 1, ExpiresAt: end}
	if direction == c.Recover {
		g.OwnerDelegationRevision = 1
	}
	key := graphKey(t)
	g.SignedBinding, err = c.SignGrant(key, g)
	if err != nil {
		t.Fatal(err)
	}
	now := at.Add(time.Second)
	i := c.Intent{Execution: c.Execution{WorkerID: "executor", OperationID: op, JobID: "job", Incarnation: "store", StopGeneration: 1, LeaseGeneration: 1},
		Grant: g, OperationID: op, AdmissionEpoch: 1, SourceDeadline: now.Add(time.Minute)}
	i.TargetDigest, i.EffectDigest = c.IntentDigests(p, digest)
	f.facts = c.DispatchFacts{Intent: i, GrantKey: key.Public().(ed25519.PublicKey), Current: in.Observed, Now: now, AdmittedAt: now, LeaseUntil: now.Add(20 * time.Second)}
	f.route = broker.ContainmentRoute{TenantID: in.TenantID, CaseID: in.CaseID, Incarnation: g.Incarnation, Target: target, Definition: def,
		Identity: id, ExpiresAt: end, Binding: c.DispatchBinding{WriterID: "writer", ExecutorID: "executor", CredentialRevision: 1,
			WriterKey: f.writer.Public().(ed25519.PublicKey), ExecutorKey: graphKey(t).Public().(ed25519.PublicKey)}}
	f.scope = graphScope{now: now, admittedAt: f.facts.AdmittedAt, operation: op, definition: def, inventory: inv, tenant: f.rec.Tenant, issuer: f.rec.Issuer,
		audience: "https://graph.example.invalid", permission: "User.RevokeSessions.All", member: true, internal: true,
		fenced: true, object: target.ID, qualification: in.QualificationDigest, precondition: in.Observed.StateDigest}
	// Pin the independent ledger view before dispatch. The broker never sees
	// the observer key, and a writer or executor cannot satisfy this trust.
	trusted := i
	trusted.AdmittedAt, trusted.WriterID, trusted.ObserverID = now, f.route.Binding.WriterID, "observer"
	trusted.ObserverGeneration = "44444444-4444-4444-8444-444444444444"
	trusted.ObserverKey = reader.key.Public().(ed25519.PublicKey)
	if bytes.Equal(trusted.ObserverKey, f.route.Binding.WriterKey) || bytes.Equal(trusted.ObserverKey, f.route.Binding.ExecutorKey) ||
		trusted.ObserverID == trusted.WriterID || trusted.ObserverID == i.Execution.WorkerID {
		t.Fatal("observer not independent")
	}
	return f, reader, trusted
}

func (f *graphFixture) adapter() *Entra {
	b := broker.ContainmentBroker{Authority: f, Registry: f}
	handle, err := b.OpenContainment(f.t.Context(), f.facts.Intent.Execution)
	if err != nil {
		f.t.Fatal(err)
	}
	return &Entra{handle: handle}
}

// disableRequest is only a serializer for the candidate PATCH fixture.
// No catalogue entry permits sending it. Use the Entra directory identity
// rules from the registered session variant to reject aliases and paths.
func disableRequest(ctx context.Context, id c.Identity) (*http.Request, error) {
	ref := c.DefinitionRef{Kind: c.RevokeSessions, Direction: c.Apply, Platform: c.Entra, Version: 1}
	target := c.TargetRef{Kind: c.Directory, ID: id.Directory.ObjectID, Revision: 1}
	if !id.ValidFor(ref, target) {
		return nil, errEntra
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPatch, graphOrigin+"/v1.0/users/"+target.ID, strings.NewReader(`{"accountEnabled":false}`))
	if err != nil {
		return nil, errEntra
	}
	r.Header.Set("Content-Type", "application/json")
	return r, nil
}

func TestM6DirectoryEntraRecordedRevocation(t *testing.T) {
	f := newGraphFixture(t, c.Apply)
	patch, err := disableRequest(t.Context(), f.route.Identity)
	if err != nil {
		t.Fatal(err)
	}
	defer patch.Body.Close()
	raw, err := io.ReadAll(patch.Body)
	if err != nil || patch.Method != "PATCH" || patch.URL.String() != f.rec.UserURL || patch.Header.Get("Content-Type") != "application/json" || string(raw) != f.rec.DisableBody {
		t.Fatal("disable serializer changed another property or target")
	}
	bad := f.route.Identity
	bad.Directory.ObjectID = "../me"
	if _, err := disableRequest(t.Context(), bad); err == nil {
		t.Fatal("accepted a path as an object")
	}
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		changes int
	}{
		{"ack", 200, f.rec.Ack, 1}, {"throttle", 429, f.rec.Throttle, 0}, {"lost reply after effect", 0, "", 1},
		{"redirect", 307, "", 0}, {"redirect GET", 302, "", 0}, {"negative", 200, `{"value":false}`, 1},
		{"ambiguous", 200, `{"value":false,"value":true}`, 1}, {"oversized", 200, f.rec.Ack + strings.Repeat(" ", 8192), 1},
		{"unexpected status", 202, f.rec.Ack, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGraphFixture(t, c.Apply)
			f.status, f.body = tc.status, tc.body
			a := f.adapter()
			i := f.facts.Intent
			r, err := a.Dispatch(graphContext(t), i)
			if tc.name == "ack" {
				if err != nil || c.ValidateDispatchReceipt(i, r) != nil || f.records != 1 {
					t.Fatal("missing acknowledgement", err)
				}
			} else if err == nil || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), syntheticMarker) || f.records != 0 || !reflect.DeepEqual(r, c.DispatchReceipt{}) {
				t.Fatal("uncertain delivery returned success or diagnostics")
			}
			if _, err := a.Dispatch(graphContext(t), i); err == nil {
				t.Fatal("replayed revocation")
			}
			if a.Close() != nil || f.calls != 1 || len(f.changed) != tc.changes || tc.changes == 1 && f.changed[0] != f.rec.Object {
				t.Fatal("expected only one request at the approved object")
			}
		})
	}
	t.Run("clearance", func(t *testing.T) {
		f := newGraphFixture(t, c.Recover)
		a := f.adapter()
		i := f.facts.Intent
		r, err := a.Dispatch(graphContext(t), i)
		if err != nil || c.ValidateDispatchReceipt(i, r) != nil || r.ProviderRef != "fresh_authentication" || a.Close() != nil || f.records != 1 || f.calls != 0 {
			t.Fatal("clearance must only acknowledge fresh authentication authority", err)
		}
	})
	for _, tc := range []struct {
		name      string
		direction c.Direction
		state     c.WorkflowState
	}{
		{"stale cutoff", c.Apply, "failed"},
		{"pre-existing app cookie", c.Apply, "partial"},
		{"surviving access token", c.Apply, "partial"},
		{"failed reauthentication", c.Recover, "recovery_failed"},
		{"verified clean sign-in", c.Recover, "recovered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, reader, i := graphTrial(t, tc.direction)
			reader.sample = tc.name
			a := f.adapter()
			if _, err := a.Dispatch(graphContext(t), f.facts.Intent); err != nil || a.Close() != nil {
				t.Fatal("dispatch", err)
			}
			var observer executor.Observer = reader
			o, err := observer.Observe(t.Context(), i)
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []ed25519.PublicKey{f.route.Binding.WriterKey, f.route.Binding.ExecutorKey} {
				if c.VerifyObservation(o, key) {
					t.Fatal("accepted writer or executor as observer")
				}
			}
			v, err := c.EvaluateEffect(i, o, o.ObservedAt)
			if err != nil || reader.reads != 2 || v.State != tc.state || v.Contained || v.VerifiedRecovery != (tc.state == "recovered") ||
				tc.state == "partial" && (v.Issuer != c.CheckPass || v.RelyingServices != c.CheckFail || v.ResidualAccess != c.CheckFail || len(v.Services) != 1) ||
				tc.name == "surviving access token" && (v.Services[0].AccessToken != c.CheckFail || v.Services[0].Access != c.CheckPass) ||
				tc.name == "pre-existing app cookie" && (v.Services[0].Access != c.CheckFail || v.Services[0].AccessToken != c.CheckPass) ||
				!v.VerifiedRecovery && len(v.Gaps) == 0 || tc.direction == c.Apply && f.calls != 1 || tc.direction == c.Recover && f.calls != 0 {
				t.Fatal("independent observation failed", v, err)
			}
		})
	}
}

func TestM6DirectoryOrdinaryMember(t *testing.T) {
	f := newGraphFixture(t, c.Apply)
	type trial struct {
		name string
		edit func(*graphScope, *c.PreviewInput)
		want bool
	}
	cases := []trial{
		{"ordinary", func(*graphScope, *c.PreviewInput) {}, true},
		{"invalid timestamp", func(s *graphScope, _ *c.PreviewInput) {
			s.inventory.ObservedAt = s.inventory.ObservedAt.Add(time.Nanosecond)
		}, false},
		{"digest mismatch", func(*graphScope, *c.PreviewInput) {}, false},
		{"non UTC", func(s *graphScope, _ *c.PreviewInput) { s.now = s.now.In(time.FixedZone("other", 3600)) }, false},
		{"submicrosecond", func(s *graphScope, _ *c.PreviewInput) { s.now = s.now.Add(time.Nanosecond) }, false},
		{"future", func(s *graphScope, _ *c.PreviewInput) { s.inventory.ObservedAt = s.now.Add(time.Microsecond) }, false},
		{"five minutes", func(s *graphScope, _ *c.PreviewInput) { s.inventory.ObservedAt = s.now.Add(-5 * time.Minute) }, false},
		{"expired", func(s *graphScope, _ *c.PreviewInput) { s.inventory.ValidUntil = s.now.Add(-time.Microsecond) }, false},
		{"expiry boundary", func(s *graphScope, _ *c.PreviewInput) { s.inventory.ValidUntil = s.now }, false},
		{"tenant", func(s *graphScope, _ *c.PreviewInput) { s.inventory.TenantID = "other" }, false},
		{"case", func(s *graphScope, _ *c.PreviewInput) { s.inventory.CaseID = "other" }, false},
		{"revision", func(s *graphScope, _ *c.PreviewInput) { s.inventory.Revision++ }, false},
		{"target", func(s *graphScope, _ *c.PreviewInput) { s.inventory.Target.Revision++ }, false},
		{"identity", func(s *graphScope, _ *c.PreviewInput) { s.inventory.Identity.PeerID = "other" }, false},
		{"kind", func(s *graphScope, in *c.PreviewInput) {
			s.inventory.Target.Kind = c.Endpoint
			in.Observed.Target = s.inventory.Target
		}, false},
		{"class", func(s *graphScope, _ *c.PreviewInput) { s.inventory.Class = "unknown" }, false},
		{"host class", func(s *graphScope, _ *c.PreviewInput) { s.inventory.HostClass = "x" }, false},
		{"Independent", func(s *graphScope, _ *c.PreviewInput) { s.inventory.Independent = false }, false},
		{"OwnerEnrolled", func(s *graphScope, _ *c.PreviewInput) { s.inventory.OwnerEnrolled = false }, false},
		{"DependenciesClear", func(s *graphScope, _ *c.PreviewInput) { s.inventory.DependenciesClear = false }, false},
		{"GroupsComplete", func(s *graphScope, _ *c.PreviewInput) { s.inventory.GroupsComplete = false }, false},
	}
	for name, field := range map[string]func(*c.Protection) *c.ProtectionCheck{
		"TransitivePrivilege":   func(p *c.Protection) *c.ProtectionCheck { return &p.TransitivePrivilege },
		"PrimaryGroupPrivilege": func(p *c.Protection) *c.ProtectionCheck { return &p.PrimaryGroupPrivilege },
		"Privileged":            func(p *c.Protection) *c.ProtectionCheck { return &p.Privileged },
		"EmergencyAccess":       func(p *c.Protection) *c.ProtectionCheck { return &p.EmergencyAccess },
		"ServiceIdentity":       func(p *c.Protection) *c.ProtectionCheck { return &p.ServiceIdentity },
		"DomainController":      func(p *c.Protection) *c.ProtectionCheck { return &p.DomainController },
		"FartexHost":            func(p *c.Protection) *c.ProtectionCheck { return &p.FartexHost },
		"ControlPlane":          func(p *c.Protection) *c.ProtectionCheck { return &p.ControlPlane },
		"EndpointAgent":         func(p *c.Protection) *c.ProtectionCheck { return &p.EndpointAgent },
		"Responder":             func(p *c.Protection) *c.ProtectionCheck { return &p.Responder },
	} {
		for label, value := range map[string]c.ProtectionCheck{"unknown": 0, "protected": c.Protected} {
			cases = append(cases, trial{name + "/" + label, func(s *graphScope, _ *c.PreviewInput) {
				*field(&s.inventory) = value
			}, false})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, in := f.scope, f.facts.Intent.Grant.Preview.Input
			tc.edit(&s, &in)
			// Exercise the predicate directly so preview validation and operation
			// bindings cannot mask a missing check. Match even a failed digest's zero value.
			digest, err := s.inventory.Digest()
			if (err != nil) != (tc.name == "invalid timestamp") {
				t.Fatalf("unexpected digest result: %v", err)
			}
			in.Observed.ProtectionDigest = digest
			if tc.name == "digest mismatch" {
				in.Observed.ProtectionDigest[0]++
			}
			if got := s.ordinaryMember(in); got != tc.want {
				t.Fatalf("ordinaryMember = %v, want %v", got, tc.want)
			}
		})
	}
}

func graphContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func TestM6DirectoryObjectIDs(t *testing.T) {
	for name, object := range map[string]string{
		"alias": "me", "UPN": "user@example.invalid", "path": "../x", "escaped": "%2e%2e",
		"query": "a?b", "fragment": "a#b", "newline": "11111111-1111-4111-8111-111111111111\n",
		"uppercase": "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA",
	} {
		t.Run(name, func(t *testing.T) {
			f := newGraphFixture(t, c.Apply)
			i := f.facts.Intent
			in := &i.Grant.Preview.Input
			in.Proposal.Target.ID = object
			in.Observed.Target.ID = object
			in.Observed.Identity.Directory.ObjectID = object
			f.scope.object = object
			f.scope.inventory.Target = in.Observed.Target
			f.scope.inventory.Identity = in.Observed.Identity
			digest, err := f.scope.inventory.Digest()
			if err != nil {
				t.Fatal(err)
			}
			in.Observed.ProtectionDigest = digest
			ctx := graphContext(t)
			h := &graphCounter{}
			a := &Entra{handle: h}
			if _, err := a.Dispatch(ctx, i); err == nil || h.calls != 0 {
				t.Error("invalid object reached broker")
			}
			if _, err := dispatchGraph(ctx, i, f.scope, f); err == nil || f.calls != 0 {
				t.Error("invalid object reached Graph")
			}
		})
	}
}

// A typed nil must be refused before invoking even a nil-safe transport.
type nilGraphTransport struct{}

func (*nilGraphTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"value":true}`))}, nil
}

func TestM6DirectoryTransport(t *testing.T) {
	t.Run("typed nil", func(t *testing.T) {
		f := newGraphFixture(t, c.Apply)
		var transport *nilGraphTransport
		if _, err := dispatchGraph(graphContext(t), f.facts.Intent, f.scope, transport); err == nil {
			t.Fatal("accepted typed nil transport")
		}
	})
	t.Run("unbounded caller", func(t *testing.T) {
		f := newGraphFixture(t, c.Apply)
		h := &graphCounter{}
		a := &Entra{handle: h}
		if _, err := a.Dispatch(context.Background(), f.facts.Intent); err == nil || h.calls != 0 {
			t.Error("unbounded caller reached broker")
		}
		if _, err := dispatchGraph(context.Background(), f.facts.Intent, f.scope, f); err == nil || f.calls != 0 {
			t.Fatal("unbounded caller reached transport")
		}
	})
	t.Run("client timeout", func(t *testing.T) {
		f := newGraphFixture(t, c.Apply)
		f.authenticated.Store(true)
		ctx := graphContext(t)
		start := time.Now()
		if _, err := dispatchGraph(ctx, f.facts.Intent, f.scope, f); err != nil || f.calls != 1 {
			t.Fatal("bounded dispatch failed", err)
		}
		if f.deadline.Before(start.Add(10*time.Second)) || f.deadline.After(time.Now().Add(10*time.Second)) {
			t.Fatal("request missing ten-second client timeout")
		}
	})
}

func TestM6DirectoryExpiry(t *testing.T) {
	for _, tc := range []struct {
		name      string
		direction c.Direction
		edit      func(*c.Intent, time.Time)
	}{
		{"dispatch", c.Apply, func(i *c.Intent, now time.Time) { i.Grant.Preview.Input.DispatchExpiresAt = now }},
		{"past dispatch", c.Apply, func(i *c.Intent, now time.Time) { i.Grant.Preview.Input.DispatchExpiresAt = now.Add(-time.Microsecond) }},
		{"grant", c.Apply, func(i *c.Intent, now time.Time) { i.Grant.ExpiresAt = now }},
		{"clearance", c.Recover, func(i *c.Intent, now time.Time) { i.Grant.Preview.Input.Clearance.ExpiresAt = now }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGraphFixture(t, tc.direction)
			i, s := f.facts.Intent, f.scope
			if !s.matches(i) || !s.now.Before(i.SourceDeadline) {
				t.Fatal("expected matching scope with time left at source")
			}
			// Check the source predicate in isolation, before a stale preview
			// digest or invalid signature can reject the modified intent.
			tc.edit(&i, s.now)
			if s.matches(i) {
				t.Fatal("expired authority accepted")
			}
		})
	}
}

func TestM6DirectoryRefusesOutOfScope(t *testing.T) {
	for name, edit := range map[string]func(*graphScope){
		"issuer": func(s *graphScope) {
			s.issuer = "https://login.microsoftonline.com/22222222-2222-4222-8222-222222222222/v2.0"
		},
		"bare tenant issuer": func(s *graphScope) { s.issuer = s.tenant },
		"issuer suffix":      func(s *graphScope) { s.issuer += "/" },
		"tenant":             func(s *graphScope) { s.tenant = "22222222-2222-4222-8222-222222222222" },
		"audience":           func(s *graphScope) { s.audience = "https://other.example.invalid" },
		"object":             func(s *graphScope) { s.object = "22222222-2222-4222-8222-222222222222" },
		"role":               func(s *graphScope) { s.permission = "Directory.ReadWrite.All" },
		"guest":              func(s *graphScope) { s.member = false },
		"external":           func(s *graphScope) { s.internal = false },
		"unfenced":           func(s *graphScope) { s.fenced = false },
		"unqualified":        func(s *graphScope) { s.qualification = [32]byte{} },
		"changed state":      func(s *graphScope) { s.precondition[0]++ },
		"direction":          func(s *graphScope) { s.definition.Direction = c.Recover },
		"action":             func(s *graphScope) { s.definition.Kind = c.DisableAccount },
		"operation":          func(s *graphScope) { s.operation = "another" },
		"missing admission":  func(s *graphScope) { s.admittedAt = time.Time{} },
		"before admission":   func(s *graphScope) { s.now = s.admittedAt.Add(-time.Microsecond) },
		"deadline":           func(s *graphScope) { s.now = s.now.Add(time.Minute) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newGraphFixture(t, c.Apply)
			a := f.adapter()
			edit(&f.scope)
			if _, err := a.Dispatch(graphContext(t), f.facts.Intent); err == nil || a.Close() != nil || f.calls != 0 || f.records != 0 {
				t.Fatal("unsafe source reached successful Graph fake")
			}
		})
	}
	for name, edit := range map[string]func(*c.Intent){
		"disable":           func(i *c.Intent) { i.Grant.Preview.Input.Proposal.Definition.Kind = c.DisableAccount },
		"AD":                func(i *c.Intent) { i.Grant.Preview.Input.Proposal.Definition.Platform = c.ADDS },
		"version":           func(i *c.Intent) { i.Grant.Preview.Input.Proposal.Definition.Version++ },
		"invitation":        func(i *c.Intent) { i.EndpointNonce[0]++ },
		"digest":            func(i *c.Intent) { i.EffectDigest[0]++ },
		"target":            func(i *c.Intent) { i.TargetDigest[0]++ },
		"operation":         func(i *c.Intent) { i.OperationID = "other" },
		"missing clearance": func(i *c.Intent) { i.Grant.Preview.Input.Clearance = c.RecoveryClearance{} },
	} {
		t.Run("invalid intent "+name, func(t *testing.T) {
			f := newGraphFixture(t, c.Recover)
			i := f.facts.Intent
			edit(&i)
			h := &graphCounter{}
			a := &Entra{handle: h}
			if _, err := a.Dispatch(graphContext(t), i); err == nil || h.calls != 0 {
				t.Fatal("invalid intent reached broker")
			}
		})
	}
	f := newGraphFixture(t, c.Apply)
	h := &graphCounter{}
	a := &Entra{handle: h}
	if _, err := a.Dispatch(graphContext(t), f.facts.Intent); err == nil || h.calls != 1 {
		t.Fatal("accepted unbound acknowledgement")
	}
	if err := a.Close(); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("unsafe close")
	}
	var empty Entra
	if _, err := empty.Dispatch(t.Context(), f.facts.Intent); err == nil || empty.Close() == nil {
		t.Fatal("empty capability")
	}
}

type graphCounter struct{ calls int }

func (h *graphCounter) Dispatch(context.Context, c.Intent) (c.DispatchReceipt, error) {
	h.calls++
	return c.DispatchReceipt{}, nil
}
func (*graphCounter) Close() error { return errGraphFixture }
