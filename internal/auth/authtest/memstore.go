// Package authtest has an in-memory auth.Store for tests that need no database.
// The PostgreSQL store is tested separately against a real database.
package authtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
)

type link struct {
	hash      []byte
	expiresAt time.Time
	used      bool
}

type session struct {
	hash      []byte
	id        string
	expiresAt time.Time
	revoked   bool
}

type MemoryStore struct {
	mu       sync.Mutex
	links    []*link
	sessions []*session
	operator auth.Operator
	failures []string
}

func NewMemoryStore() *MemoryStore { return &MemoryStore{} }

func (m *MemoryStore) CreateLoginLink(_ context.Context, tokenHash []byte, _, expiresAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.links = append(m.links, &link{hash: append([]byte(nil), tokenHash...), expiresAt: expiresAt})
	return nil
}

func (m *MemoryStore) RedeemLoginLink(_ context.Context, linkHash, sessionHash []byte, now, sessionExpiresAt time.Time) (auth.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, l := range m.links {
		if string(l.hash) != string(linkHash) {
			continue
		}
		if l.used || !now.Before(l.expiresAt) {
			return auth.Session{}, auth.ErrLinkInvalid
		}
		l.used = true
		if m.operator.ID == "" {
			m.operator = auth.Operator{ID: randomID(), Name: auth.OperatorName}
		}
		s := &session{hash: append([]byte(nil), sessionHash...), id: randomID(), expiresAt: sessionExpiresAt}
		m.sessions = append(m.sessions, s)
		return auth.Session{ID: s.id, Operator: m.operator, ExpiresAt: s.expiresAt}, nil
	}
	return auth.Session{}, auth.ErrLinkInvalid
}

func (m *MemoryStore) SessionByTokenHash(_ context.Context, tokenHash []byte, now time.Time) (auth.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if string(s.hash) == string(tokenHash) && !s.revoked && now.Before(s.expiresAt) {
			return auth.Session{ID: s.id, Operator: m.operator, ExpiresAt: s.expiresAt}, nil
		}
	}
	return auth.Session{}, auth.ErrNoSession
}

func (m *MemoryStore) RevokeSession(_ context.Context, tokenHash []byte, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if string(s.hash) == string(tokenHash) {
			s.revoked = true
		}
	}
	return nil
}

// RecordLoginFailure keeps the reason of each refused link, and nothing else.
func (m *MemoryStore) RecordLoginFailure(_ context.Context, linkHash []byte, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	reason := "malformed"
	if linkHash != nil {
		reason = "unknown"
		for _, l := range m.links {
			if string(l.hash) == string(linkHash) {
				switch {
				case l.used:
					reason = "used"
				case !now.Before(l.expiresAt):
					reason = "expired"
				}
			}
		}
	}
	m.failures = append(m.failures, reason)
	return nil
}

// Failures returns the reason of every refused link, in order.
func (m *MemoryStore) Failures() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.failures...)
}

// LinkHashes returns every stored link value.
func (m *MemoryStore) LinkHashes() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out [][]byte
	for _, l := range m.links {
		out = append(out, append([]byte(nil), l.hash...))
	}
	return out
}

// SessionHashes returns every stored session value.
func (m *MemoryStore) SessionHashes() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out [][]byte
	for _, s := range m.sessions {
		out = append(out, append([]byte(nil), s.hash...))
	}
	return out
}

func randomID() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}
