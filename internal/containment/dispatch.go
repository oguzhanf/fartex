package containment

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// DispatchFacts is read from current authority by the worker and, separately,
// by the broker. A successful Begin consumes delivery even if its reply is lost.
type DispatchFacts struct {
	Intent                      Intent
	Current                     ObservedState
	GrantKey                    ed25519.PublicKey
	Now, LeaseUntil, AdmittedAt time.Time
	Started                     bool
}

// DispatchBinding contains public identity only. It is committed before
// source I/O and repeated on the acknowledgement for exact comparison.
type DispatchBinding struct {
	WriterID, ExecutorID   string
	WriterKey, ExecutorKey ed25519.PublicKey
	CredentialRevision     int64
}

const ReceiptAcknowledged ReceiptStatus = "acknowledged"

var errDispatch = errors.New("invalid containment dispatch")

// ErrDispatchUnresolved means a request may have reached the source but its
// outcome is unknown. It authorizes neither acknowledgement nor retry.
var ErrDispatchUnresolved = errors.New("containment dispatch unresolved")

// OperationID and IntentDigests preserve the decision ledger's v1 domains.
func OperationID(digest [32]byte) string {
	op := sha256.Sum256(append([]byte("containment/operation/v1\x00"), digest[:]...))
	return hex.EncodeToString(op[:])
}

func IntentDigests(p Preview, digest [32]byte) ([32]byte, [32]byte) {
	o := p.Input.Observed
	target, err := json.Marshal(struct {
		Target   TargetRef
		Identity Identity
	}{o.Target, o.Identity})
	if err != nil {
		return [32]byte{}, [32]byte{}
	}
	return sha256.Sum256(append([]byte("containment/target/v1\x00"), target...)),
		sha256.Sum256(append([]byte("containment/effect/v1\x00"), digest[:]...))
}

// ValidateDispatchGrant is also available before admission, for preflight.
// A signed grant alone never confers a delivery capability.
func ValidateDispatchGrant(e Execution, f DispatchFacts) error {
	i, g := f.Intent, f.Intent.Grant
	if e != i.Execution || !ids(e.WorkerID) || e.LeaseGeneration <= 0 ||
		e.JobID != g.JobID || e.OperationID != i.OperationID || e.OperationID != g.OperationID ||
		e.StopGeneration != g.StopGeneration || e.Incarnation != g.Incarnation ||
		!validStamp(f.Now) || !validStamp(f.LeaseUntil) || !f.Now.Before(f.LeaseUntil) ||
		f.Now.Before(g.Preview.Input.CreatedAt) || !f.Now.Before(g.ExpiresAt) ||
		VerifyGrant(f.GrantKey, g) != nil {
		return errDispatch
	}
	digest, err := g.Preview.Digest()
	if err != nil || OperationID(digest) != e.OperationID {
		return errDispatch
	}
	return nil
}

// ValidateDispatchFacts checks the committed invitation or final admission.
// The caller must separately check whether delivery has already started.
func ValidateDispatchFacts(e Execution, f DispatchFacts) error {
	i := f.Intent
	p := i.Grant.Preview
	if ValidateDispatchGrant(e, f) != nil || i.AdmissionEpoch != int64(e.LeaseGeneration) ||
		!validStamp(i.SourceDeadline) || !f.Now.Before(i.SourceDeadline) {
		return errDispatch
	}
	digest, err := p.Digest()
	target, effect := IntentDigests(p, digest)
	if err != nil || i.TargetDigest != target || i.EffectDigest != effect {
		return errDispatch
	}
	if f.AdmittedAt.IsZero() {
		if p.Definition.TargetKind == Directory || i.EndpointNonce == [32]byte{} || i.SourceDeadline.After(f.LeaseUntil) ||
			i.SourceDeadline.After(i.Grant.ExpiresAt) || i.SourceDeadline.After(f.Now.Add(p.Definition.MaxAdmission)) {
			return errDispatch
		}
	} else if i.EndpointNonce != [32]byte{} || !validStamp(f.AdmittedAt) || f.AdmittedAt.After(f.Now) || f.AdmittedAt.Before(p.Input.CreatedAt) ||
		i.SourceDeadline.After(f.AdmittedAt.Add(p.Definition.MaxCompletion)) {
		return errDispatch
	}
	return nil
}

func (b DispatchBinding) ValidFor(i Intent) bool {
	return ids(b.WriterID, b.ExecutorID) && b.ExecutorID == i.Execution.WorkerID && !strings.EqualFold(b.WriterID, b.ExecutorID) &&
		b.CredentialRevision > 0 && b.CredentialRevision == i.Grant.Preview.Input.CredentialRevision &&
		len(b.WriterKey) == ed25519.PublicKeySize && len(b.ExecutorKey) == ed25519.PublicKeySize &&
		[32]byte(b.WriterKey) != [32]byte{} && [32]byte(b.ExecutorKey) != [32]byte{} && !bytes.Equal(b.WriterKey, b.ExecutorKey)
}

// ValidateDispatchReceipt only validates a narrow acknowledgement. It has
// no authority to assert an effect, unlock the target or authorize a retry.
func ValidateDispatchReceipt(i Intent, r DispatchReceipt) error {
	proposal := i.Grant.Preview.Input.Proposal
	if proposal.Definition.Kind == RevokeSessions && proposal.Definition.Direction == Recover &&
		r.EvidenceRef != proposal.ParentOperationID {
		return errDispatch
	}
	start := i.AdmittedAt
	if start.IsZero() {
		start = i.Grant.Preview.Input.CreatedAt
	}
	if r.Status != ReceiptAcknowledged || !ids(r.ProviderRef, r.EvidenceRef, r.PeerID, r.OperationID) ||
		r.OperationID != i.OperationID || r.AdmissionEpoch <= 0 || r.AdmissionEpoch != i.AdmissionEpoch ||
		r.PeerID != i.Grant.Preview.Input.Observed.Identity.PeerID ||
		r.TargetDigest != i.TargetDigest || r.EffectDigest != i.EffectDigest ||
		!validStamp(start) || !validStamp(r.SourceTime) || r.SourceTime.Before(start) ||
		!r.SourceTime.Before(i.SourceDeadline) || !r.Binding.ValidFor(i) {
		return errDispatch
	}
	return nil
}
