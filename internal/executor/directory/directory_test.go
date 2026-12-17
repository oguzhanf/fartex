package directory

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-ldap/ldap/v3"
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
	t.Run("AD", adOutOfScope)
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

// adFixture reuses just the synthetic authority, key proof and start/receipt
// ledger from the Graph tests. Its Dial and Dispatch only reach the AD recording.
type adRecording struct {
	Replica, DomainGUID, DomainSID, BaseGUID, DN, ObjectGUID, SID, Address string
	Enabled, Disabled, Concurrent                                          uint32
}

type adFixture struct {
	*graphFixture
	rec               adRecording
	scope             adScope
	dn                string
	current, expected uint32
	writes            int
	lost              bool
	binds             int
	dials             int
	peer              tls.ConnectionState
	wire              adConnection
}

func newADFixture(t *testing.T, direction c.Direction) *adFixture {
	t.Helper()
	f := &adFixture{graphFixture: &graphFixture{t: t, writer: graphKey(t)}}
	data, err := os.ReadFile("testdata/ad-ldaps.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &f.rec); err != nil {
		t.Fatal(err)
	}
	r := f.rec
	f.dn = r.DN
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := at.Add(5 * time.Minute)
	now := at.Add(time.Second)
	def := c.DefinitionRef{Kind: c.DisableAccount, Platform: c.ADDS, Version: 1, Direction: direction}
	target := c.TargetRef{ID: r.ObjectGUID, Kind: c.Directory, Revision: 1}
	id := c.Identity{Kind: c.Directory, PeerID: r.Replica, ConfigDigest: [32]byte{1},
		Directory: c.DirectoryIdentity{ObjectID: r.ObjectGUID, SID: r.SID, DomainGUID: r.DomainGUID, ScopeID: r.BaseGUID}}
	inv := c.Protection{TenantID: "tenant", CaseID: "case", Identity: id, Target: target, Class: "ordinary_user", Revision: 1,
		Independent: true, OwnerEnrolled: true, GroupsComplete: true, DependenciesClear: true,
		TransitivePrivilege: c.Clear, PrimaryGroupPrivilege: c.Clear, DomainController: c.Clear, FartexHost: c.Clear,
		ControlPlane: c.Clear, EndpointAgent: c.Clear, Responder: c.Clear, EmergencyAccess: c.Clear, Privileged: c.Clear,
		ServiceIdentity: c.Clear, ObservedAt: at, ValidUntil: end}
	f.current, f.expected = r.Enabled, r.Disabled
	control := "account_enabled"
	if direction == c.Recover {
		f.current, f.expected = r.Disabled, r.Enabled
		control = "owned_disable"
	}
	transport, err := newADTransport(&adBrokerHandle{fqdn: "dc1.example.invalid", roots: x509.NewCertPool(),
		certPin: sha256.Sum256([]byte("synthetic DC certificate")), revision: 1})
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{Raw: []byte("synthetic DC certificate")}
	f.peer = tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}, VerifiedChains: [][]*x509.Certificate{{leaf}}}
	f.scope = adScope{now: now, admittedAt: now, definition: def, inventory: inv, qualification: [32]byte{5},
		transport: transport, replica: r.Replica, writable: true,
		permission: "userAccountControl", fenced: true, domainGUID: r.DomainGUID, domainSID: r.DomainSID,
		objectGUID: r.ObjectGUID, sid: r.SID, baseGUID: r.BaseGUID, groups: [32]byte{9}, uac: f.current,
		replicas: map[string]uint32{r.Replica: f.current, "dc2": f.current}}
	in := c.PreviewInput{Proposal: c.ProposalInput{Definition: def, Target: target, Reason: c.HarmfulPath, EvidenceIDs: []string{"case-ref"}},
		TenantID: inv.TenantID, CaseID: inv.CaseID, RequestID: "request", RequesterID: "requester", ProposalID: "proposal",
		Revision: 1, ProposalRevision: 1, CredentialRevision: 1, AuthorityRevision: 1,
		Observed: c.ObservedState{Identity: id, Target: target, ObservedAt: at, ProtectRevision: 1, Control: control, PathID: "path",
			EvidenceIDs: []string{"before"}, DependencyIDs: []string{"directory"}, RelyingServiceIDs: []string{"app"}, ReplicaIDs: []string{r.Replica, "dc2"}},
		PolicyDigest: [32]byte{4}, CatalogueDigest: c.CatalogueDigest(), QualificationDigest: f.scope.qualification,
		CreatedAt: at, ApprovalExpiresAt: end, DispatchExpiresAt: end, CaseExpiresAt: end, AuthorityExpiresAt: end, IdentityExpiresAt: end, CredentialExpiresAt: end}
	if direction == c.Recover {
		in.Proposal.Reason = c.OwnerClearance
		in.Proposal.ParentOperationID = "parent"
		in.Clearance = c.RecoveryClearance{ParentOperationID: "parent", OwnerID: "owner", ParentIdentity: id, ParentEffectDigest: [32]byte{6}, IssuedAt: at, ExpiresAt: end}
		f.scope.parent = c.ParentOperation{TenantID: in.TenantID, CaseID: in.CaseID, OperationID: "parent", Target: target, Identity: id, Applied: true,
			Definition: c.DefinitionRef{Kind: c.DisableAccount, Platform: c.ADDS, Direction: c.Apply, Version: 1}, EffectDigest: in.Clearance.ParentEffectDigest}
		f.scope.postState, f.scope.noHold, f.scope.unchanged = f.scope.stateDigest(), true, true
	}
	f.route = broker.ContainmentRoute{TenantID: in.TenantID, CaseID: in.CaseID, Incarnation: "store", Target: target, Definition: def, Identity: id, ExpiresAt: end,
		Binding: c.DispatchBinding{WriterID: "writer", ExecutorID: "executor", CredentialRevision: 1, WriterKey: f.writer.Public().(ed25519.PublicKey), ExecutorKey: graphKey(t).Public().(ed25519.PublicKey)}}
	f.approve(in)
	return f
}

// Sign even an ineligible snapshot so the source guard, not stale approval,
// must reject it. No policy decisions or live keys are used by the fixture.
func (f *adFixture) approve(in c.PreviewInput) {
	f.t.Helper()
	protection, err := f.scope.inventory.Digest()
	if err != nil {
		f.t.Fatal(err)
	}
	in.Observed.ProtectionDigest = protection
	in.Observed.StateDigest = f.scope.stateDigest()
	p, err := c.BuildPreview(in)
	if err != nil {
		f.t.Fatal(err)
	}
	digest, err := p.Digest()
	if err != nil {
		f.t.Fatal(err)
	}
	op := c.OperationID(digest)
	g := c.Grant{Preview: p, Approver: c.Actor{OperatorID: "approver", ReauthenticatedAt: in.CreatedAt}, RequesterDelegationRevision: 1, ApproverDelegationRevision: 1,
		OperationID: op, JobID: "job", Incarnation: "store", StopGeneration: 1, ExpiresAt: in.ApprovalExpiresAt}
	if in.Proposal.Definition.Direction == c.Recover {
		g.OwnerDelegationRevision = 1
	}
	key := graphKey(f.t)
	g.SignedBinding, err = c.SignGrant(key, g)
	if err != nil {
		f.t.Fatal(err)
	}
	now := f.scope.now
	i := c.Intent{Execution: c.Execution{WorkerID: "executor", OperationID: op, JobID: "job", Incarnation: "store", StopGeneration: 1, LeaseGeneration: 1},
		Grant: g, OperationID: op, AdmissionEpoch: 1, SourceDeadline: now.Add(time.Minute)}
	i.TargetDigest, i.EffectDigest = c.IntentDigests(p, digest)
	f.facts = c.DispatchFacts{Intent: i, GrantKey: key.Public().(ed25519.PublicKey), Current: in.Observed, Now: now, AdmittedAt: now, LeaseUntil: now.Add(20 * time.Second)}
	f.scope.operation = op
}

func (f *adFixture) adapter() *AD {
	f.t.Helper()
	b := broker.ContainmentBroker{Authority: f, Registry: f}
	h, err := b.OpenContainment(f.t.Context(), f.facts.Intent.Execution)
	if err != nil {
		f.t.Fatal(err)
	}
	return &AD{handle: h}
}

func (f *adFixture) Dial(_ context.Context, route broker.ContainmentRoute) (broker.ContainmentPeer, error) {
	if !f.scope.pinned(route.Identity, route.Binding.CredentialRevision) {
		return nil, errGraphFixture
	}
	if f.scope.transport.verifyPeer(f.peer) != nil {
		return nil, errGraphFixture
	}
	f.dials++
	return f, nil
}

func (f *adFixture) Authenticate(ctx context.Context, proof broker.ContainmentWriterProof) error {
	f.binds++
	return f.graphFixture.Authenticate(ctx, proof)
}

func (f *adFixture) Dispatch(ctx context.Context, i c.Intent) (c.DispatchReceipt, error) {
	if !f.authenticated.Load() {
		return c.DispatchReceipt{}, errGraphFixture
	}
	if f.wire != nil {
		return dispatchAD(ctx, i, f.scope, f.wire)
	}
	return dispatchAD(ctx, i, f.scope, f)
}

// The recording represents one atomic provider operation. Record every call,
// including a failed comparison. A lost response follows the committed change.
func (f *adFixture) Modify(ctx context.Context, req *ldap.ModifyRequest) error {
	f.calls++
	f.deadline, _ = ctx.Deadline()
	if ctx.Err() != nil || !f.authenticated.Load() || req.DN != f.rec.Address || len(req.Controls) != 0 || len(req.Changes) != 2 {
		f.t.Error("expected a single authenticated GUID Modify without controls")
		return errGraphFixture
	}
	del, add := req.Changes[0], req.Changes[1]
	if del.Operation != ldap.DeleteAttribute || add.Operation != ldap.AddAttribute ||
		del.Modification.Type != "userAccountControl" || add.Modification.Type != "userAccountControl" ||
		len(del.Modification.Vals) != 1 || len(add.Modification.Vals) != 1 ||
		del.Modification.Vals[0] != strconv.FormatUint(uint64(f.scope.uac), 10) ||
		add.Modification.Vals[0] != strconv.FormatUint(uint64(f.expected), 10) || f.expected^f.scope.uac != 2 {
		f.t.Error("Modify must delete the entire old value then add exactly the one-bit revision")
		return errGraphFixture
	}
	if del.Modification.Vals[0] != strconv.FormatUint(uint64(f.current), 10) {
		return errAD // comparison failed, no write
	}
	f.current = f.expected
	f.writes++
	if f.lost {
		return errors.New(syntheticMarker)
	}
	return nil
}

func TestM6DirectoryADRecordedCompareAndSet(t *testing.T) {
	for _, tc := range []struct {
		name        string
		direction   c.Direction
		ack, writes int
	}{{"disable", c.Apply, 1, 1}, {"separately approved recovery", c.Recover, 1, 1}, {"concurrent change", c.Apply, 0, 0}, {"lost reply", c.Apply, 0, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newADFixture(t, tc.direction)
			if tc.name == "concurrent change" {
				f.current = f.rec.Concurrent
			}
			f.lost = tc.name == "lost reply"
			a, i := f.adapter(), f.facts.Intent
			before := time.Now()
			r, err := a.Dispatch(graphContext(t), i)
			if errors.Is(err, c.ErrDispatchUnresolved) != f.lost {
				t.Fatal("incorrect outcome for lost reply or confirmed compare failure", err)
			}
			if tc.ack == 1 {
				if err != nil || c.ValidateDispatchReceipt(i, r) != nil {
					t.Fatal("missing AD acknowledgement", err)
				}
			} else if err == nil || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), syntheticMarker) || !reflect.DeepEqual(r, c.DispatchReceipt{}) {
				t.Fatal("uncertain result acknowledged or disclosed diagnostics")
			}
			if f.deadline.Before(before.Add(10*time.Second)) || f.deadline.After(time.Now().Add(10*time.Second)) {
				t.Fatal("missing ten-second upper bound")
			}
			if _, err := a.Dispatch(graphContext(t), i); err == nil {
				t.Fatal("accepted replay")
			}
			want := f.expected
			if tc.writes == 0 {
				want = f.rec.Concurrent
			}
			if a.Close() != nil || f.calls != 1 || f.writes != tc.writes || f.current != want || f.records != tc.ack {
				t.Fatal("wrong call, change or acknowledgement count", f.calls, f.writes, f.records)
			}
		})
	}
	t.Run("clearance alone", func(t *testing.T) {
		f := newADFixture(t, c.Recover)
		a := f.adapter()
		i := f.facts.Intent
		i.Grant.SignedBinding = nil
		i.Grant.Approver = c.Actor{}
		if _, err := a.Dispatch(graphContext(t), i); err == nil || a.Close() != nil || f.calls != 0 || f.started.Load() {
			t.Fatal("clearance alone reached writer")
		}
	})
	for name, edit := range map[string]func(*adScope){
		"unowned":            func(s *adScope) { s.parent.Applied = false },
		"parent id":          func(s *adScope) { s.parent.OperationID = "other" },
		"parent effect":      func(s *adScope) { s.parent.EffectDigest[0]++ },
		"parent identity":    func(s *adScope) { s.parent.Identity.PeerID = "other" },
		"parent case":        func(s *adScope) { s.parent.CaseID = "other" },
		"parent tenant":      func(s *adScope) { s.parent.TenantID = "other" },
		"parent target":      func(s *adScope) { s.parent.Target.Revision++ },
		"parent action":      func(s *adScope) { s.parent.Definition.Kind = c.RevokeSessions },
		"post-state":         func(s *adScope) { s.postState[0]++ },
		"intervening change": func(s *adScope) { s.unchanged = false },
		"hold":               func(s *adScope) { s.noHold = false },
	} {
		t.Run("recovery/"+name, func(t *testing.T) {
			f := newADFixture(t, c.Recover)
			edit(&f.scope)
			f.mustRefuse()
		})
	}
	for _, direction := range []c.Direction{c.Apply, c.Recover} {
		t.Run("already in requested state/"+string(direction), func(t *testing.T) {
			f := newADFixture(t, direction)
			f.scope.uac = f.expected
			f.current = f.expected
			for k := range f.scope.replicas {
				f.scope.replicas[k] = f.current
			}
			if direction == c.Recover {
				f.scope.postState = f.scope.stateDigest()
			}
			f.approve(f.facts.Intent.Grant.Preview.Input)
			f.mustRefuse()
		})
	}
}

func (f *adFixture) mustRefuse() {
	f.t.Helper()
	a := f.adapter()
	if _, err := a.Dispatch(graphContext(f.t), f.facts.Intent); err == nil || a.Close() != nil || f.calls != 0 || f.records != 0 {
		f.t.Fatal("unsafe AD operation reached transport or acknowledged", f.calls)
	}
}

func TestM6DirectoryADOrdinaryAccount(t *testing.T) {
	for _, direction := range []c.Direction{c.Apply, c.Recover} {
		for name, flags := range map[string]uint32{
			"missing normal account": 0,
			"interdomain trust":      0x200 | 0x800,
			"workstation trust":      0x200 | 0x1000,
			"server trust":           0x200 | 0x2000,
			"reserved high bit":      0x200 | 0x80000000,
			"unknown low bit":        0x200 | 0x4,
		} {
			t.Run(string(direction)+"/"+name, func(t *testing.T) {
				f := newADFixture(t, direction)
				if direction == c.Recover {
					flags |= 2
				}
				// Keep the recording, every replica, the parent state and the
				// signed approval consistent. Only account eligibility may fail.
				f.current, f.expected, f.scope.uac = flags, flags^2, flags
				for id := range f.scope.replicas {
					f.scope.replicas[id] = flags
				}
				f.scope.postState = f.scope.stateDigest()
				f.approve(f.facts.Intent.Grant.Preview.Input)
				f.mustRefuse()
			})
		}
	}
}

func adOutOfScope(t *testing.T) {
	for name, edit := range map[string]func(*adScope){
		"DN reused":                func(s *adScope) { s.objectGUID = "22222222-2222-4222-8222-222222222222" },
		"issuer":                   func(s *adScope) { s.domainGUID = "22222222-2222-4222-8222-222222222222" },
		"domain SID":               func(s *adScope) { s.domainSID = "S-1-5-21-111111111-222222222-33333333" },
		"object SID":               func(s *adScope) { s.sid = s.domainSID + "-1002" },
		"moved OU":                 func(s *adScope) { s.baseGUID = "22222222-2222-4222-8222-222222222222" },
		"group change":             func(s *adScope) { s.groups[0]++ },
		"role change":              func(s *adScope) { s.permission = "genericWrite" },
		"referral":                 func(s *adScope) { s.referral = true },
		"continuation":             func(s *adScope) { s.continuation = true },
		"observed replication lag": func(s *adScope) { s.replicas["dc2"] ^= 2 },
		"missing replica":          func(s *adScope) { delete(s.replicas, "dc2") },
		"extra replica":            func(s *adScope) { s.replicas["dc3"] = s.uac },
		"unpinned replica":         func(s *adScope) { s.replica = "dc2" },
		"not writable":             func(s *adScope) { s.writable = false },
		"unfenced":                 func(s *adScope) { s.fenced = false },
		"unqualified":              func(s *adScope) { s.qualification[0]++ },
		"operation":                func(s *adScope) { s.operation = "another" },
		"direction":                func(s *adScope) { s.definition.Direction = c.Recover },
		"missing admission":        func(s *adScope) { s.admittedAt = time.Time{} },
		"before admission":         func(s *adScope) { s.now = s.admittedAt.Add(-time.Microsecond) },
		"deadline":                 func(s *adScope) { s.now = s.now.Add(time.Minute) },
		"changed flags": func(s *adScope) {
			s.uac ^= 65536
			for k := range s.replicas {
				s.replicas[k] = s.uac
			}
		},
		"inventory drift": func(s *adScope) { s.inventory.ObservedAt = s.inventory.ObservedAt.Add(-time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newADFixture(t, c.Apply)
			edit(&f.scope)
			if name == "DN reused" && (f.dn == "" || f.dn != f.rec.DN || f.scope.objectGUID == f.rec.ObjectGUID) {
				t.Fatal("expected the former DN to identify a different GUID")
			}
			if f.scope.matches(f.facts.Intent) {
				t.Error("source snapshot accepted")
			}
			f.mustRefuse()
		})
	}
	for _, field := range []string{"Responder", "FartexHost", "ControlPlane", "EndpointAgent", "DomainController", "EmergencyAccess", "ServiceIdentity", "Privileged", "TransitivePrivilege", "PrimaryGroupPrivilege"} {
		for label, value := range map[string]c.ProtectionCheck{"unknown": 0, "protected": c.Protected} {
			t.Run(field+"/"+label, func(t *testing.T) {
				f := newADFixture(t, c.Apply)
				reflect.ValueOf(&f.scope.inventory).Elem().FieldByName(field).SetUint(uint64(value))
				f.approve(f.facts.Intent.Grant.Preview.Input)
				f.mustRefuse()
			})
		}
	}
	for name, id := range map[string]string{
		"star": "*", "parentheses": "()", "filter": "*)(objectGUID=*)", "backslash": "\\", "NUL": "\x00", "escaped comma": "CN=User\\, Name,OU=Enrolled",
		"newline": "01234567-89ab-4cde-8fed-cba987654321\n", "uppercase": "01234567-89AB-4CDE-8FED-CBA987654321",
		"mixed": "01234567-89Ab-4cde-8fed-cba987654321", "zero": "00000000-0000-0000-0000-000000000000",
		"RID below 1000": "S-1-5-21-111111111-222222222-333333333-999",
	} {
		t.Run(name, func(t *testing.T) {
			f := newADFixture(t, c.Apply)
			i := f.facts.Intent
			in := &i.Grant.Preview.Input
			if name == "RID below 1000" {
				in.Observed.Identity.Directory.SID = id
				f.scope.sid = id
			} else {
				in.Proposal.Target.ID = id
				in.Observed.Target.ID = id
				in.Observed.Identity.Directory.ObjectID = id
				f.scope.objectGUID = id
			}
			f.scope.inventory.Identity = in.Observed.Identity
			f.scope.inventory.Target = in.Observed.Target
			var err error
			in.Observed.ProtectionDigest, err = f.scope.inventory.Digest()
			if err != nil {
				t.Fatal(err)
			}
			in.Observed.StateDigest = f.scope.stateDigest()
			if f.scope.matches(i) {
				t.Error("invalid source identity")
			}
			f.refuseIntent(graphContext(t), i)
		})
	}
	for name, edit := range map[string]func(*c.Intent){
		"session revocation": func(i *c.Intent) { i.Grant.Preview.Input.Proposal.Definition.Kind = c.RevokeSessions },
		"wrong issuer":       func(i *c.Intent) { i.Grant.Preview.Input.Proposal.Definition.Platform = c.Entra },
		"version":            func(i *c.Intent) { i.Grant.Preview.Input.Proposal.Definition.Version++ },
		"invitation":         func(i *c.Intent) { i.EndpointNonce[0]++ },
		"epoch":              func(i *c.Intent) { i.AdmissionEpoch++ },
		"digest":             func(i *c.Intent) { i.EffectDigest[0]++ },
		"target":             func(i *c.Intent) { i.TargetDigest[0]++ },
		"operation":          func(i *c.Intent) { i.OperationID = "other" },
		"missing clearance":  func(i *c.Intent) { i.Grant.Preview.Input.Clearance = c.RecoveryClearance{} },
	} {
		t.Run("invalid intent/"+name, func(t *testing.T) {
			f := newADFixture(t, c.Recover)
			i := f.facts.Intent
			edit(&i)
			f.refuseIntent(graphContext(t), i)
		})
	}
}

func (f *adFixture) refuseIntent(ctx context.Context, i c.Intent) {
	f.t.Helper()
	h := &graphCounter{}
	a := &AD{handle: h}
	if _, err := a.Dispatch(ctx, i); err == nil || h.calls != 0 {
		f.t.Error("invalid request reached broker")
	}
	if _, err := dispatchAD(ctx, i, f.scope, f); err == nil || f.calls != 0 {
		f.t.Error("invalid request reached LDAPS")
	}
}

type nilADConn struct{}

func (*nilADConn) Modify(context.Context, *ldap.ModifyRequest) error {
	panic("called typed nil connection")
}

type cancelledADConn struct {
	cancel context.CancelFunc
	calls  int
}

func (c *cancelledADConn) Modify(context.Context, *ldap.ModifyRequest) error {
	c.calls++
	c.cancel()
	return nil
}

func TestM6DirectoryADTransport(t *testing.T) {
	f := newADFixture(t, c.Apply)
	i := f.facts.Intent
	f.refuseIntent(context.Background(), i)
	f.refuseIntent(nil, i)
	cancelled, cancel := context.WithTimeout(t.Context(), time.Second)
	cancel()
	f.refuseIntent(cancelled, i)
	ctx, stop := context.WithCancel(graphContext(t))
	defer stop()
	conn := &cancelledADConn{cancel: stop}
	if r, err := dispatchAD(ctx, i, f.scope, conn); !errors.Is(err, c.ErrDispatchUnresolved) || conn.calls != 1 || !reflect.DeepEqual(r, c.DispatchReceipt{}) {
		t.Fatal("acknowledged or retried a cancelled Modify")
	}
	other := newGraphFixture(t, c.Apply)
	f.refuseIntent(graphContext(t), other.facts.Intent)
	for _, conn := range []adConnection{nil, (*nilADConn)(nil)} {
		if _, err := dispatchAD(graphContext(t), i, f.scope, conn); err == nil {
			t.Fatal("accepted nil connection")
		}
	}
	for _, a := range []*AD{nil, {}, {handle: (*graphCounter)(nil)}} {
		if _, err := a.Dispatch(graphContext(t), i); err == nil || a.Close() == nil {
			t.Fatal("accepted empty capability")
		}
	}
	h := &graphCounter{}
	a := &AD{handle: h}
	if _, err := a.Dispatch(graphContext(t), i); err == nil || h.calls != 1 {
		t.Fatal("accepted unbound receipt")
	}
	if err := a.Close(); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("unsafe close")
	}
}

func TestM6DirectoryADSourceEvidence(t *testing.T) {
	// Isolate each time check from digest and signature validation.
	f := newADFixture(t, c.Recover)
	s, i := f.scope, f.facts.Intent
	if !s.matches(i) || !s.ownsDisable(i.Grant.Preview.Input) {
		t.Fatal("ineligible baseline")
	}
	dispatch, grant, clearance := i, i, i
	dispatch.Grant.Preview.Input.DispatchExpiresAt = s.now
	grant.Grant.ExpiresAt = s.now
	clearance.Grant.Preview.Input.Clearance.ExpiresAt = s.now
	if s.matches(dispatch) || s.matches(grant) || s.ownsDisable(clearance.Grant.Preview.Input) {
		t.Fatal("expired authority")
	}
	t.Run("unknown groups", func(t *testing.T) {
		f := newADFixture(t, c.Apply)
		f.scope.groups = [32]byte{}
		f.approve(f.facts.Intent.Grant.Preview.Input)
		f.mustRefuse()
	})
	t.Run("missing writer observation", func(t *testing.T) {
		f := newADFixture(t, c.Apply)
		in := f.facts.Intent.Grant.Preview.Input
		in.Observed.ReplicaIDs = []string{"dc2"}
		delete(f.scope.replicas, f.rec.Replica)
		f.approve(in)
		f.mustRefuse()
	})
}

// Simulate cancellation between the initial context check and the request.
type cancelAtDeadline struct {
	context.Context
	cancel context.CancelFunc
}

func (ctx cancelAtDeadline) Deadline() (time.Time, bool) {
	ctx.cancel()
	return ctx.Context.Deadline()
}

type failedADHandle struct{ receipt c.DispatchReceipt }

func (h *failedADHandle) Dispatch(context.Context, c.Intent) (c.DispatchReceipt, error) {
	return h.receipt, errGraphFixture
}
func (*failedADHandle) Close() error { panic("unexpected close") }

func TestM6DirectoryADBindings(t *testing.T) {
	if matchesADDomain("", "-1001") || matchesADDomain("S", "S") {
		t.Fatal("missing domain component")
	}
	f := newADFixture(t, c.Apply)
	i := f.facts.Intent
	for name, edit := range map[string]func(*c.DefinitionRef){
		"platform": func(ref *c.DefinitionRef) { ref.Platform = c.Entra },
		"kind":     func(ref *c.DefinitionRef) { ref.Kind = c.RevokeSessions },
		"version":  func(ref *c.DefinitionRef) { ref.Version++ },
	} {
		t.Run(name, func(t *testing.T) {
			ref := f.scope.definition
			edit(&ref)
			if adDefinition(ref) {
				t.Fatal("unexpected catalogue definition")
			}
		})
	}
	for name, edit := range map[string]func(*c.Intent){
		"epoch zero":          func(i *c.Intent) { i.AdmissionEpoch = 0; i.Execution.LeaseGeneration = 0 },
		"grant operation":     func(i *c.Intent) { i.Grant.OperationID = "other" },
		"execution operation": func(i *c.Intent) { i.Execution.OperationID = "other" },
		"preview operation": func(i *c.Intent) {
			i.OperationID = "other"
			i.Grant.OperationID = "other"
			i.Execution.OperationID = "other"
		},
		"invalid preview matching zero digest": func(i *c.Intent) {
			i.Grant.Preview.Input.Revision = 0
			i.OperationID = c.OperationID([32]byte{})
			i.Grant.OperationID = i.OperationID
			i.Execution.OperationID = i.OperationID
			i.TargetDigest, i.EffectDigest = c.IntentDigests(i.Grant.Preview, [32]byte{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			bad := i
			edit(&bad)
			f.refuseIntent(graphContext(t), bad)
		})
	}
	ctx, cancel := context.WithCancel(graphContext(t))
	defer cancel()
	if _, err := dispatchAD(cancelAtDeadline{ctx, cancel}, i, f.scope, f); err == nil || f.calls != 0 {
		t.Fatal("cancelled before Modify")
	}

	r := c.DispatchReceipt{OperationID: i.OperationID, AdmissionEpoch: i.AdmissionEpoch, SourceTime: f.scope.now, Status: c.ReceiptAcknowledged,
		PeerID: f.rec.Replica, TargetDigest: i.TargetDigest, EffectDigest: i.EffectDigest, Binding: f.route.Binding, ProviderRef: "ack", EvidenceRef: i.OperationID}
	if c.ValidateDispatchReceipt(i, r) != nil {
		t.Fatal("invalid baseline receipt")
	}
	a := &AD{handle: &failedADHandle{r}}
	if got, err := a.Dispatch(graphContext(t), i); err == nil || strings.Contains(err.Error(), "private") || !reflect.DeepEqual(got, c.DispatchReceipt{}) {
		t.Fatal("acknowledged a failed dispatch or disclosed a diagnostic")
	}
	s := adScope{replica: "dc1", replicas: map[string]uint32{"dc1": 0, "dc2": 0}}
	if s.converged([]string{"dc1", "other"}) {
		t.Fatal("missing replica read as zero")
	}
	for name, base := range map[string]string{
		"opaque": "enrolled", "uppercase": strings.ToUpper(f.rec.BaseGUID), "zero": "00000000-0000-0000-0000-000000000000", "trailing newline": f.rec.BaseGUID + "\n",
	} {
		t.Run("base GUID/"+name, func(t *testing.T) {
			f := newADFixture(t, c.Apply)
			in := f.facts.Intent.Grant.Preview.Input
			in.Observed.Identity.Directory.ScopeID = base
			f.scope.inventory.Identity = in.Observed.Identity
			f.scope.baseGUID = base
			f.route.Identity = in.Observed.Identity
			if name == "trailing newline" {
				if validADBase(base) {
					t.Fatal("invalid base")
				}
				return
			}
			f.approve(in)
			f.mustRefuse()
		})
	}
}
