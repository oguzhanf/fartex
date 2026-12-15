package caseexport

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	pq "github.com/parquet-go/parquet-go"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func hash(b []byte) string              { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func encode(t *testing.T, v any) []byte { b, err := json.Marshal(v); must(t, err); return b }

type fixture struct {
	ex       ExportRequest
	re       RestoreRequest
	approval ed25519.PrivateKey
	data     map[string][]byte
	ledger   Snapshot
}

func (f *fixture) approve(t *testing.T) {
	f.ex.Policy.Signature = ed25519.Sign(f.approval, encode(t, f.ex.Policy.Manifest))
	f.re.Policy = f.ex.Policy
}
func (f *fixture) snapshot(t *testing.T) {
	b := encode(t, f.ledger)
	f.data["ledger"] = b
	e := &f.ex.Policy.Manifest.Entries[1]
	e.SizeBytes = int64(len(b))
	e.SHA256 = hash(b)
	f.approve(t)
}
func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	out, target := filepath.Join(dir, "archive"), filepath.Join(dir, "fresh")
	must(t, os.Mkdir(target, 0700))
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	auth, approval, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	secret := make([]byte, 32)
	_, err = rand.Read(secret)
	must(t, err)
	trust := Trust{Authority: auth, Signer: pub, Key: func(context.Context, string) ([]byte, error) { return secret, nil }, Available: func(string) (int64, error) { return 1 << 30, nil }}
	scope := Scope{ReleaseManifestDigest: hash([]byte("fixture-release")), Deployment: "fixture", CaseID: "case-a", OperatorID: "operator", ReviewerID: "reviewer", Checkpoint: hash([]byte("checkpoint")), Watermark: 9, Cutoff: time.Now().UTC(), Holds: true, PendingRecovery: true, Gaps: []string{"restricted-brokered-excluded"}}
	scope.GrantDigest = hash([]byte("fixture-grant"))
	data := map[string][]byte{"original": bytes.Repeat([]byte("private evidence"), 9000), "brief": []byte("released text")}
	var segment bytes.Buffer
	w := pq.NewGenericWriter[Event](&segment)
	_, err = w.Write([]Event{{CaseID: scope.CaseID, EvidenceID: "original", SHA256: hash(data["original"])}})
	must(t, err)
	must(t, w.Close())
	data["segment"] = segment.Bytes()
	brief := Release{ID: "brief", Version: 3, BindingDigest: hash([]byte("binding")), ByteDigest: hash(data["brief"])}
	m := Manifest{Version: 1, Scope: scope, Destination: out, Target: target, Expires: time.Now().UTC().Add(time.Hour), SignerID: "custodian", KeyID: "custody", Schema: "fixture-v1", Migration: "0037", Briefs: []Release{brief}, ExpectedRows: 1}
	for _, id := range []string{"brief", "ledger", "original", "segment"} {
		m.Entries = append(m.Entries, Entry{ID: id, Kind: id, Path: id + ".enc", CaseID: scope.CaseID, SizeBytes: int64(len(data[id])), SHA256: hash(data[id]), StorageVersion: "v1", CustodyHash: hash([]byte("origin-" + id)), Access: "case"})
	}
	f := &fixture{approval: approval, data: data, ledger: Snapshot{Scope: scope, Schema: m.Schema, Migration: m.Migration, Findings: []Finding{{"f1", "original", hash(data["original"])}}, Graph: []Edge{{"g1", "f1"}}, Released: []BriefLink{{"g1", brief}}, Audit: []Verification{{"approval1", "effect1", "original", true}}}}
	m.Entries[3].CustodyHash = m.Entries[2].CustodyHash
	f.ex = ExportRequest{Out: out, Boundary: filepath.Join(dir, "deployment"), Policy: SignedPolicy{Manifest: m}, Trust: trust, Signer: key,
		Open: func(_ context.Context, id string) (io.ReadCloser, string, error) {
			return io.NopCloser(bytes.NewReader(data[id])), "v1", nil
		}}
	must(t, os.Mkdir(f.ex.Boundary, 0700))
	f.re = RestoreRequest{Input: out, Target: target, Trust: trust}
	f.snapshot(t)
	return f
}

func TestM8CaseExportBindsSnapshotAndScope(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t)
	receipt, err := Export(ctx, f.ex)
	must(t, err)
	if !receipt.Retain || receipt.ManifestDigest != hash(encode(t, f.ex.Policy.Manifest)) || receipt.Checkpoint != f.ledger.Scope.Checkpoint || !receipt.Holds || !receipt.PendingRecovery || len(receipt.Gaps) != 1 {
		t.Fatal("unbound receipt")
	}
	files, err := os.ReadDir(f.ex.Out)
	must(t, err)
	if len(files) != 5 {
		t.Fatal("coverage")
	}
	for _, file := range files {
		raw, err := os.ReadFile(filepath.Join(f.ex.Out, file.Name()))
		must(t, err)
		for _, s := range []string{"private evidence", "released text", "case-a"} {
			if bytes.Contains(raw, []byte(s)) {
				t.Fatal("plaintext")
			}
		}
	}
	if _, err := Export(ctx, f.ex); err == nil {
		t.Fatal("overwrote sealed archive")
	}
	for name, change := range map[string]func(*fixture){
		"cross-case":         func(f *fixture) { f.ex.Policy.Manifest.Entries[2].CaseID = "other" },
		"restricted":         func(f *fixture) { f.ex.Policy.Manifest.Entries[2].Access = "restricted" },
		"missing provenance": func(f *fixture) { f.ex.Policy.Manifest.Entries[2].CustodyHash = "" },
		"version":            func(f *fixture) { f.ex.Policy.Manifest.Entries[2].StorageVersion = "v2" },
		"lost object":        func(f *fixture) { delete(f.data, "original") },
		"traversal":          func(f *fixture) { f.ex.Policy.Manifest.Entries[2].Path = "../outside" },
		"duplicate":          func(f *fixture) { f.ex.Policy.Manifest.Entries[2].Path = "brief.enc" },
		"missing coverage":   func(f *fixture) { f.ex.Policy.Manifest.Entries = f.ex.Policy.Manifest.Entries[:3] },
		"space":              func(f *fixture) { f.ex.Trust.Available = func(string) (int64, error) { return 1, nil } },
		"expired":            func(f *fixture) { f.ex.Policy.Manifest.Expires = time.Now().UTC().Add(-time.Minute) },
		"wrong signer":       func(f *fixture) { f.ex.Signer = f.approval },
		"within boundary": func(f *fixture) {
			f.ex.Out = filepath.Join(f.ex.Boundary, "inside")
			f.ex.Policy.Manifest.Destination = f.ex.Out
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			change(f)
			f.approve(t)
			r, err := Export(ctx, f.ex)
			if err == nil || !r.Retain {
				t.Fatal("invalid export accepted")
			}
			if _, err = os.Lstat(f.ex.Out); !os.IsNotExist(err) {
				t.Fatal("published failed export")
			}
		})
	}
	t.Run("forged policy", func(t *testing.T) {
		f := newFixture(t)
		f.ex.Policy.Signature[0] ^= 1
		if _, err := Export(ctx, f.ex); err == nil {
			t.Fatal("forged policy")
		}
	})
	for _, point := range []string{"before-seal", "after-seal"} {
		t.Run(point, func(t *testing.T) {
			f := newFixture(t)
			sentinel := errors.New("crash")
			dir := filepath.Dir(f.ex.Out)
			foreign := filepath.Join(dir, ".m8-foreign")
			must(t, os.WriteFile(foreign, []byte("keep"), 0600))
			f.ex.interrupt = func(at string) error {
				if at == point {
					return sentinel
				}
				return nil
			}
			r, err := Export(ctx, f.ex)
			if !errors.Is(err, sentinel) || !r.Retain || r.ManifestDigest != "" {
				t.Fatal("partial receipt")
			}
			files, err := os.ReadDir(dir)
			must(t, err)
			if len(files) != 3 {
				t.Fatal("stage leaked")
			}
			raw, err := os.ReadFile(foreign)
			must(t, err)
			if string(raw) != "keep" {
				t.Fatal("foreign changed")
			}
			f.ex.interrupt = nil
			_, err = Export(ctx, f.ex)
			must(t, err)
		})
	}
}

func TestM8RestoreIndependentlyVerifiesCustody(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t)
	ex, err := Export(ctx, f.ex)
	must(t, err)
	original := bytes.Clone(f.data["original"])
	clear(f.data)
	f.ex = ExportRequest{}
	r, err := VerifyAndRestore(ctx, f.re)
	must(t, err)
	if !r.Retain || r.ManifestDigest != ex.ManifestDigest || r.ReviewerID != "reviewer" || r.Target != f.re.Target || r.Files != 4 || r.Rows != 1 || r.QueryMatches != 1 || r.Watermark != 9 || r.CaseID != "case-a" || r.Audits != 1 {
		t.Fatal("incomplete reconciliation")
	}
	got, err := os.ReadFile(filepath.Join(f.re.Target, "original"))
	must(t, err)
	if !bytes.Equal(got, original) {
		t.Fatal("original mismatch")
	}
	reject := func(t *testing.T, f *fixture) {
		t.Helper()
		r, err := VerifyAndRestore(ctx, f.re)
		if err == nil || !r.Retain || r.ManifestDigest != "" {
			t.Fatal("invalid restore accepted")
		}
		entries, err := os.ReadDir(f.re.Target)
		must(t, err)
		for _, e := range entries {
			if e.Name() != "foreign" {
				t.Fatal("partial restore")
			}
		}
	}
	for name, change := range map[string]func(*fixture){
		"bad case":       func(f *fixture) { f.ledger.Scope.CaseID = "other" },
		"bad watermark":  func(f *fixture) { f.ledger.Scope.Watermark++ },
		"bad audit":      func(f *fixture) { f.ledger.Audit[0].ApprovalID = "" },
		"broken graph":   func(f *fixture) { f.ledger.Graph[0].FindingID = "missing" },
		"wrong evidence": func(f *fixture) { f.ledger.Findings[0].SHA256 = hash(nil) },
		"wrong release":  func(f *fixture) { f.ledger.Released[0].Release.ByteDigest = hash(nil) },
		"wrong count":    func(f *fixture) { f.ex.Policy.Manifest.ExpectedRows++ },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			change(f)
			f.snapshot(t)
			_, err := Export(ctx, f.ex)
			must(t, err)
			reject(t, f)
		})
	}
	for _, name := range []string{"corrupt manifest", "missing", "extra", "symlink", "hardlink", "corrupt payload", "wrong key", "wrong signer", "shared signer", "tampered signature", "tampered custody signature", "nonempty", "space", "self-review", "expired"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			_, err := Export(ctx, f.ex)
			must(t, err)
			path := filepath.Join(f.ex.Out, "original.enc")
			switch name {
			case "corrupt manifest":
				must(t, os.WriteFile(filepath.Join(f.ex.Out, "manifest.enc"), []byte("bad"), 0600))
			case "missing":
				must(t, os.Remove(path))
			case "extra":
				must(t, os.WriteFile(filepath.Join(f.ex.Out, "extra"), nil, 0600))
			case "symlink", "hardlink":
				outside := filepath.Join(filepath.Dir(path), "..", "other")
				must(t, os.Rename(path, outside))
				if name == "symlink" {
					must(t, os.Symlink(outside, path))
				} else {
					must(t, os.Link(outside, path))
				}
			case "corrupt payload":
				b, err := os.ReadFile(path)
				must(t, err)
				b[len(b)-1] ^= 1
				must(t, os.WriteFile(path, b, 0600))
			case "wrong key":
				f.re.Trust.Key = func(context.Context, string) ([]byte, error) { return make([]byte, 32), nil }
			case "shared signer":
				f.re.Trust.Signer = f.re.Trust.Authority
			case "wrong signer":
				other, _, err := ed25519.GenerateKey(rand.Reader)
				must(t, err)
				f.re.Trust.Signer = other
			case "tampered custody signature":
				// A holder of the decryption key alone cannot substitute a custody seal.
				v, err := authorize(ctx, f.re.Policy, f.re.Trust, f.re.Input, f.re.Target, f.re.Target)
				must(t, err)
				seal := filepath.Join(f.re.Input, "manifest.enc")
				encrypted, err := os.ReadFile(seal)
				must(t, err)
				plain, err := v.aead.Open(nil, nil, encrypted, []byte(v.hash))
				must(t, err)
				plain[0] ^= 1
				must(t, os.WriteFile(seal, v.aead.Seal(nil, nil, plain, []byte(v.hash)), 0600))
			case "tampered signature":
				f.re.Policy.Signature[0] ^= 1
			case "nonempty":
				must(t, os.WriteFile(filepath.Join(f.re.Target, "foreign"), nil, 0600))
			case "space":
				f.re.Trust.Available = func(string) (int64, error) { return 0, nil }
			case "self-review":
				f.ex.Policy.Manifest.Scope.ReviewerID = "operator"
				f.approve(t)
			case "expired":
				f.ex.Policy.Manifest.Expires = time.Now().UTC().Add(-time.Minute)
				f.approve(t)
			}
			reject(t, f)
		})
	}
}
