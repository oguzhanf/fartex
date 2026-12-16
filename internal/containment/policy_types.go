package containment

import "time"

type PolicyPhase string

type PolicyRow struct {
	DefinitionRef
	Class                  string
	Scope                  TargetKind
	Tier, Targets, Seconds int
}

type PolicyRules struct {
	Schema   int
	Revision int64
	Digest   [32]byte `json:"-"`
	Rows     [10]PolicyRow
}

// PolicyScope is an independent, locked registry and read authority projection.
// Verified requires current source preconditions and an unambiguous registry match.
type PolicyScope struct {
	TenantID, CaseID                                                          string
	Definition                                                                DefinitionRef
	Target                                                                    TargetRef
	AuthorityRevision, CredentialRevision, StopGeneration                     int64
	Armed, Connected, ReadAuthorized, CaseOpen, Verified, Revoked             bool
	CaseExpiresAt, AuthorityExpiresAt, IdentityExpiresAt, CredentialExpiresAt time.Time
}

type Delegation struct {
	Actor                                Actor
	TenantID, CaseID, Class, Permission  string
	Definition                           DefinitionRef
	Revision                             int64
	Member, NamedHuman, IndependentGrant bool
	ExpiresAt                            time.Time
}

// Only an explicit Clear satisfies a protection check. Zero means unknown.
type ProtectionCheck uint8

const (
	Clear ProtectionCheck = iota + 1
	Protected
)

// Protection must come from complete independent inventory. Class is exclusive,
// including host protections for workloads. Unknown or conflicting classes deny.
type Protection struct {
	TenantID, CaseID                                                     string
	HostClass                                                            string
	Identity                                                             Identity
	Target                                                               TargetRef
	Class                                                                string
	Revision                                                             int64
	Independent, OwnerEnrolled, GroupsComplete, DependenciesClear        bool
	TransitivePrivilege, PrimaryGroupPrivilege                           ProtectionCheck
	DomainController, FartexHost, ControlPlane, EndpointAgent, Responder ProtectionCheck
	EmergencyAccess, Privileged, ServiceIdentity                         ProtectionCheck
	ObservedAt, ValidUntil                                               time.Time
}

// Digest commits the complete evaluation, including its observation window.
// Policy checks each result independently before allowing any decision.
func (p Protection) Digest() ([32]byte, error) {
	if !validStamp(p.ObservedAt) || !validStamp(p.ValidUntil) || !p.ValidUntil.After(p.ObservedAt) {
		return [32]byte{}, errPreview
	}
	return hashV1("protection", p)
}

// ParentOperation is independently loaded from the original operation record.
type ParentOperation struct {
	TenantID, CaseID, OperationID string
	Definition                    DefinitionRef
	Target                        TargetRef
	Identity                      Identity
	EffectDigest                  [32]byte
	Applied                       bool
}

type QualificationReceipt struct {
	Definition DefinitionRef
	Profile    string
	Digest     [32]byte
}

// PolicyInput is internal to the decision authority, never a client DTO.
// Expected fields are from the locked decision, current facts must be reloaded
// for each phase, including final admission at the enrolled source.
// Now must be freshly read from the database in UTC at each phase.
type PolicyInput struct {
	Phase                                               PolicyPhase
	Now                                                 time.Time
	Preview                                             Preview
	ExpectedDigest                                      [32]byte
	Scope                                               PolicyScope
	Current                                             ObservedState
	Inventory                                           Protection
	Requester, Approver                                 Delegation
	ApproverID                                          string
	RequesterRevision, ApproverRevision, StopGeneration int64
	Receipt                                             QualificationReceipt
	Parent                                              ParentOperation
	Owner                                               Delegation
	OwnerRevision                                       int64
	CurrentClearance                                    RecoveryClearance
}

// ValidCurrentRefs uses the preview's vocabulary for fresh evidence and the
// additional operator. The decision phase determines if an approver is required.
func (in PolicyInput) ValidCurrentRefs() bool {
	_, ok := sortedRefs(in.Current.EvidenceIDs)
	return ok && (in.ApproverID == "" || ids(in.ApproverID))
}
