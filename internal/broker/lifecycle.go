package broker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/oguzhanf/fartex/internal/reach"
)

// Authority verifies the approved scope and the execution's existing session
// intent against the live ledger. The returned deadline bounds that intent.
type Authority interface {
	VerifyBrokerOpen(context.Context, reach.Execution) (reach.Scope, time.Time, error)
}

// Dialer constructs a restricted, idempotently closable protocol capability.
// It owns peer verification and never hands credential access to a worker.
// The callback is reserved for authentication and must not retain the Secret.
type Dialer func(ctx context.Context, scope reach.Scope, use func(func(Secret) error) error) (Connection, error)

var (
	errCredentialOperation = errors.New("credential operation unavailable")
	errBrokerDial          = errors.New("source authentication unavailable")
	errBrokerClosure       = errors.New("source session closure could not be confirmed")
)

const (
	authorityPoll    = 250 * time.Millisecond
	authorityTimeout = time.Second
	closeTimeout     = 3 * time.Second
)

// Broker contains the write-only credential entry points and owns the source
// capabilities until their execution or binding ceases to be live.
type Broker struct {
	store     credentialStore
	authority Authority
	dialers   map[string]Dialer
	mu        sync.Mutex
	sessions  map[string]*liveSession
}

type liveSession struct {
	execution      reach.Execution
	scope          reach.Scope
	intentDeadline time.Time
	ctx            context.Context
	cancel         context.CancelFunc
	dialDone       chan struct{}
	closed         chan struct{}
	connection     Connection // published by closing dialDone
	uncertain      bool       // published by closing dialDone
	closeErr       error      // published by closing closed
}

type liveSessionKey struct{}

type liveSessionCheck struct {
	broker  *Broker
	session *liveSession
}

var _ Opener = (*Broker)(nil)

// CheckSession rechecks current authority immediately before a capability
// dispatch. Pass the broker's lifecycle context supplied to the Dialer. This
// checks lease metadata without accessing the credential material.
func CheckSession(ctx context.Context) error {
	if ctx == nil {
		return reach.ErrDenied
	}
	check, ok := ctx.Value(liveSessionKey{}).(liveSessionCheck)
	if !ok {
		return reach.ErrDenied
	}
	if ctx.Err() != nil || !check.broker.current(check.session) {
		check.session.cancel()
		return reach.ErrDenied
	}
	return nil
}

// New opens the embedded backend. The state directory is credential-only and
// must be excluded from a normal evidence and ledger backup.
func New(stateDir, keyFile string, authority Authority, dialers map[string]Dialer) (*Broker, error) {
	return newBroker(stateDir, keyFile, "", "", authority, dialers)
}

// NewForIncarnation isolates credential state by the live ledger incarnation.
// A logical database restore selects fresh binding state even if the old
// credential volume remains attached. The authority must verify the same
// incarnation on each call.
func NewForIncarnation(stateDir, keyFile, incarnation string, authority Authority, dialers map[string]Dialer) (*Broker, error) {
	if incarnation == "" || len(incarnation) > 128 || stateDir == "" || keyFile == "" {
		return nil, ErrSealed
	}
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, ErrSealed
	}
	root, err := physicalPath(stateDir)
	if err != nil {
		return nil, ErrSealed
	}
	name := sha256.Sum256([]byte(incarnation))
	return newBroker(filepath.Join(root, hex.EncodeToString(name[:])), keyFile, incarnation, root, authority, dialers)
}

func newBroker(stateDir, keyFile, incarnation, credentialRoot string, authority Authority, dialers map[string]Dialer) (*Broker, error) {
	store, err := openFileStore(stateDir, keyFile, incarnation, credentialRoot)
	if err != nil {
		return nil, err
	}
	return &Broker{store: store, authority: authority, dialers: maps.Clone(dialers), sessions: make(map[string]*liveSession)}, nil
}

// Store creates a new revision and absolute binding lease. Rotation cancels
// sessions authorized by the previous revision before returning.
func (b *Broker) Store(binding string, secret Secret, expiresAt time.Time) (int64, error) {
	b.mu.Lock()
	revision, writeErr := b.store.put(binding, secret, expiresAt)
	sessions := b.stopBinding(binding)
	b.mu.Unlock()
	return revision, errors.Join(credentialFailure(binding, writeErr), waitForBinding(binding, sessions))
}

// Delete removes a binding and ends all of its live sessions.
func (b *Broker) Delete(binding string) error {
	return b.changeBinding(binding, b.store.delete)
}

// Revoke persistently denies a binding lease and ends all of its live sessions.
func (b *Broker) Revoke(binding string) error {
	return b.changeBinding(binding, b.store.revoke)
}

func (b *Broker) changeBinding(binding string, change func(string) error) error {
	b.mu.Lock()
	err := change(binding)
	sessions := b.stopBinding(binding)
	b.mu.Unlock()
	return errors.Join(credentialFailure(binding, err), waitForBinding(binding, sessions))
}

func credentialFailure(binding string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrSealed) {
		return bindingFailure(binding, ErrSealed)
	}
	return bindingFailure(binding, errCredentialOperation)
}

func bindingFailure(binding string, reason error) error {
	if binding == "" || len(binding) > 1024 {
		return reason
	}
	return fmt.Errorf("binding %q: %w", binding, reason)
}

// stopBinding is called with mu held, so no authentication can enter on a
// previously accepted revision after the mutation has been committed.
func (b *Broker) stopBinding(binding string) []*liveSession {
	var sessions []*liveSession
	for _, s := range b.sessions {
		if s.scope.Target.CredentialBinding == binding {
			s.cancel()
			sessions = append(sessions, s)
		}
	}
	return sessions
}

func waitForBinding(binding string, sessions []*liveSession) error {
	deadline := time.NewTimer(closeTimeout)
	defer deadline.Stop()
	var err error
	for _, s := range sessions {
		select {
		case <-s.closed:
			if s.closeErr != nil {
				err = errBrokerClosure
			}
		case <-deadline.C:
			return bindingFailure(binding, errBrokerClosure)
		}
	}
	if err != nil {
		return bindingFailure(binding, err)
	}
	return nil
}

// Open admits one broker-owned capability for the worker's live execution.
// Source-specific capabilities expose fixed operations only.
func (b *Broker) Open(ctx context.Context, execution reach.Execution) (Connection, error) {
	denied := errors.Join(reach.ErrNoSession, reach.ErrDenied)
	if b == nil || b.authority == nil || ctx.Err() != nil || execution.CollectionID == "" || execution.JobID == "" ||
		execution.Worker == "" || execution.LeaseGeneration <= 0 {
		return nil, denied
	}
	scope, deadline, err := b.verify(ctx, execution)
	if err != nil {
		return nil, denied
	}
	target := scope.Target
	dial := b.dialers[target.ProfileID]
	if dial == nil || target.ID == "" || target.Revision <= 0 || target.ProfileRevision <= 0 ||
		target.Operation == "" || target.CredentialBinding == "" || target.CredentialRevision <= 0 ||
		target.Destination == "" || target.Peer == "" || target.Source == "" || !deadline.After(time.Now()) {
		return nil, bindingFailure(target.CredentialBinding, denied)
	}
	s, err := b.reserve(ctx, execution, scope, deadline)
	if err != nil {
		return nil, bindingFailure(target.CredentialBinding, err)
	}
	go b.watch(s)
	conn, dialErr := dial(s.ctx, scope, func(authenticate func(Secret) error) error {
		return b.authenticate(s, authenticate)
	})
	s.connection = conn
	s.uncertain = conn == nil && !errors.Is(dialErr, reach.ErrNoSession)
	close(s.dialDone)
	if conn != nil && dialErr == nil && b.current(s) {
		return conn, nil
	}
	return b.failedOpen(s, conn, dialErr)
}

func (b *Broker) reserve(ctx context.Context, e reach.Execution, scope reach.Scope, deadline time.Time) (*liveSession, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	lease, err := b.store.lease(scope.Target.CredentialBinding)
	if errors.Is(err, ErrSealed) {
		return nil, errors.Join(reach.ErrNoSession, reach.ErrDenied, ErrSealed)
	}
	if err != nil || lease.revoked || lease.revision != scope.Target.CredentialRevision || !lease.expiresAt.After(time.Now()) ||
		!scope.ExpiresAt.After(time.Now()) || ctx.Err() != nil {
		return nil, errors.Join(reach.ErrNoSession, reach.ErrDenied)
	}
	if b.sessions[e.CollectionID] != nil {
		// The first caller can still own a source session. Do not allow a
		// duplicate caller to clear the ledger's one shared dispatch intent.
		return nil, errBrokerClosure
	}
	ctx, cancel := context.WithDeadline(ctx, minTime(scope.ExpiresAt, minTime(deadline, lease.expiresAt)))
	s := &liveSession{execution: e, scope: scope, intentDeadline: deadline, cancel: cancel,
		dialDone: make(chan struct{}), closed: make(chan struct{})}
	s.ctx = context.WithValue(ctx, liveSessionKey{}, liveSessionCheck{broker: b, session: s})
	b.sessions[e.CollectionID] = s
	return s, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (b *Broker) verify(ctx context.Context, e reach.Execution) (reach.Scope, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, authorityTimeout)
	defer cancel()
	scope, deadline, err := b.authority.VerifyBrokerOpen(ctx, e)
	if ctx.Err() != nil {
		return reach.Scope{}, time.Time{}, reach.ErrDenied
	}
	return scope, deadline, err
}

func (b *Broker) current(s *liveSession) bool {
	if s.ctx.Err() != nil {
		return false
	}
	scope, deadline, err := b.verify(s.ctx, s.execution)
	if err != nil || scope != s.scope || !deadline.Equal(s.intentDeadline) || !deadline.After(time.Now()) {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	lease, err := b.store.lease(s.scope.Target.CredentialBinding)
	return s.ctx.Err() == nil && err == nil && !lease.revoked && lease.revision == s.scope.Target.CredentialRevision &&
		lease.expiresAt.After(time.Now())
}

func (b *Broker) authenticate(s *liveSession, authenticate func(Secret) error) error {
	if authenticate == nil || !b.current(s) {
		s.cancel()
		return reach.ErrDenied
	}
	target := s.scope.Target
	err := b.store.use(target.CredentialBinding, target.CredentialRevision, func(secret Secret) error {
		if s.ctx.Err() != nil {
			return reach.ErrDenied
		}
		return authenticate(secret)
	})
	if errors.Is(err, ErrSealed) || errors.Is(err, errBindingUnavailable) {
		s.cancel()
		return errors.Join(reach.ErrDenied, err)
	}
	return err
}

func (b *Broker) watch(s *liveSession) {
	tick := time.NewTicker(authorityPoll)
	defer tick.Stop()
	for s.ctx.Err() == nil {
		select {
		case <-s.ctx.Done():
		case <-tick.C:
			if !b.current(s) {
				s.cancel()
			}
		}
	}
	<-s.dialDone
	if s.connection != nil {
		s.closeErr = s.connection.Close()
	} else if s.uncertain {
		s.closeErr = errBrokerClosure
	}
	close(s.closed)
	if s.closeErr != nil {
		// Keep the local fence to the original authorization limit. The
		// worker independently preserves the durable ledger session fence.
		<-time.After(time.Until(s.intentDeadline))
	}
	b.mu.Lock()
	delete(b.sessions, s.execution.CollectionID)
	b.mu.Unlock()
}

func (b *Broker) failedOpen(s *liveSession, conn Connection, dialErr error) (Connection, error) {
	s.cancel()
	binding := s.scope.Target.CredentialBinding
	if err := waitForBinding(binding, []*liveSession{s}); err != nil {
		return conn, err
	}
	if conn != nil || errors.Is(dialErr, reach.ErrNoSession) {
		reason := errBrokerDial
		if dialErr == nil || errors.Is(dialErr, reach.ErrDenied) {
			reason = reach.ErrDenied
		}
		return nil, bindingFailure(binding, errors.Join(reach.ErrNoSession, reason))
	}
	return nil, bindingFailure(binding, errBrokerDial)
}
