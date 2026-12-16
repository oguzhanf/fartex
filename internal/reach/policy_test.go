package reach

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type fixtureEvaluator func() (bool, error)

func (f fixtureEvaluator) Allow(context.Context, Scope, Snapshot, string, string) (bool, error) {
	return f()
}

func TestM6EvaluateRequiresExplicitAllow(t *testing.T) {
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	during, stop := context.WithCancel(t.Context())
	defer stop()
	unexpected := fixtureEvaluator(func() (bool, error) {
		t.Error("called evaluator with unavailable context")
		return true, nil
	})
	for _, tc := range []struct {
		name   string
		ctx    context.Context
		policy Evaluator
	}{
		{"nil context", nil, unexpected},
		{"cancelled context", cancelled, unexpected},
		{"cancelled during evaluation", during, fixtureEvaluator(func() (bool, error) { stop(); return true, nil })},
		{"allow with error", t.Context(), fixtureEvaluator(func() (bool, error) { return true, errors.New("fixture failure") })},
		{"denied", t.Context(), fixtureEvaluator(func() (bool, error) { return false, nil })},
		{"typed nil pointer", t.Context(), (*GoPolicy)(nil)},
		{"typed nil function", t.Context(), fixtureEvaluator(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := Evaluate(tc.ctx, tc.policy, Scope{}, Snapshot{}, "example-requester", ""); !errors.Is(err, ErrDenied) {
				t.Fatalf("expected denial, got %v", err)
			}
		})
	}
}

func TestM2PolicyRejectsUnboundScope(t *testing.T) {
	at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	scope := Scope{
		TenantID: "tenant", CaseID: "case", PolicyRevision: 1,
		Target: Target{ID: "target", Revision: 1, ProfileID: "brokered:logs", ProfileRevision: 1,
			Operation: "read-logs", Purpose: "investigate", Destination: "fixture.example", Peer: "fixture-peer",
			Source: "logs", Boundary: "fixture-stream", CredentialBinding: "binding", CredentialRevision: 1},
		WindowStart: at.Add(-time.Hour), WindowEnd: at, ExpiresAt: at.Add(time.Minute),
		Limits: Limits{Requests: 3, Pages: 3, Objects: 3, Bytes: 4096, Deadline: time.Second, Concurrent: 1},
	}
	current := Snapshot{
		Now: at, CaseOpen: true, Authority: Authority{Scope: scope, Owner: "source-owner", Record: "authority-1",
			IdentityVerified: true, Retention: 24 * time.Hour, ExpectedCoverage: "fixture events"},
		Requester: Membership{ID: "requester", Revision: 1, CanRequest: true},
		Approver:  Membership{ID: "approver", Revision: 2, CanApprove: true},
	}
	policy := GoPolicy{Revision: 1}
	if err := Evaluate(t.Context(), policy, scope, current, "requester", "approver"); err != nil {
		t.Fatalf("complete current authority: %v", err)
	}

	for name, change := range map[string]func(*Scope, *Snapshot){
		"invented target":       func(s *Scope, _ *Snapshot) { s.Target.ID = "invented" },
		"wrong tenant":          func(s *Scope, _ *Snapshot) { s.TenantID = "other" },
		"wrong case":            func(s *Scope, _ *Snapshot) { s.CaseID = "other" },
		"wrong policy":          func(s *Scope, _ *Snapshot) { s.PolicyRevision++ },
		"wrong deployed policy": func(s *Scope, a *Snapshot) { s.PolicyRevision++; a.Authority.Scope.PolicyRevision++ },
		"target revision":       func(s *Scope, _ *Snapshot) { s.Target.Revision++ },
		"destination":           func(s *Scope, _ *Snapshot) { s.Target.Destination = "other.example" },
		"peer":                  func(_ *Scope, a *Snapshot) { a.Authority.Scope.Target.Peer = "changed" },
		"source":                func(s *Scope, _ *Snapshot) { s.Target.Source = "other" },
		"boundary":              func(s *Scope, _ *Snapshot) { s.Target.Boundary = "other" },
		"operation":             func(s *Scope, _ *Snapshot) { s.Target.Operation = "other" },
		"purpose":               func(s *Scope, _ *Snapshot) { s.Target.Purpose = "other" },
		"profile ID":            func(s *Scope, _ *Snapshot) { s.Target.ProfileID = "brokered:other" },
		"profile revision":      func(_ *Scope, a *Snapshot) { a.Authority.Scope.Target.ProfileRevision++ },
		"credential binding":    func(s *Scope, _ *Snapshot) { s.Target.CredentialBinding = "other" },
		"credential revision":   func(_ *Scope, a *Snapshot) { a.Authority.Scope.Target.CredentialRevision++ },
		"requests":              func(s *Scope, _ *Snapshot) { s.Limits.Requests++ },
		"pages":                 func(s *Scope, _ *Snapshot) { s.Limits.Pages++ },
		"objects":               func(s *Scope, _ *Snapshot) { s.Limits.Objects++ },
		"bytes":                 func(s *Scope, _ *Snapshot) { s.Limits.Bytes++ },
		"deadline":              func(s *Scope, _ *Snapshot) { s.Limits.Deadline++ },
		"concurrency":           func(s *Scope, _ *Snapshot) { s.Limits.Concurrent++ },
		"missing limits":        func(s *Scope, _ *Snapshot) { s.Limits.Pages = 0 },
		"earlier window":        func(s *Scope, _ *Snapshot) { s.WindowStart = s.WindowStart.Add(-time.Second) },
		"later window":          func(s *Scope, _ *Snapshot) { s.WindowEnd = s.WindowEnd.Add(time.Second) },
		"non UTC window":        func(s *Scope, _ *Snapshot) { s.WindowStart = s.WindowStart.In(time.FixedZone("fixture", 3600)) },
		"excess expiry":         func(s *Scope, _ *Snapshot) { s.ExpiresAt = s.ExpiresAt.Add(time.Second) },
		"expired authority":     func(s *Scope, a *Snapshot) { a.Now = s.ExpiresAt },
		"revoked requester":     func(_ *Scope, a *Snapshot) { a.Requester = Membership{} },
		"revoked approver":      func(_ *Scope, a *Snapshot) { a.Approver = Membership{} },
		"unavailable authority": func(_ *Scope, a *Snapshot) { a.Authority = Authority{} },
		"unverified source":     func(s *Scope, a *Snapshot) { s.Target.Peer = ""; a.Authority.Scope.Target.Peer = "" },
		"unverified identity":   func(_ *Scope, a *Snapshot) { a.Authority.IdentityVerified = false },
		"beyond retention":      func(_ *Scope, a *Snapshot) { a.Authority.Retention = time.Minute },
		"closed case":           func(_ *Scope, a *Snapshot) { a.CaseOpen = false },
	} {
		t.Run(name, func(t *testing.T) {
			s, a := scope, current
			change(&s, &a)
			if err := Evaluate(t.Context(), policy, s, a, "requester", "approver"); !errors.Is(err, ErrDenied) {
				t.Fatalf("unbound scope allowed: %v", err)
			}
		})
	}
	if err := Evaluate(t.Context(), nil, scope, current, "requester", "approver"); !errors.Is(err, ErrDenied) {
		t.Fatalf("missing policy allowed: %v", err)
	}

	key := []byte(strings.Repeat("k", 32))
	binding := Binding{RequestID: "request", Revision: 1, Scope: scope, Requester: current.Requester,
		Approver: current.Approver, AuthorityRecord: current.Authority.Record, CollectionID: "collection", JobID: "job"}
	tag, err := binding.Sign(key)
	if err != nil || binding.Verify(key, tag) != nil {
		t.Fatalf("valid binding: %v", err)
	}
	for name, change := range map[string]func(*Binding){
		"request":    func(b *Binding) { b.RequestID = "other" },
		"preview":    func(b *Binding) { b.Revision++ },
		"tenant":     func(b *Binding) { b.Scope.TenantID = "other" },
		"case":       func(b *Binding) { b.Scope.CaseID = "other" },
		"peer":       func(b *Binding) { b.Scope.Target.Peer = "other" },
		"authority":  func(b *Binding) { b.AuthorityRecord = "other" },
		"approver":   func(b *Binding) { b.Approver.ID = "other" },
		"delegation": func(b *Binding) { b.Approver.Revision++ },
		"collection": func(b *Binding) { b.CollectionID = "other" },
		"job":        func(b *Binding) { b.JobID = "other" },
	} {
		t.Run("binding/"+name, func(t *testing.T) {
			altered := binding
			change(&altered)
			if err := altered.Verify(key, tag); !errors.Is(err, ErrDenied) {
				t.Fatalf("altered binding allowed: %v", err)
			}
		})
	}
	if !errors.Is(binding.Verify(nil, tag), ErrDenied) || !errors.Is(binding.Verify(key, nil), ErrDenied) {
		t.Fatal("missing key or authentication tag allowed")
	}
}
