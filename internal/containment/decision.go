package containment

import (
	"crypto/ed25519"
	"errors"
	"strings"
	"time"
)

// ReauthenticationInterval and role assignments are provisional, awaiting owner.
// This is independent of D3's fixed maximum preview lifetime.
const ReauthenticationInterval = 5 * time.Minute

var errGrant = errors.New("invalid containment grant")

// ValidFor lets registration check identity against the same catalogue and
// target rules as a preview, before a human proposal exists.
func (id Identity) ValidFor(ref DefinitionRef, target TargetRef) bool {
	d, ok := Lookup(ref)
	return ok && d.TargetKind == target.Kind && id.Kind == target.Kind &&
		target.Revision > 0 && ids(target.ID) && id.valid(ref, target)
}

// ProposalDigest identifies a pending proposal for human adoption. A proposal
// has no requester authority, observation or deadline until a preview is built.
func ProposalDigest(in PreviewInput) ([32]byte, error) {
	if _, ok := in.Proposal.definition(); !ok || !ids(in.TenantID, in.CaseID, in.RequestID, in.ProposalID) ||
		in.Revision <= 0 || in.ProposalRevision <= 0 {
		return [32]byte{}, errProposal
	}
	in.Proposal.EvidenceIDs, _ = sortedRefs(in.Proposal.EvidenceIDs)
	return hashV1("proposal", struct {
		TenantID, CaseID, RequestID, ProposalID string
		Revision, ProposalRevision              int64
		Proposal                                ProposalInput
	}{in.TenantID, in.CaseID, in.RequestID, in.ProposalID, in.Revision, in.ProposalRevision, in.Proposal})
}

// The preview digest includes the requester, proposal lineage, exact effect,
// authority, credential, qualification and both copies of the deadline.
func grantDigest(g Grant) ([32]byte, error) {
	digest, err := g.Preview.Digest()
	a, in := g.Approver, g.Preview.Input
	if err != nil || !ids(a.OperatorID, g.OperationID, g.JobID, g.Incarnation) ||
		a.RunID != "" || a.WorkerID != "" || a.LeaseGeneration != 0 ||
		strings.EqualFold(a.OperatorID, in.RequesterID) || !validStamp(a.ReauthenticatedAt) ||
		!a.ReauthenticatedAt.Before(g.ExpiresAt) || g.ExpiresAt != in.ApprovalExpiresAt ||
		g.RequesterDelegationRevision <= 0 || g.ApproverDelegationRevision <= 0 ||
		(in.Proposal.Definition.Direction == Recover && g.OwnerDelegationRevision <= 0) ||
		(in.Proposal.Definition.Direction == Apply && g.OwnerDelegationRevision != 0) ||
		g.StopGeneration <= 0 || g.OperationID == g.JobID ||
		strings.EqualFold(in.Clearance.OwnerID, in.RequesterID) || strings.EqualFold(in.Clearance.OwnerID, a.OperatorID) {
		return [32]byte{}, errGrant
	}
	return hashV1("grant", struct {
		PreviewDigest                                           [32]byte
		Approver                                                Actor
		RequesterDelegationRevision, ApproverDelegationRevision int64
		OwnerDelegationRevision                                 int64
		OperationID, JobID, Incarnation                         string
		StopGeneration                                          int64
		ExpiresAt                                               time.Time
	}{digest, a, g.RequesterDelegationRevision, g.ApproverDelegationRevision,
		g.OwnerDelegationRevision, g.OperationID, g.JobID, g.Incarnation, g.StopGeneration, g.ExpiresAt})
}

// SignGrant uses the containment decision authority's dedicated Ed25519 key.
// The caller checks current authority and time under lock before signing.
func SignGrant(key ed25519.PrivateKey, unsigned Grant) ([]byte, error) {
	if len(key) != ed25519.PrivateKeySize || len(unsigned.SignedBinding) != 0 {
		return nil, errGrant
	}
	digest, err := grantDigest(unsigned)
	if err != nil {
		return nil, err
	}
	return ed25519.Sign(key, digest[:]), nil
}

// VerifyGrant authenticates the exact binding. Live policy, clock, incarnation
// and cancellation checks remain necessary at each use.
func VerifyGrant(key ed25519.PublicKey, grant Grant) error {
	digest, err := grantDigest(grant)
	if err != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, digest[:], grant.SignedBinding) {
		return errGrant
	}
	return nil
}
