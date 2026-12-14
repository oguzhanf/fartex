package ledger_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

const (
	testEngine  = "chainsaw"
	testEngineV = "2.18.1"
	testRules   = "sigma-552f3fe"
)

var t0 = time.Date(2021, 6, 10, 21, 0, 0, 0, time.UTC)

// seedLog adds an evidence item that the sniff hook calls an event log.
func seedLog(t *testing.T, db *ledger.DB) (ledger.Case, ledger.EvidenceItem) {
	t.Helper()
	c, _ := seedCase(t, db)
	db.SetEvtxCheck(func(_ context.Context, hash string) (bool, error) { return strings.HasPrefix(hash, "ee"), nil })
	sha := "ee" + hashOf("log " + c.ID)[2:]
	item, created, err := db.AddEvidence(context.Background(), c.ID, meta("Security.evtx"), sha, 1000)
	if err != nil || !created {
		t.Fatalf("AddEvidence = %v %v", created, err)
	}
	return c, item
}

func host(name string) *ledger.EntityInput {
	return &ledger.EntityInput{Kind: ledger.EntityHost, Key: strings.ToLower(name), Display: strings.ToUpper(name)}
}

func account(key string) ledger.EntityInput {
	return ledger.EntityInput{Kind: ledger.EntityAccount, Key: key, Display: key, Attrs: map[string]any{"domain_unknown": true}}
}

func match(rule string, record int64, hostName string) ledger.DetectionMatch {
	return ledger.DetectionMatch{
		RuleID: rule, Title: "Rule " + rule, Severity: "high", Authors: []string{"Author A"},
		References: []string{"https://example.com/" + rule}, Tactics: []string{"execution"}, Techniques: []string{"T1059"},
		Channel: "Security", EventID: 4688, RecordID: uint64(record), HappenedAt: t0.Add(time.Duration(record) * time.Second),
		Host: host(hostName), Fields: map[string]string{"CommandLine": "cmd /c whoami"},
	}
}

func begin(t *testing.T, db *ledger.DB, evidenceID string) ledger.DetectionRun {
	t.Helper()
	run, finished, err := db.BeginDetection(context.Background(), evidenceID, testEngine, testEngineV, testRules)
	if err != nil || finished {
		t.Fatalf("BeginDetection = %+v finished=%v err=%v", run, finished, err)
	}
	return run
}

func add(t *testing.T, db *ledger.DB, runID string, matches ...ledger.DetectionMatch) ledger.AddMatchesResult {
	t.Helper()
	res, err := db.AddDetectionMatches(context.Background(), runID, matches, 50000)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestEventLogEvidenceQueuesADetectJobInTheSameTransaction(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, item := seedLog(t, db)
	if !item.EventLog {
		t.Error("the item is not marked as an event log")
	}
	if n := count(t, db, `SELECT count(*) FROM jobs WHERE kind = 'detect.evtx' AND status = 'queued' AND payload->>'evidence_id' = $1 AND case_id = $2`, item.ID, c.ID); n != 1 {
		t.Errorf("detect jobs = %d, want 1", n)
	}
	// The same content again queues nothing new.
	if _, created, err := db.AddEvidence(ctx, c.ID, meta("again.evtx"), item.SHA256, 1000); err != nil || created {
		t.Fatalf("duplicate add: %v %v", created, err)
	}
	if n := count(t, db, `SELECT count(*) FROM jobs WHERE kind = 'detect.evtx'`); n != 1 {
		t.Errorf("detect jobs after a duplicate add = %d, want 1", n)
	}
	// A file that is not an event log queues nothing, and its kind is not changed.
	other, created, err := db.AddEvidence(ctx, c.ID, meta("notes.txt"), hashOf("plain text"), 10)
	if err != nil || !created || other.EventLog || other.Kind != "file" {
		t.Fatalf("plain file: %+v %v %v", other, created, err)
	}
	if n := count(t, db, `SELECT count(*) FROM jobs WHERE kind = 'detect.evtx'`); n != 1 {
		t.Errorf("a plain file queued a detect job: %d", n)
	}
}

func TestAFailedSniffRollsBackTheEvidence(t *testing.T) {
	db := ledgertest.Open(t)
	c, _ := seedCase(t, db)
	db.SetEvtxCheck(func(context.Context, string) (bool, error) { return false, errors.New("the disk is unreadable") })
	if _, _, err := db.AddEvidence(context.Background(), c.ID, meta("x"), hashOf("x"), 1); err == nil {
		t.Fatal("the add succeeded although the file could not be read")
	}
	if n := count(t, db, `SELECT count(*) FROM evidence`); n != 0 {
		t.Errorf("evidence rows = %d, want 0", n)
	}
}

func TestMatchesBecomeOneFindingWithACountAndAnExactSample(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	if run.Status != "running" || run.CaseID != c.ID {
		t.Fatalf("run = %+v", run)
	}
	var batch []ledger.DetectionMatch
	for i := int64(1); i <= 300; i++ {
		batch = append(batch, match("r1", i, "FS01"))
	}
	res := add(t, db, run.ID, batch...)
	if res.NewMatches != 300 || res.NewFindings != 1 {
		t.Fatalf("result = %+v", res)
	}
	var occurrences, total int64
	var ref, title, certainty, createdBy, summary string
	err := db.QueryRow(ctx, `SELECT ref, title, certainty, created_by, summary, occurrence_count, (SELECT count(*) FROM finding_occurrences o WHERE o.finding_id = f.id)
	                          FROM findings f WHERE case_id = $1`, c.ID).Scan(&ref, &title, &certainty, &createdBy, &summary, &total, &occurrences)
	if err != nil {
		t.Fatal(err)
	}
	if ref != "F-0001" || title != "Rule r1" || certainty != "observed" || createdBy != "detect" || !strings.HasPrefix(summary, "Rule matched: ") {
		t.Errorf("finding = %q %q %q %q %q", ref, title, certainty, createdBy, summary)
	}
	if total != 300 || occurrences != int64(ledger.MaxOccurrencesPerFinding) {
		t.Errorf("count = %d occurrences = %d, want 300 and %d", total, occurrences, ledger.MaxOccurrencesPerFinding)
	}
	// The M1a link from a finding to its evidence exists.
	if n := count0(t, db, `SELECT count(*) FROM finding_evidence WHERE evidence_id = $1`, item.ID); n != 1 {
		t.Errorf("finding_evidence rows = %d", n)
	}
	// A second rule and another host give separate findings with the next refs.
	add(t, db, run.ID, match("r2", 1, "FS01"), match("r1", 1000, "WS07"))
	if n := count0(t, db, `SELECT count(*) FROM findings WHERE case_id = $1`, c.ID); n != 3 {
		t.Errorf("findings = %d, want 3", n)
	}
	if n := count0(t, db, `SELECT count(DISTINCT ref) FROM findings WHERE case_id = $1 AND ref IN ('F-0001','F-0002','F-0003')`, c.ID); n != 3 {
		t.Errorf("refs are not F-0001 to F-0003")
	}
}

// count0 is count for queries whose result column is not named count.
func count0(t *testing.T, db *ledger.DB, query string, args ...any) int {
	return count(t, db, query, args...)
}

// Review Focus 3: 100,000 matches of one rule on one host are one finding.
func TestAHundredThousandMatchesAreOneFinding(t *testing.T) {
	if testing.Short() {
		t.Skip("long")
	}
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	started := time.Now()
	for start := int64(1); start <= 100000; start += 500 {
		var batch []ledger.DetectionMatch
		for i := start; i < start+500; i++ {
			batch = append(batch, match("hot", i, "FS01"))
		}
		if _, err := db.AddDetectionMatches(ctx, run.ID, batch, 200000); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("100,000 matches took %v", time.Since(started))
	if n := count(t, db, `SELECT count(*) FROM findings WHERE case_id = $1`, c.ID); n != 1 {
		t.Fatalf("findings = %d, want 1", n)
	}
	var total int64
	if err := db.QueryRow(ctx, `SELECT occurrence_count FROM findings WHERE case_id = $1`, c.ID).Scan(&total); err != nil || total != 100000 {
		t.Fatalf("count = %d, %v", total, err)
	}
	if n := count(t, db, `SELECT count(*) FROM finding_occurrences`); n != ledger.MaxOccurrencesPerFinding {
		t.Errorf("occurrences = %d, want %d", n, ledger.MaxOccurrencesPerFinding)
	}
	// The case events stay few: one recorded, and one update per batch at most.
	if n := count(t, db, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = 'finding.recorded'`, c.ID); n != 1 {
		t.Errorf("finding.recorded events = %d, want 1", n)
	}
	if n := count(t, db, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = 'finding.updated'`, c.ID); n > 200 {
		t.Errorf("finding.updated events = %d, want at most one per batch", n)
	}
}

func TestRepeatedBatchesAndAKillBetweenBatchesAddNothingTwice(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	_, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	var all []ledger.DetectionMatch
	for i := int64(1); i <= 40; i++ {
		m := match("r1", i, "FS01")
		m.Links = []ledger.EntityLink{{Entity: account(fmt.Sprintf("user%d", i%5)), Role: "account"}}
		m.Edges = []ledger.EdgeInput{{Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: fmt.Sprintf("user%d", i%5)},
			Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "fs01"}, Kind: ledger.EdgeLoggedOnTo}}
		all = append(all, m)
	}
	snapshot := func() string {
		var out string
		for _, q := range []string{
			`SELECT count(*) FROM findings`, `SELECT coalesce(sum(occurrence_count),0) FROM findings`, `SELECT count(*) FROM finding_occurrences`,
			`SELECT count(*) FROM entities`, `SELECT count(*) FROM edges`, `SELECT coalesce(sum(count),0) FROM edges`,
			`SELECT count(*) FROM edge_sources`, `SELECT count(*) FROM finding_entities`, `SELECT count(*) FROM graph_events`,
			`SELECT count(*) FROM detection_match_keys`,
		} {
			out += fmt.Sprintf("%d,", count(t, db, q))
		}
		return out
	}
	// The first attempt writes two batches, then the worker is killed.
	add(t, db, run.ID, all[:20]...)
	add(t, db, run.ID, all[20:30]...)
	partial := snapshot()
	// The retry begins the same run again and sends everything again, in another order.
	again, finished, err := db.BeginDetection(ctx, item.ID, testEngine, testEngineV, testRules)
	if err != nil || finished || again.ID != run.ID {
		t.Fatalf("retry begin = %+v %v %v", again, finished, err)
	}
	reordered := append(append([]ledger.DetectionMatch{}, all[25:]...), all[:25]...)
	res := add(t, db, run.ID, reordered[:15]...)
	add(t, db, run.ID, reordered[15:]...)
	if res.SkippedKnown == 0 {
		t.Errorf("the retry skipped nothing: %+v", res)
	}
	whole := snapshot()
	// A clean run of the same input in a second case gives the same numbers.
	db2 := ledgertest.Open(t)
	_, item2 := seedLog(t, db2)
	run2 := begin(t, db2, item2.ID)
	add(t, db2, run2.ID, all...)
	snapshot2 := func() string {
		var out string
		for _, q := range []string{
			`SELECT count(*) FROM findings`, `SELECT coalesce(sum(occurrence_count),0) FROM findings`, `SELECT count(*) FROM finding_occurrences`,
			`SELECT count(*) FROM entities`, `SELECT count(*) FROM edges`, `SELECT coalesce(sum(count),0) FROM edges`,
			`SELECT count(*) FROM edge_sources`, `SELECT count(*) FROM finding_entities`, `SELECT count(*) FROM graph_events`,
			`SELECT count(*) FROM detection_match_keys`,
		} {
			out += fmt.Sprintf("%d,", count(t, db2, q))
		}
		return out
	}()
	if whole != snapshot2 {
		t.Errorf("killed and retried = %s\nclean run          = %s\n(after the kill: %s)", whole, snapshot2, partial)
	}
	// Sending everything once more changes nothing.
	add(t, db, run.ID, all...)
	if snapshot() != whole {
		t.Errorf("a repeat changed the rows: %s vs %s", snapshot(), whole)
	}
}

func TestFinishAndTheSecondRunWithTheSameVersions(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	m := match("r1", 1, "FS01")
	m.Links = []ledger.EntityLink{{Entity: account("alice"), Role: "account"}}
	m.Edges = []ledger.EdgeInput{{Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: "alice"}, Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "fs01"}, Kind: ledger.EdgeLoggedOnTo}}
	add(t, db, run.ID, m, match("r1", 2, "FS01"), match("r2", 2, "FS01"))
	if err := db.FinishDetection(ctx, run.ID, ledger.RunDone, "", map[string]any{"detections": 3}); err != nil {
		t.Fatal(err)
	}
	var status string
	var matched int
	if err := db.QueryRow(ctx, `SELECT status, matched_events FROM detection_runs WHERE id = $1`, run.ID).Scan(&status, &matched); err != nil {
		t.Fatal(err)
	}
	if status != "done" || matched != 2 {
		t.Errorf("run = %s with %d matched events; one event under two rules counts once, so 2", status, matched)
	}
	// Same versions again: nothing to do, nothing new.
	again, finished, err := db.BeginDetection(ctx, item.ID, testEngine, testEngineV, testRules)
	if err != nil || !finished || again.ID != run.ID {
		t.Fatalf("second begin = %+v finished=%v %v", again, finished, err)
	}
	if n := count(t, db, `SELECT count(*) FROM detection_runs`); n != 1 {
		t.Errorf("runs = %d", n)
	}
	// A new ruleset is a new run. The old findings stay, and the graph does not count the event twice.
	run2, finished, err := db.BeginDetection(ctx, item.ID, testEngine, testEngineV, "sigma-newer")
	if err != nil || finished || run2.ID == run.ID {
		t.Fatalf("new ruleset begin = %+v %v %v", run2, finished, err)
	}
	var edgeCount int
	if err := db.QueryRow(ctx, `SELECT count FROM edges`).Scan(&edgeCount); err != nil || edgeCount != 1 {
		t.Fatalf("edge count = %d %v", edgeCount, err)
	}
	add(t, db, run2.ID, m, match("r3", 5, "FS01"))
	if n := count(t, db, `SELECT count(*) FROM findings WHERE case_id = $1`, c.ID); n != 4 {
		t.Errorf("findings = %d, want 2 old + 2 new", n)
	}
	if err := db.QueryRow(ctx, `SELECT count FROM edges`).Scan(&edgeCount); err != nil || edgeCount != 1 {
		t.Errorf("the same event in a second run counted again: edge count = %d", edgeCount)
	}
	if n := count(t, db, `SELECT count(DISTINCT run_id) FROM findings WHERE case_id = $1`, c.ID); n != 2 {
		t.Errorf("the findings should belong to two runs")
	}
}

func TestM4AssertionDetectionRules(t *testing.T) {
	r := ledgertest.OpenRoles(t)
	c, item := seedLog(t, r.Owner)
	run := begin(t, r.Detect, item.ID)
	first := match("first", 7, "FS01")
	first.Links = []ledger.EntityLink{{Entity: account("alice"), Role: "account"}}
	first.Edges = []ledger.EdgeInput{{Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: "alice"},
		Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "fs01"}, Kind: ledger.EdgeLoggedOnTo}}
	second := first
	second.RuleID = "second"
	second.Links = append(second.Links, ledger.EntityLink{Entity: account("bob"), Role: "account"})
	another := first.Edges[0]
	another.Src.Key = "bob"
	second.Edges = append(second.Edges, another)
	add(t, r.Detect, run.ID, first, second)
	if err := r.Detect.FinishDetection(t.Context(), run.ID, "done", "", nil); err != nil {
		t.Fatal(err)
	}
	next, _, err := r.Detect.BeginDetection(t.Context(), item.ID, testEngine, testEngineV, "new")
	if err != nil {
		t.Fatal(err)
	}
	add(t, r.Detect, next.ID, first)
	add(t, r.Detect, next.ID, first)
	for _, check := range []struct {
		rule, version string
		want          int
	}{{"first", testRules, 1}, {"second", testRules, 2}, {"first", "new", 1}} {
		if got := count(t, r.Owner, `SELECT count(*) FROM graph_assertions WHERE case_id=$1
			AND body#>>'{Reason,RuleID}'=$2 AND body#>>'{Reason,Version}'=$3 AND body#>>'{Evidence,0,Locator}'='Security:7'`,
			c.ID, check.rule, check.version); got != check.want {
			t.Errorf("%s at %s has %d assertions, want %d", check.rule, check.version, got, check.want)
		}
	}
	if n := count(t, r.Owner, `SELECT count(*) FROM graph_events WHERE evidence_id=$1`, item.ID); n != 1 {
		t.Errorf("legacy event count = %d, want 1", n)
	}
	first.RecordID++
	first.Edges[0].Certainty = "unsupported"
	if _, err := r.Detect.AddDetectionMatches(t.Context(), next.ID, []ledger.DetectionMatch{first}, 50000); err == nil {
		t.Fatal("invalid certainty accepted")
	}
}

func TestM4AssertionOnlyEdgesPreserveRunBudget(t *testing.T) {
	db := ledgertest.Open(t)
	c, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	lowerLimits(t, ledger.Limits{NewEntitiesPerRun: 100, NewEdgesPerRun: 1, EntitiesPerCase: 100, FindingsPerRun: 100})
	logon := func(rule string, record int64, user string) ledger.DetectionMatch {
		m := match(rule, record, "FS01")
		m.Links = []ledger.EntityLink{{Entity: account(user), Role: "account"}}
		m.Edges = []ledger.EdgeInput{{Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: user},
			Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "fs01"}, Kind: ledger.EdgeLoggedOnTo}}
		return m
	}
	// The first rule names no relation. Later rules cite the same native
	// record without adding another event to the legacy aggregate.
	add(t, db, run.ID, match("first", 7, "FS01"), logon("second", 7, "alice"))
	if n := count(t, db, `SELECT new_edges FROM detection_runs WHERE id=$1`, run.ID); n != 0 {
		t.Errorf("assertion alone charged %d legacy edges", n)
	}
	if res := add(t, db, run.ID, logon("new", 8, "bob")); res.GraphLimited || res.ChangedEdges != 1 {
		t.Errorf("first aggregate edge should fit: %+v", res)
	}
	if res := add(t, db, run.ID, logon("third", 7, "alice")); res.GraphLimited || res.ChangedEdges != 0 {
		t.Errorf("another citation at the limit should fit: %+v", res)
	}
	if n := count(t, db, `SELECT count(*) FROM graph_assertions WHERE case_id=$1`, c.ID); n != 3 {
		t.Errorf("got %d assertions, want 3", n)
	}
	if n := count(t, db, `SELECT count(*) FROM edges WHERE case_id=$1`, c.ID); n != 1 {
		t.Errorf("got %d legacy edges, want 1", n)
	}
}

func TestM4AssertionDetectionSources(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	c, item := seedLog(t, roles.Owner)
	run := begin(t, roles.Detect, item.ID)
	const total = ledger.MaxOccurrencesPerFinding + 1
	var matches []ledger.DetectionMatch
	for i := 1; i <= total; i++ {
		m := match("rule", int64(i), "FS01")
		m.Links = []ledger.EntityLink{{Entity: account("alice"), Role: "account"}}
		m.Edges = []ledger.EdgeInput{{
			Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: "alice"},
			Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "fs01"}, Kind: ledger.EdgeLoggedOnTo,
		}}
		if i == total {
			m.Edges[0].Certainty = "inferred"
		}
		matches = append(matches, m)
	}
	add(t, roles.Detect, run.ID, matches...)
	add(t, roles.Detect, run.ID, matches...)
	if n := count(t, roles.Owner, `SELECT count(*) FROM graph_assertions WHERE case_id=$1`, c.ID); n != total {
		t.Fatalf("stored %d source assertions, want %d", n, total)
	}
	var id string
	if err := roles.Owner.QueryRow(t.Context(), `SELECT assertion_id FROM graph_assertions WHERE case_id=$1 AND body->>'Certainty'='inferred'`, c.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	got, err := roles.API.ReadAssertion(t.Context(), c.ID, c.CreatedBy, id, 0)
	if err != nil || got.Certainty != "inferred" || got.Reason == nil || got.Reason.Version != testRules ||
		len(got.Evidence) != 1 || got.Evidence[0].EvidenceID != item.ID || got.Evidence[0].Locator != fmt.Sprintf("Security:%d", total) {
		t.Fatalf("last source = %+v, %v", got, err)
	}
	if err := roles.Detect.FinishDetection(t.Context(), run.ID, "done", "", nil); err != nil {
		t.Fatal(err)
	}
	for rev, status := range map[ledger.GraphRevision]string{got.Revision - 1: "running", got.Revision: "running", got.Revision + 1: "done"} {
		view, err := roles.API.GraphAt(t.Context(), c.ID, c.CreatedBy, rev)
		if err != nil {
			t.Fatal(err)
		}
		var actual string
		for _, node := range view.Nodes {
			if node.ID == "evidence:"+item.ID {
				actual = node.Status
			}
		}
		if actual != status {
			t.Errorf("revision %d detection state = %q, want %q", rev, actual, status)
		}
	}
}

func TestEntitiesAndEdgesAreSharedAcrossMatches(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	mk := func(rule string, record int64) ledger.DetectionMatch {
		m := match(rule, record, "FS01")
		m.Links = []ledger.EntityLink{{Entity: account(`corp\alice`), Role: "account"}}
		m.Edges = []ledger.EdgeInput{{Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: `corp\alice`}, Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "fs01"}, Kind: ledger.EdgeLoggedOnTo}}
		return m
	}
	var batch []ledger.DetectionMatch
	for i := int64(1); i <= 25; i++ {
		batch = append(batch, mk("r1", i))
	}
	batch = append(batch, mk("r2", 1)) // the same event under a second rule
	res := add(t, db, run.ID, batch...)
	if n := count(t, db, `SELECT count(*) FROM entities WHERE case_id = $1`, c.ID); n != 2 {
		t.Errorf("entities = %d, want 2 (host and account)", n)
	}
	var edges, sources int
	var edgeCount int64
	if err := db.QueryRow(ctx, `SELECT count(*), sum(count) FROM edges`).Scan(&edges, &edgeCount); err != nil {
		t.Fatal(err)
	}
	if edges != 1 || edgeCount != 25 {
		t.Errorf("edges = %d with count %d; 25 events, one of them under two rules, count 25", edges, edgeCount)
	}
	sources = count(t, db, `SELECT count(*) FROM edge_sources`)
	if sources != ledger.MaxEdgeSources {
		t.Errorf("edge sources = %d, want %d", sources, ledger.MaxEdgeSources)
	}
	if n := count(t, db, `SELECT count(*) FROM finding_entities`); n != 4 {
		t.Errorf("finding_entities = %d, want 2 findings x (host, account)", n)
	}
	if res.NewFindings != 2 || res.NewEntities != 2 || res.ChangedEdges != 1 {
		t.Errorf("result = %+v", res)
	}
	// Events: one graph.updated for the batch, one finding.recorded per finding.
	if n := count(t, db, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = 'graph.updated'`, c.ID); n != 1 {
		t.Errorf("graph.updated events = %d, want 1", n)
	}
	if n := count(t, db, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = 'finding.recorded'`, c.ID); n != 2 {
		t.Errorf("finding.recorded events = %d, want 2", n)
	}
	// A batch that changes nothing writes no event.
	before := count(t, db, `SELECT count(*) FROM case_events WHERE case_id = $1`, c.ID)
	add(t, db, run.ID, batch...)
	if after := count(t, db, `SELECT count(*) FROM case_events WHERE case_id = $1`, c.ID); after != before {
		t.Errorf("a repeat wrote %d events", after-before)
	}
}

func TestTheEventLimitHoldsAcrossARetry(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	_, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	var first, second []ledger.DetectionMatch
	for i := int64(1); i <= 6; i++ {
		first = append(first, match("r1", i, "FS01"))
	}
	for i := int64(4); i <= 12; i++ { // overlaps in 4 to 6, then new events
		second = append(second, match("r1", i, "FS01"))
	}
	if res, err := db.AddDetectionMatches(ctx, run.ID, first, 8); err != nil || res.Limited || res.NewMatches != 6 {
		t.Fatalf("first = %+v %v", res, err)
	}
	res, err := db.AddDetectionMatches(ctx, run.ID, second, 8)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Limited || res.NewMatches != 2 || res.DroppedByLimit != 4 {
		t.Errorf("second = %+v, want 2 new events (7 and 8) and 4 dropped", res)
	}
	var matched int
	_ = db.QueryRow(ctx, `SELECT matched_events FROM detection_runs WHERE id = $1`, run.ID).Scan(&matched)
	if matched != 8 {
		t.Errorf("matched events = %d, want 8", matched)
	}
	if n := count(t, db, `SELECT count(DISTINCT record_id) FROM detection_match_keys WHERE run_id = $1`, run.ID); n != 8 {
		t.Errorf("distinct events = %d, want 8", n)
	}
}

func TestFindingsAndOccurrencesAreProtected(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	_, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	add(t, db, run.ID, match("r1", 1, "FS01"))
	for name, query := range map[string]string{
		"title":               `UPDATE findings SET title = 'x'`,
		"rule":                `UPDATE findings SET rule_id = 'x'`,
		"severity":            `UPDATE findings SET severity = 'low'`,
		"delete finding":      `DELETE FROM findings`,
		"truncate findings":   `TRUNCATE findings CASCADE`,
		"update occurrence":   `UPDATE finding_occurrences SET record_id = 7`,
		"delete occurrence":   `DELETE FROM finding_occurrences`,
		"truncate occurrence": `TRUNCATE finding_occurrences`,
	} {
		if _, err := db.Exec(ctx, query); err == nil {
			t.Errorf("%s: the change was accepted", name)
		}
	}
	// The count and the times may change.
	if _, err := db.Exec(ctx, `UPDATE findings SET occurrence_count = occurrence_count + 1, last_seen = now()`); err != nil {
		t.Errorf("a change of the count was refused: %v", err)
	}
}

func TestPoisonDetectJobEndsTheRunFailed(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, item := seedLog(t, db)
	ledger.MaxJobAttempts, ledger.JobVisibilityTimeout = 2, 50*time.Millisecond
	t.Cleanup(func() { ledger.MaxJobAttempts, ledger.JobVisibilityTimeout = 20, 45*time.Second })
	if err := db.SetDetectVersions(ctx, testEngine, testEngineV, testRules); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		job, err := db.ClaimJob(ctx, []string{ledger.JobDetect}, "w1")
		if err != nil || job == nil {
			t.Fatalf("claim %d = %v %v", i, job, err)
		}
		if i == 0 {
			begin(t, db, item.ID)
		}
		time.Sleep(100 * time.Millisecond)
	}
	job, err := db.ClaimJob(ctx, []string{ledger.JobDetect}, "w2")
	if err != nil || job != nil {
		t.Fatalf("a job that ran out of attempts was claimed again: %v %v", job, err)
	}
	var status, message string
	if err := db.QueryRow(ctx, `SELECT status, message FROM detection_runs WHERE evidence_id = $1`, item.ID).Scan(&status, &message); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || message != ledger.MessageDetectJobExhausted {
		t.Errorf("run = %q %q", status, message)
	}
	if n := count(t, db, `SELECT count(*) FROM jobs WHERE kind = 'detect.evtx' AND status = 'failed'`); n != 1 {
		t.Errorf("failed jobs = %d", n)
	}
	if n := count(t, db, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = 'detection.updated'`, c.ID); n < 1 {
		t.Errorf("no detection.updated event")
	}
}

func TestFailDetectJobEndsJobAndRunTogether(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	_, item := seedLog(t, db)
	if err := db.SetDetectVersions(ctx, testEngine, testEngineV, testRules); err != nil {
		t.Fatal(err)
	}
	job, err := db.ClaimJob(ctx, []string{ledger.JobDetect}, "w1")
	if err != nil || job == nil {
		t.Fatal(job, err)
	}
	run := begin(t, db, item.ID)
	if err := db.FailDetectJob(ctx, job.ID, "w1", "the job failed", "This file is not a Windows event log, so it was not analysed."); err != nil {
		t.Fatal(err)
	}
	var status, message string
	_ = db.QueryRow(ctx, `SELECT status, message FROM detection_runs WHERE id = $1`, run.ID).Scan(&status, &message)
	if status != "failed" || !strings.Contains(message, "not a Windows event log") {
		t.Errorf("run = %q %q", status, message)
	}
	// A failed run is run again when the analyst asks.
	res, err := db.AnalyseEvidence(ctx, item.ID, "operator")
	if err != nil || !res.Queued {
		t.Fatalf("AnalyseEvidence after a failure = %+v %v", res, err)
	}
	again := begin(t, db, item.ID)
	if again.ID != run.ID || again.Message != "" {
		t.Errorf("the failed run was not reset: %+v", again)
	}
}

func TestAnalyseEvidenceRules(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, item := seedLog(t, db)
	// A job is already queued: no second one.
	res, err := db.AnalyseEvidence(ctx, item.ID, "operator")
	if err != nil || res.Queued || res.Message == "" {
		t.Fatalf("with a job queued: %+v %v", res, err)
	}
	if n := count(t, db, `SELECT count(*) FROM jobs WHERE kind = 'detect.evtx'`); n != 1 {
		t.Errorf("jobs = %d", n)
	}
	// Finish the first analysis.
	if err := db.SetDetectVersions(ctx, testEngine, testEngineV, testRules); err != nil {
		t.Fatal(err)
	}
	job, _ := db.ClaimJob(ctx, []string{ledger.JobDetect}, "w")
	run := begin(t, db, item.ID)
	if err := db.FinishDetection(ctx, run.ID, ledger.RunDone, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := db.CompleteJob(ctx, job.ID, "w"); err != nil {
		t.Fatal(err)
	}
	res, err = db.AnalyseEvidence(ctx, item.ID, "operator")
	if err != nil || res.Queued || res.Message == "" {
		t.Fatalf("after a done run with the same versions: %+v %v", res, err)
	}
	// A new ruleset: the analyst can ask again.
	if err := db.SetDetectVersions(ctx, testEngine, testEngineV, "sigma-newer"); err != nil {
		t.Fatal(err)
	}
	res, err = db.AnalyseEvidence(ctx, item.ID, "operator")
	if err != nil || !res.Queued {
		t.Fatalf("after a ruleset change: %+v %v", res, err)
	}
	if n := count(t, db, `SELECT count(*) FROM audit_log WHERE action = 'detection.requested' AND object_id = $1`, item.ID); n != 1 {
		t.Errorf("audit rows = %d", n)
	}
	// Not an event log: a plain error. An old item that is one gets marked and queued.
	plain, _, _ := db.AddEvidence(ctx, c.ID, meta("a.txt"), hashOf("plain"), 5)
	if _, err := db.AnalyseEvidence(ctx, plain.ID, "operator"); !errors.Is(err, ledger.ErrNotEventLog) {
		t.Errorf("a plain file: %v", err)
	}
	if _, err := db.AnalyseEvidence(ctx, ledger.NewID(), "operator"); !errors.Is(err, ledger.ErrNotFound) {
		t.Errorf("an unknown item: %v", err)
	}
	old, _, _ := db.AddEvidence(ctx, c.ID, meta("old.evtx"), hashOf("old log"), 5)
	db.SetEvtxCheck(func(context.Context, string) (bool, error) { return true, nil })
	res, err = db.AnalyseEvidence(ctx, old.ID, "operator")
	if err != nil || !res.Queued {
		t.Fatalf("an old item that is a log: %+v %v", res, err)
	}
	if got, _ := db.GetEvidence(ctx, old.ID); !got.EventLog {
		t.Error("the old item was not marked as an event log")
	}
}
