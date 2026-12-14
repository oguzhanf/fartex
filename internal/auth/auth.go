// Package auth holds sign-in links and sessions.
//
// A sign-in link token and a session token are each 256 random bits from
// crypto/rand, written in base64url. Only the SHA-256 of a token is stored.
// A token is never logged.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log"
	"time"
)

const (
	// LinkTTL is how long a sign-in link works.
	LinkTTL = 10 * time.Minute
	// SessionTTL is how long a session works.
	SessionTTL = 12 * time.Hour
	// CookieName is the session cookie.
	CookieName = "fartex_session"
	// OperatorName is the bootstrap operator of the Kit profile.
	OperatorName = "operator"

	tokenBytes  = 32
	tokenLength = 43 // length of 32 bytes in unpadded base64url
)

var (
	// ErrLinkInvalid means a sign-in link is unknown, used or expired. The
	// three cases are not told apart.
	ErrLinkInvalid = errors.New("the sign-in link is invalid, used or expired")
	// ErrNoSession means a session token is unknown, revoked or expired.
	ErrNoSession = errors.New("there is no valid session")
)

type Operator struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Investigator bool       `json:"investigator"`
	Approver     bool       `json:"approver"`
	Admin        bool       `json:"admin"`
	DisabledAt   *time.Time `json:"disabled_at"`
}

type Session struct {
	ID        string
	Operator  Operator
	ExpiresAt time.Time
}

// Store keeps hashes only. Every method takes the current time so that the
// service clock decides, not the database clock.
type Store interface {
	CreateLoginLink(ctx context.Context, tokenHash []byte, createdAt, expiresAt time.Time) error
	// RedeemLoginLink marks the link used and creates a session for its bound
	// operator in one transaction. An unknown, used or expired link gives ErrLinkInvalid.
	RedeemLoginLink(ctx context.Context, linkHash, sessionHash []byte, now, sessionExpiresAt time.Time) (Session, error)
	// SessionByTokenHash gives ErrNoSession for an unknown, revoked or expired session.
	SessionByTokenHash(ctx context.Context, tokenHash []byte, now time.Time) (Session, error)
	RevokeSession(ctx context.Context, tokenHash []byte, now time.Time) error
	// RecordLoginFailure writes an audit entry for a refused sign-in link, in
	// its own transaction. linkHash is nil when the token was not even shaped
	// like a token. The store may use the hash to tell an unknown, a used and an
	// expired link apart. It must store neither the hash nor the token.
	RecordLoginFailure(ctx context.Context, linkHash []byte, now time.Time) error
}

type Service struct {
	Store Store
	// Now returns the current time. Nil means time.Now.
	Now func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// NewToken returns 256 random bits in base64url.
func NewToken() (string, error) {
	var raw [tokenBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

// HashToken returns the SHA-256 of a token.
func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// ValidToken reports whether token has the shape NewToken produces.
func ValidToken(token string) bool {
	if len(token) != tokenLength {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	return err == nil && len(raw) == tokenBytes
}

// NewLoginLink creates a sign-in link valid for LinkTTL and returns its token.
func (s *Service) NewLoginLink(ctx context.Context) (string, error) {
	token, err := NewToken()
	if err != nil {
		return "", err
	}
	now := s.now()
	if err := s.Store.CreateLoginLink(ctx, HashToken(token), now, now.Add(LinkTTL)); err != nil {
		return "", err
	}
	return token, nil
}

// Login redeems a link token. It returns the new session token.
func (s *Service) Login(ctx context.Context, linkToken string) (string, Session, error) {
	if !ValidToken(linkToken) {
		s.recordFailure(ctx, nil)
		return "", Session{}, ErrLinkInvalid
	}
	sessionToken, err := NewToken()
	if err != nil {
		return "", Session{}, err
	}
	now := s.now()
	linkHash := HashToken(linkToken)
	session, err := s.Store.RedeemLoginLink(ctx, linkHash, HashToken(sessionToken), now, now.Add(SessionTTL))
	if err != nil {
		if errors.Is(err, ErrLinkInvalid) {
			s.recordFailure(ctx, linkHash)
		}
		return "", Session{}, err
	}
	return sessionToken, session, nil
}

// recordFailure audits a refused link. A failure to write the audit entry does
// not change the answer to the caller; it is logged without any token.
func (s *Service) recordFailure(ctx context.Context, linkHash []byte) {
	if err := s.Store.RecordLoginFailure(ctx, linkHash, s.now()); err != nil {
		log.Printf("could not record a failed sign-in: %v", err)
	}
}

// Authenticate returns the session for a session token.
func (s *Service) Authenticate(ctx context.Context, sessionToken string) (Session, error) {
	if !ValidToken(sessionToken) {
		return Session{}, ErrNoSession
	}
	return s.Store.SessionByTokenHash(ctx, HashToken(sessionToken), s.now())
}

// Logout revokes a session. A token that is not valid is ignored.
func (s *Service) Logout(ctx context.Context, sessionToken string) error {
	if !ValidToken(sessionToken) {
		return nil
	}
	return s.Store.RevokeSession(ctx, HashToken(sessionToken), s.now())
}
