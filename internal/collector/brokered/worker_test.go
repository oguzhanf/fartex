package brokered

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"go/build"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/reach"
)

const fixture = "synthetic source bytes"

type fixtureConnector func(context.Context, broker.Connection, reach.Scope, reach.Sink) error

func (f fixtureConnector) Collect(ctx context.Context, conn broker.Connection, scope reach.Scope, sink reach.Sink) error {
	return f(ctx, conn, scope, sink)
}

type fixtureBroker func(context.Context, reach.Execution) (broker.Connection, error)

func (f fixtureBroker) Open(ctx context.Context, e reach.Execution) (broker.Connection, error) {
	return f(ctx, e)
}

type fixtureConnection struct {
	source string
	close  func() error
}

func (f fixtureConnection) Source() string { return f.source }

func (f fixtureConnection) Close() error { return f.close() }

type fixtureLedger struct {
	mu                sync.Mutex
	attempt           reach.Attempt
	live              bool
	stopped           bool
	session           int
	key               evidence.CustodyVerificationKey
	objects           map[string]evidence.AcquisitionObject
	manifests         []evidence.SignedCustodyRecord
	outcomes          []reach.Outcome
	checkpoint        *reach.Checkpoint
	checkpointReceipt evidence.SignedCustodyRecord
	cutCheckpoint     bool
	beforeCommit      func()
	usage             reach.Usage
}

func (l *fixtureLedger) ClaimBrokered(_ context.Context, worker string) (*reach.Attempt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.live || l.stopped || l.session != 0 || len(l.outcomes) != 0 ||
		(l.attempt.Execution.LeaseGeneration != 0 && l.checkpoint == nil && len(l.objects) == 0) {
		return nil, nil
	}
	l.live = true
	l.attempt.Execution.Worker = worker
	l.attempt.Execution.LeaseGeneration++
	copy := l.attempt
	copy.Previous = l.checkpoint
	copy.Usage = l.usage
	copy.HasEvidence = len(l.objects) != 0
	return &copy, nil
}

func (l *fixtureLedger) valid(caseID string, e reach.Execution) bool {
	return l.live && !l.stopped && e == l.attempt.Execution && caseID == l.attempt.CaseID
}

func (l *fixtureLedger) VerifyReach(_ context.Context, caseID string, e reach.Execution) (reach.Scope, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.valid(caseID, e) {
		return reach.Scope{}, reach.ErrDenied
	}
	return l.attempt.Scope, nil
}

func (l *fixtureLedger) TouchBrokered(ctx context.Context, caseID string, e reach.Execution) error {
	_, err := l.VerifyReach(ctx, caseID, e)
	return err
}

func (l *fixtureLedger) BeginBrokeredSession(_ context.Context, caseID string, e reach.Execution, expiry time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.valid(caseID, e) || l.session != 0 || expiry.After(l.attempt.Scope.ExpiresAt) {
		return reach.ErrDenied
	}
	l.session = e.LeaseGeneration
	return nil
}

func (l *fixtureLedger) EndBrokeredSession(_ context.Context, caseID string, e reach.Execution) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.session != e.LeaseGeneration || e != l.attempt.Execution || caseID != l.attempt.CaseID {
		return reach.ErrDenied
	}
	l.session = 0
	return nil
}

func (l *fixtureLedger) ReserveBrokered(_ context.Context, caseID string, e reach.Execution, u reach.Usage) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.valid(caseID, e) {
		return reach.ErrDenied
	}
	limits := l.attempt.Scope.Limits
	if l.usage.Bytes+u.Bytes > limits.Bytes || l.usage.Objects+u.Objects > limits.Objects ||
		l.usage.Requests+u.Requests > limits.Requests || l.usage.Pages+u.Pages > limits.Pages {
		return reach.ErrBounds
	}
	l.usage.Bytes += u.Bytes
	l.usage.Objects += u.Objects
	l.usage.Requests += u.Requests
	l.usage.Pages += u.Pages
	return nil
}

func (l *fixtureLedger) CommitBrokered(_ context.Context, caseID string, e reach.Execution, receipt evidence.SignedCustodyRecord) error {
	if l.beforeCommit != nil {
		l.beforeCommit()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.valid(caseID, e) {
		return reach.ErrDenied
	}
	m, err := receipt.VerifyManifest(l.key)
	if err != nil || m.Object == nil || m.Source != l.attempt.Scope.Target.Source {
		return errors.New("invalid object receipt")
	}
	key := m.Source + "/" + m.Object.ObjectKey + "/" + m.Object.Version
	if old, ok := l.objects[key]; ok {
		if old.SHA256 != m.Object.SHA256 || old.ProviderReceipt != m.Object.ProviderReceipt {
			return errors.New("conflicting commit")
		}
		return nil
	}
	l.objects[key] = *m.Object
	l.manifests = append(l.manifests, receipt)
	return nil
}

func (l *fixtureLedger) CheckpointBrokered(_ context.Context, caseID string, e reach.Execution, checkpoint reach.Checkpoint, receipt evidence.SignedCustodyRecord) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cutCheckpoint && checkpoint.Cursor == "next-page" {
		l.live = false
	}
	if !l.valid(caseID, e) {
		return reach.ErrDenied
	}
	c, err := receipt.VerifyCheckpoint(l.key)
	if err != nil || c.CursorSHA256 != digest(string(checkpoint.Cursor)) {
		return errors.New("invalid checkpoint receipt")
	}
	l.checkpoint, l.checkpointReceipt = &checkpoint, receipt
	return nil
}

func (l *fixtureLedger) FinishBrokered(_ context.Context, caseID string, e reach.Execution, outcome reach.Outcome, receipt evidence.SignedCustodyRecord) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.valid(caseID, e) || l.session != 0 {
		return reach.ErrDenied
	}
	m, err := receipt.VerifyManifest(l.key)
	if err != nil || m.Object != nil || m.Status != string(outcome.State) {
		return errors.New("invalid attempt receipt")
	}
	l.outcomes = append(l.outcomes, outcome)
	l.manifests = append(l.manifests, receipt)
	return nil
}

func (l *fixtureLedger) expire(stopped bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.live, l.stopped = false, stopped
}

func digest(s string) string {
	hash := sha256.Sum256([]byte(s))
	return hex.EncodeToString(hash[:])
}

func seed(t *testing.T, source string) (*Worker, *fixtureLedger, *evidence.Store, *evidence.RestrictedStore, string) {
	t.Helper()
	ordinary, err := evidence.OpenStore(t.TempDir(), "connectors")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ordinary.Close() })
	restrictedDir := t.TempDir()
	restricted, err := evidence.OpenRestrictedStore(restrictedDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restricted.Close() })
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := evidence.NewEd25519CustodySigner("fixture-custody", private)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Microsecond).Add(-2 * time.Hour)
	scope := reach.Scope{
		CaseID: "fixture-case", TenantID: "fixture-tenant", PolicyRevision: 1,
		Target:      reach.Target{ID: "fixture-target", Revision: 1, ProfileID: "brokered:fixture", ProfileRevision: 2, Source: source},
		WindowStart: start, WindowEnd: start.Add(time.Hour), ExpiresAt: start.Add(3 * time.Hour),
		Limits: reach.Limits{Requests: 5, Pages: 4, Objects: 5, Bytes: 128, Deadline: time.Minute, Concurrent: 1},
	}
	l := &fixtureLedger{key: evidence.CustodyVerificationKey{Reference: "fixture-custody", PublicKey: public}, objects: map[string]evidence.AcquisitionObject{}}
	l.attempt = reach.Attempt{CaseID: scope.CaseID, Scope: scope,
		Execution: reach.Execution{CollectionID: "fixture-collection", JobID: "fixture-job"},
		RequestID: "fixture-request", AuthorityRecord: "fixture-authority", AuthorityDigest: digest("authority"),
		ApproverID: "fixture-approver", RequesterID: "fixture-requester", SourceOwner: "fixture-owner", ExpectedCoverage: "native-records"}
	custodyProfile := CustodyProfile{ID: scope.Target.ProfileID, Revision: scope.Target.ProfileRevision,
		Parameters: map[string]string{"format": "native"}, Classify: func(reach.Item) reach.Classification { return reach.Ordinary }}
	w := &Worker{Ledger: l, Identity: "fixture-worker", Version: "fixture-version", Heartbeat: 5 * time.Millisecond,
		Custody:  NewCustody(ordinary, restricted, signer, l, custodyProfile),
		Profiles: []Profile{{ID: scope.Target.ProfileID, Revision: scope.Target.ProfileRevision}}}
	w.Broker = fixtureBroker(func(context.Context, reach.Execution) (broker.Connection, error) {
		return fixtureConnection{source: source, close: func() error { return nil }}, nil
	})
	return w, l, ordinary, restricted, restrictedDir
}

func fixtureItem(scope reach.Scope) reach.Item {
	return reach.Item{Source: scope.Target.Source, ObjectKey: "native/object", Version: "v1", OriginalName: "object.native",
		Size: int64(len(fixture)), SourceTime: scope.WindowStart.Add(time.Minute), ProviderReceipt: "fixture-receipt", SHA256: digest(fixture)}
}

func completeCoverage(scope reach.Scope) reach.Coverage {
	return reach.Coverage{State: reach.CoverageVerified, WindowStart: scope.WindowStart, WindowEnd: scope.WindowEnd,
		EarliestAvailable: scope.WindowStart.Add(-time.Hour), ExpectedClasses: []string{"native-records"}, SourceLive: true}
}

func runFixture(t *testing.T, worker *Worker) error {
	t.Helper()
	claimed, err := worker.RunOne(context.Background())
	if !claimed {
		t.Fatalf("expected worker to claim an attempt: %v", err)
	}
	return err
}

func TestM2CustodyPreservesNativeEvidence(t *testing.T) {
	t.Run("classification_uses_local_digest_without_claiming_source_verification", func(t *testing.T) {
		w, l, ordinary, _, _ := seed(t, "fixture-source")
		w.Custody.(*Custody).profiles[0].Classify = func(item reach.Item) reach.Classification {
			if item.SHA256 == digest(fixture) {
				return reach.Ordinary
			}
			return reach.Uncertain
		}
		w.Profiles[0].Connector = fixtureConnector(func(ctx context.Context, _ broker.Connection, scope reach.Scope, sink reach.Sink) error {
			item := fixtureItem(scope)
			item.SHA256 = ""
			return sink.Put(ctx, item, strings.NewReader(fixture))
		})
		if err := runFixture(t, w); err != nil {
			t.Fatal(err)
		}
		m, err := l.manifests[0].VerifyManifest(l.key)
		if err != nil || m.Object == nil || m.Object.SourceSHA256 != "" || m.Object.Verification.SHA256 != evidence.VerificationUnavailable ||
			m.Object.Restricted != nil || !ordinary.HasBlob(digest(fixture)) || len(l.objects) != 1 {
			t.Fatal("custody must classify using the computed digest and preserve the source verification result")
		}
	})
	w, l, ordinary, _, _ := seed(t, "fixture-source")
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Custody.(*Custody).profiles[0].SourceKey = evidence.CustodyVerificationKey{Reference: "fixture-source-key", PublicKey: pub}
	w.Profiles[0].Connector = fixtureConnector(func(ctx context.Context, _ broker.Connection, scope reach.Scope, sink reach.Sink) error {
		item := fixtureItem(scope)
		h := sha256.Sum256([]byte(fixture))
		item.SourceSignature = &reach.SourceSignature{KeyRef: "fixture-source-key", Signature: ed25519.Sign(priv, h[:])}
		if err := sink.Put(ctx, item, strings.NewReader(fixture)); err != nil {
			return err
		}
		return sink.Checkpoint(ctx, reach.Cursor("private-fixture-cursor"), completeCoverage(scope))
	})
	if err := runFixture(t, w); err != nil {
		t.Fatal(err)
	}
	m, err := l.manifests[0].VerifyManifest(l.key)
	if err != nil || m.Object == nil || m.AuthorityRecord != l.attempt.AuthorityRecord || m.CollectorVersion != w.Version ||
		m.ProfileRevision != 2 || m.Parameters["format"] != "native" || m.Object.Version != "v1" || m.Object.ProviderReceipt != "fixture-receipt" ||
		m.Object.SHA256 != digest(fixture) || m.Object.Verification.Signature != evidence.VerificationVerified {
		t.Fatalf("invalid signed attribution: %+v, %v", m, err)
	}
	dest := filepath.Join(t.TempDir(), "verified.native")
	if _, err := ordinary.CopyToExpect(context.Background(), m.Object.SHA256, dest, m.Object.Size, m.Object.Size); err != nil {
		t.Fatal(err)
	}
	if transferred, err := os.ReadFile(dest); err != nil || string(transferred) != fixture {
		t.Fatalf("transfer = %q, %v", transferred, err)
	}
	tampered := l.manifests[0]
	tampered.Payload = bytes.ReplaceAll(tampered.Payload, []byte("fixture-receipt"), []byte("changed-receipt"))
	if _, err := tampered.VerifyManifest(l.key); err == nil {
		t.Fatal("tampered manifest verified")
	}
	bad, badLedger, badStore, _, _ := seed(t, "fixture-source")
	bad.Custody.(*Custody).profiles[0].SourceKey = w.Custody.(*Custody).profiles[0].SourceKey
	bad.Profiles[0].Connector = fixtureConnector(func(ctx context.Context, _ broker.Connection, scope reach.Scope, sink reach.Sink) error {
		item := fixtureItem(scope)
		item.SourceSignature = &reach.SourceSignature{KeyRef: "fixture-source-key", Signature: ed25519.Sign(priv, []byte("changed"))}
		return sink.Put(ctx, item, strings.NewReader(fixture))
	})
	_ = runFixture(t, bad)
	if len(badLedger.objects) != 0 || badStore.HasBlob(digest(fixture)) || len(badLedger.outcomes) != 1 || badLedger.outcomes[0].State != reach.OutcomeFailed {
		t.Fatal("bad source signature entered verified evidence or failed to record the attempt")
	}
}

func TestM2CustodySealsSuspectedSecrets(t *testing.T) {
	w, l, ordinary, _, restrictedDir := seed(t, "fixture-source")
	w.Custody.(*Custody).profiles[0].Classify = nil
	opens := 0
	w.Broker = fixtureBroker(func(context.Context, reach.Execution) (broker.Connection, error) {
		opens++
		return fixtureConnection{source: "fixture-source", close: func() error { return nil }}, nil
	})
	w.Profiles[0].Connector = fixtureConnector(func(ctx context.Context, _ broker.Connection, scope reach.Scope, sink reach.Sink) error {
		return sink.Put(ctx, fixtureItem(scope), strings.NewReader(fixture))
	})
	if err := runFixture(t, w); err != nil {
		t.Fatal(err)
	}
	m, err := l.manifests[0].VerifyManifest(l.key)
	if err != nil || m.Object == nil || m.Object.Restricted == nil || m.SourceOwner != "fixture-owner" || opens != 1 || ordinary.HasBlob(digest(fixture)) {
		t.Fatalf("restricted disposition failed: %+v; source opens=%d; %v", m, opens, err)
	}
	ctx := context.Background()
	allowed := false
	reader, err := evidence.OpenRestrictedReader(restrictedDir, func(context.Context, evidence.RestrictedReceipt) error {
		if !allowed {
			return reach.ErrDenied
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if file, err := reader.OpenOriginal(ctx, *m.Object.Restricted); err == nil {
		file.Close()
		t.Fatal("unapproved inspection opened the original")
	}
	allowed = true
	file, err := reader.OpenOriginal(ctx, *m.Object.Restricted)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil || string(data) != fixture {
		t.Fatalf("restricted recovery = %q, %v", data, err)
	}
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

func awaitFixture(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("fixture did not reach the expected state")
	}
}

func TestM2ExecutorFencesLeaseTakeover(t *testing.T) {
	for _, closeConfirmed := range []bool{true, false} {
		name := "confirmed"
		if !closeConfirmed {
			name = "unconfirmed"
		}
		t.Run(name, func(t *testing.T) {
			w, l, _, _, _ := seed(t, "fixture-source")
			started, closing, allowClose, done := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			closeOnce := sync.OnceFunc(func() { close(allowClose) })
			defer closeOnce()
			var opens, reads atomic.Int32
			late := make(chan [3]error, 1)
			w.Broker = fixtureBroker(func(_ context.Context, e reach.Execution) (broker.Connection, error) {
				opens.Add(1)
				return fixtureConnection{source: "fixture-source", close: func() error {
					if e.LeaseGeneration != 1 {
						return nil
					}
					close(closing)
					<-allowClose
					if !closeConfirmed {
						return errors.New("private provider error")
					}
					return nil
				}}, nil
			})
			w.Profiles[0].Connector = fixtureConnector(func(ctx context.Context, _ broker.Connection, scope reach.Scope, sink reach.Sink) error {
				if opens.Load() > 1 {
					return sink.Checkpoint(ctx, reach.Cursor("finished"), completeCoverage(scope))
				}
				if err := sink.Checkpoint(ctx, reach.Cursor("start"), reach.Coverage{State: reach.CoverageUnknown}); err != nil {
					return err
				}
				reader := readFunc(func(p []byte) (int, error) {
					reads.Add(1)
					close(started)
					<-closing
					return copy(p, fixture), io.EOF
				})
				readErr := sink.Put(ctx, fixtureItem(scope), reader)
				writeErr := sink.Put(context.Background(), fixtureItem(scope), strings.NewReader(fixture))
				checkpointErr := sink.Checkpoint(context.Background(), reach.Cursor("late"), completeCoverage(scope))
				late <- [3]error{readErr, writeErr, checkpointErr}
				return nil
			})
			go func() { w.RunOne(context.Background()); close(done) }()
			awaitFixture(t, started)
			l.expire(false)
			awaitFixture(t, closing)
			if claimed, err := w.RunOne(context.Background()); claimed || err != nil || opens.Load() != 1 {
				t.Fatalf("replacement opened before close confirmation: %v, %v", claimed, err)
			}
			closeOnce()
			awaitFixture(t, done)
			if rejected := <-late; rejected[0] == nil || rejected[1] == nil || rejected[2] == nil || reads.Load() != 1 || len(l.objects) != 0 || len(l.outcomes) != 0 {
				t.Fatalf("expired worker retained access or finished: %v", rejected)
			}
			claimed, err := w.RunOne(context.Background())
			if err != nil || claimed != closeConfirmed || (opens.Load() == 2) != closeConfirmed {
				t.Fatalf("replacement after close attempt = %v, %v; opens = %d", claimed, err, opens.Load())
			}
		})
	}
}

func TestM2ExecutorResumesWithoutLosingAttribution(t *testing.T) {
	w, l, ordinary, _, _ := seed(t, "source-one")
	l.cutCheckpoint = true
	transfer := fixtureConnector(func(ctx context.Context, _ broker.Connection, scope reach.Scope, sink reach.Sink) error {
		if err := sink.Put(ctx, fixtureItem(scope), strings.NewReader(fixture)); err != nil {
			return err
		}
		return sink.Checkpoint(ctx, reach.Cursor("next-page"), completeCoverage(scope))
	})
	w.Profiles[0].Connector = transfer
	_ = runFixture(t, w)
	if len(l.objects) != 1 || l.checkpoint == nil || l.checkpoint.Cursor != "" || len(l.outcomes) != 0 {
		t.Fatal("cut between evidence commit and checkpoint lost evidence or completed")
	}
	l.cutCheckpoint = false
	if err := runFixture(t, w); err != nil {
		t.Fatal(err)
	}
	if len(l.objects) != 1 || l.checkpoint == nil || l.attempt.Execution.LeaseGeneration != 2 || len(l.outcomes) != 1 || l.outcomes[0].State != reach.OutcomeComplete {
		t.Fatal("resume duplicated a source version or lost the signed checkpoint")
	}
	other, otherLedger, _, restricted, _ := seed(t, "source-two")
	otherProfile := other.Custody.(*Custody).profiles[0]
	other.Custody = NewCustody(ordinary, restricted, signerForFixture(t, otherLedger), otherLedger, otherProfile)
	other.Profiles[0].Connector = transfer
	if err := runFixture(t, other); err != nil {
		t.Fatal(err)
	}
	one, err := l.manifests[0].VerifyManifest(l.key)
	if err != nil {
		t.Fatal(err)
	}
	two, err := otherLedger.manifests[0].VerifyManifest(otherLedger.key)
	if err != nil || one.Source == two.Source || one.Object.SHA256 != two.Object.SHA256 || !ordinary.HasBlob(one.Object.SHA256) {
		t.Fatalf("identical originals lost a source link: %+v; %+v; %v", one, two, err)
	}
}

func signerForFixture(t *testing.T, l *fixtureLedger) evidence.CustodySigner {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	l.key = evidence.CustodyVerificationKey{Reference: "other-fixture-custody", PublicKey: public}
	signer, err := evidence.NewEd25519CustodySigner(l.key.Reference, private)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func TestM2ExecutorRecordsEvidenceFreeGap(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(*reach.Coverage)
		outcome reach.OutcomeState
		wantGap bool
	}{
		{"denied", nil, reach.OutcomeDenied, true},
		{"missing window", func(c *reach.Coverage) { c.WindowStart, c.WindowEnd = time.Time{}, time.Time{} }, reach.OutcomeFailed, false},
		{"outside grant", func(c *reach.Coverage) { c.WindowEnd = c.WindowEnd.Add(time.Second) }, reach.OutcomeFailed, false},
		{"unrecognized reason", func(c *reach.Coverage) { c.Gaps = []string{"source-provided diagnostic"} }, reach.OutcomeFailed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, l, _, _, _ := seed(t, "fixture-source")
			w.Profiles[0].Connector = fixtureConnector(func(ctx context.Context, _ broker.Connection, scope reach.Scope, sink reach.Sink) error {
				coverage := reach.Coverage{State: reach.CoveragePartial, WindowStart: scope.WindowStart,
					WindowEnd: scope.WindowEnd, Gaps: []string{reach.GapAccessDenied}}
				if tc.change != nil {
					tc.change(&coverage)
				}
				if err := sink.Checkpoint(ctx, "", coverage); err != nil {
					return err
				}
				return reach.ErrDenied
			})
			if err := runFixture(t, w); !errors.Is(err, ErrCollectionFailed) {
				t.Fatalf("collection returned %v", err)
			}
			if len(l.objects) != 0 || len(l.outcomes) != 1 || len(l.manifests) != 1 ||
				l.outcomes[0].State != tc.outcome || l.checkpoint == nil || l.checkpoint.Cursor != "" {
				t.Fatalf("unexpected evidence, cursor or outcome: objects=%d checkpoint=%+v outcomes=%+v", len(l.objects), l.checkpoint, l.outcomes)
			}
			checkpoint, cpErr := l.checkpointReceipt.VerifyCheckpoint(l.key)
			manifest, err := l.manifests[0].VerifyManifest(l.key)
			if err != nil || cpErr != nil || manifest.Object != nil || manifest.Status != string(tc.outcome) {
				t.Fatalf("invalid signatures or manifest: %v, %v", cpErr, err)
			}
			for _, c := range []reach.Coverage{checkpoint.Coverage, manifest.Coverage, l.outcomes[0].Coverage} {
				if !tc.wantGap {
					if len(c.Gaps) != 0 || c.State != reach.CoverageUnknown {
						t.Fatalf("invalid gap became durable: %+v", c)
					}
					continue
				}
				if c.State != reach.CoveragePartial || !slices.Equal(c.Gaps, []string{reach.GapAccessDenied}) ||
					!c.WindowStart.Equal(l.attempt.Scope.WindowStart) || !c.WindowEnd.Equal(l.attempt.Scope.WindowEnd) {
					t.Fatalf("signed coverage lost the denied window: %+v", c)
				}
			}
		})
	}
	t.Run("custody refuses an unbounded terminal gap", func(t *testing.T) {
		w, l, _, _, _ := seed(t, "fixture-source")
		a, err := l.ClaimBrokered(t.Context(), w.Identity)
		if err != nil || a == nil {
			t.Fatalf("claim: %+v, %v", a, err)
		}
		outcome := reach.Outcome{State: reach.OutcomeDenied,
			Coverage: reach.Coverage{State: reach.CoveragePartial, Gaps: []string{reach.GapAccessDenied}}}
		if err := w.Custody.Finish(t.Context(), *a, w.Version, outcome, nil); err == nil || len(l.manifests) != 0 {
			t.Fatal("custody signed a terminal gap without a window")
		}
	})
}

func TestM2ExecutorEnforcesBoundsAndCoverage(t *testing.T) {
	t.Run("fixture omitted from runtime", func(t *testing.T) {
		pkg, err := build.Default.ImportDir(".", 0)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(pkg.TestGoFiles, "worker_test.go") || slices.Contains(pkg.GoFiles, "worker_test.go") {
			t.Fatalf("fixture appeared outside Go test inputs: %v, %v", pkg.GoFiles, pkg.TestGoFiles)
		}
	})
	for _, tc := range []struct {
		name     string
		want     reach.OutcomeState
		coverage reach.CoverageState
		err      error
	}{
		{name: "verified empty", want: reach.OutcomeEmpty, coverage: reach.CoverageVerified},
		{name: "denied", want: reach.OutcomeDenied, coverage: reach.CoverageUnknown, err: reach.ErrDenied},
		{name: "unsupported", want: reach.OutcomeUnsupported, coverage: reach.CoverageUnknown, err: reach.ErrUnsupported},
		{name: "partial", want: reach.OutcomePartial, coverage: reach.CoveragePartial},
		{name: "unknown", want: reach.OutcomeUnknownCoverage, coverage: reach.CoverageUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, l, _, _, _ := seed(t, "fixture-source")
			w.Profiles[0].Connector = fixtureConnector(func(ctx context.Context, _ broker.Connection, scope reach.Scope, sink reach.Sink) error {
				if tc.err != nil || tc.coverage == reach.CoverageUnknown {
					return tc.err
				}
				coverage := completeCoverage(scope)
				coverage.State = tc.coverage
				if tc.coverage == reach.CoveragePartial {
					coverage.Gaps = []string{"query-failed"}
				}
				return sink.Checkpoint(ctx, "", coverage)
			})
			_ = runFixture(t, w)
			if len(l.outcomes) != 1 || l.outcomes[0].State != tc.want || l.outcomes[0].Coverage.State != tc.coverage {
				t.Fatalf("outcome = %+v, want %s and %s", l.outcomes, tc.want, tc.coverage)
			}
		})
	}
	for _, name := range []string{"path", "byte budget", "cut stream", "overlong stream", "actual byte budget", "request budget", "page budget", "stale grant", "post stop"} {
		t.Run(name, func(t *testing.T) {
			w, l, ordinary, _, _ := seed(t, "fixture-source")
			if name == "actual byte budget" {
				l.attempt.Scope.Limits.Bytes = int64(len(fixture))
			}
			read := false
			readBytes := 0
			attempted := false
			var operationErr error
			w.Profiles[0].Connector = fixtureConnector(func(ctx context.Context, _ broker.Connection, scope reach.Scope, sink reach.Sink) error {
				attempted = true
				item := fixtureItem(scope)
				data := fixture
				switch name {
				case "path":
					item.ObjectKey, item.OriginalName = "../outside", `C:\outside`
				case "byte budget":
					item.Size = scope.Limits.Bytes + 1
				case "cut stream":
					item.SHA256 = ""
					data = fixture[:len(fixture)-1]
				case "overlong stream", "actual byte budget":
					data += "x"
				case "request budget", "page budget":
					limit, admit := scope.Limits.Requests, sink.Request
					if name == "page budget" {
						limit, admit = scope.Limits.Pages, sink.Page
					}
					for n := int64(0); n <= limit && operationErr == nil; n++ {
						operationErr = admit(ctx)
					}
					return operationErr
				case "stale grant", "post stop":
					l.expire(name == "post stop")
				}
				r := strings.NewReader(data)
				operationErr = sink.Put(ctx, item, readFunc(func(p []byte) (int, error) {
					read = true
					n, err := r.Read(p)
					readBytes += n
					return n, err
				}))
				return operationErr
			})
			_ = runFixture(t, w)
			wantRead := name == "cut stream" || name == "overlong stream" || name == "actual byte budget"
			if !attempted || operationErr == nil || read != wantRead || ordinary.HasBlob(digest(fixture)) || len(l.objects) != 0 {
				t.Fatalf("unsafe operation admitted: attempted=%t read=%t error=%v objects=%d", attempted, read, operationErr, len(l.objects))
			}
			if name == "actual byte budget" && readBytes != len(fixture) {
				t.Fatalf("read %d bytes with %d granted", readBytes, len(fixture))
			}
		})
	}
	t.Run("revoked between last read and commit", func(t *testing.T) {
		w, l, _, _, _ := seed(t, "fixture-source")
		called := make(chan struct{}, 1)
		l.beforeCommit = func() { l.expire(true); called <- struct{}{} }
		w.Profiles[0].Connector = fixtureConnector(func(ctx context.Context, _ broker.Connection, scope reach.Scope, sink reach.Sink) error {
			return sink.Put(ctx, fixtureItem(scope), strings.NewReader(fixture))
		})
		if err := runFixture(t, w); !errors.Is(err, ErrStopped) {
			t.Fatalf("revoked worker returned %v", err)
		}
		awaitFixture(t, called)
		if len(l.objects) != 0 || len(l.outcomes) != 0 {
			t.Fatal("revocation allowed a commit or terminal success")
		}
	})
}
