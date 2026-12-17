package containment

import (
	"errors"
	"slices"
	"time"
)

// Clearance combines the owner's immutable receipt with the ledger's current
// assessment. Now, ParentState, Reconciled and PostStateDigest come from locked facts,
// never from the owner or the requester. CleanupDigest describes the observed
// post-state. ParentEffectDigest identifies the original approved effect.
type Clearance struct {
	RecoveryClearance
	Now                                                                    time.Time
	OwnerRole, OwnerReceiptID, RecoveryProfile                             string
	ParentState                                                            WorkflowState
	CleanupDigest                                                          [32]byte
	PostStateDigest                                                        [32]byte `json:"-"`
	Reconciled, Owned, RemoteFenced, NoExternalHold, Remediated, Unchanged bool
}

var errRecovery = errors.New("invalid containment recovery")

// Role names are provisional. The ledger verifies the named owner's live
// delegation and separation from the requester and approver.
func recoveryOwner(kind Kind) string {
	switch kind {
	case IsolateHost:
		return "asset"
	case DisableAccount:
		return "directory"
	case RevokeSessions:
		return "identity"
	case StopProcess:
		return "workload"
	default:
		return ""
	}
}

func recoveryScopeMatches(before, current ObservedState) bool {
	if before.Target != current.Target || before.Identity != current.Identity || before.PathID != current.PathID {
		return false
	}
	// The parent preview is canonical. Independent reads may return these
	// sets in a different order, but may not add, omit or duplicate an item.
	same := func(expected, actual []string) bool {
		if len(expected) == 0 {
			return len(actual) == 0
		}
		refs, ok := sortedRefs(actual)
		return ok && slices.Equal(expected, refs)
	}
	return same(before.DependencyIDs, current.DependencyIDs) && same(before.ExceptionIDs, current.ExceptionIDs) &&
		same(before.ReplicaIDs, current.ReplicaIDs) && same(before.RelyingServiceIDs, current.RelyingServiceIDs)
}

// PlanRecovery produces only a proposal. The ledger authenticates the parent
// grant, final admission and independent proof before calling this function.
// Check expiry at historical admission, not at today's recovery request.
func PlanRecovery(parent Intent, current ObservedState, clearance Clearance) (ProposalInput, error) {
	p := parent.Grant.Preview
	digest, err := p.Digest()
	if err != nil || p.Definition.Ref.Direction != Apply || parent.OperationID != OperationID(digest) ||
		parent.OperationID != parent.Grant.OperationID || parent.OperationID != parent.Execution.OperationID ||
		parent.AdmissionEpoch <= 0 || parent.AdmissionEpoch != int64(parent.Execution.LeaseGeneration) ||
		parent.EndpointNonce != [32]byte{} || !validStamp(parent.AdmittedAt) || parent.AdmittedAt.Before(p.Input.CreatedAt) ||
		parent.Grant.ExpiresAt != p.Input.DispatchExpiresAt || !parent.AdmittedAt.Before(parent.Grant.ExpiresAt) ||
		!parent.SourceDeadline.Equal(parent.AdmittedAt.Add(p.Definition.MaxCompletion)) {
		return ProposalInput{}, errRecovery
	}
	target, effect := IntentDigests(p, digest)
	if target != parent.TargetDigest || effect != parent.EffectDigest || clearance.ParentEffectDigest != effect ||
		clearance.ParentOperationID != parent.OperationID || clearance.ParentIdentity != current.Identity ||
		!recoveryScopeMatches(p.Input.Observed, current) {
		return ProposalInput{}, errRecovery
	}

	ref := p.Definition.Ref
	ref.Direction = Recover
	recovery, ok := Lookup(ref)
	if !ok || clearance.RecoveryProfile != recovery.QualificationProfile || clearance.OwnerRole != recoveryOwner(ref.Kind) ||
		!ids(clearance.OwnerID) || !validGUID(clearance.OwnerReceiptID) || current.Control != recovery.Before ||
		current.ProtectRevision <= 0 || current.ProtectionDigest == [32]byte{} ||
		current.StateDigest == [32]byte{} || current.StateDigest != clearance.CleanupDigest ||
		clearance.PostStateDigest != clearance.CleanupDigest {
		return ProposalInput{}, errRecovery
	}
	if !validStamp(clearance.Now) || !validStamp(clearance.IssuedAt) || !validStamp(clearance.ExpiresAt) ||
		!validStamp(current.ObservedAt) || !current.ObservedAt.After(parent.AdmittedAt) ||
		current.ObservedAt.After(clearance.IssuedAt) || clearance.IssuedAt.After(clearance.Now) ||
		!clearance.Now.Before(clearance.ExpiresAt) || !clearance.Now.Before(current.ObservedAt.Add(ObservationFreshness)) {
		return ProposalInput{}, errRecovery
	}
	applied := clearance.ParentState == "verified" || (clearance.ParentState == "partial" && clearance.Reconciled)
	if !applied || !clearance.Owned || !clearance.RemoteFenced || !clearance.NoExternalHold ||
		!clearance.Remediated || !clearance.Unchanged {
		return ProposalInput{}, errRecovery
	}
	evidence, ok := sortedRefs(current.EvidenceIDs)
	if !ok {
		return ProposalInput{}, errRecovery
	}
	return ProposalInput{
		Definition: ref, Target: current.Target, ParentOperationID: parent.OperationID,
		Reason: OwnerClearance, EvidenceIDs: evidence,
	}, nil
}
