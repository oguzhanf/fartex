// Package reach defines authority for fixed, defensive collection operations.
package reach

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"
)

// ErrDenied is the safe error returned when current collection authority cannot be proved.
var ErrDenied = errors.New("collection authority denied")

// BrokeredProfilePrefix reserves a namespace separate from the enrolled catalogue.
const BrokeredProfilePrefix = "brokered:"

type Target struct {
	ID                 string `json:"id"`
	Revision           int64  `json:"revision"`
	ProfileID          string `json:"profile_id"`
	ProfileRevision    int64  `json:"profile_revision"`
	Operation          string `json:"operation"`
	Purpose            string `json:"purpose"`
	Destination        string `json:"destination"`
	Peer               string `json:"peer"`
	Source             string `json:"source"`
	Boundary           string `json:"boundary"`
	CredentialBinding  string `json:"credential_binding"`
	CredentialRevision int64  `json:"credential_revision"`
}

type Limits struct {
	Requests   int64         `json:"requests"`
	Pages      int64         `json:"pages"`
	Objects    int64         `json:"objects"`
	Bytes      int64         `json:"bytes"`
	Deadline   time.Duration `json:"deadline_ns"`
	Concurrent int64         `json:"concurrent"`
}

type Scope struct {
	TenantID       string    `json:"tenant_id"`
	CaseID         string    `json:"case_id"`
	Target         Target    `json:"target"`
	PolicyRevision int64     `json:"policy_revision"`
	WindowStart    time.Time `json:"window_start"`
	WindowEnd      time.Time `json:"window_end"`
	ExpiresAt      time.Time `json:"expires_at"`
	Limits         Limits    `json:"limits"`
}

// Actor comes from the authenticated session or the authenticated investigator
// worker. ID is the initiating operator's stable ID in either case.
type Actor struct {
	ID              string
	RunID           string
	Worker          string
	LeaseGeneration int
}

type Authority struct {
	Scope            Scope         `json:"scope"`
	Owner            string        `json:"owner"`
	Record           string        `json:"record"`
	IdentityVerified bool          `json:"identity_verified"`
	Retention        time.Duration `json:"retention_ns"`
	ExpectedCoverage string        `json:"expected_coverage"`
}

type Membership struct {
	ID         string `json:"id"`
	Revision   int64  `json:"revision"`
	CanRequest bool   `json:"can_request"`
	CanApprove bool   `json:"can_approve"`
}

type Request struct {
	ID                string
	Revision          int64
	Scope             Scope
	Requester         Actor
	RequesterRevision int64
	AuthorityRecord   string
	AuthorityDigest   string
	SourceOwner       string
	Reason            string
}

type Grant struct {
	RequestID    string
	CollectionID string
	JobID        string
	ExpiresAt    time.Time
	Binding      []byte
}

type Execution struct {
	CollectionID    string
	JobID           string
	Worker          string
	LeaseGeneration int
}

// Binding authenticates the approved preview and the immutable job identities.
// A verifier reconstructs it from the stored preview and current delegation.
type Binding struct {
	RequestID       string
	Revision        int64
	Scope           Scope
	Requester       Membership
	RequesterRunID  string
	Approver        Membership
	AuthorityRecord string
	AuthorityDigest string
	SourceOwner     string
	CollectionID    string
	JobID           string
}

// Sign uses a versioned encoding of fixed-order Go structs. The scope digest
// commits to the full scope, including revisions, identities and limits. The
// format uses UTC microseconds and integer nanoseconds for duration.
func (b Binding) Sign(key []byte) ([]byte, error) {
	if len(key) < sha256.Size || b.RequestID == "" || b.Revision <= 0 ||
		b.CollectionID == "" || b.JobID == "" || b.AuthorityRecord == "" ||
		b.Requester.ID == "" || b.Requester.Revision <= 0 || b.Approver.ID == "" || b.Approver.Revision <= 0 {
		return nil, ErrDenied
	}
	scope := b.Scope
	scope.WindowStart = scope.WindowStart.UTC()
	scope.WindowEnd = scope.WindowEnd.UTC()
	scope.ExpiresAt = scope.ExpiresAt.UTC()
	for _, stamp := range []time.Time{scope.WindowStart, scope.WindowEnd, scope.ExpiresAt} {
		if stamp.IsZero() || stamp.Nanosecond()%1000 != 0 {
			return nil, ErrDenied
		}
	}
	data, err := json.Marshal(scope)
	if err != nil {
		return nil, ErrDenied
	}
	envelope := struct {
		Version          string
		RequestID        string
		Revision         int64
		TenantID, CaseID string
		ScopeDigest      [sha256.Size]byte
		Requester        Membership
		RequesterRunID   string
		Approver         Membership
		AuthorityRecord  string
		AuthorityDigest  string
		SourceOwner      string
		CollectionID     string
		JobID            string
	}{
		Version: "fartex/reach-approval/v1", RequestID: b.RequestID, Revision: b.Revision,
		TenantID: scope.TenantID, CaseID: scope.CaseID, ScopeDigest: sha256.Sum256(data),
		Requester: b.Requester, RequesterRunID: b.RequesterRunID, Approver: b.Approver,
		AuthorityRecord: b.AuthorityRecord, AuthorityDigest: b.AuthorityDigest, SourceOwner: b.SourceOwner,
		CollectionID: b.CollectionID, JobID: b.JobID,
	}
	data, err = json.Marshal(envelope)
	if err != nil {
		return nil, ErrDenied
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil), nil
}

func (b Binding) Verify(key, tag []byte) error {
	expected, err := b.Sign(key)
	if err != nil || !hmac.Equal(expected, tag) {
		return ErrDenied
	}
	return nil
}

// Evaluator can be replaced without changing the ledger. The owner decision
// between a typed Go policy and OPA is open. Only an explicit allow succeeds.
type Evaluator interface {
	Allow(context.Context, Scope, Snapshot, string, string) (bool, error)
}
