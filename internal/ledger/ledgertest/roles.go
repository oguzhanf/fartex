package ledgertest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oguzhanf/fartex/internal/ledger"
)

// Roles holds one pool per database role, all on the same migrated schema. Owner
// is the pool that migrated it: tests use it to set up data that no service role
// may write, and to read what no service role may read.
type Roles struct {
	Owner     *ledger.DB
	API       *ledger.DB
	Collector *ledger.DB
	Detect    *ledger.DB
	Agents    *ledger.DB
	Scoped    *ledger.DB
}

// OpenScopedWorker provisions a separate login in the throwaway test cluster.
// It is deliberately absent from the deployed service password list.
func OpenScopedWorker(t testing.TB, owner *ledger.DB) *ledger.DB {
	t.Helper()
	const role = ledger.RoleScopedWorker
	passwordsMu.Lock()
	defer passwordsMu.Unlock()
	verifier := ledger.ScramVerifier(TestRolePassword(role), []byte("fixture-only-salt"), 4096)
	var err error
	for attempt := 0; attempt < 8; attempt++ {
		if _, err = owner.Exec(t.Context(), "ALTER ROLE "+role+" PASSWORD '"+verifier+"'"); err == nil {
			return connectAs(t, owner, role)
		}
		time.Sleep(time.Duration(25*(attempt+1)) * time.Millisecond)
	}
	t.Fatalf("provision scoped fixture worker: %v", err)
	return nil
}

// TestRolePassword is the password of every service role in the test database.
// The roles are shared by the whole database server and by parallel test
// programs, so the password is the same for all of them. It guards a throwaway
// database only.
func TestRolePassword(role string) string { return "fxsec-test-" + role }

// TestRolePasswords is the map that SetRolePasswords takes for the test passwords.
func TestRolePasswords() map[string]string {
	out := map[string]string{}
	for _, role := range ledger.ServiceRoles {
		out[role] = TestRolePassword(role)
	}
	return out
}

var passwordsMu sync.Mutex

// ResetRolePasswords sets the test password of every role again.
func ResetRolePasswords(ctx context.Context, owner *pgxpool.Pool) error {
	passwordsMu.Lock()
	defer passwordsMu.Unlock()
	// Roles belong to the whole server: test programs that run at the same time
	// set the same passwords, and PostgreSQL may refuse two writes of one role
	// row at the same moment ("tuple concurrently updated"). Try again.
	var err error
	for attempt := 0; attempt < 8; attempt++ {
		if err = ledger.SetRolePasswords(ctx, owner, TestRolePasswords()); err == nil {
			return nil
		}
		time.Sleep(time.Duration(25*(attempt+1)) * time.Millisecond)
	}
	return err
}

// OpenRoles returns a migrated schema with a pool for the owner and for each role.
// The test is skipped when FARTEX_TEST_DB_URL is unset.
func OpenRoles(t testing.TB) *Roles { return RolesFor(t, Open(t)) }

// RolesFor adds the role pools to an owner pool that Open or OpenUnmigrated made.
// The roles must exist, so the schema must be migrated to the roles migration.
func RolesFor(t testing.TB, owner *ledger.DB) *Roles {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := ResetRolePasswords(ctx, owner.Pool); err != nil {
		t.Fatalf("set the test passwords of the roles: %v", err)
	}
	r := &Roles{Owner: owner}
	for role, target := range map[string]**ledger.DB{ledger.RoleAPI: &r.API, ledger.RoleCollector: &r.Collector, ledger.RoleDetect: &r.Detect, ledger.RoleAgents: &r.Agents} {
		*target = connectAs(t, owner, role)
	}
	return r
}

// OpenAs returns a pool that signs in as one service role, on a fresh migrated
// schema. Use OpenRoles when the test also needs the owner.
func OpenAs(t testing.TB, role string) *ledger.DB {
	t.Helper()
	r := OpenRoles(t)
	switch role {
	case ledger.RoleAPI:
		return r.API
	case ledger.RoleCollector:
		return r.Collector
	case ledger.RoleDetect:
		return r.Detect
	case ledger.RoleAgents:
		return r.Agents
	}
	t.Fatalf("%q is not a service role", role)
	return nil
}

// RoleConfig is the pool configuration of a role on the schema of this Roles.
func (r *Roles) RoleConfig(role string) *pgxpool.Config { return roleConfig(r.Owner, role) }

func roleConfig(owner *ledger.DB, role string) *pgxpool.Config {
	config := owner.Pool.Config().Copy()
	config.ConnConfig.User = role
	config.ConnConfig.Password = TestRolePassword(role)
	// Few connections: the roles have connection limits, and parallel tests share them.
	config.MaxConns = 3
	return config
}

func connectAs(t testing.TB, owner *ledger.DB, role string) *ledger.DB {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, roleConfig(owner, role))
	if err != nil {
		t.Fatalf("pool for %s: %v", role, err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("sign in as %s: %v", role, err)
	}
	return &ledger.DB{Pool: pool}
}

func (r *Roles) as(role string) *ledger.DB {
	switch role {
	case ledger.RoleAPI:
		return r.API
	case ledger.RoleCollector:
		return r.Collector
	case ledger.RoleDetect:
		return r.Detect
	case ledger.RoleAgents:
		return r.Agents
	}
	panic("FARTEX_TEST_AS_ROLE is not a service role: " + role)
}
