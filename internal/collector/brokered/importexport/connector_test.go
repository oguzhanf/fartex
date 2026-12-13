package importexport

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/collector/brokered"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/reach"
)

const (
	safeNative   = "{\"event\":\"login\",\"outcome\":\"allowed\"}\n"
	secretNative = "{\"event\":\"login\",\"pass\\u0077ord\":\"synthetic-export-secret-sentinel\"}"
)

func fixtureHash(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// The ledger double verifies signed Task 3 records. Worker, reader fences,
// classifier, manifest signer and both custody stores are the real components.
type testLedger struct {
	attempt    reach.Attempt
	key        evidence.CustodyVerificationKey
	usage      reach.Usage
	objects    []evidence.AcquisitionManifest
	outcome    reach.Outcome
	terminal   evidence.AcquisitionManifest
	checkpoint reach.Checkpoint
}

func (l *testLedger) ClaimBrokered(context.Context, string) (*reach.Attempt, error) {
	a := l.attempt
	return &a, nil
}

func (l *testLedger) VerifyReach(ctx context.Context, caseID string, execution reach.Execution) (reach.Scope, error) {
	if ctx.Err() != nil || caseID != l.attempt.CaseID || execution != l.attempt.Execution {
		return reach.Scope{}, reach.ErrDenied
	}
	return l.attempt.Scope, nil
}

func (l *testLedger) TouchBrokered(ctx context.Context, id string, e reach.Execution) error {
	_, err := l.VerifyReach(ctx, id, e)
	return err
}

func (l *testLedger) BeginBrokeredSession(ctx context.Context, id string, e reach.Execution, _ time.Time) error {
	return l.TouchBrokered(ctx, id, e)
}

func (l *testLedger) EndBrokeredSession(ctx context.Context, id string, e reach.Execution) error {
	return l.TouchBrokered(ctx, id, e)
}

func (l *testLedger) ReserveBrokered(ctx context.Context, id string, e reach.Execution, u reach.Usage) error {
	if err := l.TouchBrokered(ctx, id, e); err != nil {
		return err
	}
	limits := l.attempt.Scope.Limits
	if l.usage.Bytes+u.Bytes > limits.Bytes || l.usage.Objects+u.Objects > limits.Objects ||
		l.usage.Requests+u.Requests > limits.Requests || l.usage.Pages+u.Pages > limits.Pages {
		return reach.ErrBounds
	}
	l.usage = reach.Usage{Requests: l.usage.Requests + u.Requests, Pages: l.usage.Pages + u.Pages,
		Objects: l.usage.Objects + u.Objects, Bytes: l.usage.Bytes + u.Bytes}
	return nil
}

func (l *testLedger) CommitBrokered(ctx context.Context, id string, e reach.Execution, record evidence.SignedCustodyRecord) error {
	if err := l.TouchBrokered(ctx, id, e); err != nil {
		return err
	}
	m, err := record.VerifyManifest(l.key)
	if err == nil {
		l.objects = append(l.objects, m)
	}
	return err
}

func (l *testLedger) CheckpointBrokered(ctx context.Context, id string, e reach.Execution, c reach.Checkpoint, record evidence.SignedCustodyRecord) error {
	if err := l.TouchBrokered(ctx, id, e); err != nil {
		return err
	}
	receipt, err := record.VerifyCheckpoint(l.key)
	if err != nil || receipt.CursorSHA256 != fixtureHash([]byte(c.Cursor)) {
		return errors.New("bad checkpoint")
	}
	l.checkpoint = c
	return nil
}

func (l *testLedger) FinishBrokered(ctx context.Context, id string, e reach.Execution, outcome reach.Outcome, record evidence.SignedCustodyRecord) error {
	if err := l.TouchBrokered(ctx, id, e); err != nil {
		return err
	}
	m, err := record.VerifyManifest(l.key)
	if err == nil {
		l.outcome, l.terminal = outcome, m
	}
	return err
}

type fixtureSetup struct {
	receipt         Receipt
	ledger          *testLedger
	staging, sealed string
	ordinary        *evidence.Store
	worker          *brokered.Worker
	signer          evidence.CustodySigner
	restricted      *evidence.RestrictedStore
	checkLoad       func() error
}

func setup(t *testing.T, body []byte, format Format) *fixtureSetup {
	t.Helper()
	f := &fixtureSetup{staging: filepath.Join(t.TempDir(), "staged"), sealed: t.TempDir()}
	if err := os.Mkdir(f.staging, 0700); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
	f.receipt = Receipt{StageID: fixtureHash([]byte("synthetic-stage-id")), Version: "fixture-v3", TenantID: "fixture-tenant",
		CaseID: "fixture-case", Source: "fixture-audit-source", SourceOwner: "fixture-source-owner",
		Stager: "fixture-uploader", SourceReceipt: "fixture-source-receipt", Format: format,
		Classes: []string{"audit"}, WindowStart: start, WindowEnd: start.Add(time.Hour), ExportedAt: start.Add(90 * time.Minute),
		StageSize: int64(len(body)), StageSHA256: fixtureHash(body)}
	f.ledger = &testLedger{attempt: reach.Attempt{CaseID: f.receipt.CaseID, RequestID: "fixture-request",
		Execution:       reach.Execution{CollectionID: "fixture-collection", JobID: "fixture-job", Worker: "fixture-worker", LeaseGeneration: 1},
		AuthorityRecord: "fixture-authority", AuthorityDigest: fixtureHash([]byte("fixture-authority")),
		ApproverID: "fixture-approver", RequesterID: "fixture-requester", SourceOwner: f.receipt.SourceOwner,
		Scope: reach.Scope{TenantID: f.receipt.TenantID, CaseID: f.receipt.CaseID, PolicyRevision: 1,
			WindowStart: start, WindowEnd: start.Add(time.Hour), ExpiresAt: start.Add(3 * time.Hour),
			Limits: reach.Limits{Requests: 1, Pages: 1, Objects: 1, Bytes: int64(len(body)), Deadline: time.Minute, Concurrent: 1}}}}
	f.approve(t)
	if err := os.WriteFile(f.path(), body, 0600); err != nil {
		t.Fatal(err)
	}
	pub, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	f.signer, err = evidence.NewEd25519CustodySigner("fixture-custody-signer", private)
	if err != nil {
		t.Fatal(err)
	}
	f.ledger.key = evidence.CustodyVerificationKey{Reference: "fixture-custody-signer", PublicKey: pub}
	f.ordinary, err = evidence.OpenStore(t.TempDir(), "fixture-import")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.ordinary.Close() })
	f.restricted, err = evidence.OpenRestrictedStore(f.sealed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.restricted.Close() })
	b, err := NewBroker(f.staging, func(_ context.Context, e reach.Execution) (reach.Attempt, Receipt, error) {
		if e != f.ledger.attempt.Execution {
			return reach.Attempt{}, Receipt{}, reach.ErrDenied
		}
		if f.checkLoad != nil {
			if err := f.checkLoad(); err != nil {
				return reach.Attempt{}, Receipt{}, err
			}
		}
		return f.ledger.attempt, f.receipt, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	f.worker = &brokered.Worker{Ledger: f.ledger, Broker: b, Identity: "fixture-worker", Version: "fixture-version",
		Heartbeat: time.Hour, Profiles: []brokered.Profile{WorkerProfile()},
		Custody: brokered.NewCustody(f.ordinary, f.restricted, f.signer, f.ledger, CustodyProfile(evidence.CustodyVerificationKey{}))}
	return f
}

func (f *fixtureSetup) path() string { return filepath.Join(f.staging, f.receipt.StageID) }

func (f *fixtureSetup) approve(t *testing.T) {
	t.Helper()
	target, err := ApprovedTarget(f.receipt, "investigation")
	if err != nil {
		t.Fatal(err)
	}
	f.ledger.attempt.Scope.Target = target
}

func (f *fixtureSetup) run(t *testing.T) error {
	t.Helper()
	claimed, err := f.worker.RunOne(context.Background())
	if !claimed {
		t.Fatalf("worker did not claim fixture: %v", err)
	}
	return err
}

func (f *fixtureSetup) deny(t *testing.T) {
	t.Helper()
	if err := f.run(t); err == nil || len(f.ledger.objects) != 0 || f.ledger.checkpoint.Cursor != "" {
		t.Fatalf("unsafe import advanced: err=%v objects=%d cursor=%q", err, len(f.ledger.objects), f.ledger.checkpoint.Cursor)
	}
	r, err := f.ordinary.Open(context.Background(), f.receipt.StageSHA256)
	if err == nil {
		r.Close()
		t.Fatal("unsafe import landed in ordinary custody")
	}
}

func TestM2ExportImportPreservesProvenance(t *testing.T) {
	t.Run("ordinary-native-original", func(t *testing.T) {
		f := setup(t, []byte(safeNative), FormatJSON)
		if err := f.run(t); err != nil {
			t.Fatal(err)
		}
		if len(f.ledger.objects) != 1 {
			t.Fatalf("got %d signed objects", len(f.ledger.objects))
		}
		m := f.ledger.objects[0]
		o := m.Object
		if o == nil || o.Restricted != nil || o.ObjectKey != f.receipt.StageID || o.Version != f.receipt.Version ||
			o.SHA256 != f.receipt.StageSHA256 || o.SourceSHA256 != "" || o.Verification.SHA256 != evidence.VerificationUnavailable ||
			m.Source != f.receipt.Source || m.SourceOwner != f.receipt.SourceOwner {
			t.Fatalf("unexpected import manifest: %+v / %+v", m, o)
		}
		var provenance struct {
			Receipt         Receipt `json:"receipt"`
			ReceiptDigest   string  `json:"receipt_sha256"`
			SourceTimeBasis string  `json:"source_time_basis"`
		}
		if err := json.Unmarshal([]byte(o.ProviderReceipt), &provenance); err != nil ||
			provenance.Receipt.SourceReceipt != f.receipt.SourceReceipt || provenance.Receipt.ExportedAt != f.receipt.ExportedAt ||
			provenance.Receipt.Stager != f.receipt.Stager || provenance.Receipt.StageSHA256 != f.receipt.StageSHA256 ||
			provenance.ReceiptDigest != f.ledger.attempt.Scope.Target.Boundary ||
			provenance.SourceTimeBasis != "approved-window-anchor" || !o.SourceTime.Equal(f.receipt.WindowStart) {
			t.Fatalf("provenance was not preserved: %+v, %v", provenance, err)
		}
		if f.ledger.outcome.State != reach.OutcomeUnknownCoverage || f.ledger.outcome.Coverage.State != reach.CoverageUnknown ||
			f.ledger.outcome.Coverage.SourceLive || f.ledger.checkpoint.Cursor == "" || f.ledger.usage.Objects != 1 ||
			f.ledger.usage.Bytes != int64(len(safeNative)) {
			t.Fatalf("invalid progress or coverage: %+v %+v %+v", f.ledger.outcome, f.ledger.checkpoint, f.ledger.usage)
		}
		r, err := f.ordinary.Open(context.Background(), o.SHA256)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		got, err := io.ReadAll(r)
		if err != nil || string(got) != safeNative {
			t.Fatalf("native bytes changed: %q, %v", got, err)
		}
	})
	t.Run("wrong-scope", func(t *testing.T) {
		f := setup(t, []byte(safeNative), FormatJSON)
		f.ledger.attempt.Scope.WindowEnd = f.ledger.attempt.Scope.WindowEnd.Add(time.Minute)
		f.deny(t)
	})
	t.Run("traversal", func(t *testing.T) {
		f := setup(t, zipped(t, "../outside.json", safeNative), FormatZIP)
		f.deny(t)
	})
	t.Run("oversized", func(t *testing.T) {
		f := setup(t, []byte(safeNative), FormatJSON)
		f.ledger.attempt.Scope.Limits.Bytes--
		f.deny(t)
		if f.ledger.usage.Requests != 0 || f.ledger.usage.Pages != 0 {
			t.Fatal("the importer admitted a staged read above the byte cap")
		}
	})
	t.Run("restricted-secret-and-uncertain", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			body   []byte
			format Format
		}{
			{"json-secret", []byte(secretNative), FormatJSON},
			{"zip-secret-name", zipped(t, "password.json", safeNative), FormatZIP},
			{"zip-secret-content", zipped(t, "approved.json", secretNative), FormatZIP},
			{"uncertain-valid-json", []byte("{\"message\":\"unqualified-free-text\"}"), FormatJSON},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := setup(t, tc.body, tc.format)
				if err := f.run(t); err != nil || len(f.ledger.objects) != 1 {
					t.Fatalf("restricted import failed: %v", err)
				}
				o := f.ledger.objects[0].Object
				if o == nil || o.Restricted == nil || o.OriginalName == "password.json" {
					t.Fatal("suspected or uncertain artifact entered ordinary custody")
				}
				if r, err := f.ordinary.Open(context.Background(), o.SHA256); err == nil {
					r.Close()
					t.Fatal("original is present in ordinary storage")
				}
				visible, err := json.Marshal(f.ledger.outcome)
				if err != nil || strings.Contains(string(visible), "sentinel") || strings.Contains(string(visible), "password") ||
					strings.Contains(string(visible), f.receipt.SourceReceipt) || strings.Contains(string(visible), o.SHA256) {
					t.Fatalf("unsafe terminal outcome: %s, %v", visible, err)
				}
				sealed, err := evidence.OpenRestrictedReader(f.sealed, func(context.Context, evidence.RestrictedReceipt) error { return nil })
				if err != nil {
					t.Fatal(err)
				}
				defer sealed.Close()
				r, err := sealed.OpenOriginal(context.Background(), *o.Restricted)
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				got, err := io.ReadAll(r)
				if err != nil || !bytes.Equal(got, tc.body) {
					t.Fatal("sealed original changed")
				}
			})
		}
	})
}

func TestM2ExportImportRejectsChangedStage(t *testing.T) {
	f := setup(t, []byte(safeNative), FormatJSON)
	changed := strings.Replace(safeNative, "allowed", "blocked", 1)
	if len(changed) != len(safeNative) {
		t.Fatal("fixture size changed")
	}
	if err := os.WriteFile(f.path(), []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	f.deny(t)
	if r, err := f.ordinary.Open(context.Background(), fixtureHash([]byte(changed))); err == nil {
		r.Close()
		t.Fatal("unapproved bytes entered ordinary storage")
	}
}

func TestM2ExportImportPinnedStagingRoot(t *testing.T) {
	f := setup(t, []byte(safeNative), FormatJSON)
	old := f.staging + "-moved"
	if err := os.Rename(f.staging, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.staging, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.path(), []byte(strings.Replace(safeNative, "allowed", "blocked", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.run(t); err != nil || len(f.ledger.objects) != 1 || f.ledger.objects[0].Object.SHA256 != f.receipt.StageSHA256 {
		t.Fatalf("fixture no longer read from the original root: %v", err)
	}
}

func TestM2ExportImportClassifiesStagedFilename(t *testing.T) {
	f := setup(t, []byte(safeNative), FormatJSON)
	f.receipt.SuspectedFilename = SuspectedFilename("fixture-password.json")
	f.approve(t)
	if err := f.run(t); err != nil || len(f.ledger.objects) != 1 {
		t.Fatalf("failed seal of otherwise qualified staged export: %v", err)
	}
	o := f.ledger.objects[0].Object
	if o == nil || o.Restricted == nil || o.OriginalName != secretName || strings.Contains(o.ProviderReceipt, "fixture-password.json") {
		t.Fatal("suspected filename did not produce a safe restricted receipt")
	}
}

func TestM2ExportImportBindsProtectedReceipt(t *testing.T) {
	for _, change := range []struct {
		name string
		edit func(*Receipt)
	}{
		{"object", func(r *Receipt) { r.StageID = fixtureHash([]byte("another-object")) }},
		{"version", func(r *Receipt) { r.Version = "another-version" }},
		{"tenant", func(r *Receipt) { r.TenantID = "another-tenant" }},
		{"case", func(r *Receipt) { r.CaseID = "another-case" }},
		{"source", func(r *Receipt) { r.Source = "another-source" }},
		{"owner", func(r *Receipt) { r.SourceOwner = "another-owner" }},
		{"format", func(r *Receipt) { r.Format = FormatZIP }},
		{"classes", func(r *Receipt) { r.Classes = []string{"other-audit"} }},
		{"source-window", func(r *Receipt) { r.WindowStart = r.WindowStart.Add(time.Second) }},
		{"export-time", func(r *Receipt) { r.ExportedAt = r.ExportedAt.Add(time.Second) }},
		{"stager", func(r *Receipt) { r.Stager = "another-stager" }},
		{"receipt", func(r *Receipt) { r.SourceReceipt = "another-receipt" }},
		{"size", func(r *Receipt) { r.StageSize-- }},
		{"digest", func(r *Receipt) { r.StageSHA256 = fixtureHash([]byte("another-payload")) }},
		{"filename-class", func(r *Receipt) { r.SuspectedFilename = !r.SuspectedFilename }},
	} {
		t.Run(change.name, func(t *testing.T) {
			f := setup(t, []byte(safeNative), FormatJSON)
			change.edit(&f.receipt)
			f.deny(t)
		})
	}
}

func TestM2ExportImportRejectsPathLayouts(t *testing.T) {
	for _, leaf := range []string{"../fixture", `..\fixture`, "/fixture", `C:\fixture`, "file:stream", strings.Repeat("A", 64), "https://fixture.invalid/x"} {
		t.Run(leaf, func(t *testing.T) {
			f := setup(t, []byte(safeNative), FormatJSON)
			f.receipt.StageID = leaf
			if _, err := ApprovedTarget(f.receipt, "investigation"); err == nil {
				t.Fatal("invalid staged leaf was canonicalized into approval")
			}
			f.deny(t)
		})
	}
	for _, name := range []string{"../p.json", `..\p.json`, "/p.json", `c:\p.json`, "a.json:stream", "a/./p.json", "a//p.json", "con.json", "a /p.json", "leaf.zip"} {
		t.Run(name, func(t *testing.T) { setup(t, zipped(t, name, safeNative), FormatZIP).deny(t) })
	}
	t.Run("case collisions", func(t *testing.T) {
		body := zipEntries(t, []zipFixture{{"Index.json", safeNative, 0}, {"index.json", safeNative, 0}})
		setup(t, body, FormatZIP).deny(t)
	})
	t.Run("escaping symlink", func(t *testing.T) {
		f := setup(t, []byte(safeNative), FormatJSON)
		outside := filepath.Join(t.TempDir(), "outside")
		if err := os.WriteFile(outside, []byte(safeNative), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(f.path()); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, f.path()); err != nil {
			t.Fatal(err)
		}
		f.deny(t)
	})
	t.Run("archive link", func(t *testing.T) {
		body := zipEntries(t, []zipFixture{{"link.json", "outside.json", os.ModeSymlink | 0777}})
		setup(t, body, FormatZIP).deny(t)
	})
}

func TestM2ExportImportBoundsAndArchiveIntegrity(t *testing.T) {
	t.Run("objects", func(t *testing.T) {
		f := setup(t, []byte(safeNative), FormatJSON)
		f.ledger.attempt.Usage.Objects = 1
		f.deny(t)
	})
	t.Run("interrupted-attempt", func(t *testing.T) {
		f := setup(t, []byte(safeNative), FormatJSON)
		f.ledger.attempt.Usage.Requests = 1
		f.ledger.attempt.Scope.Limits.Requests = 2
		f.deny(t)
	})
	t.Run("expired deadline", func(t *testing.T) {
		f := setup(t, []byte(safeNative), FormatJSON)
		f.ledger.attempt.Deadline = time.Now().Add(-time.Second)
		f.deny(t)
	})
	t.Run("archive-count", func(t *testing.T) {
		entries := make([]zipFixture, MaxArchiveEntries+1)
		for i := range entries {
			entries[i] = zipFixture{fixtureHash([]byte{byte(i)}) + ".json", safeNative, 0}
		}
		setup(t, zipEntries(t, entries), FormatZIP).deny(t)
	})
	t.Run("expansion-ratio", func(t *testing.T) {
		setup(t, zipped(t, "audit.json", strings.Repeat(" ", 1<<20)+safeNative), FormatZIP).deny(t)
	})
	t.Run("archive-missing-ending", func(t *testing.T) {
		body := tarred(t, "audit.json", safeNative)
		setup(t, body[:len(body)-1024], FormatTAR).deny(t)
	})
	t.Run("truncated-gzip", func(t *testing.T) {
		body := gzipped(t, []byte(safeNative))
		setup(t, body[:len(body)-1], FormatGZIP).deny(t)
	})
	t.Run("concatenated-gzip", func(t *testing.T) {
		body := gzipped(t, []byte(safeNative))
		setup(t, append(body, body...), FormatGZIP).deny(t)
	})
	t.Run("nested-content", func(t *testing.T) {
		setup(t, zipped(t, "audit.txt", string(gzipped(t, []byte(safeNative)))), FormatZIP).deny(t)
	})
	t.Run("valid-originals", func(t *testing.T) {
		for _, tc := range []struct {
			format Format
			body   []byte
		}{
			{FormatZIP, zipped(t, "audit.json", safeNative)},
			{FormatTAR, tarred(t, "audit.json", safeNative)},
			{FormatGZIP, gzipped(t, []byte(safeNative))},
		} {
			t.Run(string(tc.format), func(t *testing.T) {
				f := setup(t, tc.body, tc.format)
				if err := f.run(t); err != nil || len(f.ledger.objects) != 1 {
					t.Fatalf("approved native archive failed: %v", err)
				}
				o := f.ledger.objects[0].Object
				if o == nil || o.SHA256 != fixtureHash(tc.body) || o.Size != int64(len(tc.body)) ||
					o.Restricted == nil || f.ledger.outcome.State != reach.OutcomeUnknownCoverage {
					t.Fatal("native container changed or overstated coverage")
				}
			})
		}
	})
}

type zipFixture struct {
	name, body string
	mode       os.FileMode
}

func zipped(t testing.TB, name, body string) []byte {
	t.Helper()
	return zipEntries(t, []zipFixture{{name, body, 0}})
}

func zipEntries(t testing.TB, entries []zipFixture) []byte {
	t.Helper()
	var body bytes.Buffer
	w := zip.NewWriter(&body)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		if entry.mode != 0 {
			header.SetMode(entry.mode)
		}
		file, err := w.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(file, entry.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes()
}

func tarred(t testing.TB, name, contents string) []byte {
	t.Helper()
	var body bytes.Buffer
	w := tar.NewWriter(&body)
	if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(contents)), Format: tar.FormatUSTAR}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, contents); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes()
}

func gzipped(t testing.TB, contents []byte) []byte {
	t.Helper()
	var body bytes.Buffer
	w := gzip.NewWriter(&body)
	if _, err := w.Write(contents); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes()
}
