package ledger_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestTimelineIsAKeysetOverTheIndexAndSortsOnlyAPage(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	add(t, db, run.ID, match("r1", 1, "FS01"))
	var findingID string
	if err := db.QueryRow(ctx, `SELECT id::text FROM findings`).Scan(&findingID); err != nil {
		t.Fatal(err)
	}
	// 30,000 events with a time and 100 without, made by the database.
	if _, err := db.Exec(ctx, `INSERT INTO finding_occurrences (finding_id, case_id, evidence_id, channel, event_id, record_id, happened_at, fields)
		SELECT $1, $2, $3, 'Security', 4688, 1000 + n, '2021-06-10T00:00:00Z'::timestamptz + n * interval '1 second', '{}'
		FROM generate_series(1, 30000) n`, findingID, c.ID, item.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO finding_occurrences (finding_id, case_id, evidence_id, channel, event_id, record_id, happened_at, fields)
		SELECT $1, $2, $3, 'Security', 4688, 90000 + n, NULL, '{}' FROM generate_series(1, 100) n`, findingID, c.ID, item.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `ANALYZE finding_occurrences`); err != nil {
		t.Fatal(err)
	}

	// Walk the whole timeline in pages of 1,000: every event once, in order, the
	// events without a time last.
	seen := 0
	var key *ledger.TimelineKey
	var last time.Time
	for page := 0; page < 40; page++ {
		items, more, err := db.Timeline(ctx, c.ID, ledger.TimelineQuery{Limit: 1000, After: key})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range items {
			if e.HappenedAt != nil {
				if e.HappenedAt.Before(last) {
					t.Fatalf("out of order at %d", seen)
				}
				last = *e.HappenedAt
			}
			seen++
		}
		if !more {
			break
		}
		tail := items[len(items)-1]
		key = &ledger.TimelineKey{At: tail.HappenedAt, ID: tail.ID}
	}
	if seen != 30101 {
		t.Errorf("walked %d events, want 30101 (30000 timed, 100 untimed, 1 from the match)", seen)
	}

	// The plan of one page from a cursor: an index scan, no sort, and it reads
	// about one page of the index, not the case.
	after := time.Date(2021, 6, 10, 3, 0, 0, 0, time.UTC)
	for _, timed := range []bool{true, false} {
		q := ledger.TimelineQuery{After: &ledger.TimelineKey{At: &after, ID: 10}}
		if !timed {
			q.After = &ledger.TimelineKey{ID: 10}
		}
		sql, args := ledger.BuildTimelineSQL(c.ID, q, 201, timed)
		var raw []byte
		if err := db.QueryRow(ctx, `EXPLAIN (ANALYZE, FORMAT JSON) `+sql, args...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plans []map[string]any
		if err := json.Unmarshal(raw, &plans); err != nil {
			t.Fatal(err)
		}
		root, _ := plans[0]["Plan"].(map[string]any)
		indexScans := 0
		planNodes(root, false, func(n map[string]any, _ bool) {
			if n["Node Type"] == "Sort" || n["Node Type"] == "Incremental Sort" {
				// Only the rows of one page may be put in order again, never the case.
				if rows, _ := n["Actual Rows"].(float64); rows > 201 {
					t.Errorf("timed=%v: the plan sorts %v rows", timed, rows)
				}
			}
			if relation, _ := n["Relation Name"].(string); relation == "finding_occurrences" {
				switch n["Node Type"] {
				case "Index Scan", "Index Only Scan":
					indexScans++
					rows, _ := n["Actual Rows"].(float64)
					loops, _ := n["Actual Loops"].(float64)
					if rows*loops > 1000 {
						t.Errorf("timed=%v: the index scan read %v rows for a page of 200", timed, rows*loops)
					}
				default:
					t.Errorf("timed=%v: finding_occurrences is read by %v, not by its index", timed, n["Node Type"])
				}
			}
		})
		if indexScans == 0 {
			t.Errorf("timed=%v: no index scan of finding_occurrences", timed)
		}
	}
}
