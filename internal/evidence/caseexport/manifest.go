// Package caseexport is the provisional single-case custody fixture. It does
// not grant disposition authority. Production custody and key policy are pending.
package caseexport

import (
	"bytes"
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type Scope struct {
	ReleaseManifestDigest, GrantDigest                     string
	Deployment, CaseID, OperatorID, ReviewerID, Checkpoint string
	Watermark                                              int64
	Cutoff                                                 time.Time
	Holds, PendingRecovery                                 bool
	Gaps                                                   []string
}
type Entry struct {
	ID, Kind, Path, CaseID, SHA256, StorageVersion, CustodyHash, Access string
	SizeBytes                                                           int64
}

// Release projects only the M7 released artifact identifiers and digests.
type Release struct {
	ID, BindingDigest, ByteDigest string
	Version                       int64
}
type Manifest struct {
	Version                                                 int
	Scope                                                   Scope
	Destination, Target, SignerID, KeyID, Schema, Migration string
	Expires                                                 time.Time
	Entries                                                 []Entry
	Briefs                                                  []Release
	ExpectedRows                                            int64
}
type SignedPolicy struct {
	Manifest  Manifest
	Signature []byte
}
type CustodyKey func(context.Context, string) ([]byte, error)
type Trust struct {
	Authority, Signer ed25519.PublicKey
	Key               CustodyKey
	Available         func(string) (int64, error)
}
type ExportRequest struct {
	Out, Boundary string
	Policy        SignedPolicy
	Trust         Trust
	Signer        crypto.Signer
	Open          func(context.Context, string) (io.ReadCloser, string, error)
	interrupt     func(string) error
}
type RestoreRequest struct {
	Input, Target string
	Policy        SignedPolicy
	Trust         Trust
}
type ExportReceipt struct {
	Scope
	ManifestDigest string
	Retain         bool
}
type RestoreReceipt struct {
	ExportReceipt
	Target                            string
	Files, Rows, QueryMatches, Audits int64
}

type Event struct{ CaseID, EvidenceID, SHA256 string }
type Finding struct{ ID, EvidenceID, SHA256 string }
type Edge struct{ ID, FindingID string }
type BriefLink struct {
	GraphID string
	Release Release
}

// Verification is provisional pending a qualified M6 receipt.
type Verification struct {
	ApprovalID, EffectID, EvidenceID string
	Verified                         bool
}
type Snapshot struct {
	Scope             Scope
	Schema, Migration string
	Findings          []Finding
	Graph             []Edge
	Released          []BriefLink
	Audit             []Verification
}

// v1 accepts an ordered, complete fixture inventory. Only field-ordered JSON
// structs and slices are signed. A separate trust input pins the approval and
// custody public keys, neither is read from the archive.
var (
	refused    = errors.New("case custody validation failed")
	digest     = regexp.MustCompile("^[a-f0-9]{64}$")
	identifier = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$")
)

const chunk = 64 << 10
const maxRecord = 16 << 20

type verified struct {
	raw  []byte
	hash string
	aead cipher.AEAD
}

func authorize(ctx context.Context, p SignedPolicy, t Trust, out, target, volume string) (verified, error) {
	var v verified
	m := p.Manifest
	s := m.Scope
	b, err := json.Marshal(m)
	if err != nil || len(b) > maxRecord || len(t.Authority) != ed25519.PublicKeySize || len(t.Signer) != ed25519.PublicKeySize || bytes.Equal(t.Authority, t.Signer) || !ed25519.Verify(t.Authority, b, p.Signature) || t.Key == nil || t.Available == nil {
		return v, refused
	}
	if m.Version != 1 || out != m.Destination || target != m.Target || !separate(out, target) || m.Schema != "fixture-v1" || m.Migration != "0037" || m.ExpectedRows <= 0 ||
		!m.Expires.After(time.Now()) || s.Cutoff.IsZero() || s.Cutoff.After(time.Now()) || s.Watermark <= 0 || !digest.MatchString(s.Checkpoint) || !digest.MatchString(s.ReleaseManifestDigest) || !digest.MatchString(s.GrantDigest) || s.OperatorID == s.ReviewerID {
		return v, refused
	}
	for _, id := range []string{s.Deployment, s.CaseID, s.OperatorID, s.ReviewerID, m.SignerID, m.KeyID} {
		if !identifier.MatchString(id) {
			return v, refused
		}
	}
	for _, gap := range s.Gaps {
		if !identifier.MatchString(gap) {
			return v, refused
		}
	}
	remaining, err := t.Available(volume)
	if err != nil || remaining < int64(len(b))+4096 {
		return v, refused
	}
	remaining -= int64(len(b)) + 4096
	counts := map[string]int{}
	prev := ""
	for _, e := range m.Entries {
		if !identifier.MatchString(e.ID) || !filepath.IsLocal(e.ID) || e.ID <= prev || e.ID != strings.ToLower(e.ID) || e.ID == "manifest" || e.Path != e.ID+".enc" || e.CaseID != s.CaseID || e.Access != "case" || e.StorageVersion == "" || !digest.MatchString(e.CustodyHash) || !digest.MatchString(e.SHA256) || e.SizeBytes <= 0 || e.SizeBytes > 1<<42 {
			return v, refused
		}
		size := e.SizeBytes + ((e.SizeBytes+chunk-1)/chunk)*28
		if size > remaining {
			return v, refused
		}
		remaining -= size
		switch e.Kind {
		case "ledger":
			if e.SizeBytes > maxRecord {
				return v, refused
			}
		case "segment":
			if e.SizeBytes > maxRecord {
				return v, refused
			}
		case "original":
		case "brief":
			i := counts[e.Kind]
			if i >= len(m.Briefs) {
				return v, refused
			}
			r := m.Briefs[i]
			if r.ID != e.ID || r.Version <= 0 || r.ByteDigest != e.SHA256 || !digest.MatchString(r.BindingDigest) {
				return v, refused
			}
		default:
			return v, refused
		}
		counts[e.Kind]++
		prev = e.ID
	}
	if counts["ledger"] != 1 || counts["original"] == 0 || counts["segment"] == 0 || counts["brief"] == 0 || counts["brief"] != len(m.Briefs) {
		return v, refused
	}
	key, err := t.Key(ctx, m.KeyID)
	if err != nil || len(key) != 32 {
		return v, refused
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return v, refused
	}
	v.aead, err = cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return v, refused
	}
	sum := sha256.Sum256(b)
	v.raw = b
	v.hash = hex.EncodeToString(sum[:])
	return v, nil
}

// The fixture uses dedicated, already provisioned local parents. Refuse
// aliases and overlapping trees including an archive under the deletion root.
func separate(a, b string) bool {
	for _, p := range []string{a, b} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return false
		}
		parent := filepath.Dir(p)
		if real, err := filepath.EvalSymlinks(parent); err != nil || real != parent {
			return false
		}
		if st, err := os.Lstat(p); err == nil {
			if !st.IsDir() {
				return false
			}
		} else if !os.IsNotExist(err) {
			return false
		}
	}
	for _, pair := range [][2]string{{a, b}, {b, a}} {
		rel, err := filepath.Rel(pair[0], pair[1])
		if err == nil && filepath.IsLocal(rel) {
			return false
		}
	}
	return true
}

func (v verified) receipt(s Scope) ExportReceipt {
	return ExportReceipt{Scope: s, ManifestDigest: v.hash, Retain: true}
}
