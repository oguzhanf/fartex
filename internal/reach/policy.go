package reach

import (
	"context"
	"reflect"
	"strings"
	"time"
)

// Snapshot comes from locked ledger rows. Now is the database wall clock.
type Snapshot struct {
	Now             time.Time  `json:"now"`
	CaseOpen        bool       `json:"case_open"`
	Authority       Authority  `json:"authority"`
	AuthorityDigest string     `json:"authority_digest"`
	Requester       Membership `json:"requester"`
	Approver        Membership `json:"approver"`
}

// Evaluate treats unavailable policy, cancellation and evaluation failure as denial.
func Evaluate(ctx context.Context, policy Evaluator, scope Scope, current Snapshot, requester, approver string) error {
	return explicitAllow(ctx, evaluatorAvailable(policy), ErrDenied, func() (bool, error) {
		return policy.Allow(ctx, scope, current, requester, approver)
	})
}

// An interface can hold a nil receiver even when the interface itself is non-nil.
func evaluatorAvailable(policy Evaluator) bool {
	v := reflect.ValueOf(policy)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice:
		return !v.IsNil()
	default:
		return v.IsValid()
	}
}

func explicitAllow(ctx context.Context, available bool, denied error, evaluate func() (bool, error)) error {
	if !available || ctx == nil || ctx.Err() != nil {
		return denied
	}
	if allow, err := evaluate(); err != nil || !allow || ctx.Err() != nil {
		return denied
	}
	return nil
}

// GoPolicy evaluates separate collection and containment domains at a deployed revision.
type GoPolicy struct {
	Revision int64
}

func (p GoPolicy) Allow(_ context.Context, s Scope, current Snapshot, requester, approver string) (bool, error) {
	authority := current.Authority
	a := authority.Scope
	t := s.Target
	if p.Revision <= 0 || s.PolicyRevision != p.Revision || s.PolicyRevision != a.PolicyRevision ||
		!current.CaseOpen || !authority.IdentityVerified || authority.Retention <= 0 ||
		!populated(s.TenantID, s.CaseID, authority.Record, authority.Owner, authority.ExpectedCoverage) ||
		s.TenantID != a.TenantID || s.CaseID != a.CaseID || t != a.Target ||
		t.Revision <= 0 || t.ProfileRevision <= 0 || t.CredentialRevision <= 0 ||
		!strings.HasPrefix(t.ProfileID, BrokeredProfilePrefix) ||
		!populated(t.ID, strings.TrimPrefix(t.ProfileID, BrokeredProfilePrefix), t.Operation, t.Purpose,
			t.Destination, t.Peer, t.Source, t.Boundary, t.CredentialBinding) {
		return false, nil
	}
	if !current.Requester.CanRequest || current.Requester.ID != requester || requester == "" || current.Requester.Revision <= 0 {
		return false, nil
	}
	if approver != "" && (approver == requester || current.Approver.ID != approver ||
		!current.Approver.CanApprove || current.Approver.Revision <= 0) {
		return false, nil
	}
	if !validWindow(s) || !validWindow(a) || s.WindowStart.Before(a.WindowStart) ||
		s.WindowEnd.After(a.WindowEnd) || s.ExpiresAt.After(a.ExpiresAt) ||
		current.Now.IsZero() || !current.Now.Before(s.ExpiresAt) || s.WindowStart.Before(current.Now.Add(-authority.Retention)) ||
		!within(s.Limits, a.Limits) {
		return false, nil
	}
	return true, nil
}

func populated(fields ...string) bool {
	for _, field := range fields {
		if field == "" || strings.TrimSpace(field) != field || len(field) > 1024 || strings.ContainsRune(field, 0) {
			return false
		}
	}
	return true
}

func validWindow(s Scope) bool {
	for _, stamp := range []time.Time{s.WindowStart, s.WindowEnd, s.ExpiresAt} {
		_, offset := stamp.Zone()
		if stamp.IsZero() || offset != 0 || stamp.Nanosecond()%1000 != 0 {
			return false
		}
	}
	return s.WindowStart.Before(s.WindowEnd) && !s.WindowEnd.After(s.ExpiresAt)
}

func within(s, a Limits) bool {
	return s.Requests > 0 && s.Requests <= a.Requests &&
		s.Pages > 0 && s.Pages <= a.Pages &&
		s.Objects > 0 && s.Objects <= a.Objects &&
		s.Bytes > 0 && s.Bytes <= a.Bytes &&
		s.Deadline > 0 && s.Deadline <= a.Deadline &&
		s.Concurrent > 0 && s.Concurrent <= a.Concurrent
}
