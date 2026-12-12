package auth_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
	"github.com/oguzhanf/fartex/internal/auth/authtest"
)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time          { return c.now }
func (c *clock) advance(d time.Duration) { c.now = c.now.Add(d) }

func newService() (*auth.Service, *authtest.MemoryStore, *clock) {
	clk := &clock{now: time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)}
	store := authtest.NewMemoryStore()
	return &auth.Service{Store: store, Now: clk.Now}, store, clk
}

func TestLoginLinkSingleUse(t *testing.T) {
	service, _, _ := newService()
	ctx := context.Background()
	link, err := service.NewLoginLink(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sessionToken, session, err := service.Login(ctx, link)
	if err != nil {
		t.Fatalf("first use of the link failed: %v", err)
	}
	if sessionToken == "" || session.Operator.Name != auth.OperatorName {
		t.Fatalf("unexpected session: %q %+v", sessionToken, session)
	}
	if _, _, err := service.Login(ctx, link); !errors.Is(err, auth.ErrLinkInvalid) {
		t.Fatalf("second use of the link: err = %v, want ErrLinkInvalid", err)
	}
}

func TestLoginLinkExpires(t *testing.T) {
	service, _, clk := newService()
	ctx := context.Background()

	early, _ := service.NewLoginLink(ctx)
	late, _ := service.NewLoginLink(ctx)
	clk.advance(auth.LinkTTL - time.Second)
	if _, _, err := service.Login(ctx, early); err != nil {
		t.Fatalf("a link used just before 10 minutes must work: %v", err)
	}
	clk.advance(time.Second) // exactly 10 minutes after creation
	if _, _, err := service.Login(ctx, late); !errors.Is(err, auth.ErrLinkInvalid) {
		t.Fatalf("a link used after 10 minutes: err = %v, want ErrLinkInvalid", err)
	}
}

func TestLoginRejectsUnknownAndMalformedTokens(t *testing.T) {
	service, _, _ := newService()
	ctx := context.Background()
	unknown, _ := auth.NewToken()
	for _, token := range []string{"", "x", unknown, string(bytes.Repeat([]byte("A"), 5000))} {
		if _, _, err := service.Login(ctx, token); !errors.Is(err, auth.ErrLinkInvalid) {
			t.Errorf("Login(%.10q) err = %v, want ErrLinkInvalid", token, err)
		}
	}
}

func TestOnlyHashesStored(t *testing.T) {
	service, store, _ := newService()
	ctx := context.Background()
	link, _ := service.NewLoginLink(ctx)
	sessionToken, _, err := service.Login(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	stored := append(store.LinkHashes(), store.SessionHashes()...)
	if len(stored) != 2 {
		t.Fatalf("stored %d values, want 2 (one link, one session)", len(stored))
	}
	for _, value := range stored {
		if len(value) != 32 {
			t.Errorf("stored value has %d bytes, want a 32 byte SHA-256", len(value))
		}
		for _, secret := range []string{link, sessionToken} {
			if bytes.Contains(value, []byte(secret)) || bytes.Equal(value, []byte(secret)) {
				t.Error("a token is stored in clear")
			}
		}
	}
	if !bytes.Equal(stored[0], auth.HashToken(link)) || !bytes.Equal(stored[1], auth.HashToken(sessionToken)) {
		t.Error("the stored values are not the SHA-256 of the tokens")
	}
}

func TestTokensAre256BitsAndUnique(t *testing.T) {
	first, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	second, _ := auth.NewToken()
	raw, err := base64.RawURLEncoding.DecodeString(first)
	if err != nil || len(raw) != 32 {
		t.Fatalf("token is not 32 random bytes in base64url: %q (%v)", first, err)
	}
	if first == second {
		t.Fatal("two tokens are equal")
	}
	if !auth.ValidToken(first) || auth.ValidToken("short") || auth.ValidToken(first+"=") {
		t.Fatal("ValidToken accepts or rejects the wrong shapes")
	}
}

func TestSessionLifecycle(t *testing.T) {
	service, _, clk := newService()
	ctx := context.Background()
	link, _ := service.NewLoginLink(ctx)
	token, session, err := service.Login(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	if want := clk.now.Add(auth.SessionTTL); !session.ExpiresAt.Equal(want) {
		t.Fatalf("session expires at %v, want %v", session.ExpiresAt, want)
	}
	got, err := service.Authenticate(ctx, token)
	if err != nil || got.Operator.Name != auth.OperatorName || got.ID != session.ID {
		t.Fatalf("Authenticate = %+v, %v", got, err)
	}
	if _, err := service.Authenticate(ctx, "not-a-session"); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("unknown token: err = %v, want ErrNoSession", err)
	}
	if _, err := service.Authenticate(ctx, ""); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("empty token: err = %v, want ErrNoSession", err)
	}

	// A session that is logged out stops working.
	if err := service.Logout(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Authenticate(ctx, token); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("revoked session: err = %v, want ErrNoSession", err)
	}

	// A session that is too old stops working.
	link, _ = service.NewLoginLink(ctx)
	token, _, _ = service.Login(ctx, link)
	clk.advance(auth.SessionTTL - time.Second)
	if _, err := service.Authenticate(ctx, token); err != nil {
		t.Fatalf("session just before 12 hours: %v", err)
	}
	clk.advance(time.Second)
	if _, err := service.Authenticate(ctx, token); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("expired session: err = %v, want ErrNoSession", err)
	}
}

// TestFailedSignInsAreRecordedWithoutTheToken: a bad, expired or re-used link
// is recorded as a failure. The store learns the hash only to tell the cases
// apart; what it records holds no token and no hash.
func TestFailedSignInsAreRecordedWithoutTheToken(t *testing.T) {
	service, store, clk := newService()
	ctx := context.Background()

	if _, _, err := service.Login(ctx, "not a token"); !errors.Is(err, auth.ErrLinkInvalid) {
		t.Fatal(err)
	}
	unknown, _ := auth.NewToken()
	service.Login(ctx, unknown)

	used, _ := service.NewLoginLink(ctx)
	if _, _, err := service.Login(ctx, used); err != nil {
		t.Fatal(err)
	}
	service.Login(ctx, used)

	expired, _ := service.NewLoginLink(ctx)
	clk.advance(auth.LinkTTL)
	service.Login(ctx, expired)

	want := []string{"malformed", "unknown", "used", "expired"}
	got := store.Failures()
	if len(got) != len(want) {
		t.Fatalf("recorded failures = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("failure %d = %q, want %q", i, got[i], want[i])
		}
	}
	// A good sign-in records no failure.
	fresh, _ := service.NewLoginLink(ctx)
	if _, _, err := service.Login(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	if len(store.Failures()) != len(want) {
		t.Errorf("a good sign-in was recorded as a failure: %v", store.Failures())
	}
}
