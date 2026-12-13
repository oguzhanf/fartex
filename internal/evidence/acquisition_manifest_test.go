package evidence

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestM2CustodyManifestAndTransfer(t *testing.T) {
	ctx := context.Background()
	private, err := OpenRestrictedStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer private.Close()
	dir := t.TempDir()
	ordinary, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ordinary.Close()
	native := []byte{0x00, 0x1f, 0x8b, 0xe1, 0xff, 0x00}
	digest := sha256.Sum256(native)
	hash := hex.EncodeToString(digest[:])
	sum := int64(len(native))
	sourcePub, sourcePriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	sourceKey := CustodyVerificationKey{Reference: "fixture-source-key", PublicKey: sourcePub}
	sourceSig := &SuppliedSourceSignature{KeyRef: sourceKey.Reference, Signature: ed25519.Sign(sourcePriv, digest[:])}

	t.Run("rejects tampered supplied signature at receipt", func(t *testing.T) {
		badSig := &SuppliedSourceSignature{KeyRef: sourceSig.KeyRef, Signature: bytes.Clone(sourceSig.Signature)}
		badSig.Signature[0] ^= 1
		if _, err := private.StageAcquisition(ctx, bytes.NewReader(native), sum, hash, badSig, sourceKey); !errors.Is(err, ErrSourceVerification) {
			t.Fatalf("invalid source signature accepted: %v", err)
		}
		if _, err := private.StageAcquisition(ctx, bytes.NewReader([]byte("change")), sum, hash, nil, CustodyVerificationKey{}); !errors.Is(err, ErrHashMismatch) {
			t.Fatalf("mismatched source digest accepted: %v", err)
		}
		if ordinary.HasBlob(hash) {
			t.Fatal("failed checks deposited accessible bytes")
		}
	})

	staged, err := private.StageAcquisition(ctx, bytes.NewReader(native), sum, hash, sourceSig, sourceKey)
	if err != nil {
		t.Fatal(err)
	}
	defer staged.Close()
	if staged.Hash != hash || staged.Size != sum || staged.Verification != (SourceVerification{SHA256: VerificationVerified, Signature: VerificationVerified}) {
		t.Fatal("wrong receipt verification or digest")
	}
	if ordinary.HasBlob(hash) {
		t.Fatal("staged bytes are visible before publication")
	}
	result, err := staged.Publish(ctx, ordinary)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Release()
	parsed := filepath.Join(t.TempDir(), "verified.evtx")
	if size, err := ordinary.CopyToExpect(ctx, result.Hash, parsed, sum, sum); err != nil || size != sum {
		t.Fatalf("copy failed: size %d, error %v", size, err)
	}
	if got, err := os.ReadFile(parsed); err != nil || !bytes.Equal(got, native) {
		t.Fatal("transfer changed the native bytes")
	}

	custodyPub, custodyPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	custodyKey := CustodyVerificationKey{Reference: "fixture-custody-key", PublicKey: custodyPub}
	signer, err := NewEd25519CustodySigner(custodyKey.Reference, custodyPriv)
	if err != nil {
		t.Fatal(err)
	}
	stamp := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	manifest := AcquisitionManifest{
		TenantID: "tenant", CaseID: "case", CollectionID: "collection", JobID: "job",
		Worker: "worker", LeaseGeneration: 1, RequestID: "request", AuthorityRecord: "decision",
		RequesterID: "requester", ApproverID: "approver", ProfileID: "profile", ProfileRevision: 2,
		CollectorVersion: "v1", Source: "fixture", SourceOwner: "owner", Status: "received",
		RequestedStart: stamp, RequestedEnd: stamp.Add(time.Minute), ReceivedAt: stamp.Add(time.Hour),
		Object: &AcquisitionObject{ObjectKey: "object", Version: "v42", OriginalName: "native.evtx",
			SourceTime: stamp, ProviderReceipt: "fixture-provider-receipt", SHA256: hash, Size: sum,
			SourceSHA256: hash, SourceSignature: sourceSig, Verification: staged.Verification},
	}
	record, err := signer.SignManifest(ctx, manifest)
	if err != nil {
		t.Fatal(err)
	}
	export, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	var imported SignedCustodyRecord
	if err := json.Unmarshal(export, &imported); err != nil {
		t.Fatal(err)
	}
	verified, err := imported.VerifyManifest(custodyKey)
	if err != nil {
		t.Fatal(err)
	}
	if verified.Object.Version != "v42" || verified.Object.ProviderReceipt != "fixture-provider-receipt" || verified.Object.SHA256 != result.Hash || !bytes.Equal(verified.Object.SourceSignature.Signature, sourceSig.Signature) {
		t.Fatal("manifest lost native evidence attribution")
	}
	t.Run("rejects tampered manifest and wrong verification key", func(t *testing.T) {
		changed := imported
		changed.Payload = bytes.ReplaceAll(imported.Payload, []byte("v42"), []byte("v43"))
		if _, err := changed.VerifyManifest(custodyKey); !errors.Is(err, ErrCustodyVerification) {
			t.Fatalf("tampered manifest accepted: %v", err)
		}
		wrongKey := CustodyVerificationKey{Reference: custodyKey.Reference, PublicKey: sourcePub}
		if _, err := imported.VerifyManifest(wrongKey); !errors.Is(err, ErrCustodyVerification) {
			t.Fatalf("untrusted signing key accepted: %v", err)
		}
	})
	checkpoint := CheckpointReceipt{TenantID: "tenant", CaseID: "case", CollectionID: "collection", JobID: "job", Worker: "worker", LeaseGeneration: 1, RequestID: "request", CursorSHA256: hash, RecordedAt: stamp}
	cp, err := signer.SignCheckpoint(ctx, checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := cp.VerifyCheckpoint(custodyKey); err != nil || got.CursorSHA256 != checkpoint.CursorSHA256 {
		t.Fatalf("checkpoint receipt failed verification: %v", err)
	}
	if _, err := cp.VerifyManifest(custodyKey); !errors.Is(err, ErrCustodyVerification) {
		t.Fatalf("checkpoint accepted as a manifest: %v", err)
	}

	t.Run("rejects a tampered file at transfer", func(t *testing.T) {
		stored := filepath.Join(dir, filepath.FromSlash(StoredPath(hash)))
		if err := os.Chmod(stored, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stored, []byte("change"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ordinary.CopyToExpect(ctx, hash, filepath.Join(t.TempDir(), "tampered"), sum, sum); !errors.Is(err, ErrIntegrity) {
			t.Fatalf("tampered transfer accepted: %v", err)
		}
	})
}

func TestM2CustodyRestrictedStoreIsolation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	private, err := OpenRestrictedStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer private.Close()
	native := []byte("synthetic suspected secret\x00\xff")
	staged, err := private.StageAcquisition(ctx, bytes.NewReader(native), int64(len(native)), "", nil, CustodyVerificationKey{})
	if err != nil {
		t.Fatal(err)
	}
	defer staged.Close()
	receipt, err := private.Seal(ctx, staged)
	if err != nil {
		t.Fatal(err)
	}
	if !ValidHash(receipt.SHA256) || receipt.Size != int64(len(native)) {
		t.Fatal("invalid sealed receipt")
	}
	other, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := staged.Publish(ctx, other); !errors.Is(err, ErrRestrictedAccess) || other.HasBlob(receipt.SHA256) {
		t.Fatalf("sealed staging handle could publish to the ordinary store: %v", err)
	}
	if err := staged.Close(); err != nil {
		t.Fatal(err)
	}
	if err := private.Close(); err != nil {
		t.Fatal(err)
	}

	// Exercise normal download and parser entry points against the same root.
	// Even a hash disclosed by a receipt does not address the sealed namespace.
	ordinary, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ordinary.Close()
	if ordinary.HasBlob(receipt.SHA256) {
		t.Fatal("sealed original is visible to the ordinary store")
	}
	if _, err := ordinary.Open(ctx, receipt.SHA256); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("ordinary download could open sealed original: %v", err)
	}
	if _, err := ordinary.CopyTo(ctx, receipt.SHA256, filepath.Join(t.TempDir(), "parser-input"), receipt.Size); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("ordinary parser could open sealed original: %v", err)
	}

	allowed := false
	reader, err := OpenRestrictedReader(dir, func(_ context.Context, presented RestrictedReceipt) error {
		if !allowed || presented != receipt {
			return errors.New("synthetic authorization decision")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := reader.OpenOriginal(ctx, receipt); !errors.Is(err, ErrRestrictedAccess) {
		t.Fatalf("restricted original opened without current authorization: %v", err)
	}
	allowed = true
	original, err := reader.OpenOriginal(ctx, receipt)
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	got, err := io.ReadAll(original)
	if err != nil || !bytes.Equal(got, native) {
		t.Fatal("restricted custody did not preserve the unchanged original")
	}
}
