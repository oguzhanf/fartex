package evidence

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/reach"
)

var (
	ErrCustodyVerification = errors.New("custody record verification failed")
	ErrSourceVerification  = errors.New("source signature verification failed")
)

const (
	manifestKind   = "acquisition-manifest"
	checkpointKind = "checkpoint-receipt"
	custodyDomain  = "fartex/custody/v1\x00"
	maxCustodyBody = 1 << 20
)

type VerificationResult string

const (
	VerificationUnavailable VerificationResult = "unavailable"
	VerificationVerified    VerificationResult = "verified"
	VerificationFailed      VerificationResult = "failed"
)

// SourceVerification describes assertions provided by the source. The
// receiver computes SHA256 of the captured bytes even when neither assertion
// was available.
type SourceVerification struct {
	SHA256    VerificationResult `json:"sha256"`
	Signature VerificationResult `json:"signature"`
}

// SuppliedSourceSignature is a detached Ed25519 signature over the 32 decoded
// SHA-256 bytes. Its key reference must match a key trusted for the source.
type SuppliedSourceSignature struct {
	KeyRef    string `json:"key_ref"`
	Signature []byte `json:"signature"`
}

// AcquisitionManifest is a protected record. It contains exact authority,
// source and transfer attribution and is suitable for authorized export.
type AcquisitionManifest struct {
	TenantID           string             `json:"tenant_id"`
	CaseID             string             `json:"case_id"`
	CollectionID       string             `json:"collection_id"`
	JobID              string             `json:"job_id"`
	Worker             string             `json:"worker"`
	LeaseGeneration    int                `json:"lease_generation"`
	RequestID          string             `json:"request_id"`
	AuthorityRecord    string             `json:"authority_record"`
	AuthorityDigest    string             `json:"authority_digest"`
	ApproverID         string             `json:"approver_id"`
	RequesterID        string             `json:"requester_id"`
	Source             string             `json:"source"`
	SourceOwner        string             `json:"source_owner"`
	CollectorVersion   string             `json:"collector_version"`
	TargetID           string             `json:"target_id"`
	TargetRevision     int64              `json:"target_revision"`
	ProfileID          string             `json:"profile_id"`
	ProfileRevision    int64              `json:"profile_revision"`
	PolicyRevision     int64              `json:"policy_revision"`
	Parameters         map[string]string  `json:"parameters,omitempty"`
	RequestedStart     time.Time          `json:"requested_start"`
	RequestedEnd       time.Time          `json:"requested_end"`
	ReceivedAt         time.Time          `json:"received_at"`
	Coverage           reach.Coverage     `json:"coverage"`
	Status             string             `json:"status"`
	Object             *AcquisitionObject `json:"object,omitempty"`
	FailedVerification *AcquisitionObject `json:"failed_verification,omitempty"`
}

type AcquisitionObject struct {
	ObjectKey       string                   `json:"object_key"`
	Version         string                   `json:"version"`
	OriginalName    string                   `json:"original_name"`
	SHA256          string                   `json:"sha256"`
	Size            int64                    `json:"size"`
	SourceTime      time.Time                `json:"source_time"`
	TransferredAt   time.Time                `json:"transferred_at"`
	ProviderReceipt string                   `json:"provider_receipt,omitempty"`
	SourceSHA256    string                   `json:"source_sha256,omitempty"`
	SourceSignature *SuppliedSourceSignature `json:"source_signature,omitempty"`
	Verification    SourceVerification       `json:"verification"`
	Restricted      *RestrictedReceipt       `json:"restricted,omitempty"`
}

// CheckpointReceipt signs the cursor digest. The source cursor itself remains
// in the protected checkpoint store.
type CheckpointReceipt struct {
	TenantID        string         `json:"tenant_id"`
	CaseID          string         `json:"case_id"`
	CollectionID    string         `json:"collection_id"`
	JobID           string         `json:"job_id"`
	Worker          string         `json:"worker"`
	LeaseGeneration int            `json:"lease_generation"`
	RequestID       string         `json:"request_id"`
	CursorSHA256    string         `json:"cursor_sha256"`
	RecordedAt      time.Time      `json:"recorded_at"`
	Coverage        reach.Coverage `json:"coverage"`
}

// SignedCustodyRecord carries an exact JSON payload encoded as base64 for
// export. Its Ed25519 signature covers the UTF-8 prefix "fartex/custody/v1",
// kind and key reference, each followed by a NUL byte, then the payload bytes.
type SignedCustodyRecord struct {
	Kind      string `json:"kind"`
	KeyRef    string `json:"key_ref"`
	Payload   []byte `json:"payload"`
	Signature []byte `json:"signature"`
}

// CustodyVerificationKey is selected by the verifier from its trust record.
// A signed record supplies only a reference and never supplies its own key.
type CustodyVerificationKey struct {
	Reference string
	PublicKey ed25519.PublicKey
}

// CustodySigner belongs to the trusted custody component. The collection
// executor uses a custody client that cannot access the signing key.
type CustodySigner interface {
	SignManifest(context.Context, AcquisitionManifest) (SignedCustodyRecord, error)
	SignCheckpoint(context.Context, CheckpointReceipt) (SignedCustodyRecord, error)
}

type ed25519CustodySigner struct {
	ref string
	key ed25519.PrivateKey
}

// NewEd25519CustodySigner opens the key within the custody signing authority.
func NewEd25519CustodySigner(ref string, key ed25519.PrivateKey) (CustodySigner, error) {
	if !keyReferencePattern.MatchString(ref) || len(key) != ed25519.PrivateKeySize {
		return nil, ErrCustodyVerification
	}
	return &ed25519CustodySigner{ref: ref, key: bytes.Clone(key)}, nil
}

func (s *ed25519CustodySigner) SignManifest(ctx context.Context, manifest AcquisitionManifest) (SignedCustodyRecord, error) {
	if !manifest.valid() {
		return SignedCustodyRecord{}, ErrCustodyVerification
	}
	return s.sign(ctx, manifestKind, manifest)
}

func (s *ed25519CustodySigner) SignCheckpoint(ctx context.Context, receipt CheckpointReceipt) (SignedCustodyRecord, error) {
	if !receipt.valid() {
		return SignedCustodyRecord{}, ErrCustodyVerification
	}
	return s.sign(ctx, checkpointKind, receipt)
}

func (s *ed25519CustodySigner) sign(ctx context.Context, kind string, data any) (SignedCustodyRecord, error) {
	if err := ctx.Err(); err != nil {
		return SignedCustodyRecord{}, err
	}
	payload, err := json.Marshal(data)
	if err != nil || len(payload) > maxCustodyBody {
		return SignedCustodyRecord{}, ErrCustodyVerification
	}
	record := SignedCustodyRecord{Kind: kind, KeyRef: s.ref, Payload: payload}
	record.Signature = ed25519.Sign(s.key, record.signingBytes())
	return record, nil
}

func (r SignedCustodyRecord) signingBytes() []byte {
	return append([]byte(custodyDomain+r.Kind+"\x00"+r.KeyRef+"\x00"), r.Payload...)
}

func (r SignedCustodyRecord) verify(kind string, key CustodyVerificationKey, dst any) bool {
	return r.Kind == kind && key.valid() && r.KeyRef == key.Reference &&
		len(r.Payload) <= maxCustodyBody && len(r.Signature) == ed25519.SignatureSize &&
		ed25519.Verify(key.PublicKey, r.signingBytes(), r.Signature) && json.Unmarshal(r.Payload, dst) == nil
}

func (r SignedCustodyRecord) VerifyManifest(key CustodyVerificationKey) (AcquisitionManifest, error) {
	var result AcquisitionManifest
	if !r.verify(manifestKind, key, &result) || !result.valid() {
		return AcquisitionManifest{}, ErrCustodyVerification
	}
	return result, nil
}

func (r SignedCustodyRecord) VerifyCheckpoint(key CustodyVerificationKey) (CheckpointReceipt, error) {
	var result CheckpointReceipt
	if !r.verify(checkpointKind, key, &result) || !result.valid() {
		return CheckpointReceipt{}, ErrCustodyVerification
	}
	return result, nil
}

func (m AcquisitionManifest) valid() bool {
	if !validCustodyIdentity(m.LeaseGeneration, m.TenantID, m.CaseID, m.CollectionID, m.JobID, m.Worker) {
		return false
	}
	switch reach.OutcomeState(m.Status) {
	case "received":
		return m.Object != nil && m.Object.valid() && m.FailedVerification == nil
	case reach.OutcomeComplete, reach.OutcomeEmpty, reach.OutcomePartial, reach.OutcomeDenied,
		reach.OutcomeUnsupported, reach.OutcomeFailed, reach.OutcomeStopped, reach.OutcomeUnknownCoverage:
		return m.Object == nil && (m.FailedVerification == nil || m.FailedVerification.Restricted == nil)
	default:
		return false
	}
}

func (o AcquisitionObject) valid() bool {
	return ValidAcquisitionObjectKey(o.ObjectKey) && o.Version != "" && len(o.Version) <= 256 &&
		ValidAcquisitionName(o.OriginalName) && ValidHash(o.SHA256) && o.Size >= 0 &&
		o.validSourceVerification() &&
		(o.Restricted == nil || (o.Restricted.valid() && o.Restricted.SHA256 == o.SHA256 && o.Restricted.Size == o.Size))
}

func (o AcquisitionObject) validSourceVerification() bool {
	digest := o.Verification.SHA256
	if o.SourceSHA256 != "" {
		if digest != VerificationVerified || o.SourceSHA256 != o.SHA256 {
			return false
		}
	} else if digest != "" && digest != VerificationUnavailable {
		return false
	}
	signature := o.Verification.Signature
	if o.SourceSignature == nil {
		return signature == "" || signature == VerificationUnavailable
	}
	return signature == VerificationVerified && keyReferencePattern.MatchString(o.SourceSignature.KeyRef) &&
		len(o.SourceSignature.Signature) == ed25519.SignatureSize
}

func (r CheckpointReceipt) valid() bool {
	return validCustodyIdentity(r.LeaseGeneration, r.TenantID, r.CaseID, r.CollectionID, r.JobID, r.Worker) &&
		ValidHash(r.CursorSHA256) && !r.RecordedAt.IsZero()
}

func validCustodyIdentity(generation int, ids ...string) bool {
	if generation <= 0 {
		return false
	}
	for _, id := range ids {
		if id == "" || len(id) > 128 {
			return false
		}
	}
	return true
}

var (
	keyReferencePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:._/-]{0,127}$`)
	acquisitionName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_. -]{0,127}$`)
)

func (k CustodyVerificationKey) valid() bool {
	return keyReferencePattern.MatchString(k.Reference) && len(k.PublicKey) == ed25519.PublicKeySize
}

// ValidAcquisitionName permits a bounded, portable file leaf in a manifest.
// Original names never determine where data is stored.
func ValidAcquisitionName(name string) bool {
	if !acquisitionName.MatchString(name) || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return false
	}
	base, _, _ := strings.Cut(name, ".")
	base = strings.ToUpper(strings.TrimSpace(base))
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return false
	}
	return !(len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '0' && base[3] <= '9')
}

// ValidAcquisitionObjectKey checks a bounded provider key with portable
// components. It is preserved as attribution and is never opened as a path.
func ValidAcquisitionObjectKey(key string) bool {
	if key == "" || len(key) > 2048 {
		return false
	}
	for _, part := range strings.Split(key, "/") {
		if !ValidAcquisitionName(part) {
			return false
		}
	}
	return true
}

// VerifySourceSignature verifies the preserved signature independently of a
// custody signature. The caller selects the trusted source key.
func VerifySourceSignature(hash string, sig SuppliedSourceSignature, key CustodyVerificationKey) error {
	digest, err := hex.DecodeString(hash)
	if err != nil || !ValidHash(hash) || !key.valid() || sig.KeyRef != key.Reference ||
		len(sig.Signature) != ed25519.SignatureSize || !ed25519.Verify(key.PublicKey, digest, sig.Signature) {
		return ErrSourceVerification
	}
	return nil
}
