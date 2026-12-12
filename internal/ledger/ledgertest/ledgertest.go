// Package ledgertest opens a migrated ledger for tests that need a real
// PostgreSQL 17. It is imported only by test files.
//
// Set FARTEX_TEST_DB_URL to a PostgreSQL URL to run those tests. Each test gets
// its own schema, so tests and packages do not disturb each other. Without the
// variable the tests skip. build/api.Dockerfile documents how to start a
// throwaway database container on a private network.
package ledgertest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oguzhanf/fartex/internal/ledger"
)

// SkipMessage is shown when FARTEX_TEST_DB_URL is not set.
const SkipMessage = "FARTEX_TEST_DB_URL is not set, so this database test is skipped. " +
	"Start a throwaway PostgreSQL 17 as described in build/api.Dockerfile and set the variable to run it."

// Open returns a ledger with all migrations applied in a fresh schema. The
// schema is dropped when the test ends. The test is skipped when
// FARTEX_TEST_DB_URL is unset.
func Open(t testing.TB) *ledger.DB { return open(t, true) }

// OpenUnmigrated returns the owner pool on a fresh, empty schema. It is for tests
// that build an older schema and upgrade it.
func OpenUnmigrated(t testing.TB) *ledger.DB { return open(t, false) }

func open(t testing.TB, migrate bool) *ledger.DB {
	t.Helper()
	url := os.Getenv("FARTEX_TEST_DB_URL")
	if url == "" {
		t.Skip(SkipMessage)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	schema := "t_" + hex.EncodeToString(raw[:])

	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("cannot reach the test database: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		admin.Close(ctx)
		t.Fatal(err)
	}

	config, err := pgxpool.ParseConfig(url)
	if err != nil {
		admin.Close(ctx)
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		admin.Close(ctx)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dropCancel()
		_, _ = admin.Exec(dropCtx, "DROP SCHEMA "+schema+" CASCADE")
		admin.Close(dropCtx)
	})
	if !migrate {
		return &ledger.DB{Pool: pool}
	}
	if _, err := ledger.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate the test schema: %v", err)
	}
	owner := &ledger.DB{Pool: pool}
	if role := os.Getenv("FARTEX_TEST_AS_ROLE"); role != "" {
		// Run an existing suite as a service role: used once to find out what a
		// role really needs. Setup that writes what the role may not write fails.
		return RolesFor(t, owner).as(role)
	}
	return owner
}
