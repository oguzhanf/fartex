package kubernetes

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/reach"
)

const syntheticText = "fixture-private-source-text"

type fixtureSession struct {
	info  SessionInfo
	token string
	calls atomic.Int32
}

func (f *fixtureSession) Source() string                 { return f.info.Registration.ClusterID }
func (f *fixtureSession) Close() error                   { return nil }
func (f *fixtureSession) KubernetesSession() SessionInfo { return f.info }

// The fake retains the bearer on the broker side of the handoff.
func (f *fixtureSession) KubernetesRoundTrip(_ context.Context, peer io.ReadWriter, request *http.Request) (SessionResponse, error) {
	f.calls.Add(1)
	request = request.Clone(request.Context())
	request.Header.Set("Authorization", "Bearer "+f.token)
	if err := request.Write(peer); err != nil {
		return SessionResponse{}, err
	}
	response, err := http.ReadResponse(bufio.NewReader(peer), request)
	if err != nil {
		return SessionResponse{}, err
	}
	return SessionResponse{StatusCode: response.StatusCode, ContentEncoding: response.Header.Get("Content-Encoding"), Body: response.Body}, nil
}

var _ Connection = (*fixtureSession)(nil)

type bareSession struct{}

func (bareSession) Close() error { return nil }

type capturedItem struct {
	item reach.Item
	data []byte
}

type testSink struct {
	requests, pages int
	items           []capturedItem
	checkpoints     []reach.Checkpoint
}

func (s *testSink) Request(context.Context) error    { s.requests++; return nil }
func (s *testSink) Page(context.Context) error       { s.pages++; return nil }
func (s *testSink) Resume() (reach.Checkpoint, bool) { return reach.Checkpoint{}, false }
func (s *testSink) Put(_ context.Context, item reach.Item, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.items = append(s.items, capturedItem{item: item, data: data})
	return nil
}
func (s *testSink) Checkpoint(_ context.Context, cursor reach.Cursor, coverage reach.Coverage) error {
	s.checkpoints = append(s.checkpoints, reach.Checkpoint{Cursor: cursor, Coverage: coverage})
	return nil
}

func fixtureRegistration(ca []byte, serverName string) Registration {
	return Registration{
		ClusterID: "fixture-cluster", Namespace: "fxm2k-allowed", NamespaceUID: "fixture-namespace-uid",
		Pod: "workload", PodUID: "fixture-pod-uid", Container: "app", ServiceAccount: "reader",
		ServiceAccountUID: "fixture-reader-uid", Issuer: "https://kubernetes.default.svc.cluster.local",
		Audience: "https://kubernetes.default.svc.cluster.local", ServerName: serverName, CAPEM: ca,
		LogOverlap: time.Minute,
	}
}

func fixtureScope(r Registration, destination string) reach.Scope {
	now := time.Now().UTC().Truncate(time.Microsecond)
	return reach.Scope{
		TenantID: "fixture-tenant", CaseID: "fixture-case", PolicyRevision: 1,
		Target: reach.Target{
			ID: "fixture-target", Revision: 1, ProfileID: ProfileID, ProfileRevision: ProfileRevision,
			Operation: Operation, Purpose: "defensive-collection", Destination: destination,
			Peer: r.Peer(), Source: r.ClusterID, Boundary: r.Boundary(),
			CredentialBinding: "fixture-credential", CredentialRevision: 1,
		},
		WindowStart: now.Add(-5 * time.Minute), WindowEnd: now.Add(15 * time.Second), ExpiresAt: now.Add(time.Minute),
		Limits: reach.Limits{Requests: 12, Pages: 12, Objects: 64, Bytes: 2 << 20, Deadline: 30 * time.Second, Concurrent: 1},
	}
}

func testServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, Registration) {
	t.Helper()
	s := httptest.NewTLSServer(handler)
	t.Cleanup(s.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})
	return s, fixtureRegistration(ca, "example.com")
}

func TestM2KubernetesRejectsUnapprovedAPI(t *testing.T) {
	var sawRequests atomic.Int32
	server, reg := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
		sawRequests.Add(1)
		http.Error(w, syntheticText, http.StatusForbidden)
	})
	scope := fixtureScope(reg, server.URL)
	ctx := t.Context()

	for _, tc := range []struct {
		name string
		read apiRead
	}{
		{"secrets", apiRead{method: "GET", namespace: reg.Namespace, resource: "secrets", name: "canary"}},
		{"other_namespace", apiRead{method: "GET", namespace: "fxm2k-neighbor", resource: "events"}},
		{"cluster_scope", apiRead{method: "GET", resource: "events"}},
		{"nodes", apiRead{method: "GET", resource: "nodes"}},
		{"exec", apiRead{method: "POST", namespace: reg.Namespace, resource: "pods", name: reg.Pod, subresource: "exec"}},
		{"attach", apiRead{method: "POST", namespace: reg.Namespace, resource: "pods", name: reg.Pod, subresource: "attach"}},
		{"port_forward", apiRead{method: "POST", namespace: reg.Namespace, resource: "pods", name: reg.Pod, subresource: "portforward"}},
		{"debug", apiRead{method: "PATCH", namespace: reg.Namespace, resource: "pods", name: reg.Pod, subresource: "ephemeralcontainers"}},
		{"mutation", apiRead{method: "PATCH", namespace: reg.Namespace, resource: "pods", name: reg.Pod}},
		{"other_pod", apiRead{method: "GET", namespace: reg.Namespace, resource: "pods", name: "another"}},
		{"other_container", apiRead{method: "GET", namespace: reg.Namespace, resource: "pods", name: reg.Pod, subresource: "log", container: "another"}},
		{"audit", apiRead{method: "GET", namespace: reg.Namespace, resource: "audit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := &fixtureSession{info: SessionInfo{Registration: reg, Target: scope.Target, ExpiresAt: scope.ExpiresAt}, token: "fixture-bearer"}
			sink := &testSink{}
			a := newAcquisition(ctx, session, scope, sink, reg)
			_, err := a.get(tc.read)
			if !errors.Is(err, reach.ErrDenied) || sink.requests != 0 || sink.pages != 0 || session.calls.Load() != 0 {
				t.Fatal("unauthorized operation passed pre-dispatch checks")
			}
		})
	}

	t.Run("ambient_credentials", func(t *testing.T) {
		config := filepath.Join(t.TempDir(), "fixture-kubeconfig")
		if err := os.WriteFile(config, []byte(syntheticText), 0600); err != nil {
			t.Fatal("cannot stage synthetic kubeconfig")
		}
		t.Setenv("KUBECONFIG", config)
		t.Setenv("KUBERNETES_SERVICE_HOST", "127.0.0.1")
		t.Setenv("KUBERNETES_SERVICE_PORT", "12345")
		t.Setenv("KUBERNETES_BEARER_TOKEN", "fixture-ambient-bearer")
		if err := (Connector{}).Collect(ctx, bareSession{}, scope, &testSink{}); !errors.Is(err, reach.ErrDenied) {
			t.Fatal("collection did not require a broker capability")
		}
	})

	for _, tc := range []struct {
		name   string
		change func(*Registration, *reach.Scope, *SessionInfo)
	}{
		{"wrong_name", func(r *Registration, s *reach.Scope, _ *SessionInfo) {
			r.ServerName = "fixture-wrong-peer.invalid"
			s.Target.Peer = r.Peer()
		}},
		{"changed_peer_pin", func(r *Registration, _ *reach.Scope, _ *SessionInfo) {
			r.ServerName = "fixture-wrong-peer.invalid"
		}},
		{"changed_namespace_uid", func(r *Registration, _ *reach.Scope, _ *SessionInfo) {
			r.NamespaceUID = "fixture-replacement-namespace"
		}},
		{"changed_service_account_uid", func(r *Registration, _ *reach.Scope, _ *SessionInfo) {
			r.ServiceAccountUID = "fixture-replacement-reader"
		}},
		{"expired_session", func(_ *Registration, _ *reach.Scope, i *SessionInfo) {
			i.ExpiresAt = time.Now().Add(-time.Second)
		}},
		{"out_of_bound_log_acquisition", func(r *Registration, s *reach.Scope, _ *SessionInfo) {
			s.WindowEnd = time.Now().Add(-2 * r.LogOverlap).UTC().Truncate(time.Microsecond)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registration, approved := reg, scope
			info := SessionInfo{Registration: registration, ExpiresAt: approved.ExpiresAt}
			tc.change(&registration, &approved, &info)
			info.Registration = registration
			info.Target = approved.Target
			session := &fixtureSession{info: info, token: "fixture-bearer"}
			err := (Connector{}).Collect(ctx, session, approved, &testSink{})
			if !errors.Is(err, reach.ErrDenied) || session.calls.Load() != 0 {
				t.Fatal("unapproved peer, identity or session reached authentication")
			}
		})
	}
	if sawRequests.Load() != 0 {
		t.Fatal("an unapproved network request reached a server")
	}
}

func TestM2KubernetesNoRedirectOrProxy(t *testing.T) {
	var leaked atomic.Int32
	other, _ := testServer(t, func(w http.ResponseWriter, _ *http.Request) { leaked.Add(1); w.WriteHeader(200) })
	t.Setenv("HTTPS_PROXY", other.URL)
	var accepted atomic.Int32
	server, reg := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer fixture-bearer" {
			accepted.Add(1)
		}
		w.Header().Set("Location", other.URL)
		http.Error(w, syntheticText, http.StatusFound)
	})
	scope := fixtureScope(reg, server.URL)
	session := &fixtureSession{info: SessionInfo{Registration: reg, Target: scope.Target, ExpiresAt: scope.ExpiresAt}, token: "fixture-bearer"}
	err := (Connector{}).Collect(t.Context(), session, scope, &testSink{})
	if err == nil || strings.Contains(err.Error(), syntheticText) || strings.Contains(err.Error(), other.URL) ||
		accepted.Load() != 1 || leaked.Load() != 0 {
		t.Fatal("redirect, proxy or diagnostic escaped the approved boundary")
	}
}

func TestM2KubernetesReportsPermissionLossAndAuditGap(t *testing.T) {
	stamp := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	server, reg := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			fmt.Fprintf(w, `{"kind":"EventList","apiVersion":"events.k8s.io/v1","metadata":{},"items":[{"kind":"Event","apiVersion":"events.k8s.io/v1","metadata":{"name":"fixture-event","namespace":"fxm2k-allowed","uid":"fixture-event-uid","resourceVersion":"7"},"regarding":{"kind":"Pod","namespace":"fxm2k-allowed","name":"workload","uid":"fixture-pod-uid"},"eventTime":%q,"note":%q}]}`, stamp, syntheticText)
			return
		}
		http.Error(w, syntheticText, http.StatusForbidden)
	})
	scope := fixtureScope(reg, server.URL)
	session := &fixtureSession{info: SessionInfo{Registration: reg, Target: scope.Target, ExpiresAt: scope.ExpiresAt}, token: "fixture-bearer"}
	sink := &testSink{}
	err := (Connector{}).Collect(t.Context(), session, scope, sink)
	if !errors.Is(err, reach.ErrDenied) || strings.Contains(err.Error(), syntheticText) {
		t.Fatal("permission loss did not return a safe denial")
	}
	if len(sink.items) != 1 || !bytes.Contains(nativeRecord(t, sink.items[0].data), []byte(syntheticText)) || len(sink.checkpoints) == 0 {
		t.Fatal("permission loss discarded already captured event data")
	}
	t.Run("gap", func(t *testing.T) {
		got := sink.checkpoints[len(sink.checkpoints)-1].Coverage
		if got.State != reach.CoveragePartial || !got.SourceLive || !got.WindowStart.Equal(scope.WindowStart) || !got.WindowEnd.Equal(scope.WindowEnd) ||
			!slices.Contains(got.Gaps, reach.GapAccessDenied) {
			t.Fatal("permission-loss checkpoint did not record the denied coverage gap")
		}
	})
	t.Run("audit_distinction", func(t *testing.T) {
		got := string(sink.items[0].data)
		if !strings.Contains(got, `"control_plane_audit":"unavailable"`) ||
			!strings.Contains(got, `"kind":"event"`) ||
			slices.Contains(sink.checkpoints[len(sink.checkpoints)-1].Coverage.ExpectedClasses, "control-plane-audit") {
			t.Fatal("ordinary events were counted as control-plane audit")
		}
	})
	for _, tc := range []struct {
		name   string
		status int
		err    error
		gap    string
	}{
		{"denied before evidence", http.StatusForbidden, reach.ErrDenied, reach.GapAccessDenied},
		{"missing before evidence", http.StatusNotFound, errUnavailable, reach.GapUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, reg := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, syntheticText, tc.status)
			})
			scope := fixtureScope(reg, server.URL)
			session := &fixtureSession{info: SessionInfo{Registration: reg, Target: scope.Target, ExpiresAt: scope.ExpiresAt}, token: "fixture-bearer"}
			sink := &testSink{}
			err := (Connector{}).Collect(t.Context(), session, scope, sink)
			if !errors.Is(err, tc.err) || strings.Contains(err.Error(), syntheticText) || len(sink.items) != 0 || len(sink.checkpoints) != 1 {
				t.Fatalf("want a safe source error and one gap checkpoint without evidence, got %v, %d objects, %d checkpoints", err, len(sink.items), len(sink.checkpoints))
			}
			checkpoint := sink.checkpoints[0]
			c := checkpoint.Coverage
			if checkpoint.Cursor != "" || c.State != reach.CoveragePartial || !slices.Equal(c.Gaps, []string{reach.GapRetention, tc.gap}) ||
				!c.WindowStart.Equal(scope.WindowStart) || !c.WindowEnd.Equal(scope.WindowEnd) {
				t.Fatalf("unexpected gap checkpoint: %+v", checkpoint)
			}
		})
	}
}

func nativeRecord(t *testing.T, b []byte) []byte {
	t.Helper()
	var record struct {
		Native []byte `json:"native_bytes"`
	}
	if err := json.Unmarshal(b, &record); err != nil {
		t.Fatal("invalid evidence record")
	}
	return record.Native
}

func TestM2KubernetesWorkloadBounds(t *testing.T) {
	for _, tc := range []struct {
		name       string
		replace    bool
		historical bool
	}{
		{name: "lossless_log"},
		{name: "replacement", replace: true},
		{name: "historical_metadata", historical: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Second)
			at := func(delta time.Duration) string { return now.Add(delta).Format(time.RFC3339Nano) }
			kept := append([]byte(at(-time.Minute)+" retained "), 0xff, '\n')
			var podReads atomic.Int32
			server, reg := testServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/events"):
					io.WriteString(w, `{"kind":"EventList","apiVersion":"events.k8s.io/v1","items":[]}`)
				case strings.HasSuffix(r.URL.Path, "/log"):
					q := r.URL.Query()
					if q.Get("container") != "app" || q.Get("timestamps") != "true" ||
						q.Get("sinceTime") != at(-5*time.Minute) || q.Get("limitBytes") == "" ||
						q.Has("follow") || q.Has("previous") {
						t.Error("log request escaped its approved query bounds")
					}
					io.WriteString(w, at(-6*time.Minute)+" before-window\n")
					w.Write(kept)
					io.WriteString(w, at(time.Minute)+" after-window\n")
				default:
					uid := "fixture-pod-uid"
					if podReads.Add(1) == 2 && tc.replace {
						uid = "fixture-replacement-pod"
					}
					fmt.Fprintf(w, `{"kind":"Pod","apiVersion":"v1","metadata":{"namespace":"fxm2k-allowed","name":"workload","uid":%q,"resourceVersion":"8","creationTimestamp":%q,"annotations":{"private":"fixture-metadata-private"}},"spec":{"containers":[{"name":"app","image":"fixture:tag"}]},"status":{"containerStatuses":[{"name":"app","image":"fixture:tag","imageID":"fixture@sha256:sample","containerID":"fixture://id","restartCount":0,"state":{"running":{"startedAt":%q}}}]}}`, uid, at(-2*time.Minute), at(-2*time.Minute))
				}
			})
			scope := fixtureScope(reg, server.URL)
			scope.WindowStart = now.Add(-5 * time.Minute)
			if tc.historical {
				scope.WindowEnd = now.Add(-time.Second)
			}
			sink := &testSink{}
			session := &fixtureSession{info: SessionInfo{Registration: reg, Target: scope.Target, ExpiresAt: scope.ExpiresAt}, token: "fixture-bearer"}
			err := (Connector{}).Collect(t.Context(), session, scope, sink)

			if tc.replace {
				if !errors.Is(err, errIdentity) || len(sink.items) != 1 ||
					!strings.Contains(string(sink.items[0].data), `"kind":"pod-metadata"`) {
					t.Fatal("replacement pod did not withhold staged logs")
				}
				return
			}
			if err != nil {
				t.Fatalf("approved collection failed: %v", err)
			}
			expected := 2
			if tc.historical {
				expected = 1
			}
			if len(sink.items) != expected {
				t.Fatal("unexpected evidence count for metadata and logs")
			}
			for _, item := range sink.items {
				if bytes.Contains(item.data, []byte("fixture-metadata-private")) {
					t.Fatal("unapproved Pod metadata was preserved")
				}
			}
			log := sink.items[len(sink.items)-1]
			if !bytes.Equal(nativeRecord(t, log.data), kept) ||
				!bytes.Contains(log.data, []byte("fixture@sha256:sample")) ||
				!bytes.Contains(log.data, []byte(`"kind":"pod-log"`)) {
				t.Fatal("captured log altered original bytes, lost identity or exceeded the window")
			}
		})
	}
}

func TestM2KubernetesTransportUnavailable(t *testing.T) {
	server, reg := testServer(t, func(http.ResponseWriter, *http.Request) {
		t.Error("unavailable fixture unexpectedly received a request")
	})
	scope := fixtureScope(reg, server.URL)
	server.Close()
	session := &fixtureSession{info: SessionInfo{Registration: reg, Target: scope.Target, ExpiresAt: scope.ExpiresAt}, token: "fixture-bearer"}
	sink := &testSink{}
	err := (Connector{}).Collect(t.Context(), session, scope, sink)
	if err != errQuery || session.calls.Load() != 0 || len(sink.checkpoints) != 1 {
		t.Fatal("unavailable transport was not reported as a safe query failure")
	}
	coverage := sink.checkpoints[0].Coverage
	if coverage.SourceLive || !slices.Contains(coverage.Gaps, reach.GapQueryFailed) || slices.Contains(coverage.Gaps, reach.GapAccessDenied) {
		t.Fatal("unavailable transport was reported as a live source or an access denial")
	}
}
