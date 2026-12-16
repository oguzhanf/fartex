package ledger_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// A few historical upgrade fixtures use current Go writers to populate an
// older schema. Supply only the function definitions, with no service grants,
// and remove them before upgrading through 0045.
func fixtureAppendFunctions(t *testing.T, db *ledger.DB) func() {
	t.Helper()
	sql, err := os.ReadFile("migrations/0045_custody_append.sql")
	if err != nil {
		t.Fatal(err)
	}
	defs, _, ok := strings.Cut(string(sql), "REVOKE INSERT ON custody_events")
	if !ok {
		t.Fatal("missing append grant boundary")
	}
	mustExec(t, db, defs)
	return func() {
		t.Helper()
		mustExec(t, db, `DROP FUNCTION custody_append(uuid,timestamptz,text,text,jsonb),
			audit_append(timestamptz,text,text,text,text,jsonb), custody_json(jsonb)`)
	}
}

func TestCustodyAppendRoles(t *testing.T) {
	r := ledgertest.OpenRoles(t)
	checkAppendPrivileges(t, r.Owner)
	c, _ := seedCase(t, r.Owner)
	item, _, err := r.API.AddEvidence(t.Context(), c.ID, meta("fixture"), hashOf("fixture"), 7)
	if err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		db     *ledger.DB
		actor  string
		denied []string
	}{
		{r.API, "operator", []string{"verified", "exported"}},
		{r.Collector, "collector", []string{"read", "verify_failed"}},
		{r.Detect, "detect", []string{"received", "duplicate_add", "read"}},
	} {
		// Explicit IDs ensure a revoked sequence cannot mask a table INSERT grant.
		refused(t, tc.db, tc.actor+" direct custody", `INSERT INTO custody_events(id,evidence_id,at,actor,action,prev_hash,entry_hash) VALUES ($1,$2,now(),'fixture','read','p','h')`, -1-i, item.ID)
		refused(t, tc.db, tc.actor+" direct audit", `INSERT INTO audit_log(id,actor,action,object_type,object_id) VALUES ($1,'fixture','case.created','case','fixture')`, -1-i)
		for _, action := range tc.denied {
			refused(t, tc.db, tc.actor+" "+action, `SELECT custody_append($1,now(),$2,$3,'{}')`, item.ID, tc.actor, action)
		}
		for _, action := range []string{"reach.approved", "custody.read", "evidence.added"} {
			refused(t, tc.db, tc.actor+" "+action, `SELECT audit_append(now(),$1,$2,'evidence','fixture','{}')`, tc.actor, action)
		}
	}
	refused(t, r.API, "unknown actor", `SELECT custody_append($1,now(),'unknown','read','{}')`, item.ID)
	refused(t, r.API, "unknown audit actor", `SELECT audit_append(now(),'unknown','case.created','case','fixture','{}')`)
	refused(t, r.Detect, "wrong actor", `SELECT audit_append(now(),'collector','detection.failed','evidence','fixture','{}')`)
	refused(t, r.Detect, "false custody anchor", `SELECT audit_append(now(),'detect','detection.failed','evidence','fixture','{"entry_hash":"fixture"}')`)
	mustExec(t, r.Collector, `SELECT custody_append($1,now(),'collector','duplicate_add','{}')`, item.ID)
	mustExec(t, r.API, `SELECT custody_append($1,now(),'operator','verify_failed','{}')`, item.ID)
	if entries, ok, err := r.API.Custody(t.Context(), item.ID); err != nil || !ok || len(entries) != 3 {
		t.Fatalf("after role checks: %d valid=%t err=%v", len(entries), ok, err)
	}
}

func TestCustodyAppendHash(t *testing.T) {
	db := ledgertest.Open(t)
	c, _ := seedCase(t, db)
	item, _, err := db.AddEvidence(t.Context(), c.ID, meta("<>&"), hashOf("hash"), 4)
	if err != nil {
		t.Fatal(err)
	}
	detail := map[string]any{"a-long": []any{nil, true, false, map[string]any{"z": 9007199254740993, "a": "\u0001\n\t"}}, "b": "x, y: z", "ä": "<>&\u2028\u2029"}
	const actor = "fixture<>&\u2028\u2029"
	for _, nanos := range []int{0, 100000000, 1000, 987654000} {
		at := time.Date(2026, 1, 1, 1, 2, 3, nanos, time.FixedZone("", 3600))
		var prev, got string
		err := db.QueryRow(t.Context(), `SELECT prev_hash,entry_hash FROM custody_append($1,$2,$3,'read',$4)`, item.ID, at, actor, detail).Scan(&prev, &got)
		if err != nil {
			t.Fatal(err)
		}
		want, err := evidence.NewEntry(prev, c.ID, item.ID, at, actor, "read", detail)
		if err != nil || want.EntryHash != got {
			t.Errorf("hash at %v = %s want %s, %v", at, got, want.EntryHash, err)
		}
	}
}

func TestCustodyAppendRestore(t *testing.T) {
	for _, tool := range []string{"pg_dump", "pg_restore"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("logical restore requires " + tool)
		}
	}
	db := ledgertest.Open(t)
	c, _ := seedCase(t, db)
	item, _, err := db.AddEvidence(t.Context(), c.ID, meta("fixture"), hashOf("fixture"), 7)
	if err != nil {
		t.Fatal(err)
	}
	before, ok, err := db.Custody(t.Context(), item.ID)
	if err != nil || !ok || len(before) != 1 {
		t.Fatal("invalid pre-restore chain", err)
	}
	snapshotLedger(t, db)()
	r := ledgertest.RolesFor(t, db)
	checkAppendPrivileges(t, db)
	mustExec(t, r.API, `SELECT custody_append($1,now(),'operator','read','{}')`, item.ID)
	after, ok, err := r.API.Custody(t.Context(), item.ID)
	if err != nil || !ok || len(after) != 2 || after[1].PrevHash != before[0].EntryHash || !evidence.Verify(item.SHA256, c.ID, after) {
		t.Fatalf("restored chain: %d valid=%t err=%v", len(after), ok, err)
	}
}

func TestCustodyAppendConcurrentSQL(t *testing.T) {
	r := ledgertest.OpenRoles(t)
	c, _ := seedCase(t, r.Owner)
	ctx := t.Context()
	item, _, err := r.API.AddEvidence(ctx, c.ID, meta("fixture"), hashOf("fixture"), 7)
	if err != nil {
		t.Fatal(err)
	}
	const n = 24
	errs := make(chan error, n)
	for range n {
		go func() {
			_, err := r.API.Exec(ctx, `SELECT custody_append($1,now(),'operator','read','{}')`, item.ID)
			errs <- err
		}()
	}
	for range n {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	entries, ok, err := r.API.Custody(ctx, item.ID)
	if err != nil || !ok || len(entries) != n+1 || !evidence.Verify(item.SHA256, c.ID, entries) {
		t.Fatalf("concurrent chain: %d valid=%t err=%v", len(entries), ok, err)
	}
}
