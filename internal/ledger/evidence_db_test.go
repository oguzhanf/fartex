package ledger_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func hashOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func seedOperator(t *testing.T, db *ledger.DB) auth.Operator {
	t.Helper()
	operator := auth.Operator{ID: ledger.NewID(), Name: "operator"}
	if _, err := db.Exec(context.Background(), `INSERT INTO operators (id, name) VALUES ($1, $2)`, operator.ID, operator.Name); err != nil {
		t.Fatal(err)
	}
	return operator
}

func seedCase(t *testing.T, db *ledger.DB) (ledger.Case, auth.Operator) {
	t.Helper()
	operator := seedOperator(t, db)
	created, err := db.CreateCase(context.Background(), operator.ID, operator.Name, "Test case")
	if err != nil {
		t.Fatal(err)
	}
	return created, operator
}

func count(t *testing.T, db *ledger.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func meta(name string) ledger.EvidenceMeta {
	return ledger.EvidenceMeta{Kind: "file", OriginalName: name, Actor: "operator", Source: []byte(`{"type":"upload"}`)}
}

func TestAddEvidenceWritesEverything(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	sha := hashOf("content")

	item, created, err := db.AddEvidence(ctx, c.ID, meta("../../x<script>\n"), sha, 7)
	if err != nil || !created {
		t.Fatalf("AddEvidence = %+v, %v, %v", item, created, err)
	}
	if item.OriginalName != "../../x<script>\n" || item.SHA256 != sha || item.SizeBytes != 7 || item.CaseID != c.ID {
		t.Fatalf("item = %+v", item)
	}
	entries, valid, err := db.Custody(ctx, item.ID)
	if err != nil || !valid || len(entries) != 1 {
		t.Fatalf("custody = %+v, valid %v, %v", entries, valid, err)
	}
	if entries[0].Action != "received" || entries[0].PrevHash != sha {
		t.Errorf("first entry = %+v, want received with prev_hash = evidence sha256", entries[0])
	}
	if n := count(t, db, `SELECT count(*) FROM audit_log WHERE action = 'evidence.added' AND object_id = $1`, item.ID); n != 1 {
		t.Errorf("audit rows = %d, want 1", n)
	}
	var payload string
	if err := db.QueryRow(ctx, `SELECT payload::text FROM case_events WHERE case_id = $1 AND type = 'evidence.added'`, c.ID).Scan(&payload); err != nil {
		t.Fatalf("no evidence.added case event: %v", err)
	}
	if !strings.Contains(payload, item.ID) {
		t.Errorf("event payload = %s", payload)
	}
}

func TestDuplicateAddReturnsExistingAndAddsCustody(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	sha := hashOf("same content")

	first, created, err := db.AddEvidence(ctx, c.ID, meta("first.bin"), sha, 12)
	if err != nil || !created {
		t.Fatal(err, created)
	}
	second, created, err := db.AddEvidence(ctx, c.ID, meta("renamed.bin"), sha, 12)
	if err != nil || created {
		t.Fatalf("second add: created=%v err=%v, want created=false", created, err)
	}
	if second.ID != first.ID || second.OriginalName != "first.bin" {
		t.Fatalf("the second add must return the existing item: %+v", second)
	}
	if n := count(t, db, `SELECT count(*) FROM evidence WHERE case_id = $1`, c.ID); n != 1 {
		t.Fatalf("%d evidence rows, want 1", n)
	}
	entries, valid, err := db.Custody(ctx, first.ID)
	if err != nil || !valid || len(entries) != 2 || entries[1].Action != "duplicate_add" {
		t.Fatalf("custody = %+v valid=%v err=%v", entries, valid, err)
	}
	if n := count(t, db, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = 'evidence.added'`, c.ID); n != 1 {
		t.Errorf("evidence.added events = %d, want 1", n)
	}
	if n := count(t, db, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = 'custody.added'`, c.ID); n != 1 {
		t.Errorf("custody.added events = %d, want 1", n)
	}

	// The same content in another case is a separate evidence item.
	other, err := db.CreateCase(ctx, seedOperator2(t, db), "operator", "Other")
	if err != nil {
		t.Fatal(err)
	}
	third, created, err := db.AddEvidence(ctx, other.ID, meta("x"), sha, 12)
	if err != nil || !created || third.ID == first.ID {
		t.Fatalf("same content in another case: %+v %v %v", third, created, err)
	}
}

func seedOperator2(t *testing.T, db *ledger.DB) string {
	t.Helper()
	var id string
	if err := db.QueryRow(context.Background(), `SELECT id::text FROM operators LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAddEvidenceUnknownCase(t *testing.T) {
	db := ledgertest.Open(t)
	_, _, err := db.AddEvidence(context.Background(), ledger.NewID(), meta("x"), hashOf("x"), 1)
	if !errors.Is(err, ledger.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if n := count(t, db, `SELECT count(*) FROM evidence`); n != 0 {
		t.Fatalf("%d evidence rows after a failed add", n)
	}
}

// TestAddEvidenceIsOneTransaction makes each of the later writes fail in turn
// and checks that nothing from the same call stays behind.
func TestAddEvidenceIsOneTransaction(t *testing.T) {
	for _, table := range []string{"custody_events", "audit_log", "case_events"} {
		t.Run(table, func(t *testing.T) {
			db := ledgertest.Open(t)
			ctx := context.Background()
			c, _ := seedCase(t, db)
			// Count what exists before, including the case.created rows.
			auditBefore := count(t, db, `SELECT count(*) FROM audit_log`)
			eventsBefore := count(t, db, `SELECT count(*) FROM case_events`)

			setup := fmt.Sprintf(`
				CREATE FUNCTION refuse_insert() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused by test'; END $$;
				CREATE TRIGGER refuse BEFORE INSERT ON %s FOR EACH ROW EXECUTE FUNCTION refuse_insert();`, table)
			if _, err := db.Exec(ctx, setup); err != nil {
				t.Fatal(err)
			}
			if _, _, err := db.AddEvidence(ctx, c.ID, meta("x"), hashOf("x"), 1); err == nil {
				t.Fatal("AddEvidence must fail when a write fails")
			}
			for query, want := range map[string]int{
				`SELECT count(*) FROM evidence`:       0,
				`SELECT count(*) FROM custody_events`: 0,
				`SELECT count(*) FROM audit_log`:      auditBefore,
				`SELECT count(*) FROM case_events`:    eventsBefore,
			} {
				if got := count(t, db, query); got != want {
					t.Errorf("%s = %d after the failed add, want %d", query, got, want)
				}
			}

			// With the fault removed, the same call works: all rows are present.
			if _, err := db.Exec(ctx, `DROP TRIGGER refuse ON `+table); err != nil {
				t.Fatal(err)
			}
			if _, created, err := db.AddEvidence(ctx, c.ID, meta("x"), hashOf("x"), 1); err != nil || !created {
				t.Fatal(err, created)
			}
			if count(t, db, `SELECT count(*) FROM evidence`) != 1 || count(t, db, `SELECT count(*) FROM custody_events`) != 1 ||
				count(t, db, `SELECT count(*) FROM audit_log`) != auditBefore+1 || count(t, db, `SELECT count(*) FROM case_events`) != eventsBefore+2 ||
				count(t, db, `SELECT count(*) FROM case_events WHERE type='evidence.added'`) != 1 {
				t.Error("the successful add must include the evidence event and graph invalidation")
			}
		})
	}
}

func TestCustodyChainDetectsTamperingInDatabase(t *testing.T) {
	ctx := context.Background()
	cases := map[string]func(t *testing.T, db *ledger.DB, evidenceID string){
		"edit a middle entry": func(t *testing.T, db *ledger.DB, id string) {
			tamperExec(t, db, "custody_events", `UPDATE custody_events SET actor = 'someone else' WHERE evidence_id = $1 AND action = 'read'`, id)
		},
		"edit the detail": func(t *testing.T, db *ledger.DB, id string) {
			tamperExec(t, db, "custody_events", `UPDATE custody_events SET detail = '{"verified": false}' WHERE evidence_id = $1 AND id = (SELECT min(id) FROM custody_events WHERE evidence_id = $1)`, id)
		},
		"edit the time": func(t *testing.T, db *ledger.DB, id string) {
			tamperExec(t, db, "custody_events", `UPDATE custody_events SET at = at + interval '1 second' WHERE evidence_id = $1`, id)
		},
		"delete the first entry": func(t *testing.T, db *ledger.DB, id string) {
			tamperExec(t, db, "custody_events", `DELETE FROM custody_events WHERE evidence_id = $1 AND id = (SELECT min(id) FROM custody_events WHERE evidence_id = $1)`, id)
		},
		"delete a middle entry": func(t *testing.T, db *ledger.DB, id string) {
			tamperExec(t, db, "custody_events", `DELETE FROM custody_events WHERE evidence_id = $1 AND id = (SELECT id FROM custody_events WHERE evidence_id = $1 ORDER BY id OFFSET 1 LIMIT 1)`, id)
		},
		"delete the last entry": func(t *testing.T, db *ledger.DB, id string) {
			tamperExec(t, db, "custody_events", `DELETE FROM custody_events WHERE evidence_id = $1 AND id = (SELECT max(id) FROM custody_events WHERE evidence_id = $1)`, id)
		},
		"delete every entry": func(t *testing.T, db *ledger.DB, id string) {
			tamperExec(t, db, "custody_events", `DELETE FROM custody_events WHERE evidence_id = $1`, id)
		},
	}
	for name, tamper := range cases {
		t.Run(name, func(t *testing.T) {
			db := ledgertest.Open(t)
			c, _ := seedCase(t, db)
			item, _, err := db.AddEvidence(ctx, c.ID, meta("evidence"), hashOf("data"), 4)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 3; i++ {
				if _, err := db.AppendCustody(ctx, item.ID, "operator", "read", map[string]any{"size_bytes": 4, "verified": true}); err != nil {
					t.Fatal(err)
				}
			}
			// The chain survives a round trip through jsonb and timestamptz.
			entries, valid, err := db.Custody(ctx, item.ID)
			if err != nil || !valid || len(entries) != 4 {
				t.Fatalf("untouched chain: %d entries, valid=%v, %v", len(entries), valid, err)
			}
			tamper(t, db, item.ID)
			if _, valid, err := db.Custody(ctx, item.ID); err != nil || valid {
				t.Fatalf("after %q: valid=%v err=%v, want valid=false", name, valid, err)
			}
		})
	}
}

func mustExec(t *testing.T, db *ledger.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentCustodyAppendsDoNotForkTheChain(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	item, _, err := db.AddEvidence(ctx, c.ID, meta("evidence"), hashOf("data"), 4)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := db.AppendCustody(ctx, item.ID, "operator", "read", nil); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	entries, valid, err := db.Custody(ctx, item.ID)
	if err != nil || !valid || len(entries) != 13 {
		t.Fatalf("%d entries, valid=%v, %v; want 13 and valid", len(entries), valid, err)
	}
	if !evidence.Verify(item.SHA256, item.CaseID, entries) {
		t.Fatal("chain broken")
	}
}

// TestCaseEventsAreNeverSkipped polls like the event stream while many
// writers add events, and checks the poller saw every event once, in order.
func TestCaseEventsAreNeverSkipped(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)

	stop := make(chan struct{})
	seen := make(chan []int64, 1)
	go func() {
		var ids []int64
		var last int64
		for {
			finished := false
			select {
			case <-stop:
				finished = true
			default:
			}
			events, err := db.CaseEventsAfter(ctx, c.ID, last, 50)
			if err != nil {
				t.Error(err)
			}
			for _, event := range events {
				ids = append(ids, event.ID)
				last = event.ID
			}
			if finished && len(events) == 0 {
				seen <- ids
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()

	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, _, err := db.AddEvidence(ctx, c.ID, meta(fmt.Sprint("f", i)), hashOf(fmt.Sprint("c", i)), 1); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	close(stop)
	ids := <-seen

	rows, err := db.Query(ctx, `SELECT id FROM case_events WHERE case_id = $1 ORDER BY id`, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var all []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		all = append(all, id)
	}
	if len(all) != 50 || count(t, db, `SELECT count(*) FROM case_events WHERE case_id=$1 AND type='graph.changed'`, c.ID) != 25 {
		t.Fatalf("%d events stored, want case.created and 24 evidence.added, each with one graph invalidation", len(all))
	}
	if fmt.Sprint(ids) != fmt.Sprint(all) {
		t.Fatalf("the poller saw %v, the table holds %v", ids, all)
	}
}

// TestCustodyNeverFalselyInvalidDuringAppends reads the custody record again and
// again while another goroutine appends entries. The record is consistent at
// every moment, so chain_valid must never be false. Reading the entries and the
// audit tail in separate statements made it false when an append landed between them.
func TestCustodyNeverFalselyInvalidDuringAppends(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	item, _, err := db.AddEvidence(ctx, c.ID, meta("evidence"), hashOf("data"), 4)
	if err != nil {
		t.Fatal(err)
	}

	const appends = 150
	stop := make(chan struct{})
	var readers sync.WaitGroup
	var falseAlarms, reads atomic.Int64
	for i := 0; i < 4; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_, valid, err := db.Custody(ctx, item.ID)
				if err != nil {
					t.Error(err)
					return
				}
				reads.Add(1)
				if !valid {
					falseAlarms.Add(1)
				}
			}
		}()
	}
	for i := 0; i < appends; i++ {
		if _, err := db.AppendCustody(ctx, item.ID, "operator", "read", map[string]any{"i": i}); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	readers.Wait()
	if n := falseAlarms.Load(); n != 0 {
		t.Fatalf("chain_valid was false %d times in %d reads while only appends happened", n, reads.Load())
	}
	if reads.Load() < 50 {
		t.Fatalf("only %d reads ran; the test did not exercise the race", reads.Load())
	}
}

// tamperExec runs a statement that edits a protected table the way someone with
// control of the database would: it switches the protecting triggers off first.
func tamperExec(t *testing.T, db *ledger.DB, table, query string, args ...any) {
	t.Helper()
	ctx := context.Background()
	mustExec(t, db, `ALTER TABLE `+table+` DISABLE TRIGGER USER`)
	_, err := db.Exec(ctx, query, args...)
	mustExec(t, db, `ALTER TABLE `+table+` ENABLE TRIGGER USER`)
	if err != nil {
		t.Fatal(err)
	}
}

// TestCustodyFlagsEditedEvidenceRow: an edit of the evidence row that the
// custody record vouches for (name, size, kind, hash, case) is flagged.
func TestCustodyFlagsEditedEvidenceRow(t *testing.T) {
	ctx := context.Background()
	edits := map[string]string{
		"original_name": `UPDATE evidence SET original_name = 'innocent.txt' WHERE id = $1`,
		"size_bytes":    `UPDATE evidence SET size_bytes = size_bytes + 1 WHERE id = $1`,
		"kind":          `UPDATE evidence SET kind = 'other-kind' WHERE id = $1`,
		"sha256":        `UPDATE evidence SET sha256 = repeat('a', 64) WHERE id = $1`,
		"case_id":       `UPDATE evidence SET case_id = (SELECT id FROM cases WHERE title = 'Other') WHERE id = $1`,
	}
	for name, update := range edits {
		t.Run(name, func(t *testing.T) {
			db := ledgertest.Open(t)
			c, operator := seedCase(t, db)
			if _, err := db.CreateCase(ctx, operator.ID, operator.Name, "Other"); err != nil {
				t.Fatal(err)
			}
			item, _, err := db.AddEvidence(ctx, c.ID, meta("evil.exe"), hashOf("data"), 4)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.AppendCustody(ctx, item.ID, "operator", "read", nil); err != nil {
				t.Fatal(err)
			}
			if report, err := db.CustodyReport(ctx, item.ID); err != nil || !report.ChainValid || report.Legacy {
				t.Fatalf("untouched record: %+v, %v", report, err)
			}
			tamperExec(t, db, "evidence", update, item.ID)
			report, err := db.CustodyReport(ctx, item.ID)
			if err != nil {
				t.Fatal(err)
			}
			if report.ChainValid {
				t.Fatalf("an edit of %s was not flagged", name)
			}
		})
	}
}

func TestReceivedEntryHoldsTheEvidenceFacts(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	item, _, err := db.AddEvidence(ctx, c.ID, ledger.EvidenceMeta{Kind: "disk-image", OriginalName: "../a<b>\n", Actor: "operator"}, hashOf("data"), 4)
	if err != nil {
		t.Fatal(err)
	}
	entries, _, err := db.Custody(ctx, item.ID)
	if err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
	var detail struct {
		SHA256       string `json:"sha256"`
		SizeBytes    int64  `json:"size_bytes"`
		Kind         string `json:"kind"`
		OriginalName string `json:"original_name"`
	}
	if err := json.Unmarshal(entries[0].Detail, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.SHA256 != hashOf("data") || detail.SizeBytes != 4 || detail.Kind != "disk-image" || detail.OriginalName != "../a<b>\n" {
		t.Fatalf("received detail = %s", entries[0].Detail)
	}
	if entries[0].CaseID != c.ID {
		t.Fatalf("entry case id = %q, want %q", entries[0].CaseID, c.ID)
	}
}

// TestProtectedTablesRefuseUpdateAndDelete: custody_events, audit_log and
// case_events are append only, and evidence cannot be deleted or have its
// identity changed. The refusal comes from the database, not from the application.
func TestProtectedTablesRefuseUpdateAndDelete(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	item, _, err := db.AddEvidence(ctx, c.ID, meta("e"), hashOf("data"), 4)
	if err != nil {
		t.Fatal(err)
	}
	refused := map[string]string{
		"update custody_events": `UPDATE custody_events SET actor = 'x'`,
		"delete custody_events": `DELETE FROM custody_events`,
		"truncate custody":      `TRUNCATE custody_events`,
		"update audit_log":      `UPDATE audit_log SET actor = 'x'`,
		"delete audit_log":      `DELETE FROM audit_log`,
		"truncate audit_log":    `TRUNCATE audit_log`,
		"update case_events":    `UPDATE case_events SET type = 'x'`,
		"delete case_events":    `DELETE FROM case_events`,
		"delete evidence":       `DELETE FROM evidence`,
		"rename evidence":       `UPDATE evidence SET original_name = 'x'`,
		"resize evidence":       `UPDATE evidence SET size_bytes = 1`,
		"rehash evidence":       `UPDATE evidence SET sha256 = repeat('b', 64)`,
		"move evidence":         `UPDATE evidence SET case_id = id`,
	}
	for name, statement := range refused {
		if _, err := db.Exec(ctx, statement); err == nil {
			t.Errorf("%s was not refused", name)
		} else if !strings.Contains(err.Error(), "append-only") && !strings.Contains(err.Error(), "protected") {
			t.Errorf("%s: unexpected error %v", name, err)
		}
	}
	for table, want := range map[string]int{"custody_events": 1, "evidence": 1} {
		if got := count(t, db, `SELECT count(*) FROM `+table); got != want {
			t.Errorf("%s has %d rows after refused statements, want %d", table, got, want)
		}
	}
	// What the application needs still works.
	if _, err := db.AppendCustody(ctx, item.ID, "operator", "read", nil); err != nil {
		t.Fatalf("append after the refused statements: %v", err)
	}
	mustExec(t, db, `UPDATE cases SET updated_at = now()`)
}

// TestLegacyEvidenceIsMarkedNotInconsistent: a chain written before the case id
// joined the hashed payload is checked under its own rules and marked legacy.
func TestLegacyEvidenceIsMarkedNotInconsistent(t *testing.T) {
	db := ledgertest.OpenUnmigrated(t)
	ctx := context.Background()
	if _, err := ledger.MigrateTo(ctx, db.Pool, 44); err != nil {
		t.Fatal(err)
	}
	caseID, _ := queueCase(t, db, "operator")
	sha := hashOf("old data")
	evidenceID := ledger.NewID()
	mustExec(t, db, `INSERT INTO evidence (id, case_id, sha256, size_bytes, kind, original_name, source, stored_at, added_by, custody_format)
		VALUES ($1, $2, $3, 8, 'file', 'old.bin', '{"type":"upload"}', 'x', 'operator', 1)`, evidenceID, caseID, sha)

	at := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	entry, err := evidence.NewEntry(sha, "", evidenceID, at, "operator", "received",
		map[string]any{"original_name": "old.bin", "size_bytes": 8, "kind": "file"})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `INSERT INTO custody_events (evidence_id, at, actor, action, detail, prev_hash, entry_hash) VALUES ($1, $2, 'operator', 'received', $3, $4, $5)`,
		evidenceID, entry.At, []byte(entry.Detail), entry.PrevHash, entry.EntryHash)
	mustExec(t, db, `INSERT INTO audit_log (actor, action, object_type, object_id, detail) VALUES ('operator', 'evidence.added', 'evidence', $1, $2)`,
		evidenceID, []byte(`{"entry_hash":"`+entry.EntryHash+`"}`))

	if _, err := ledger.Migrate(ctx, db.Pool); err != nil {
		t.Fatal(err)
	}
	report, err := db.CustodyReport(ctx, evidenceID)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Legacy || !report.ChainValid {
		t.Fatalf("a legacy record must be marked legacy and not reported inconsistent: %+v", report)
	}
	// New entries on a legacy chain keep the legacy rules, so the chain stays valid.
	if _, err := db.AppendCustody(ctx, evidenceID, "operator", "read", nil); err != nil {
		t.Fatal(err)
	}
	if report, err = db.CustodyReport(ctx, evidenceID); err != nil || !report.Legacy || !report.ChainValid || len(report.Entries) != 2 {
		t.Fatalf("after an append: %+v, %v", report, err)
	}
	// A legacy record that is edited is still flagged.
	tamperExec(t, db, "custody_events", `UPDATE custody_events SET actor = 'mallory' WHERE evidence_id = $1 AND action = 'received'`, evidenceID)
	if report, err = db.CustodyReport(ctx, evidenceID); err != nil || report.ChainValid {
		t.Fatalf("an edited legacy record: %+v, %v", report, err)
	}
	// New evidence is not legacy.
	item, _, err := db.AddEvidence(ctx, caseID, meta("new"), hashOf("new"), 3)
	if err != nil {
		t.Fatal(err)
	}
	if report, err = db.CustodyReport(ctx, item.ID); err != nil || report.Legacy {
		t.Fatalf("new evidence must not be legacy: %+v, %v", report, err)
	}
}

// TestCustodyReportFileVerificationTimes: the report says when the stored file
// last passed a hash check and when it last failed one, from the custody entries.
func TestCustodyReportFileVerificationTimes(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	item, _, err := db.AddEvidence(ctx, c.ID, meta("e"), hashOf("data"), 4)
	if err != nil {
		t.Fatal(err)
	}
	report, err := db.CustodyReport(ctx, item.ID)
	if err != nil || report.FileVerifiedAt != nil || report.FileVerifyFailedAt != nil {
		t.Fatalf("a new item has no verification yet: %+v, %v", report, err)
	}
	// A read that did not complete does not count as a verification.
	if _, err := db.AppendCustody(ctx, item.ID, "operator", "read", map[string]any{"outcome": "client_gone"}); err != nil {
		t.Fatal(err)
	}
	if report, _ = db.CustodyReport(ctx, item.ID); report.FileVerifiedAt != nil {
		t.Fatalf("an unfinished read counted as verified: %+v", report)
	}
	// A read of the earlier format passed the check before it sent a byte.
	if _, err := db.AppendCustody(ctx, item.ID, "operator", "read", map[string]any{"verified": true}); err != nil {
		t.Fatal(err)
	}
	if report, _ = db.CustodyReport(ctx, item.ID); report.FileVerifiedAt == nil {
		t.Fatalf("a read of the earlier format (verified: true) must count: %+v", report)
	}
	good, err := db.AppendCustody(ctx, item.ID, "operator", "read", map[string]any{"outcome": "completed"})
	if err != nil {
		t.Fatal(err)
	}
	report, _ = db.CustodyReport(ctx, item.ID)
	if report.FileVerifiedAt == nil || !report.FileVerifiedAt.Equal(good.At) || report.FileVerifyFailedAt != nil {
		t.Fatalf("after a completed read: %+v, want verified at %v", report, good.At)
	}
	bad, err := db.AppendCustody(ctx, item.ID, "operator", "verify_failed", map[string]any{"reason": "x"})
	if err != nil {
		t.Fatal(err)
	}
	report, _ = db.CustodyReport(ctx, item.ID)
	if report.FileVerifyFailedAt == nil || !report.FileVerifyFailedAt.Equal(bad.At) || report.FileVerifiedAt == nil || !report.FileVerifiedAt.Equal(good.At) {
		t.Fatalf("after a failed check: %+v", report)
	}
	if !report.ChainValid {
		t.Fatal("the record is consistent")
	}
}
