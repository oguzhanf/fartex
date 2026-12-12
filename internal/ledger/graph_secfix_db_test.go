package ledger_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// planNodes walks an EXPLAIN (FORMAT JSON) plan and calls visit with each node
// and whether it sits inside a SubPlan.
func planNodes(node map[string]any, inSubPlan bool, visit func(n map[string]any, inSubPlan bool)) {
	if node["Parent Relationship"] == "SubPlan" {
		inSubPlan = true
	}
	visit(node, inSubPlan)
	if children, ok := node["Plans"].([]any); ok {
		for _, c := range children {
			if child, ok := c.(map[string]any); ok {
				planNodes(child, inSubPlan, visit)
			}
		}
	}
}

func TestTheGraphOfALargeCaseIsFastAndHasNoQueryPerEntity(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	// 50,000 entities and 100,000 edges, made by the database.
	if _, err := db.Exec(ctx, `INSERT INTO entities (id, case_id, kind, key, display, attrs, first_seen, last_seen)
		SELECT md5('e' || n)::uuid, $1, 'account', 'acct' || n, 'acct' || n, '{}', now(), now() FROM generate_series(1, 50000) n`, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO edges (id, case_id, src_entity_id, dst_entity_id, kind, certainty, first_seen, last_seen, count)
		SELECT md5('x' || k || n)::uuid, $1, md5('e' || n)::uuid, md5('e' || ((n + k * 7) % 50000 + 1))::uuid, 'logged_on_to', 'observed', now(), now(), 1
		FROM generate_series(1, 50000) n, generate_series(1, 2) k`, c.ID); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"entities", "edges", "finding_entities", "findings"} {
		if _, err := db.Exec(ctx, "ANALYZE "+table); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, db, `SELECT count(*) FROM edges WHERE case_id = $1`, c.ID); n != 100000 {
		t.Fatalf("edges = %d, want 100000", n)
	}

	// The plan of the entity read: no sequential scan of the edges or the finding
	// links inside a sub-plan or run more than once.
	var raw []byte
	if err := db.QueryRow(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+ledger.GraphEntitiesSQL, c.ID, 5000).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var plans []map[string]any
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) == 0 {
		t.Fatalf("plan: %v", err)
	}
	root, _ := plans[0]["Plan"].(map[string]any)
	scans := 0
	planNodes(root, false, func(n map[string]any, inSubPlan bool) {
		relation, _ := n["Relation Name"].(string)
		if relation != "edges" && relation != "finding_entities" {
			return
		}
		scans++
		loops, _ := n["Actual Loops"].(float64)
		// Parallel workers run a scan more than once (a few loops, and a plan that
		// uses them is not always chosen), so more than 16 loops is the sign of a
		// read per entity (there are thousands).
		if n["Node Type"] == "Seq Scan" && (inSubPlan || loops > 16) {
			t.Errorf("sequential scan of %s inside a sub-plan or run %v times: the degree is read per entity", relation, loops)
		}
		if inSubPlan {
			t.Errorf("%s is read inside a sub-plan", relation)
		}
	})
	if scans == 0 {
		t.Error("the plan does not read the edges")
	}

	// What the plan reads is the same on every machine, whatever the load, so it is
	// what the test holds to: the buffers the query touches (measured by the server,
	// 4,200 on the reference run) stay in the thousands, and the edges are scanned a
	// fixed number of times and never once for each entity. A query per entity, or a
	// scan per entity, would be hundreds of thousands.
	var buffers float64
	if shared, ok := root["Shared Hit Blocks"].(float64); ok {
		buffers += shared
	}
	if read, ok := root["Shared Read Blocks"].(float64); ok {
		buffers += read
	}
	if buffers == 0 || buffers > 20000 {
		t.Errorf("the entity read touched %v buffers; want some, and under 20,000", buffers)
	}
	edgeScans := 0
	planNodes(root, false, func(n map[string]any, _ bool) {
		if n["Relation Name"] == "edges" {
			loops, _ := n["Actual Loops"].(float64)
			edgeScans += int(max(loops, 1))
		}
	})
	if edgeScans > 6 {
		t.Errorf("the edges are scanned %d times (workers included); want a fixed small number", edgeScans)
	}

	// The wall time is checked with a bound that a loaded machine and the race
	// detector do not reach: the reference run is about 0.3 s, and the old limit of
	// 0.5 s failed three times only because the machine was busy (0.54 to 0.65 s).
	// A per-entity query would take minutes, so 5 s still catches it. The exact
	// figure is logged.
	var took time.Duration
	var doc ledger.GraphDocument
	for attempt := 0; attempt < 2; attempt++ {
		start := time.Now()
		var err error
		doc, err = db.Graph(ctx, c.ID, 5000)
		took = time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		if took < 5*time.Second {
			break
		}
	}
	t.Logf("the graph of 50,000 entities and 100,000 edges took %v (%v buffers, %d edge scans)", took, buffers, edgeScans)
	if took >= 5*time.Second {
		t.Errorf("the graph of 50,000 entities and 100,000 edges took %v, want under 5 s", took)
	}
	if !doc.Truncated || doc.DroppedNodes != 45000 || len(doc.Nodes) != 5000 {
		t.Errorf("truncated=%v dropped=%d nodes=%d", doc.Truncated, doc.DroppedNodes, len(doc.Nodes))
	}
}

func TestTruncationKeepsTheHostOfACriticalFinding(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	// 300 well-linked accounts (a ring, two links each) and a quiet host.
	if _, err := db.Exec(ctx, `INSERT INTO entities (id, case_id, kind, key, display, attrs, first_seen, last_seen)
		SELECT md5('e' || n)::uuid, $1, 'account', 'acct' || n, 'acct' || n, '{}', now(), now() FROM generate_series(1, 300) n`, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO edges (id, case_id, src_entity_id, dst_entity_id, kind, certainty, first_seen, last_seen, count)
		SELECT md5('x' || n)::uuid, $1, md5('e' || n)::uuid, md5('e' || (n % 300 + 1))::uuid, 'logged_on_to', 'observed', now(), now(), 1
		FROM generate_series(1, 300) n`, c.ID); err != nil {
		t.Fatal(err)
	}
	critical := match("crit", 1, "quiet-host")
	critical.Severity = "critical"
	low := match("low", 2, "other-host")
	low.Severity = "low"
	linked := match("low2", 3, "linked-host")
	linked.Severity = "low"
	linked.Links = []ledger.EntityLink{{Entity: account("only-in-a-finding"), Role: "account"}}
	add(t, db, run.ID, critical, low, linked)

	const maxNodes = 12 // evidence + 3 findings + 8 entities
	doc, err := db.Graph(ctx, c.ID, maxNodes)
	if err != nil {
		t.Fatal(err)
	}
	has := map[string]bool{}
	for _, n := range doc.Nodes {
		if n.Kind == ledger.NodeEntity {
			has[n.Label] = true
		}
	}
	if !has["QUIET-HOST"] {
		t.Errorf("the host of a critical finding was dropped: %v", has)
	}
	if !has["ONLY-IN-A-FINDING"] && !has["only-in-a-finding"] {
		t.Errorf("an entity of a finding was dropped before a hub that no finding names: %v", has)
	}
	if !doc.Truncated || doc.DroppedNodes == 0 {
		t.Errorf("truncated=%v dropped=%d", doc.Truncated, doc.DroppedNodes)
	}
}
