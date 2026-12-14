package kubernetes

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/collector/brokered"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/reach"
)

type kindFixture struct {
	reg                                    Registration
	directory, endpoint, token, wrongToken string
	client                                 *http.Client
}

func kindSetup(t *testing.T) *kindFixture {
	t.Helper()
	dir := os.Getenv("FXM2K_TEST_STATE")
	if dir == "" {
		t.Skip("requires the disposable kind runner")
	}
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal("kind fixture input missing")
		}
		return strings.TrimSpace(string(data))
	}
	reg := fixtureRegistration([]byte(read("ca.pem")), "kubernetes")
	reg.NamespaceUID, reg.PodUID, reg.ServiceAccountUID = read("namespace-uid"), read("pod-uid"), read("reader-uid")
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(reg.CAPEM) {
		t.Fatal("kind fixture CA invalid")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: reg.ServerName, MinVersion: tls.VersionTLS12}}
	t.Cleanup(transport.CloseIdleConnections)
	return &kindFixture{reg: reg, directory: dir, endpoint: read("endpoint"), token: read("reader-token"),
		wrongToken: read("wrong-token"), client: &http.Client{Transport: transport, Timeout: 10 * time.Second}}
}

type fixtureClaims struct {
	Expires    int64    `json:"exp"`
	Issuer     string   `json:"iss"`
	Audience   []string `json:"aud"`
	Kubernetes struct {
		Namespace      string
		ServiceAccount struct{ Name, UID string }
	} `json:"kubernetes.io"`
}

func tokenClaims(t *testing.T, token string) fixtureClaims {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatal("kind fixture token invalid")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims fixtureClaims
	if err != nil || json.Unmarshal(payload, &claims) != nil || claims.Expires <= 0 {
		t.Fatal("kind fixture token has no expiry")
	}
	return claims
}

func tokenExpiry(t *testing.T, token string) time.Time {
	return time.Unix(tokenClaims(t, token).Expires, 0)
}

func (f *kindFixture) request(t *testing.T, method, path, token string, payload []byte) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, f.endpoint+path, bytes.NewReader(payload))
	if err != nil {
		t.Fatal("cannot construct kind fixture probe")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal("kind authorization probe failed")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		t.Fatal("cannot read kind authorization result")
	}
	return resp.StatusCode, data
}

const allowedEventPath = "/apis/events.k8s.io/v1/namespaces/fxm2k-allowed/events"

func TestM2KindCollectsWithReadOnlyRole(t *testing.T) {
	t.Parallel()
	f := kindSetup(t)
	scope := fixtureScope(f.reg, f.endpoint)
	execution := reach.Execution{CollectionID: "fixture-collection", JobID: "fixture-job", Worker: "kind-worker", LeaseGeneration: 1}
	b, scope := newFixtureBroker(t, f.reg, scope, f.token, execution)
	conn, err := b.Open(t.Context(), execution)
	if err != nil || conn == nil {
		t.Fatal("open kind through the real credential broker")
	}
	sink := &testSink{}
	if err := (Connector{}).Collect(t.Context(), conn, scope, sink); err != nil {
		t.Fatalf("bound-token collection failed: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal("close kind broker capability")
	}
	claims := tokenClaims(t, f.token)
	if !slices.Equal(claims.Audience, []string{f.reg.Audience}) || claims.Issuer != f.reg.Issuer ||
		claims.Kubernetes.Namespace != f.reg.Namespace || claims.Kubernetes.ServiceAccount.UID != f.reg.ServiceAccountUID ||
		claims.Kubernetes.ServiceAccount.Name != f.reg.ServiceAccount {
		t.Fatal("kind token did not represent the expected registered reader identity and audience")
	}
	var event, log, metadata bool
	for _, item := range sink.items {
		data := string(item.data)
		if !strings.Contains(data, f.reg.ClusterID) || !strings.Contains(data, f.reg.NamespaceUID) ||
			!strings.Contains(data, f.reg.PodUID) || !strings.Contains(data, `"requested_window"`) ||
			!strings.Contains(data, `"covered_window"`) || item.item.Source != scope.Target.Source {
			t.Fatal("native record lost its identity or window attribution")
		}
		event = event || strings.Contains(data, `"kind":"event"`) && bytes.Contains(nativeRecord(t, item.data), []byte("Scheduled"))
		log = log || strings.Contains(data, `"kind":"pod-log"`) && bytes.Contains(nativeRecord(t, item.data), []byte("fxm2k-log-canary"))
		metadata = metadata || strings.Contains(data, `"kind":"pod-metadata"`) && strings.Contains(data, `"container":"app"`) &&
			strings.Contains(data, "sha256:") && !strings.Contains(data, "fxm2k-hidden-pod-field")
	}
	if !event || !log || !metadata {
		t.Fatal("missing the expected scheduling event, workload log or allowlisted pod metadata")
	}
	for _, path := range []string{
		"/api/v1/namespaces/fxm2k-allowed/secrets/fxm2k-secret",
		"/apis/events.k8s.io/v1/namespaces/fxm2k-neighbor/events",
		"/apis/events.k8s.io/v1/events",
		"/api/v1/nodes",
		"/api/v1/namespaces/fxm2k-allowed/pods/other",
		"/api/v1/namespaces/fxm2k-allowed/pods/other/log",
	} {
		if status, _ := f.request(t, "GET", path, f.token, nil); status != http.StatusForbidden {
			t.Fatalf("unapproved read was not forbidden, status %d", status)
		}
	}
	for _, check := range []struct{ verb, resource, name, subresource string }{
		{"create", "pods", f.reg.Pod, "exec"},
		{"get", "pods", f.reg.Pod, "exec"},
		{"create", "pods", f.reg.Pod, "attach"},
		{"get", "pods", f.reg.Pod, "attach"},
		{"create", "pods", f.reg.Pod, "portforward"},
		{"get", "pods", f.reg.Pod, "portforward"},
		{"get", "pods", f.reg.Pod, "ephemeralcontainers"},
		{"patch", "pods", f.reg.Pod, "ephemeralcontainers"},
		{"update", "pods", f.reg.Pod, "ephemeralcontainers"},
		{"patch", "pods", f.reg.Pod, ""},
		{"delete", "pods", f.reg.Pod, ""},
		{"create", "configmaps", "", ""},
		{"create", "serviceaccounts", f.reg.ServiceAccount, "token"},
	} {
		body, err := json.Marshal(map[string]any{
			"apiVersion": "authorization.k8s.io/v1", "kind": "SelfSubjectAccessReview",
			"spec": map[string]any{"resourceAttributes": map[string]string{
				"verb": check.verb, "resource": check.resource, "name": check.name,
				"subresource": check.subresource, "namespace": f.reg.Namespace}},
		})
		if err != nil {
			t.Fatal("cannot encode kind authorization probe")
		}
		status, data := f.request(t, "POST", "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", f.token, body)
		var review struct {
			Status struct {
				Allowed         *bool
				EvaluationError string
			}
		}
		if status != http.StatusCreated || json.Unmarshal(data, &review) != nil || review.Status.Allowed == nil ||
			*review.Status.Allowed || review.Status.EvaluationError != "" {
			t.Fatalf("reader authorization check failed for %s %s/%s", check.verb, check.resource, check.subresource)
		}
	}
	t.Run("wrong_audience", func(t *testing.T) {
		if status, _ := f.request(t, "GET", allowedEventPath, f.wrongToken, nil); status != http.StatusUnauthorized {
			t.Fatalf("kind did not reject the wrong audience, status %d", status)
		}
		wrongBroker, _ := newFixtureBroker(t, f.reg, scope, f.wrongToken, execution)
		if conn, err := wrongBroker.Open(t.Context(), execution); conn != nil || !errors.Is(err, reach.ErrDenied) {
			t.Fatal("the broker accepted a wrong-audience token")
		}
	})
	t.Run("expired_token", func(t *testing.T) {
		t.Parallel()
		expiry := tokenExpiry(t, f.token)
		if time.Until(expiry) > 11*time.Minute {
			t.Fatal("fixture issued a longer token than expected")
		}
		for {
			if status, _ := f.request(t, "GET", allowedEventPath, f.token, nil); status == http.StatusUnauthorized {
				if time.Now().Before(expiry) {
					t.Fatal("reader stopped authenticating before token expiry")
				}
				break
			}
			if time.Now().After(expiry.Add(90 * time.Second)) {
				t.Fatal("API accepted an expired token past expected clock skew")
			}
			select {
			case <-t.Context().Done():
				t.Fatal("interrupted while waiting for genuine token expiry")
			case <-time.After(5 * time.Second):
			}
		}
		scope := fixtureScope(f.reg, f.endpoint)
		expiredBroker, _ := newFixtureBroker(t, f.reg, scope, f.token, execution)
		if conn, err := expiredBroker.Open(t.Context(), execution); conn != nil || !errors.Is(err, reach.ErrDenied) {
			t.Fatal("the broker began a new session with a genuinely expired token")
		}
	})
}

type kindLedger struct {
	attempt          reach.Attempt
	used             reach.Usage
	key              evidence.CustodyVerificationKey
	afterFirstCommit func() error
	objects          []evidence.AcquisitionObject
	recorded         []json.RawMessage
	ended            int
	outcome          reach.Outcome
}

func (l *kindLedger) ClaimBrokered(context.Context, string) (*reach.Attempt, error) {
	return &l.attempt, nil
}
func (l *kindLedger) VerifyReach(_ context.Context, caseID string, execution reach.Execution) (reach.Scope, error) {
	if caseID != l.attempt.CaseID || execution != l.attempt.Execution {
		return reach.Scope{}, reach.ErrDenied
	}
	return l.attempt.Scope, nil
}
func (l *kindLedger) TouchBrokered(ctx context.Context, caseID string, execution reach.Execution) error {
	_, err := l.VerifyReach(ctx, caseID, execution)
	return err
}
func (l *kindLedger) BeginBrokeredSession(ctx context.Context, caseID string, execution reach.Execution, _ time.Time) error {
	return l.TouchBrokered(ctx, caseID, execution)
}
func (l *kindLedger) EndBrokeredSession(ctx context.Context, caseID string, execution reach.Execution) error {
	if err := l.TouchBrokered(ctx, caseID, execution); err != nil {
		return err
	}
	l.ended++
	return nil
}
func (l *kindLedger) ReserveBrokered(ctx context.Context, caseID string, execution reach.Execution, u reach.Usage) error {
	if err := l.TouchBrokered(ctx, caseID, execution); err != nil {
		return err
	}
	l.used.Requests += u.Requests
	l.used.Pages += u.Pages
	l.used.Bytes += u.Bytes
	l.used.Objects += u.Objects
	limits := l.attempt.Scope.Limits
	if l.used.Requests > limits.Requests || l.used.Pages > limits.Pages || l.used.Bytes > limits.Bytes || l.used.Objects > limits.Objects {
		return reach.ErrBounds
	}
	return nil
}
func (l *kindLedger) CommitBrokered(_ context.Context, _ string, _ reach.Execution, receipt evidence.SignedCustodyRecord) error {
	manifest, err := receipt.VerifyManifest(l.key)
	if err != nil || manifest.Object == nil || manifest.Object.Restricted == nil {
		return errors.New("unverified kind fixture receipt")
	}
	l.objects = append(l.objects, *manifest.Object)
	l.recorded = append(l.recorded, receipt.Payload)
	if len(l.objects) == 1 && l.afterFirstCommit != nil {
		return l.afterFirstCommit()
	}
	return nil
}
func (l *kindLedger) CheckpointBrokered(_ context.Context, _ string, _ reach.Execution, cp reach.Checkpoint, receipt evidence.SignedCustodyRecord) error {
	record, err := receipt.VerifyCheckpoint(l.key)
	if err != nil || record.Coverage.State != cp.Coverage.State {
		return errors.New("unverified kind checkpoint")
	}
	l.recorded = append(l.recorded, receipt.Payload)
	return nil
}
func (l *kindLedger) FinishBrokered(_ context.Context, _ string, _ reach.Execution, outcome reach.Outcome, receipt evidence.SignedCustodyRecord) error {
	manifest, err := receipt.VerifyManifest(l.key)
	if err != nil || manifest.Status != string(outcome.State) {
		return errors.New("unverified kind outcome")
	}
	l.outcome = outcome
	l.recorded = append(l.recorded, receipt.Payload)
	return nil
}

func (f *kindFixture) admin(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "kubectl", append([]string{"--kubeconfig", filepath.Join(f.directory, "admin.yaml")}, args...)...)
	return cmd.Run()
}

func TestM2KindPermissionLossReportsGap(t *testing.T) {
	f := kindSetup(t)
	scope := fixtureScope(f.reg, f.endpoint)
	execution := reach.Execution{CollectionID: "fixture-collection", JobID: "fixture-job", Worker: "kind-worker", LeaseGeneration: 1}
	b, scope := newFixtureBroker(t, f.reg, scope, f.token, execution)
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal("cannot generate fixture custody key")
	}
	signer, err := evidence.NewEd25519CustodySigner("kind-fixture", private)
	if err != nil {
		t.Fatal("cannot open fixture custody signer")
	}
	restrictedDir := t.TempDir()
	restricted, err := evidence.OpenRestrictedStore(restrictedDir)
	if err != nil {
		t.Fatal("cannot open fixture custody store")
	}
	t.Cleanup(func() { restricted.Close() })
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := f.admin(ctx, "apply", "-f", filepath.Join(f.directory, "rbac.yaml")); err != nil {
			t.Error("could not restore fixture RoleBinding")
			return
		}
		for {
			status, _ := f.request(t, "GET", allowedEventPath, f.token, nil)
			if status == http.StatusOK {
				return
			}
			select {
			case <-ctx.Done():
				t.Error("restored fixture RoleBinding did not propagate")
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	})
	ledger := &kindLedger{
		attempt: reach.Attempt{CaseID: scope.CaseID, Scope: scope, ExpectedCoverage: "workload-events",
			Execution: execution},
		key: evidence.CustodyVerificationKey{Reference: "kind-fixture", PublicKey: public},
		afterFirstCommit: func() error {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			if err := f.admin(ctx, "-n", f.reg.Namespace, "delete", "rolebinding", "reader"); err != nil {
				return errors.New("could not withdraw fixture permission")
			}
			for {
				status, _ := f.request(t, "GET", allowedEventPath, f.token, nil)
				if status == http.StatusForbidden {
					return nil
				}
				select {
				case <-ctx.Done():
					return errors.New("withdrawal did not propagate")
				case <-time.After(100 * time.Millisecond):
				}
			}
		},
	}
	worker := &brokered.Worker{
		Ledger: ledger, Broker: b, Custody: brokered.NewCustody(nil, restricted, signer, ledger),
		Profiles: []brokered.Profile{{ID: ProfileID, Revision: ProfileRevision, Connector: Connector{}}},
		Identity: "kind-worker", Version: "kind-fixture",
	}
	didWork, err := observeWorker(t, worker, ledger, f.token)
	if !didWork || !errors.Is(err, brokered.ErrCollectionFailed) || ledger.outcome.State != reach.OutcomePartial ||
		ledger.outcome.Coverage.State != reach.CoveragePartial || !ledger.outcome.Coverage.SourceLive ||
		!slices.Contains(ledger.outcome.Coverage.Gaps, reach.GapAccessDenied) ||
		!ledger.outcome.Coverage.WindowStart.Equal(scope.WindowStart) || !ledger.outcome.Coverage.WindowEnd.Equal(scope.WindowEnd) ||
		slices.Contains(ledger.outcome.Coverage.ExpectedClasses, "control-plane-audit") || len(ledger.objects) == 0 {
		t.Fatal("permission loss failed to preserve evidence and report an accurate partial outcome")
	}
	reader, err := evidence.OpenRestrictedReader(restrictedDir, func(context.Context, evidence.RestrictedReceipt) error { return nil })
	if err != nil {
		t.Fatal("failed to open authorized fixture custody reader")
	}
	defer reader.Close()
	for _, object := range ledger.objects {
		original, err := reader.OpenOriginal(t.Context(), *object.Restricted)
		if err != nil {
			t.Fatal("verified object was not recoverable after permission loss")
		}
		data, readErr := io.ReadAll(original)
		original.Close()
		if readErr != nil || !bytes.Contains(data, []byte(`"kind":"event"`)) ||
			!bytes.Contains(data, []byte(`"control_plane_audit":"unavailable"`)) ||
			!bytes.Contains(data, []byte(f.reg.PodUID)) {
			t.Fatal("preserved workload event was missing provenance or misreported as audit")
		}
	}
}
