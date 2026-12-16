package reach

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	data "github.com/oguzhanf/fartex/deploy/containment"
	c "github.com/oguzhanf/fartex/internal/containment"
)

var ErrContainmentDenied = errors.New("containment_denied")

// Byte pinning rejects even semantically equivalent edits, including duplicate
// keys, reordered or surplus rows and unknown fields. Review every new digest.
const policySHA256 = "5138f12ffac48e46c84a35078cca8192a706a82e10e9b0e0f5dbb92c95ba1e86"

func ParseContainmentRules(raw []byte) (c.PolicyRules, error) {
	var rules c.PolicyRules
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != policySHA256 || json.Unmarshal(raw, &rules) != nil {
		return c.PolicyRules{}, ErrContainmentDenied
	}
	rules.Digest = sum
	return rules, nil
}

func EvaluateContainment(ctx context.Context, p *GoPolicy, in c.PolicyInput, r c.PolicyRules) error {
	return explicitAllow(ctx, p != nil, ErrContainmentDenied, func() (bool, error) { return p.AllowContainment(ctx, in, r) })
}

func (p GoPolicy) AllowContainment(ctx context.Context, in c.PolicyInput, r c.PolicyRules) (bool, error) {
	// No owner-approved receipt exists. Never derive trust from input or rules.
	return p.allowContainment(ctx, in, r, nil)
}

func (p GoPolicy) allowContainment(ctx context.Context, in c.PolicyInput, r c.PolicyRules, trust []c.QualificationReceipt) (bool, error) {
	valid, err := p.containmentFacts(ctx, in, r)
	return valid && slices.Contains(trust, in.Receipt), err
}

// ValidateContainmentFacts lets the ledger detect preview drift after denial.
// It never authorizes a decision or establishes qualification trust.
// Use EvaluateContainment for authorization.
func ValidateContainmentFacts(ctx context.Context, p *GoPolicy, in c.PolicyInput, r c.PolicyRules) error {
	return explicitAllow(ctx, p != nil, ErrContainmentDenied, func() (bool, error) {
		return p.containmentFacts(ctx, in, r)
	})
}

func (p GoPolicy) containmentFacts(ctx context.Context, in c.PolicyInput, r c.PolicyRules) (bool, error) {
	if ctx == nil || ctx.Err() != nil {
		return false, ErrContainmentDenied
	}
	pinned, err := ParseContainmentRules(data.Policy())
	if err != nil || r != pinned || p.Revision != r.Revision {
		return false, ErrContainmentDenied
	}
	v := in.Preview.Input
	digest, err := in.Preview.Digest()
	if err != nil || digest != in.ExpectedDigest || v.PolicyDigest != r.Digest ||
		!utcStamp(in.Now) || in.Now.Before(v.CreatedAt) || !in.Now.Before(v.DispatchExpiresAt) {
		return false, nil
	}
	if !currentScope(in) || !eligibleContainmentAsset(in) || !humanDecision(in) {
		return false, nil
	}
	receipt := in.Receipt
	if receipt.Definition != v.Proposal.Definition || receipt.Profile != in.Preview.Definition.QualificationProfile ||
		receipt.Digest != v.QualificationDigest {
		return false, nil
	}
	for _, row := range r.Rows {
		if row.DefinitionRef == v.Proposal.Definition && row.Class == in.Inventory.Class && row.Scope == v.Proposal.Target.Kind &&
			row.Tier == 1 && row.Targets == 1 && v.DispatchExpiresAt.Sub(v.CreatedAt) <= time.Duration(row.Seconds)*time.Second {
			return ctx.Err() == nil, nil
		}
	}
	return false, nil
}

func utcStamp(t time.Time) bool {
	return !t.IsZero() && t.Location() == time.UTC && t.Nanosecond()%1000 == 0
}

func currentScope(in c.PolicyInput) bool {
	v, s := in.Preview.Input, in.Scope
	if !s.CaseOpen || !s.ReadAuthorized || !s.Verified || s.Revoked || !s.Connected ||
		!s.Armed || s.StopGeneration <= 0 || s.StopGeneration != in.StopGeneration ||
		s.TenantID != v.TenantID || s.CaseID != v.CaseID || s.Definition != v.Proposal.Definition || s.Target != v.Proposal.Target ||
		s.AuthorityRevision != v.AuthorityRevision || s.CredentialRevision != v.CredentialRevision ||
		s.CaseExpiresAt != v.CaseExpiresAt || s.AuthorityExpiresAt != v.AuthorityExpiresAt ||
		s.IdentityExpiresAt != v.IdentityExpiresAt || s.CredentialExpiresAt != v.CredentialExpiresAt {
		return false
	}
	// Re-observation may advance the clock and produce new evidence. Compare
	// every other authoritative field with the exact canonical preview.
	o := in.Current
	if !utcStamp(o.ObservedAt) || o.ObservedAt.Before(v.Observed.ObservedAt) || o.ObservedAt.After(in.Now) ||
		in.Now.Sub(o.ObservedAt) >= 5*time.Minute || v.CreatedAt.Sub(v.Observed.ObservedAt) >= 5*time.Minute ||
		!slices.Equal(o.DependencyIDs, v.Observed.DependencyIDs) || !slices.Equal(o.ExceptionIDs, v.Observed.ExceptionIDs) ||
		!slices.Equal(o.ReplicaIDs, v.Observed.ReplicaIDs) || !slices.Equal(o.RelyingServiceIDs, v.Observed.RelyingServiceIDs) {
		return false
	}
	return o.Target == v.Observed.Target && o.Identity == v.Observed.Identity && o.ProtectRevision == v.Observed.ProtectRevision &&
		o.ProtectionDigest == v.Observed.ProtectionDigest &&
		o.StateDigest == v.Observed.StateDigest && o.Control == v.Observed.Control && o.PathID == v.Observed.PathID && in.ValidCurrentRefs()
}

// EligibleContainmentAsset lets the ledger check inventory and protection at
// registration. It never authorizes a decision. Use EvaluateContainment for that.
func EligibleContainmentAsset(in c.PolicyInput) bool {
	return eligibleContainmentAsset(in)
}

func eligibleContainmentAsset(in c.PolicyInput) bool {
	p, o, v := in.Inventory, in.Current, in.Preview.Input
	if !utcStamp(in.Now) || !populated(v.TenantID, v.CaseID) || p.Revision <= 0 ||
		p.TenantID != v.TenantID || p.CaseID != v.CaseID || p.Target != o.Target || p.Identity != o.Identity || p.Revision != o.ProtectRevision ||
		!p.Independent || !p.OwnerEnrolled || !p.DependenciesClear || !p.GroupsComplete ||
		!utcStamp(p.ObservedAt) || p.ObservedAt.After(in.Now) || in.Now.Sub(p.ObservedAt) >= 5*time.Minute ||
		!utcStamp(p.ValidUntil) || !in.Now.Before(p.ValidUntil) ||
		p.DomainController != c.Clear || p.FartexHost != c.Clear || p.ControlPlane != c.Clear ||
		p.EndpointAgent != c.Clear || p.Responder != c.Clear || p.EmergencyAccess != c.Clear ||
		p.Privileged != c.Clear || p.ServiceIdentity != c.Clear ||
		p.TransitivePrivilege != c.Clear || p.PrimaryGroupPrivilege != c.Clear {
		return false
	}
	digest, err := p.Digest()
	if err != nil || digest != o.ProtectionDigest {
		return false
	}
	host := p.HostClass == "windows_client" || p.HostClass == "noncritical_member_server"
	switch o.Target.Kind {
	case c.Process:
		return host && p.Class == "recoverable_workload"
	case c.Endpoint:
		return host && p.Class == p.HostClass
	case c.Directory:
		return p.HostClass == "" && p.Class == "ordinary_user"
	}
	return false
}

func validRecovery(in c.PolicyInput) bool {
	v, parent, clearance := in.Preview.Input, in.Parent, in.CurrentClearance
	if v.Proposal.Definition.Direction != c.Recover {
		return parent == (c.ParentOperation{}) && clearance == (c.RecoveryClearance{}) &&
			in.Owner == (c.Delegation{}) && in.OwnerRevision == 0
	}
	// The canonical preview validates the clearance window and parent identity.
	// Recheck the independently loaded grant and original effect at every phase.
	apply := v.Proposal.Definition
	apply.Direction = c.Apply
	if clearance != v.Clearance || in.Now.Before(clearance.IssuedAt) || !in.Now.Before(clearance.ExpiresAt) ||
		!parent.Applied || parent.Definition != apply || parent.OperationID != clearance.ParentOperationID ||
		parent.TenantID != v.TenantID || parent.CaseID != v.CaseID || parent.Target != in.Current.Target ||
		parent.EffectDigest != clearance.ParentEffectDigest || parent.Identity != in.Current.Identity {
		return false
	}
	// Pending owner role assignments, require three distinct named humans.
	return !strings.EqualFold(clearance.OwnerID, v.RequesterID) && !strings.EqualFold(clearance.OwnerID, in.ApproverID) &&
		delegated(in, in.Owner, clearance.OwnerID, "clear", in.OwnerRevision)
}

func humanDecision(in c.PolicyInput) bool {
	v := in.Preview.Input
	recovery := v.Proposal.Definition.Direction == c.Recover
	if !validRecovery(in) {
		return false
	}
	if !delegated(in, in.Requester, v.RequesterID, "request", in.RequesterRevision) {
		return false
	}
	switch in.Phase {
	case "preview":
		return in.Approver == (c.Delegation{}) && in.ApproverID == "" && in.ApproverRevision == 0
	case "recovery":
		if !recovery {
			return false
		}
	case "approval", "dispatch":
	default:
		return false
	}
	return !strings.EqualFold(in.ApproverID, v.RequesterID) && delegated(in, in.Approver, in.ApproverID, "approve", in.ApproverRevision)
}

func delegated(in c.PolicyInput, d c.Delegation, id, permission string, rev int64) bool {
	a, v := d.Actor, in.Preview.Input
	return populated(id) && a.OperatorID == id && a.WorkerID == "" && a.RunID == "" && a.LeaseGeneration == 0 &&
		d.NamedHuman && d.IndependentGrant && d.Member && d.Permission == permission && rev > 0 && d.Revision == rev &&
		d.CaseID == v.CaseID && d.TenantID == v.TenantID && d.Definition == v.Proposal.Definition && d.Class == in.Inventory.Class &&
		utcStamp(d.ExpiresAt) && !d.ExpiresAt.Before(v.DispatchExpiresAt) &&
		utcStamp(a.ReauthenticatedAt) && !a.ReauthenticatedAt.After(in.Now) && in.Now.Sub(a.ReauthenticatedAt) < c.ReauthenticationInterval
}
