// Package containment defines immutable-by-value catalogue entries and read-only
// previews. Neither lookup nor a valid preview confers execution authority.
package containment

import (
	"crypto/ed25519"
	"time"
)

type Kind string
type Direction string
type Platform string
type TargetKind string
type ReasonCode string
type DecisionKind string

const (
	IsolateHost    Kind         = "isolate_host"
	DisableAccount Kind         = "disable_account"
	RevokeSessions Kind         = "revoke_sessions"
	StopProcess    Kind         = "stop_process"
	Apply          Direction    = "apply"
	Recover        Direction    = "recover"
	Windows        Platform     = "windows"
	ADDS           Platform     = "ad_ds"
	Entra          Platform     = "entra"
	Endpoint       TargetKind   = "endpoint"
	Directory      TargetKind   = "directory"
	Process        TargetKind   = "process"
	HarmfulPath    ReasonCode   = "harmful_path"
	OwnerClearance ReasonCode   = "owner_clearance"
	Adopt          DecisionKind = "adopt"
	Approve        DecisionKind = "approve"
	Refuse         DecisionKind = "refuse"
	Cancel         DecisionKind = "cancel"
)

type DefinitionRef struct {
	Kind      Kind      `json:"kind"`
	Direction Direction `json:"direction"`
	Platform  Platform  `json:"platform"`
	Version   uint16    `json:"version"`
}

type Definition struct {
	Ref                                                   DefinitionRef
	TargetKind                                            TargetKind
	AdapterID, QualificationProfile, Effect, RecoveryKind string
	Before, After, Disruption, Dependencies, BlastRadius  string
	RecoveryConditions                                    string
	Survivals, Verification                               []string
	MaxAdmission, MaxCompletion                           time.Duration
}

type TargetRef struct {
	ID       string     `json:"id"`
	Revision int64      `json:"revision"`
	Kind     TargetKind `json:"kind"`
}

type EndpointIdentity struct {
	AssetID, ClientID, OSBuild, BootID  string
	EnrolmentGeneration, BootGeneration int64
}
type DirectoryIdentity struct {
	DomainGUID, SID, IssuerID, ObjectID, ScopeID string
}
type ProcessIdentity struct {
	PID                        uint32
	StartID, RecoveryProfileID string
	WorkloadDigest             [32]byte
}

// Process identities include their enrolled endpoint. Other variants must be zero.
type Identity struct {
	Kind         TargetKind
	PeerID       string
	ConfigDigest [32]byte
	Endpoint     EndpointIdentity
	Directory    DirectoryIdentity
	Process      ProcessIdentity
}

type ObservedState struct {
	Target           TargetRef
	Identity         Identity
	Control, PathID  string
	StateDigest      [32]byte
	ObservedAt       time.Time
	ProtectRevision  int64
	ProtectionDigest [32]byte
	EvidenceIDs      []string
	// These refs come from the registered profile and independent observation.
	DependencyIDs, ExceptionIDs, ReplicaIDs, RelyingServiceIDs []string
}

// ProposalInput is the only client-supplied part of PreviewInput.
type ProposalInput struct {
	Definition        DefinitionRef `json:"definition"`
	Target            TargetRef     `json:"target"`
	Reason            ReasonCode    `json:"reason"`
	EvidenceIDs       []string      `json:"evidence_ids"`
	ParentOperationID string        `json:"parent_operation_id,omitempty"`
}

// RecoveryClearance is independent owner evidence for one applied effect.
// An apply preview requires the zero value.
type RecoveryClearance struct {
	OwnerID, ParentOperationID string
	ParentIdentity             Identity
	ParentEffectDigest         [32]byte
	IssuedAt, ExpiresAt        time.Time
}

type PreviewInput struct {
	Proposal                                                                  ProposalInput
	Clearance                                                                 RecoveryClearance
	TenantID, CaseID, RequestID, RequesterID, ProposalID                      string
	Revision, ProposalRevision                                                int64
	Observed                                                                  ObservedState
	PolicyDigest, CatalogueDigest, QualificationDigest                        [32]byte
	AuthorityRevision, CredentialRevision                                     int64
	CreatedAt, ApprovalExpiresAt, DispatchExpiresAt                           time.Time
	CaseExpiresAt, AuthorityExpiresAt, IdentityExpiresAt, CredentialExpiresAt time.Time
}
type Preview struct {
	Input      PreviewInput
	Definition Definition
}

type Actor struct {
	OperatorID, RunID, WorkerID string
	LeaseGeneration             int
	ReauthenticatedAt           time.Time
}
type DecisionInput struct {
	RequestID string
	Revision  int64
	Digest    [32]byte
	Kind      DecisionKind
}

type StopPhase string

const (
	Stop               StopPhase = "stop"
	ProposeRearm       StopPhase = "propose_rearm"
	Rearm              StopPhase = "rearm"
	ProposeAuditRepair StopPhase = "propose_audit_repair"
	AuditRepair        StopPhase = "audit_repair"
)

// Only the second operator supplies a ProposalID. Both operators must
// act on the same stopped generation.
type StopDecision struct {
	ExpectedGeneration int64
	Phase              StopPhase
	ProposalID         string
}

// Active means the deployment-wide stop is engaged. Phase records the
// accepted transition. Both proposal phases return a proposal to review.
type StopState struct {
	Active     bool
	Generation int64
	Phase      StopPhase
	ProposalID string
}

type Grant struct {
	Preview                                                 Preview
	Approver                                                Actor
	RequesterDelegationRevision, ApproverDelegationRevision int64
	OwnerDelegationRevision                                 int64
	OperationID, JobID, Incarnation                         string
	StopGeneration                                          int64
	ExpiresAt                                               time.Time
	SignedBinding                                           []byte
}
type Execution struct {
	OperationID, JobID, WorkerID string
	LeaseGeneration              int
	Incarnation                  string
	StopGeneration               int64
}
type Intent struct {
	Execution                  Execution
	Grant                      Grant
	OperationID                string
	AdmissionEpoch             int64
	TargetDigest, EffectDigest [32]byte
	SourceDeadline             time.Time
	// Server challenge for a single endpoint invitation. Final admissions
	// and directory operations must carry the zero value.
	EndpointNonce [32]byte `json:",omitzero"`
	// Reconstructed by the ledger from final admission and observer trust.
	// Never accept these facts from an invitation or observation payload.
	AdmittedAt                               time.Time         `json:"-"`
	WriterID, ObserverID, ObserverGeneration string            `json:"-"`
	ObserverKey                              ed25519.PublicKey `json:"-"`
}
type ReceiptStatus string
type DispatchReceipt struct {
	ProviderRef, OperationID   string
	SourceTime                 time.Time
	Status                     ReceiptStatus
	EvidenceRef                string
	PeerID                     string
	AdmissionEpoch             int64
	TargetDigest, EffectDigest [32]byte
	Binding                    DispatchBinding
}
type CheckResult string
type ControlCheck struct {
	ControlID string
	Result    CheckResult
}
type EffectCheck struct {
	EffectID string
	Result   CheckResult
}
type Observation struct {
	TenantID, CaseID, PathID, ObserverGeneration string
	TargetDigest, EffectDigest                   [32]byte
	AdmissionEpoch                               int64
	ClockUncertainty                             time.Duration
	EvidenceDigests                              [][32]byte
	Signature                                    []byte
	OperationID                                  string
	Identity                                     Identity
	ObserverID                                   string
	SourceTime, ObservedAt                       time.Time
	ArtifactRevision, ProfileRevision            int64
	Controls                                     []ControlCheck
	Effects                                      []EffectCheck
	EvidenceIDs                                  []string
	// Signed independent read in the same format as ObservedState.StateDigest.
	// Earlier reports without this field cannot authorize recovery.
	PostStateDigest [32]byte `json:",omitzero"`
}

// ServiceResult names only reviewed relying services. AccessToken remains
// unknown for profiles that do not independently test issued tokens.
type ServiceResult struct {
	ServiceID           string
	Access, AccessToken CheckResult
}
type Verdict struct {
	// Only the ledger can identify reconciliation of a restored admission.
	Reconciliation                                          bool `json:"Reconciliation,omitempty"`
	State                                                   WorkflowState
	Contained                                               bool
	Issuer, RelyingServices                                 CheckResult
	Services                                                []ServiceResult
	Gaps                                                    []string
	PathID                                                  string
	SourceTime, ObservedAt, FreshUntil                      time.Time
	Effect, Coverage, Freshness, Provenance, ResidualAccess CheckResult
	VerifiedRecovery                                        bool
	EvidenceIDs                                             []string
}
type WorkflowState string
type View struct {
	Preview    Preview
	State      WorkflowState
	Verdict    Verdict
	Decisions  []DecisionKind
	CanRecover bool
}
