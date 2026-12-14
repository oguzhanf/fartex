// Command custody exercises the installed kit's two original stores in a
// disposable lane. The signed records themselves are a sealed test object.
// Only the public trust anchor travels outside the launcher backup.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/evidence"
)

const (
	ordinary = "fartex-m2-custody-test/ordinary/v1\x00\xff"
	sealed   = "fartex-m2-custody-test/restricted/v1\x00\xfe"
	ref      = "m2-disposable-signer"
)

type stores struct{ collected, restricted string }

type publicRecord struct {
	PublicKey ed25519.PublicKey
	Records   evidence.RestrictedReceipt
}

type records struct {
	Manifests  [2]evidence.SignedCustodyRecord
	Checkpoint evidence.SignedCustodyRecord
}

func digest(body string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(body))) }

func main() {
	s := stores{"/data/collected", "/data/restricted"}
	if len(os.Args) != 2 || s.run(context.Background(), os.Args[1], os.Stdin, os.Stdout) != nil {
		fmt.Fprintln(os.Stderr, "custody fixture check failed")
		os.Exit(1)
	}
}

func (s stores) run(ctx context.Context, op string, in io.Reader, out io.Writer) error {
	if op == "seed" {
		return s.seed(ctx, out)
	}
	var anchor publicRecord
	data, err := io.ReadAll(io.LimitReader(in, 4097))
	if err != nil || len(data) > 4096 || json.Unmarshal(data, &anchor) != nil ||
		len(anchor.PublicKey) != ed25519.PublicKeySize || anchor.Records.Size <= 0 || anchor.Records.Size > 65536 {
		return evidence.ErrCustodyVerification
	}
	if err := s.verify(ctx, anchor); err != nil {
		return err
	}
	switch op {
	case "verify":
		return nil
	case "withdraw":
		// Only the three verified synthetic objects may be removed. No
		// directory walk or operator-provided filesystem path is involved.
		a, err := os.OpenRoot(s.collected)
		if err != nil {
			return err
		}
		defer a.Close()
		b, err := os.OpenRoot(s.restricted)
		if err != nil {
			return err
		}
		defer b.Close()
		return errors.Join(a.Remove(evidence.StoredPath(digest(ordinary))),
			b.Remove("sealed-originals/"+evidence.StoredPath(digest(sealed))),
			b.Remove("sealed-originals/"+evidence.StoredPath(anchor.Records.SHA256)))
	}
	return evidence.ErrCustodyVerification
}

func (s stores) seed(ctx context.Context, out io.Writer) error {
	published, err := evidence.OpenAcquisitionStore(s.collected)
	if err != nil {
		return err
	}
	defer published.Close()
	private, err := evidence.OpenRestrictedStore(s.restricted)
	if err != nil {
		return err
	}
	defer private.Close()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	signer, err := evidence.NewEd25519CustodySigner(ref, key)
	clear(key)
	if err != nil {
		return err
	}
	stage := func(body string) (*evidence.StagedAcquisition, error) {
		return private.StageAcquisition(ctx, strings.NewReader(body), int64(len(body)), digest(body), nil, evidence.CustodyVerificationKey{})
	}
	var bundle records
	stamp := time.Now().UTC()
	for i, body := range []string{ordinary, sealed} {
		item, err := stage(body)
		if err != nil {
			return err
		}
		defer item.Close()
		name := fmt.Sprintf("fixture-%d.bin", i)
		obj := evidence.AcquisitionObject{ObjectKey: name, OriginalName: name, Version: "1",
			SHA256: item.Hash, SourceSHA256: item.Hash, Size: item.Size, Verification: item.Verification,
			SourceTime: stamp, TransferredAt: stamp}
		if i == 0 {
			result, err := item.Publish(ctx, published)
			if err != nil {
				return err
			}
			defer result.Release()
		} else {
			receipt, err := private.Seal(ctx, item)
			if err != nil {
				return err
			}
			obj.Restricted = &receipt
		}
		bundle.Manifests[i], err = signer.SignManifest(ctx, evidence.AcquisitionManifest{
			TenantID: "fixture", CaseID: "m2-case", CollectionID: "m2-collection", JobID: "m2-job",
			Worker: "test", LeaseGeneration: 1, RequestID: "m2-request", Source: "synthetic",
			ReceivedAt: stamp, Status: "received", Object: &obj,
		})
		if err != nil {
			return err
		}
	}
	bundle.Checkpoint, err = signer.SignCheckpoint(ctx, evidence.CheckpointReceipt{
		TenantID: "fixture", CaseID: "m2-case", CollectionID: "m2-collection", JobID: "m2-job",
		Worker: "test", LeaseGeneration: 1, RequestID: "m2-request", RecordedAt: stamp, CursorSHA256: digest("fixture-end"),
	})
	if err != nil {
		return err
	}
	data, err := json.Marshal(bundle)
	if err != nil {
		return err
	}
	item, err := stage(string(data))
	if err != nil {
		return err
	}
	defer item.Close()
	receipt, err := private.Seal(ctx, item)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(publicRecord{pub, receipt})
}

func (s stores) verify(ctx context.Context, anchor publicRecord) error {
	published, err := evidence.OpenReadOnly(s.collected)
	if err != nil {
		return err
	}
	defer published.Close()
	want := evidence.RestrictedReceipt{ID: digest(sealed), SHA256: digest(sealed), Size: int64(len(sealed))}
	private, err := evidence.OpenRestrictedReader(s.restricted, func(_ context.Context, r evidence.RestrictedReceipt) error {
		if r != anchor.Records && r != want {
			return evidence.ErrRestrictedAccess
		}
		return nil
	})
	if err != nil {
		return err
	}
	defer private.Close()
	reader, err := private.OpenOriginal(ctx, anchor.Records)
	if err != nil {
		return err
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	var bundle records
	if err != nil || json.Unmarshal(data, &bundle) != nil || published.HasBlob(want.SHA256) || published.HasBlob(anchor.Records.SHA256) {
		return evidence.ErrCustodyVerification
	}
	key := evidence.CustodyVerificationKey{Reference: ref, PublicKey: anchor.PublicKey}
	cp, err := bundle.Checkpoint.VerifyCheckpoint(key)
	if err != nil || cp.CaseID != "m2-case" || cp.CollectionID != "m2-collection" || cp.CursorSHA256 != digest("fixture-end") {
		return evidence.ErrCustodyVerification
	}
	for i, body := range []string{ordinary, sealed} {
		m, err := bundle.Manifests[i].VerifyManifest(key)
		obj := m.Object
		if err != nil || m.CaseID != cp.CaseID || m.CollectionID != cp.CollectionID || m.JobID != cp.JobID ||
			obj == nil || obj.SHA256 != digest(body) || obj.Size != int64(len(body)) {
			return evidence.ErrCustodyVerification
		}
		var r *evidence.Reader
		switch {
		case i == 0 && obj.Restricted == nil:
			r, err = published.OpenRecorded(ctx, obj.SHA256, obj.Size)
		case i == 1 && obj.Restricted != nil && *obj.Restricted == want:
			r, err = private.OpenOriginal(ctx, *obj.Restricted)
		default:
			return evidence.ErrCustodyVerification
		}
		if err != nil {
			return err
		}
		got, err := io.ReadAll(r)
		if r.Close() != nil || err != nil || string(got) != body {
			return evidence.ErrIntegrity
		}
	}
	return nil
}
