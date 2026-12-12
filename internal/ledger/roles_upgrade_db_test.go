package ledger_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// An existing deployment has the schema of version 6 and data in it. The next
// start migrates it as the owner and sets the role passwords. Nothing is lost,
// and the service roles work on the old data.
func TestExistingDatabaseUpgradesInPlaceWithoutLosingData(t *testing.T) {
	owner := ledgertest.OpenUnmigrated(t)
	ctx := context.Background()
	if applied, err := ledger.MigrateTo(ctx, owner.Pool, 6); err != nil || applied != 6 {
		t.Fatalf("MigrateTo(6) = %d, %v", applied, err)
	}
	if v, err := owner.SchemaVersion(ctx); err != nil || v != 6 {
		t.Fatalf("version = %d, %v", v, err)
	}
	var tablesBefore int
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE schemaname = current_schema()`).Scan(&tablesBefore); err != nil {
		t.Fatal(err)
	}
	mustExec(t, owner, `INSERT INTO operators (id, name) VALUES ('11111111-1111-4111-8111-111111111111', 'operator')`)
	mustExec(t, owner, `INSERT INTO cases (id, ref, title, created_by) VALUES ('22222222-2222-4222-8222-222222222222', 'C-0001', 'Old case', '11111111-1111-4111-8111-111111111111')`)
	mustExec(t, owner, `INSERT INTO evidence (id, case_id, sha256, size_bytes, kind, original_name, source, stored_at, added_by, custody_format)
		VALUES ('33333333-3333-4333-8333-333333333333', '22222222-2222-4222-8222-222222222222', $1, 12, 'file', 'old.txt', '{"type":"upload"}', 'x/y', 'operator', 2)`, hashOf("old"))
	mustExec(t, owner, `INSERT INTO custody_events (evidence_id, at, actor, action, detail, prev_hash, entry_hash)
		VALUES ('33333333-3333-4333-8333-333333333333', now(), 'operator', 'received', '{}', 'p', 'h')`)
	mustExec(t, owner, `INSERT INTO findings (id, case_id, title, summary, source, created_by) VALUES
		('44444444-4444-4444-8444-444444444444', '22222222-2222-4222-8222-222222222222', 'Old finding', 'by hand', '{}', 'operator')`)
	mustExec(t, owner, `INSERT INTO sessions (id, operator_id, token_hash, expires_at) VALUES
		('55555555-5555-4555-8555-555555555555', '11111111-1111-4111-8111-111111111111', 'tok', now() + interval '1 hour')`)
	counts := func() map[string]int {
		out := map[string]int{}
		for _, table := range []string{"operators", "cases", "evidence", "custody_events", "findings", "sessions", "ledger_meta"} {
			out[table] = count(t, owner, `SELECT count(*) FROM `+table)
		}
		return out
	}
	before := counts()

	// The upgrade: all migrations as the owner, then the passwords.
	if _, err := ledger.Migrate(ctx, owner.Pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if err := ledger.SetRolePasswords(ctx, owner.Pool, ledgertest.TestRolePasswords()); err != nil {
		t.Fatal(err)
	}
	after := counts()
	for table, n := range before {
		if after[table] != n {
			t.Errorf("%s: %d rows before, %d after", table, n, after[table])
		}
	}
	var title string
	if err := owner.QueryRow(ctx, `SELECT title FROM findings WHERE id = '44444444-4444-4444-8444-444444444444'`).Scan(&title); err != nil || title != "Old finding" {
		t.Errorf("old finding = %q, %v", title, err)
	}

	// The roles work on the old data.
	roles := ledgertest.RolesFor(t, owner)
	list, err := roles.API.ListCases(ctx)
	if err != nil || len(list) != 1 || list[0].Title != "Old case" {
		t.Fatalf("api: cases = %+v, %v", list, err)
	}
	items, err := roles.API.ListEvidence(ctx, list[0].ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("api: evidence = %+v, %v", items, err)
	}
	if _, err := roles.Detect.GetEvidence(ctx, items[0].ID); err != nil {
		t.Fatalf("detect: read evidence: %v", err)
	}
	if _, err := roles.Collector.GetEvidence(ctx, items[0].ID); err != nil {
		t.Fatalf("collector: read evidence: %v", err)
	}
	if _, err := roles.API.SessionByTokenHash(ctx, []byte("tok"), time.Now()); err != nil {
		t.Fatalf("api: old session: %v", err)
	}
	refused(t, roles.Detect, "detect reads old sessions", `SELECT token_hash FROM sessions`)
	refused(t, roles.API, "api deletes old custody", `DELETE FROM custody_events`)
}

// The roles migration can run again, for example after an interrupted upgrade, and
// gives the same result.
func TestRolesMigrationCanRunAgain(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	ctx := context.Background()
	files, err := filepath.Glob("migrations/*_roles.sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("roles migration files = %v, %v", files, err)
	}
	sql, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	// Let a grant go missing, then run the migration again: it comes back.
	mustExec(t, roles.Owner, `REVOKE SELECT ON sessions FROM fartex_api`)
	for i := 0; i < 2; i++ {
		if _, err := roles.Owner.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
	}
	if _, err := roles.API.ListCases(ctx); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := roles.Owner.QueryRow(ctx, `SELECT has_table_privilege('fartex_api', 'sessions', 'SELECT')`).Scan(&ok); err != nil || !ok {
		t.Errorf("the grant did not come back: %v %v", ok, err)
	}
	refused(t, roles.Detect, "detect reads sessions after a second run", `SELECT token_hash FROM sessions`)
	if !strings.Contains(string(sql), "fartex_detect") {
		t.Error("the migration does not name the detect role")
	}
}
