package importexport

import (
	"archive/tar"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/collector/brokered"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/reach"
)

func TestM2ExportImportSourceVerification(t *testing.T) {
	pub, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key := evidence.CustodyVerificationKey{Reference: "fixture-source-key", PublicKey: pub}
	sum := sha256.Sum256([]byte(safeNative))
	for _, tc := range []struct {
		name, scheme, keySource, digest string
		corruptSignature                bool
		want                            evidence.VerificationResult
	}{
		{"verified", "ed25519-sha256", "fixture-audit-source", hex.EncodeToString(sum[:]), false, evidence.VerificationVerified},
		{"unsupported", "other-signature-format", "fixture-audit-source", "", false, evidence.VerificationUnavailable},
		{"unrelated-key", "ed25519-sha256", "unrelated-source", "", false, evidence.VerificationUnavailable},
		{"invalid-signature", "ed25519-sha256", "fixture-audit-source", hex.EncodeToString(sum[:]), true, evidence.VerificationFailed},
		{"invalid-source-digest", "ed25519-sha256", "fixture-audit-source", fixtureHash([]byte("different source bytes")), false, evidence.VerificationFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, []byte(safeNative), FormatJSON)
			f.receipt.SourceSHA256 = tc.digest
			signature := ed25519.Sign(private, sum[:])
			if tc.corruptSignature {
				signature[0] ^= 1
			}
			f.receipt.SourceSignature = &SourceSignature{Scheme: tc.scheme, KeyRef: key.Reference, Value: signature}
			f.approve(t)
			f.worker.Profiles = []brokered.Profile{WorkerProfile(SourceVerification{Source: tc.keySource, Key: key})}
			f.worker.Custody = brokered.NewCustody(f.ordinary, f.restricted, f.signer, f.ledger, CustodyProfile(key))
			if tc.want == evidence.VerificationFailed {
				f.deny(t)
				failure := f.ledger.terminal.FailedVerification
				if failure == nil || failure.Verification.Signature != tc.want && failure.Verification.SHA256 != tc.want {
					t.Fatal("source integrity failure was not recorded")
				}
				return
			}
			if err := f.run(t); err != nil || len(f.ledger.objects) != 1 {
				t.Fatalf("failed to acquire native provenance: %v", err)
			}
			manifest := f.ledger.objects[0].Object
			if manifest.Verification.Signature != tc.want || manifest.SourceSHA256 != tc.digest {
				t.Fatalf("wrong source verification: %+v", manifest.Verification)
			}
			if tc.want == evidence.VerificationVerified && manifest.Verification.SHA256 != evidence.VerificationVerified {
				t.Fatal("verified source digest was not recorded")
			}
		})
	}
}

func TestM2ExportImportObservesAuditEventWindow(t *testing.T) {
	for _, tc := range []struct {
		name, class string
		offset      time.Duration
		allowed     bool
		extraFields string
	}{
		{"known-in-window", kubernetesAudit, time.Minute, true, ""},
		{"out-of-window", kubernetesAudit, 2 * time.Hour, false, ""},
		{"wrong-class", "audit", time.Minute, false, ""},
		{"shadowed-kind", kubernetesAudit, time.Minute, false, ",\"kind\":\"different\""},
		{"shadowed-api-version", kubernetesAudit, time.Minute, false, ",\"apiVersion\":\"different\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, []byte(safeNative), FormatJSON)
			start := f.receipt.WindowStart.Add(tc.offset)
			last := start.Add(time.Second)
			body := []byte(fmt.Sprintf("{\"kind\":\"Event\",\"apiVersion\":\"audit.k8s.io/v1\",\"requestReceivedTimestamp\":%q,\"stageTimestamp\":%q,\"verb\":\"get\"%s}",
				start.Format(time.RFC3339Nano), last.Format(time.RFC3339Nano), tc.extraFields))
			f.receipt.StageSHA256, f.receipt.StageSize = fixtureHash(body), int64(len(body))
			f.receipt.Classes = []string{tc.class}
			f.ledger.attempt.Scope.Limits.Bytes = f.receipt.StageSize
			f.approve(t)
			if err := os.WriteFile(f.path(), body, 0600); err != nil {
				t.Fatal(err)
			}
			if !tc.allowed {
				f.deny(t)
				return
			}
			if err := f.run(t); err != nil || len(f.ledger.objects) != 1 {
				t.Fatalf("observed audit event failed: %v", err)
			}
			c := f.ledger.outcome.Coverage
			o := f.ledger.objects[0].Object
			var metadata provenance
			if c.State != reach.CoverageUnknown || c.SourceLive || !c.WindowStart.Equal(start) ||
				!c.WindowEnd.Equal(last.Add(time.Microsecond)) || o.Restricted == nil || !o.SourceTime.Equal(start) ||
				json.Unmarshal([]byte(o.ProviderReceipt), &metadata) != nil || metadata.SourceTimeBasis != "observed-event-time" {
				t.Fatalf("incorrect audit observation: %+v", c)
			}
		})
	}
}

func TestM2ExportImportRejectsInvalidPortableClasses(t *testing.T) {
	for _, class := range []string{"CON", "audit."} {
		t.Run(class, func(t *testing.T) {
			f := setup(t, []byte(safeNative), FormatJSON)
			f.receipt.Classes = []string{class}
			if _, err := ApprovedTarget(f.receipt, "investigation"); err == nil {
				t.Fatal("invalid class was admitted into the approved target")
			}
			f.deny(t)
			if f.ledger.usage != (reach.Usage{}) {
				t.Fatal("invalid class consumed a collection budget")
			}
		})
	}
}

func TestM2ExportImportRejectsAmbiguousArchiveTypes(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode os.FileMode
	}{
		{"zip-symlink-with-directory-suffix", os.ModeSymlink | 0777},
		{"zip-regular-with-directory-suffix", 0600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := zipEntries(t, []zipFixture{{"records/", "", tc.mode}, {"records/audit.json", safeNative, 0}})
			setup(t, body, FormatZIP).deny(t)
		})
	}
	t.Run("tar-legacy-regular-with-directory-suffix", func(t *testing.T) {
		var buf bytes.Buffer
		w := tar.NewWriter(&buf)
		for _, h := range []*tar.Header{
			{Name: "records/", Typeflag: tar.TypeDir, Mode: 0700, Format: tar.FormatUSTAR},
			{Name: "records/audit.json", Typeflag: tar.TypeReg, Size: int64(len(safeNative)), Mode: 0600, Format: tar.FormatUSTAR},
		} {
			if err := w.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := io.WriteString(w, safeNative); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		body := buf.Bytes()
		body[156] = tar.TypeRegA
		copy(body[148:156], "        ")
		sum := 0
		for _, b := range body[:512] {
			sum += int(b)
		}
		copy(body[148:156], fmt.Sprintf("%06o\x00 ", sum))
		setup(t, body, FormatTAR).deny(t)
	})
}

func TestM2ExportImportRechecksAuthorityBeforeReading(t *testing.T) {
	f := setup(t, []byte(safeNative), FormatJSON)
	f.checkLoad = func() error {
		if f.ledger.usage.Requests > 0 {
			return reach.ErrDenied
		}
		return nil
	}
	f.deny(t)
}
