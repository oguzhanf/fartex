package kubernetes

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/collector/brokered"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/reach"
)

type brokerFixtureAuthority struct {
	scope     reach.Scope
	execution reach.Execution
}

func (a brokerFixtureAuthority) VerifyBrokerOpen(_ context.Context, e reach.Execution) (reach.Scope, time.Time, error) {
	if e != a.execution {
		return reach.Scope{}, time.Time{}, reach.ErrDenied
	}
	return a.scope, a.scope.ExpiresAt, nil
}

func newFixtureBroker(t *testing.T, reg Registration, scope reach.Scope, token string, execution reach.Execution) (*broker.Broker, reach.Scope) {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal("generate fixture store key")
	}
	defer clear(key)
	keyPath := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyPath, key, 0600); err != nil {
		t.Fatal("write fixture store key")
	}
	var authority brokerFixtureAuthority
	b, err := broker.New(t.TempDir(), keyPath, fixtureAuthorityFunc(func(ctx context.Context, e reach.Execution) (reach.Scope, time.Time, error) {
		return authority.VerifyBrokerOpen(ctx, e)
	}), map[string]broker.Dialer{ProfileID: BrokerDialer(map[string]Registration{scope.Target.ID: reg})})
	if err != nil {
		t.Fatal("start fixture credential broker")
	}
	secret := broker.NewSecret([]byte(token))
	defer secret.Destroy()
	revision, err := b.Store(scope.Target.CredentialBinding, secret, scope.ExpiresAt)
	if err != nil {
		t.Fatal("store synthetic credential")
	}
	scope.Target.CredentialRevision = revision
	authority = brokerFixtureAuthority{scope: scope, execution: execution}
	return b, scope
}

type fixtureAuthorityFunc func(context.Context, reach.Execution) (reach.Scope, time.Time, error)

func (f fixtureAuthorityFunc) VerifyBrokerOpen(ctx context.Context, e reach.Execution) (reach.Scope, time.Time, error) {
	return f(ctx, e)
}

func testBearer(t *testing.T, reg Registration, expires time.Time) string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"exp": expires.Unix(), "iss": reg.Issuer, "aud": []string{reg.Audience},
		"sub":           "system:serviceaccount:" + reg.Namespace + ":" + reg.ServiceAccount,
		"kubernetes.io": map[string]any{"namespace": reg.Namespace, "serviceaccount": map[string]string{"name": reg.ServiceAccount, "uid": reg.ServiceAccountUID}},
	})
	if err != nil {
		t.Fatal("construct synthetic bearer")
	}
	return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".c3ludGhldGljLWNhbmFyeQ"
}

func TestM2BrokerKubernetesRejectsWrongPeerAudienceAndExpiry(t *testing.T) {
	var requests atomic.Int32
	server, reg := testServer(t, func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(http.StatusOK) })
	for _, mode := range []string{"wrong_peer", "wrong_audience", "expired"} {
		t.Run(mode, func(t *testing.T) {
			r := reg
			if mode == "wrong_peer" {
				r.ServerName = "wrong.example.invalid"
			}
			scope := fixtureScope(r, server.URL)
			tokenReg, expiry := r, time.Now().Add(time.Minute)
			if mode == "wrong_audience" {
				tokenReg.Audience = "wrong-audience"
			}
			if mode == "expired" {
				expiry = time.Now().Add(-time.Minute)
			}
			execution := reach.Execution{CollectionID: "fixture-collection", JobID: "fixture-job", Worker: "fixture-worker", LeaseGeneration: 1}
			b, _ := newFixtureBroker(t, r, scope, testBearer(t, tokenReg, expiry), execution)
			conn, err := b.Open(t.Context(), execution)
			if conn != nil || !errors.Is(err, reach.ErrDenied) || requests.Load() != 0 {
				t.Fatal("broker used credential with invalid peer or claims")
			}
		})
	}
}

func TestM2BrokerKubernetesKeepsCanaryPrivate(t *testing.T) {
	var correctAuth, redirected atomic.Int32
	var token string
	target, _ := testServer(t, func(w http.ResponseWriter, r *http.Request) { redirected.Add(1); w.WriteHeader(http.StatusOK) })
	server, reg := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+token {
			correctAuth.Add(1)
		}
		w.Header().Set("Location", target.URL)
		w.WriteHeader(http.StatusTemporaryRedirect)
		_, _ = io.WriteString(w, token)
	})
	scope := fixtureScope(reg, server.URL)
	token = testBearer(t, reg, time.Now().Add(time.Minute))
	execution := reach.Execution{CollectionID: "fixture-collection", JobID: "fixture-job", Worker: "fixture-worker", LeaseGeneration: 1}
	b, scope := newFixtureBroker(t, reg, scope, token, execution)
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	conn, err := b.Open(t.Context(), execution)
	if err != nil || conn == nil {
		t.Fatal("open the broker-owned Kubernetes capability")
	}
	sink := &testSink{}
	err = (Connector{}).Collect(t.Context(), conn, scope, sink)
	closeErr := conn.Close()
	_, _ = fmt.Fprintf(&output, "%v\n%v\n%+v", err, closeErr, sink.checkpoints)
	if strings.Contains(output.String(), token) || strings.Contains(output.String(), "c3ludGhldGljLWNhbmFyeQ") {
		t.Fatal("captured output contains synthetic credential material")
	}
	if err == nil || closeErr != nil || correctAuth.Load() != 1 || redirected.Load() != 0 || len(sink.items) != 0 {
		t.Fatal("broker followed a redirect or published its response")
	}
	if err := conn.Close(); err != nil {
		t.Fatal("second close failed")
	}
	_ = (Connector{}).Collect(t.Context(), conn, scope, &testSink{})
	if correctAuth.Load() != 1 {
		t.Fatal("a closed capability reopened the peer")
	}
}

type capturedDiagnostics struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (d *capturedDiagnostics) Write(data []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.data.Write(data)
}

func observeWorker(t *testing.T, worker *brokered.Worker, ledger *kindLedger, token string) (bool, error) {
	t.Helper()
	var logs capturedDiagnostics
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	didWork, err := worker.RunOne(t.Context())
	_, _ = fmt.Fprintf(&logs, "%v\n%+v", err, ledger.outcome)
	for _, event := range ledger.recorded {
		_, _ = logs.Write(event)
	}
	logs.mu.Lock()
	defer logs.mu.Unlock()
	for _, spelling := range []string{token, base64.StdEncoding.EncodeToString([]byte(token)), "c3ludGhldGljLWNhbmFyeQ"} {
		if strings.Contains(logs.data.String(), spelling) {
			t.Fatal("worker diagnostics or signed ledger output contain the synthetic credential")
		}
	}
	if ledger.ended != 1 || len(ledger.recorded) < 3 {
		t.Fatal("no verified worker close and signed receipt lifecycle was observed")
	}
	return didWork, err
}

func TestM2BrokerWorkerKeepsSignedOutputsPrivate(t *testing.T) {
	var authorized atomic.Int32
	var token string
	stamp := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	server, reg := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		authorized.Add(1)
		switch {
		case strings.HasSuffix(r.URL.Path, "/events"):
			fmt.Fprintf(w, `{"kind":"EventList","apiVersion":"events.k8s.io/v1","items":[{"kind":"Event","apiVersion":"events.k8s.io/v1","metadata":{"name":"fixture-event","namespace":"fxm2k-allowed","uid":"fixture-event-uid","resourceVersion":"7"},"regarding":{"kind":"Pod","namespace":"fxm2k-allowed","name":"workload","uid":"fixture-pod-uid"},"eventTime":%q}]}`, stamp)
		default:
			// An upstream diagnostic can include anything. Only a safe
			// access-denied status may leave the transport.
			http.Error(w, token, http.StatusForbidden)
		}
	})
	token = testBearer(t, reg, time.Now().Add(time.Minute))
	execution := reach.Execution{CollectionID: "fixture-collection", JobID: "fixture-job", Worker: "fixture-worker", LeaseGeneration: 1}
	b, scope := newFixtureBroker(t, reg, fixtureScope(reg, server.URL), token, execution)
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal("generate fixture custody signer")
	}
	signer, err := evidence.NewEd25519CustodySigner("fixture-custody", private)
	if err != nil {
		t.Fatal("open fixture custody signer")
	}
	restricted, err := evidence.OpenRestrictedStore(t.TempDir())
	if err != nil {
		t.Fatal("open fixture custody volume")
	}
	defer restricted.Close()
	l := &kindLedger{
		attempt: reach.Attempt{CaseID: scope.CaseID, Scope: scope, Execution: execution},
		key:     evidence.CustodyVerificationKey{Reference: "fixture-custody", PublicKey: public},
	}
	w := &brokered.Worker{
		Ledger: l, Broker: b, Custody: brokered.NewCustody(nil, restricted, signer, l),
		Profiles: []brokered.Profile{{ID: ProfileID, Revision: ProfileRevision, Connector: Connector{}}},
		Identity: execution.Worker, Version: "fixture-version",
	}
	didWork, err := observeWorker(t, w, l, token)
	if !didWork || !errors.Is(err, brokered.ErrCollectionFailed) || l.outcome.State != reach.OutcomePartial || len(l.objects) != 1 || authorized.Load() != 2 {
		t.Fatal("the full brokered worker did not capture expected evidence and report safe partial completion")
	}
}
