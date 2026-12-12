package ledger_test

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

type dbClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *dbClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *dbClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newDBAuth(t *testing.T) (*auth.Service, *dbClock, func(string) int) {
	t.Helper()
	db := ledgertest.Open(t)
	clk := &dbClock{now: time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)}
	count := func(query string) int {
		var n int
		if err := db.QueryRow(context.Background(), query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	return &auth.Service{Store: db, Now: clk.Now}, clk, count
}

// TestLoginLinkSingleUseDatabase checks single use against the real SQL,
// including many concurrent attempts on one link.
func TestLoginLinkSingleUseDatabase(t *testing.T) {
	service, _, count := newDBAuth(t)
	ctx := context.Background()
	link, err := service.NewLoginLink(ctx)
	if err != nil {
		t.Fatal(err)
	}

	const attempts = 12
	var wg sync.WaitGroup
	results := make(chan error, attempts)
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := service.Login(ctx, link)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	succeeded := 0
	for err := range results {
		switch {
		case err == nil:
			succeeded++
		case !errors.Is(err, auth.ErrLinkInvalid):
			t.Errorf("unexpected error: %v", err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("%d concurrent logins succeeded, want exactly 1", succeeded)
	}
	if n := count("SELECT count(*) FROM sessions"); n != 1 {
		t.Errorf("%d sessions created, want 1", n)
	}
	if n := count("SELECT count(*) FROM operators WHERE name = 'operator'"); n != 1 {
		t.Errorf("%d operators named operator, want 1", n)
	}
}

func TestLoginLinkExpiresDatabase(t *testing.T) {
	service, clk, _ := newDBAuth(t)
	ctx := context.Background()
	early, _ := service.NewLoginLink(ctx)
	late, _ := service.NewLoginLink(ctx)
	clk.advance(auth.LinkTTL - time.Second)
	if _, _, err := service.Login(ctx, early); err != nil {
		t.Fatalf("link just before 10 minutes: %v", err)
	}
	clk.advance(time.Second)
	if _, _, err := service.Login(ctx, late); !errors.Is(err, auth.ErrLinkInvalid) {
		t.Fatalf("link at 10 minutes: err = %v, want ErrLinkInvalid", err)
	}
}

func TestOperatorIsCreatedOnceAndReused(t *testing.T) {
	service, _, count := newDBAuth(t)
	ctx := context.Background()
	var ids []string
	for i := 0; i < 2; i++ {
		link, _ := service.NewLoginLink(ctx)
		_, session, err := service.Login(ctx, link)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, session.Operator.ID)
	}
	if ids[0] != ids[1] || count("SELECT count(*) FROM operators") != 1 {
		t.Fatalf("the operator must be created once and reused: %v", ids)
	}
}

func TestOnlyHashesStoredDatabase(t *testing.T) {
	db := ledgertest.Open(t)
	clk := &dbClock{now: time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)}
	service := &auth.Service{Store: db, Now: clk.Now}
	ctx := context.Background()
	link, _ := service.NewLoginLink(ctx)
	sessionToken, _, err := service.Login(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	var linkHash, sessionHash []byte
	if err := db.QueryRow(ctx, "SELECT token_hash FROM login_links").Scan(&linkHash); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, "SELECT token_hash FROM sessions").Scan(&sessionHash); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(linkHash, auth.HashToken(link)) || !bytes.Equal(sessionHash, auth.HashToken(sessionToken)) {
		t.Fatal("the database must hold the SHA-256 of each token")
	}
	// No token or token hash appears in the audit log either.
	rows, err := db.Query(ctx, "SELECT actor || action || object_type || object_id || detail::text FROM audit_log")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains([]byte(text), []byte(link)) || bytes.Contains([]byte(text), []byte(sessionToken)) {
			t.Fatalf("a token is in the audit log: %s", text)
		}
	}
}

func TestSessionRevokeAndExpiryDatabase(t *testing.T) {
	service, clk, count := newDBAuth(t)
	ctx := context.Background()
	link, _ := service.NewLoginLink(ctx)
	token, _, _ := service.Login(ctx, link)
	if _, err := service.Authenticate(ctx, token); err != nil {
		t.Fatal(err)
	}
	if err := service.Logout(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Authenticate(ctx, token); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("revoked session: %v", err)
	}
	link, _ = service.NewLoginLink(ctx)
	token, _, _ = service.Login(ctx, link)
	clk.advance(auth.SessionTTL)
	if _, err := service.Authenticate(ctx, token); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("expired session: %v", err)
	}
	for _, action := range []string{"login_link.created", "session.login", "session.logout"} {
		if count("SELECT count(*) FROM audit_log WHERE action = '"+action+"'") == 0 {
			t.Errorf("no audit_log row for %s", action)
		}
	}
}

// TestFailedSignInsAreAuditedWithoutTheToken: a refused link leaves an audit row
// in its own transaction, so the row stays although the sign-in rolled back. The
// row names no token and no hash.
func TestFailedSignInsAreAuditedWithoutTheToken(t *testing.T) {
	db := ledgertest.Open(t)
	clk := &dbClock{now: time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)}
	service := &auth.Service{Store: db, Now: clk.Now}
	ctx := context.Background()

	unknown, _ := auth.NewToken()
	used, _ := service.NewLoginLink(ctx)
	expired, _ := service.NewLoginLink(ctx)
	if _, _, err := service.Login(ctx, used); err != nil {
		t.Fatal(err)
	}
	attempts := []string{"short", unknown, used}
	clk.advance(auth.LinkTTL)
	attempts = append(attempts, expired)
	for _, token := range attempts {
		if _, _, err := service.Login(ctx, token); !errors.Is(err, auth.ErrLinkInvalid) {
			t.Fatalf("Login(%.6q) err = %v", token, err)
		}
	}

	rows, err := db.Query(ctx, `SELECT actor, detail->>'reason', actor || action || object_type || object_id || detail::text FROM audit_log WHERE action = 'session.login_failed' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var reasons []string
	for rows.Next() {
		var actor, reason, all string
		if err := rows.Scan(&actor, &reason, &all); err != nil {
			t.Fatal(err)
		}
		reasons = append(reasons, reason)
		for _, secret := range []string{unknown, used, expired, string(auth.HashToken(unknown)), string(auth.HashToken(used)), string(auth.HashToken(expired))} {
			if bytes.Contains([]byte(all), []byte(secret)) {
				t.Fatalf("a token or hash is in the audit row: %s", all)
			}
		}
		if actor != "anonymous" {
			t.Errorf("actor = %q, want anonymous", actor)
		}
	}
	want := []string{"malformed", "unknown", "used", "expired"}
	if len(reasons) != len(want) {
		t.Fatalf("audit reasons = %v, want %v", reasons, want)
	}
	for i := range want {
		if reasons[i] != want[i] {
			t.Errorf("reason %d = %q, want %q", i, reasons[i], want[i])
		}
	}
}

func TestPurgeExpiredLinksAndSessions(t *testing.T) {
	db := ledgertest.Open(t)
	clk := &dbClock{now: time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)}
	service := &auth.Service{Store: db, Now: clk.Now}
	ctx := context.Background()
	count := func(query string) int {
		var n int
		if err := db.QueryRow(ctx, query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Session A is revoked, B expires, C stays valid. Links 1 to 3 were used and
	// have expired, so has the unused link; the last link is still valid.
	var tokens []string
	login := func() string {
		link, err := service.NewLoginLink(ctx)
		if err != nil {
			t.Fatal(err)
		}
		token, _, err := service.Login(ctx, link)
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, token)
		return token
	}
	if err := service.Logout(ctx, login()); err != nil { // A
		t.Fatal(err)
	}
	login() // B
	clk.advance(time.Hour)
	login()                                              // C, made one hour after B
	if _, err := service.NewLoginLink(ctx); err != nil { // never used
		t.Fatal(err)
	}
	clk.advance(11*time.Hour + 30*time.Minute)           // B (12 h) is expired; C (13 h) is not
	if _, err := service.NewLoginLink(ctx); err != nil { // still valid
		t.Fatal(err)
	}

	links, sessions, err := db.PurgeExpired(ctx, clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	if links != 4 || sessions != 2 {
		t.Fatalf("purged %d links and %d sessions, want 4 and 2", links, sessions)
	}
	if n := count(`SELECT count(*) FROM sessions`); n != 1 {
		t.Errorf("%d sessions left, want the valid one", n)
	}
	if n := count(`SELECT count(*) FROM login_links`); n != 1 {
		t.Errorf("%d links left, want the valid one", n)
	}
	if _, err := service.Authenticate(ctx, tokens[2]); err != nil {
		t.Errorf("the valid session was purged: %v", err)
	}
	if n := count(`SELECT count(*) FROM audit_log WHERE action = 'auth.purged'`); n != 1 {
		t.Errorf("purge audit rows = %d, want 1", n)
	}
	// Nothing to purge: no audit row.
	if _, _, err := db.PurgeExpired(ctx, clk.Now()); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT count(*) FROM audit_log WHERE action = 'auth.purged'`); n != 1 {
		t.Errorf("an empty purge wrote an audit row: %d", n)
	}
}
