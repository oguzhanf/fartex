package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/reach"
)

const lifecycleCanary = "fxm2b-synthetic-credential-canary"

type lifecycleAuthority struct {
	execution reach.Execution
	scope     reach.Scope
	deadline  time.Time
	revoked   atomic.Bool
}

func (a *lifecycleAuthority) VerifyBrokerOpen(_ context.Context, e reach.Execution) (reach.Scope, time.Time, error) {
	if e != a.execution || a.revoked.Load() {
		return reach.Scope{}, time.Time{}, reach.ErrDenied
	}
	return a.scope, a.deadline, nil
}

type lifecycleConnection struct {
	closed chan struct{}
	once   sync.Once
}

func (c *lifecycleConnection) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

type lifecycleFixture struct {
	broker    *Broker
	authority *lifecycleAuthority
	conn      *lifecycleConnection
	dials     atomic.Int32
	dir, key  string
}

func newLifecycleFixture(t *testing.T, grantUntil, bindingUntil time.Time, dial Dialer) *lifecycleFixture {
	t.Helper()
	root := t.TempDir()
	f := &lifecycleFixture{dir: filepath.Join(root, "state"), key: filepath.Join(root, "key")}
	if err := os.Mkdir(f.dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.key, bytes.Repeat([]byte{42}, 32), 0600); err != nil {
		t.Fatal(err)
	}
	f.authority = &lifecycleAuthority{
		execution: reach.Execution{CollectionID: "fixture-collection", JobID: "fixture-job", Worker: "fixture-worker", LeaseGeneration: 1},
		scope: reach.Scope{TenantID: "fixture-tenant", CaseID: "fixture-case", ExpiresAt: grantUntil,
			Target: reach.Target{ID: "fixture-target", Revision: 1, ProfileID: "brokered:fixture", ProfileRevision: 1,
				Operation: "fixed-read", Destination: "fixture.example:22", Peer: "fixture-peer", Source: "fixture-source",
				CredentialBinding: "fixture-binding"}},
		deadline: grantUntil.Add(time.Minute),
	}
	f.conn = &lifecycleConnection{closed: make(chan struct{})}
	if dial == nil {
		dial = func(_ context.Context, _ reach.Scope, use func(func(Secret) error) error) (Connection, error) {
			return f.conn, use(func(Secret) error { return nil })
		}
	}
	var err error
	f.broker, err = New(f.dir, f.key, f.authority, map[string]Dialer{"brokered:fixture": func(ctx context.Context, scope reach.Scope, use func(func(Secret) error) error) (Connection, error) {
		f.dials.Add(1)
		return dial(ctx, scope, use)
	}})
	if err != nil {
		t.Fatal(err)
	}
	secret := NewSecret([]byte(lifecycleCanary))
	t.Cleanup(secret.Destroy)
	f.authority.scope.Target.CredentialRevision, err = f.broker.Store("fixture-binding", secret, bindingUntil)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestM2BrokerRejectsUnavailableGrantAndBinding(t *testing.T) {
	for _, tt := range []struct {
		name  string
		alter func(t *testing.T, f *lifecycleFixture) reach.Execution
	}{
		{"expired-grant", func(_ *testing.T, f *lifecycleFixture) reach.Execution {
			f.authority.scope.ExpiresAt = time.Now().Add(-time.Second)
			return f.authority.execution
		}},
		{"expired-intent", func(_ *testing.T, f *lifecycleFixture) reach.Execution {
			f.authority.deadline = time.Now().Add(-time.Second)
			return f.authority.execution
		}},
		{"revoked-grant", func(_ *testing.T, f *lifecycleFixture) reach.Execution {
			f.authority.revoked.Store(true)
			return f.authority.execution
		}},
		{"wrong-credential-revision", func(_ *testing.T, f *lifecycleFixture) reach.Execution {
			f.authority.scope.Target.CredentialRevision++
			return f.authority.execution
		}},
		{"second-worker", func(_ *testing.T, f *lifecycleFixture) reach.Execution {
			e := f.authority.execution
			e.Worker = "second-fixture-worker"
			return e
		}},
		{"wrong-generation", func(_ *testing.T, f *lifecycleFixture) reach.Execution {
			e := f.authority.execution
			e.LeaseGeneration++
			return e
		}},
		{"deleted-binding", func(t *testing.T, f *lifecycleFixture) reach.Execution {
			if err := f.broker.Delete("fixture-binding"); err != nil {
				t.Fatal(err)
			}
			return f.authority.execution
		}},
		{"revoked-binding", func(t *testing.T, f *lifecycleFixture) reach.Execution {
			if err := f.broker.Revoke("fixture-binding"); err != nil {
				t.Fatal(err)
			}
			return f.authority.execution
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			until := time.Now().Add(time.Minute)
			f := newLifecycleFixture(t, until, until, nil)
			conn, err := f.broker.Open(t.Context(), tt.alter(t, f))
			if conn != nil || !errors.Is(err, reach.ErrNoSession) || f.dials.Load() != 0 {
				t.Fatalf("unavailable authority reached dial: connection=%t error=%v dials=%d", conn != nil, err, f.dials.Load())
			}
		})
	}
}

func TestM2BrokerClosesLiveConnections(t *testing.T) {
	for _, name := range []string{"grant-expiry", "binding-expiry", "grant-revoke", "binding-revoke", "binding-delete", "binding-rotate", "context-cancel"} {
		t.Run(name, func(t *testing.T) {
			grantUntil, bindingUntil := time.Now().Add(time.Minute), time.Now().Add(time.Minute)
			if name == "grant-expiry" {
				grantUntil = time.Now().Add(400 * time.Millisecond)
			}
			if name == "binding-expiry" {
				bindingUntil = time.Now().Add(400 * time.Millisecond)
			}
			f := newLifecycleFixture(t, grantUntil, bindingUntil, nil)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			conn, err := f.broker.Open(ctx, f.authority.execution)
			if err != nil || conn == nil {
				t.Fatalf("open: %v", err)
			}
			var changeErr error
			switch name {
			case "grant-revoke":
				f.authority.revoked.Store(true)
			case "binding-revoke":
				changeErr = f.broker.Revoke("fixture-binding")
			case "binding-delete":
				changeErr = f.broker.Delete("fixture-binding")
			case "binding-rotate":
				next := NewSecret([]byte("fxm2b-rotated-synthetic"))
				defer next.Destroy()
				_, changeErr = f.broker.Store("fixture-binding", next, bindingUntil)
			case "context-cancel":
				cancel()
			}
			if changeErr != nil {
				t.Fatal(changeErr)
			}
			select {
			case <-f.conn.closed:
			case <-time.After(4 * time.Second):
				t.Fatal("broker did not close the live connection")
			}
			if err := conn.Close(); err != nil {
				t.Fatal(err)
			}
			if err := conn.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestM2BrokerDeniesDuplicateDialAndRevokesInFlight(t *testing.T) {
	started := make(chan struct{})
	finished := make(chan error, 1)
	until := time.Now().Add(time.Minute)
	f := newLifecycleFixture(t, until, until, func(ctx context.Context, _ reach.Scope, _ func(func(Secret) error) error) (Connection, error) {
		close(started)
		<-ctx.Done()
		return nil, errors.Join(reach.ErrNoSession, ctx.Err())
	})
	go func() {
		_, err := f.broker.Open(t.Context(), f.authority.execution)
		finished <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("dial did not start")
	}
	if _, err := f.broker.Open(t.Context(), f.authority.execution); err == nil || errors.Is(err, reach.ErrNoSession) || f.dials.Load() != 1 {
		t.Fatal("duplicate execution reached dial")
	}
	if err := f.broker.Revoke("fixture-binding"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if !errors.Is(err, reach.ErrNoSession) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("revocation did not interrupt the dial")
	}
}

func TestM2BrokerOpenReportsSealedKey(t *testing.T) {
	for _, name := range []string{"missing", "wrong"} {
		t.Run(name, func(t *testing.T) {
			until := time.Now().Add(time.Minute)
			f := newLifecycleFixture(t, until, until, nil)
			var err error
			if name == "missing" {
				err = os.Remove(f.key)
			} else {
				err = os.WriteFile(f.key, bytes.Repeat([]byte{43}, 32), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			conn, err := f.broker.Open(t.Context(), f.authority.execution)
			if conn != nil || !errors.Is(err, ErrSealed) || !errors.Is(err, reach.ErrNoSession) || f.dials.Load() != 0 {
				t.Fatalf("sealed state reached dial or hid the broker status: %v", err)
			}
		})
	}
}

func TestM2BrokerCredentialUseRechecksLiveGrant(t *testing.T) {
	until := time.Now().Add(time.Minute)
	var authenticate func(func(Secret) error) error
	capability := &lifecycleConnection{closed: make(chan struct{})}
	f := newLifecycleFixture(t, until, until, func(_ context.Context, _ reach.Scope, use func(func(Secret) error) error) (Connection, error) {
		authenticate = use
		return capability, use(func(Secret) error { return nil })
	})
	if _, err := f.broker.Open(t.Context(), f.authority.execution); err != nil {
		t.Fatal(err)
	}
	f.authority.revoked.Store(true)
	if err := authenticate(func(Secret) error {
		t.Fatal("revoked collection retrieved a credential for another request")
		return nil
	}); !errors.Is(err, reach.ErrDenied) {
		t.Fatalf("use after revocation: %v", err)
	}
	select {
	case <-capability.closed:
	case <-time.After(time.Second):
		t.Fatal("failed authority recheck did not close the capability")
	}
}

type sessionCountStore struct {
	credentialStore
	uses atomic.Int32
}

func (s *sessionCountStore) use(binding string, revision int64, use func(Secret) error) error {
	s.uses.Add(1)
	return s.credentialStore.use(binding, revision, use)
}

func TestM2BrokerSessionCheckDetectsExternalRevocation(t *testing.T) {
	until := time.Now().Add(time.Minute)
	var sessionCtx context.Context
	capability := &lifecycleConnection{closed: make(chan struct{})}
	f := newLifecycleFixture(t, until, until, func(ctx context.Context, _ reach.Scope, use func(func(Secret) error) error) (Connection, error) {
		sessionCtx = ctx
		return capability, use(func(Secret) error { return nil })
	})
	counted := &sessionCountStore{credentialStore: f.broker.store}
	f.broker.store = counted
	if _, err := f.broker.Open(t.Context(), f.authority.execution); err != nil {
		t.Fatal(err)
	}
	if err := CheckSession(sessionCtx); err != nil {
		t.Fatalf("live session check: %v", err)
	}
	if err := CheckSession(t.Context()); !errors.Is(err, reach.ErrDenied) {
		t.Fatalf("unbound session check: %v", err)
	}
	other, err := New(f.dir, f.key, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Revoke("fixture-binding"); err != nil {
		t.Fatal(err)
	}
	if err := CheckSession(sessionCtx); !errors.Is(err, reach.ErrDenied) || sessionCtx.Err() == nil {
		t.Fatalf("external revocation did not deny and cancel the session: %v", err)
	}
	if got := counted.uses.Load(); got != 1 {
		t.Fatalf("live-state check accessed credential material, total uses = %d", got)
	}
	select {
	case <-capability.closed:
	case <-time.After(time.Second):
		t.Fatal("external revocation did not close the connection")
	}
}

func TestM2BrokerRestoredWithoutBindings(t *testing.T) {
	until := time.Now().Add(time.Minute)
	f := newLifecycleFixture(t, until, until, nil)
	dials := map[string]Dialer{"brokered:fixture": func(context.Context, reach.Scope, func(func(Secret) error) error) (Connection, error) {
		t.Fatal("restored broker used an earlier grant")
		return nil, reach.ErrDenied
	}}
	previous, err := NewForIncarnation(f.dir, f.key, "fixture-before-restore", f.authority, dials)
	if err != nil {
		t.Fatal(err)
	}
	secret := NewSecret([]byte(lifecycleCanary))
	defer secret.Destroy()
	f.authority.scope.Target.CredentialRevision, err = previous.Store("fixture-binding", secret, until)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewForIncarnation(f.dir, f.key, "fixture-after-restore", f.authority, dials)
	if err != nil {
		t.Fatal(err)
	}
	for _, reenter := range []bool{false, true} {
		if reenter {
			revision, err := b.Store("fixture-binding", secret, until)
			if err != nil || revision == f.authority.scope.Target.CredentialRevision {
				t.Fatalf("re-entry reused credential authority: %v", err)
			}
		}
		if conn, err := b.Open(t.Context(), f.authority.execution); conn != nil || !errors.Is(err, reach.ErrNoSession) {
			t.Fatalf("restored grant opened a connection: %v", err)
		}
	}
}

func TestM2BrokerKeepsCanariesPrivate(t *testing.T) {
	var out bytes.Buffer
	logger := log.New(&out, "", 0)
	events := json.NewEncoder(&out)
	until := time.Now().Add(time.Minute)
	for _, failed := range []bool{false, true} {
		f := newLifecycleFixture(t, until, until, func(_ context.Context, _ reach.Scope, use func(func(Secret) error) error) (Connection, error) {
			err := use(func(secret Secret) error {
				logger.Printf("dial uses %v %+v %#v", secret, secret, secret)
				if err := events.Encode(secret); err != nil {
					return err
				}
				if failed {
					return fmt.Errorf("synthetic provider error: %s: %w", lifecycleCanary, reach.ErrNoSession)
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			return &lifecycleConnection{closed: make(chan struct{})}, nil
		})
		conn, err := f.broker.Open(t.Context(), f.authority.execution)
		logger.Printf("open: %v", err)
		if failed {
			if conn != nil || !errors.Is(err, reach.ErrNoSession) {
				t.Fatal("expected a safe failed dial")
			}
			continue
		}
		if err != nil || conn == nil {
			t.Fatalf("open: %v", err)
		}
		if err := events.Encode(map[string]string{"type": "fixture.read", "status": "ok"}); err != nil {
			t.Fatal(err)
		}
		logger.Printf("close: %v", conn.Close())
	}
	if strings.Contains(out.String(), lifecycleCanary) {
		t.Fatal("synthetic canary escaped in observable output")
	}
}
