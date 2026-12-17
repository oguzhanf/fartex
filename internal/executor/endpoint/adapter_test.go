package endpoint

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/executor/endpoint/internal/vrtest"
	"go.yaml.in/yaml/v4"
)

type recording struct {
	Reply                           json.RawMessage
	ProviderRef, ObserverGeneration string
	Checks                          []struct {
		Name, Failed     string
		Empty, Contained bool
	}
}

func readRecording(t *testing.T) (recording, []byte) {
	t.Helper()
	data, err := os.ReadFile("testdata/velociraptor-v0.77.4.json")
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := os.ReadFile("../../../deploy/containment/artifacts/EndpointContainment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	artifact = bytes.ReplaceAll(artifact, []byte("\r\n"), []byte("\n"))
	var rec recording
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(rec.Reply, fmt.Appendf(nil, "%x", sha256.Sum256(artifact))) {
		t.Fatal("artifact drift")
	}
	return rec, artifact
}

type countedHandle struct{ calls int }

func (h *countedHandle) Dispatch(context.Context, c.Intent) (c.DispatchReceipt, error) {
	h.calls++
	return c.DispatchReceipt{}, errFixture
}
func (*countedHandle) Close() error { return nil }

func TestM6EndpointFixedCatalogueOnly(t *testing.T) {
	for name, edit := range map[string]func(*c.Intent){
		"unredeemed": func(i *c.Intent) { i.EndpointNonce[0]++ },
		"linux":      func(i *c.Intent) { i.Grant.Preview.Input.Proposal.Definition.Platform = "linux" },
		"macOS":      func(i *c.Intent) { i.Grant.Preview.Input.Proposal.Definition.Platform = "macos" },
		"version":    func(i *c.Intent) { i.Grant.Preview.Input.Proposal.Definition.Version++ },
		"command":    func(i *c.Intent) { i.Grant.Preview.Input.Proposal.Definition.Kind = "command" },
		"directory":  func(i *c.Intent) { i.Grant.Preview.Input.Proposal.Definition.Kind = c.DisableAccount },
		"artifact":   func(i *c.Intent) { i.Grant.Preview.Definition.AdapterID = "Windows.Remediation.Quarantine" },
		"label":      func(i *c.Intent) { i.Grant.Preview.Definition.Effect = "Quarantine" },
		"client":     func(i *c.Intent) { i.Grant.Preview.Input.Observed.Identity.Endpoint.ClientID = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			i, _ := testInvite(t, c.IsolateHost, nil)
			i.EndpointNonce = [32]byte{}
			edit(&i)
			h := &countedHandle{}
			a := &Adapter{Handle: h}
			if _, err := a.Dispatch(t.Context(), i); err == nil || h.calls != 0 {
				t.Fatal("non-catalogue request reached broker")
			}
		})
	}
	_, raw := readRecording(t)
	var artifact struct {
		Name       string
		Parameters []map[string]any
		Sources    []struct{ Query string }
	}
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(&artifact); err != nil {
		t.Fatal(err)
	}
	if decoder.Decode(new(any)) != io.EOF || artifact.Name != "Fartex.Windows.EndpointContainment" ||
		!reflect.DeepEqual(artifact.Parameters, []map[string]any{{"name": "Invitation", "type": "string"}}) || len(artifact.Sources) != 1 {
		t.Fatal("only one fixed artifact and opaque invitation allowed")
	}
	q := strings.ToLower(artifact.Sources[0].Query)
	argv := `execve(argv=[ 'c:\\program files\\fartex\\fartex-endpoint-guard.exe', '--invitation', token])`
	if !strings.Contains(strings.Join(strings.Fields(q), " "), argv) || !strings.Contains(q, "invitation =~ '(?-i)^[0-9a-f]{64}$'") {
		t.Fatal("expected one fixed handler argument with a bounded opaque token")
	}
	if strings.Count(q, "execve(") != 1 || strings.Count(q, "fartex-endpoint-guard.exe") != 1 || !strings.Contains(q, "invitation") {
		t.Fatal("missing fixed guard invocation")
	}
	for _, bad := range []string{"cmd.exe", "powershell", "wscript", "shell(", "remediation.", "artifact.", "label(", "collect_client(", "eval("} {
		if strings.Contains(q, bad) {
			t.Fatalf("unapproved execution path %s", bad)
		}
	}
}

// Only registry and ledger facts are faked. Use the real one-shot broker,
// including its writer challenge, historical binding and receipt checks.
type harness struct {
	facts          c.DispatchFacts
	route          broker.ContainmentRoute
	writer         ed25519.PrivateKey
	reply          []byte
	started        atomic.Bool
	records, dials int
}

func (h *harness) ContainmentDispatchFacts(context.Context, c.Execution) (c.DispatchFacts, error) {
	f := h.facts
	f.Started = h.started.Load()
	return f, nil
}
func (h *harness) BeginContainmentDispatch(_ context.Context, i c.Intent, b c.DispatchBinding) error {
	if !reflect.DeepEqual(i, h.facts.Intent) || !reflect.DeepEqual(b, h.route.Binding) || !h.started.CompareAndSwap(false, true) {
		return errFixture
	}
	return nil
}
func (h *harness) RecordContainmentDispatch(_ context.Context, e c.Execution, r c.DispatchReceipt) error {
	h.records++
	if e != h.facts.Intent.Execution || !reflect.DeepEqual(r.Binding, h.route.Binding) {
		return errFixture
	}
	return c.ValidateDispatchReceipt(h.facts.Intent, r)
}
func (h *harness) Caller(context.Context) (string, ed25519.PublicKey, error) {
	return h.route.Binding.ExecutorID, h.route.Binding.ExecutorKey, nil
}
func (h *harness) Resolve(context.Context, string, string, c.TargetRef, c.DefinitionRef) (broker.ContainmentRoute, error) {
	return h.route, nil
}
func (h *harness) Dial(_ context.Context, route broker.ContainmentRoute) (broker.ContainmentPeer, error) {
	h.dials++
	return vrtest.NewRecordedContainmentPeer(route, h.facts.Intent, h.facts.Now, h.reply)
}
func (h *harness) WithWriter(_ context.Context, _ broker.ContainmentRoute, use func(crypto.Signer) error) error {
	return use(h.writer)
}

// This signer owns the pinned key but signs only the raw challenge, omitting
// the broker's operation, peer, target, domain and nonce bindings.
type wrongTranscript struct{ ed25519.PrivateKey }

func (wrongTranscript) Nonce() [32]byte { return [32]byte{1} }

func recordedBroker(t *testing.T, rec recording, m *machine, i c.Intent) *harness {
	t.Helper()
	in := i.Grant.Preview.Input
	h := &harness{writer: testKey(t), reply: rec.Reply}
	h.facts = c.DispatchFacts{Intent: i, Current: in.Observed, GrantKey: m.guard.GrantKey, Now: m.now, AdmittedAt: m.now, LeaseUntil: m.now.Add(25 * time.Second)}
	h.route = broker.ContainmentRoute{TenantID: in.TenantID, CaseID: in.CaseID, Target: in.Proposal.Target,
		Definition: in.Proposal.Definition, Identity: in.Observed.Identity, Incarnation: i.Execution.Incarnation, ExpiresAt: i.Grant.ExpiresAt,
		Binding: c.DispatchBinding{WriterID: "writer", ExecutorID: i.Execution.WorkerID, WriterKey: h.writer.Public().(ed25519.PublicKey),
			ExecutorKey: testKey(t).Public().(ed25519.PublicKey), CredentialRevision: in.CredentialRevision}}
	return h
}

func TestM6EndpointRecordedContract(t *testing.T) {
	rec, _ := readRecording(t)
	t.Run("guard requires committed broker dispatch", func(t *testing.T) {
		m := fixture(t, c.IsolateHost, nil)
		b := &broker.ContainmentBroker{}
		m.guard.Exchange.Broker = b
		var h *harness
		m.afterRedeem = func(final *c.Intent) {
			h = recordedBroker(t, rec, m, *final)
			b.Authority, b.Registry = h, h
		}
		m.beforeIsolate = func() {
			if h == nil || !h.started.Load() || h.records != 1 || h.dials != 1 {
				t.Fatal("local effect preceded broker dispatch and acknowledgement")
			}
		}
		m.apply(t)
		if _, err := m.guard.Apply(t.Context(), m.invite); err == nil || m.isolates != 1 || h.dials != 1 || h.records != 1 {
			t.Fatal("replay of completed broker operation")
		}
	})
	m := fixture(t, c.IsolateHost, nil)
	i, err := m.guard.Redeem(t.Context(), m.invite, m.local.Observed)
	if err != nil || m.gates != 1 || m.writes() != 0 {
		t.Fatal("redemption", err)
	}
	in := i.Grant.Preview.Input
	h := recordedBroker(t, rec, m, i)
	for _, pair := range [][2]string{
		{"v0.77.4", "v0.77.5"}, {"C.0123456789abcdef", "C.other"}, {"F.1234ABCD", "Quarantine"},
		{"Fartex.Windows.EndpointContainment", "Windows.Remediation.Quarantine"},
		{"FlowId", "flowid"}, {"{", `{"FlowId":"F.1234ABCD",`}, {"{", `{"Arguments":"other",`},
		{"ArtifactSHA256\": \"", "ArtifactSHA256\": \"0"},
	} {
		bad := bytes.Replace(rec.Reply, []byte(pair[0]), []byte(pair[1]), 1)
		if _, err := vrtest.NewRecordedContainmentPeer(h.route, i, m.now, bad); err == nil {
			t.Fatalf("accepted drift %q", pair[1])
		}
	}
	peer, err := vrtest.NewRecordedContainmentPeer(h.route, i, m.now, rec.Reply)
	if err != nil {
		t.Fatal(err)
	}
	if err := peer.Authenticate(t.Context(), wrongTranscript{h.writer}); err == nil {
		t.Fatal("writer proof accepted a signature over an unbound challenge")
	}
	if _, err := peer.Dispatch(t.Context(), i); err == nil {
		t.Fatal("failed proof left the peer authenticated")
	}
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	peer, err = vrtest.NewRecordedContainmentPeer(h.route, i, m.now, rec.Reply)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := peer.Dispatch(t.Context(), i); err == nil {
		t.Fatal("direct invocation bypassed broker")
	}
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	b := &broker.ContainmentBroker{Authority: h, Registry: h}
	handle, err := b.OpenContainment(t.Context(), i.Execution)
	if err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Handle: handle}
	r, err := a.Dispatch(t.Context(), i)
	if err != nil || r.ProviderRef != rec.ProviderRef || c.ValidateDispatchReceipt(i, r) != nil {
		t.Fatal("flow acknowledgement", r.Status, err)
	}
	if _, err := a.Dispatch(t.Context(), i); err == nil {
		t.Fatal("duplicate delivery")
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}

	observer := testKey(t)
	i.AdmittedAt, i.WriterID, i.ObserverID = m.now, h.route.Binding.WriterID, "observer"
	i.ObserverGeneration, i.ObserverKey = rec.ObserverGeneration, observer.Public().(ed25519.PublicKey)
	if len(rec.Checks) != 7 {
		t.Fatal("incomplete observation fixture")
	}
	for _, check := range rec.Checks {
		t.Run(check.Name, func(t *testing.T) {
			o := c.Observation{TenantID: in.TenantID, CaseID: in.CaseID, OperationID: i.OperationID, AdmissionEpoch: i.AdmissionEpoch,
				Identity: in.Observed.Identity, PathID: in.Observed.PathID, ObserverID: i.ObserverID, ObserverGeneration: i.ObserverGeneration,
				TargetDigest: i.TargetDigest, EffectDigest: i.EffectDigest, SourceTime: m.now.Add(time.Second), ObservedAt: m.now.Add(2 * time.Second),
				ArtifactRevision: 1, ProfileRevision: 1, EvidenceIDs: []string{"independent"}, EvidenceDigests: [][32]byte{{9}}}
			if !check.Empty {
				controls, effects, err := c.RequiredObservationChecks(i)
				if err != nil {
					t.Fatal(err)
				}
				result := func(id string) c.CheckResult {
					if id == check.Failed {
						return c.CheckFail
					}
					return c.CheckPass
				}
				for j, v := range controls {
					controls[j].Result = result(v.ControlID)
				}
				for j, v := range effects {
					effects[j].Result = result(v.EffectID)
				}
				o.Controls, o.Effects = controls, effects
			}
			signed, err := c.SignObservation(o, observer)
			if err != nil {
				t.Fatal(err)
			}
			v, err := c.EvaluateEffect(i, signed, o.ObservedAt)
			if err != nil || v.Contained != check.Contained || check.Empty && v.State != "unknown" || !v.Contained && len(v.Gaps) == 0 {
				t.Fatalf("independent verdict %+v err=%v", v, err)
			}
		})
	}
	if h.records != 1 || h.dials != 1 || m.writes() != 0 {
		t.Fatal("reconciliation triggered another delivery")
	}
}
