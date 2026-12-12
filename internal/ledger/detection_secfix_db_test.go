package ledger_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

const maxUint64Text = "18446744073709551615"

func TestRecordIdsHoldTheFullUnsignedRange(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	_, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	var batch []ledger.DetectionMatch
	for _, id := range []uint64{18446744073709551615, 9007199254740993, 0, 1} {
		m := match("r1", 1, "FS01")
		m.RecordID = id
		m.HappenedAt = t0.Add(time.Duration(id%1000) * time.Second)
		m.Edges = []ledger.EdgeInput{{Src: ledger.EntityRef{Kind: ledger.EntityHost, Key: "fs01"}, Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "other"}, Kind: ledger.EdgeRanOn}}
		batch = append(batch, m)
	}
	res := add(t, db, run.ID, batch...)
	if res.NewMatches != 4 {
		t.Fatalf("result = %+v", res)
	}
	var findingID string
	if err := db.QueryRow(ctx, `SELECT id::text FROM findings`).Scan(&findingID); err != nil {
		t.Fatal(err)
	}
	items, _, err := db.OccurrencesPage(ctx, findingID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, o := range items {
		seen[o.RecordIDText] = true
		if fmt.Sprint(o.RecordID) != o.RecordIDText {
			t.Errorf("record id %d and text %q differ", o.RecordID, o.RecordIDText)
		}
	}
	for _, want := range []string{maxUint64Text, "9007199254740993", "0", "1"} {
		if !seen[want] {
			t.Errorf("record id %s was not stored exactly: %v", want, seen)
		}
	}
	// A retry with the same ids writes nothing twice, also at the top of the range.
	if res := add(t, db, run.ID, batch...); res.NewMatches != 0 || res.SkippedKnown != 4 {
		t.Errorf("retry = %+v", res)
	}
	// The column refuses what does not fit.
	for _, bad := range []string{"18446744073709551616", "-1"} {
		if _, err := db.Exec(ctx, `INSERT INTO graph_events (evidence_id, channel, record_id) VALUES ($1, 'x', `+bad+`)`, item.ID); err == nil || !strings.Contains(err.Error(), "graph_events_record_id_ck") {
			t.Errorf("record id %s: %v, want the range check to refuse it", bad, err)
		}
	}
}

func TestOutOfRangeEventIdsAreRejectedAndCounted(t *testing.T) {
	db := ledgertest.Open(t)
	_, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	good, bad, worse := match("r1", 1, "FS01"), match("r1", 2, "FS01"), match("r1", 3, "FS01")
	bad.EventID, worse.EventID = 70000, -5
	res := add(t, db, run.ID, good, bad, worse)
	if res.NewMatches != 1 || res.Rejected != 2 {
		t.Errorf("result = %+v, want 1 written and 2 rejected", res)
	}
	if n := count(t, db, `SELECT count(*) FROM detection_match_keys WHERE run_id = $1`, run.ID); n != 1 {
		t.Errorf("keys = %d, want 1", n)
	}
}

func TestEventTimesAreKeptOrClaimed(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	_, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	ok := match("r1", 1, "FS01")
	claimed := match("r1", 2, "FS01")
	claimed.HappenedAt = time.Time{}
	claimed.TimeAsClaimed = "2099-01-01T00:00:00Z"
	ancient := match("r1", 3, "FS01")
	ancient.HappenedAt = time.Date(1601, 1, 1, 0, 0, 0, 0, time.UTC) // the ledger clamps this itself
	future := match("r1", 4, "FS01")
	future.HappenedAt = time.Now().UTC().AddDate(5, 0, 0)
	long := match("r1", 5, "FS01")
	long.HappenedAt = time.Time{}
	long.TimeAsClaimed = strings.Repeat("9", 500)
	add(t, db, run.ID, ok, claimed, ancient, future, long)
	var firstSeen, lastSeen *time.Time
	if err := db.QueryRow(ctx, `SELECT first_seen, last_seen FROM findings`).Scan(&firstSeen, &lastSeen); err != nil {
		t.Fatal(err)
	}
	if firstSeen == nil || !firstSeen.Equal(ok.HappenedAt) || !lastSeen.Equal(ok.HappenedAt) {
		t.Errorf("finding times %v %v: only the event with a believable time counts", firstSeen, lastSeen)
	}
	rows, err := db.Query(ctx, `SELECT record_id::text, happened_at IS NULL, time_as_claimed FROM finding_occurrences ORDER BY record_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string][2]any{}
	for rows.Next() {
		var rec string
		var isNull bool
		var claim *string
		if err := rows.Scan(&rec, &isNull, &claim); err != nil {
			t.Fatal(err)
		}
		text := ""
		if claim != nil {
			text = *claim
		}
		got[rec] = [2]any{isNull, text}
	}
	if v := got["1"]; v[0] != false || v[1] != "" {
		t.Errorf("a good time: %v", v)
	}
	if v := got["2"]; v[0] != true || v[1] != "2099-01-01T00:00:00Z" {
		t.Errorf("a claimed time: %v", v)
	}
	if v := got["3"]; v[0] != true || !strings.HasPrefix(v[1].(string), "1601-01-01") {
		t.Errorf("an ancient time: %v", v)
	}
	if v := got["4"]; v[0] != true || v[1] == "" {
		t.Errorf("a future time: %v", v)
	}
	if v := got["5"]; v[0] != true || len(v[1].(string)) != 64 {
		t.Errorf("a long claimed text is cut to 64 bytes: %d", len(v[1].(string)))
	}
}

func lowerLimits(t *testing.T, l ledger.Limits) {
	t.Helper()
	ledger.SetLimitsForTest(t, l)
}

func TestEntityLimitOfARunKeepsFindingsAndSaysSo(t *testing.T) {
	db := ledgertest.Open(t)
	c, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	lowerLimits(t, ledger.Limits{NewEntitiesPerRun: 3, NewEdgesPerRun: 1000, EntitiesPerCase: 1000, FindingsPerRun: 1000})
	var batch []ledger.DetectionMatch
	for i := 1; i <= 10; i++ {
		m := match("r1", int64(i), fmt.Sprintf("host%02d", i))
		m.Links = []ledger.EntityLink{{Entity: account(fmt.Sprintf(`corp\u%02d`, i)), Role: "account"}}
		m.Edges = []ledger.EdgeInput{{Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: fmt.Sprintf(`corp\u%02d`, i)},
			Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: fmt.Sprintf("host%02d", i)}, Kind: ledger.EdgeLoggedOnTo}}
		batch = append(batch, m)
	}
	res := add(t, db, run.ID, batch...)
	if res.NewEntities != 3 || !res.GraphLimited || res.GraphLimit != 3 {
		t.Errorf("result = %+v, want 3 entities and the limit 3 reported", res)
	}
	if n := count(t, db, `SELECT count(*) FROM entities WHERE case_id = $1`, c.ID); n != 3 {
		t.Errorf("entities = %d, want 3", n)
	}
	if res.NewMatches != 10 {
		t.Errorf("matches written = %d, want all 10: findings continue", res.NewMatches)
	}
	if n := count(t, db, `SELECT sum(occurrence_count) FROM findings WHERE case_id = $1`, c.ID); n != 10 {
		t.Errorf("finding counts = %d, want 10", n)
	}
	if n := count(t, db, `SELECT count(*) FROM finding_occurrences WHERE case_id = $1`, c.ID); n != 10 {
		t.Errorf("occurrences = %d, want 10", n)
	}
	// An edge needs both entities.
	if n := count(t, db, `SELECT count(*) FROM edges WHERE case_id = $1`, c.ID); n > 1 {
		t.Errorf("edges = %d: an edge to a missing entity was written", n)
	}
	if n := count(t, db, `SELECT new_entities FROM detection_runs WHERE id = $1`, run.ID); n != 3 {
		t.Errorf("run counter new_entities = %d, want 3", n)
	}
	// A second batch makes no new entity but still records its finding counts.
	res2 := add(t, db, run.ID, match("r1", 50, "host01"), match("r1", 51, "hostnew"))
	if res2.NewEntities != 0 || !res2.GraphLimited || res2.NewMatches != 2 {
		t.Errorf("second = %+v", res2)
	}
}

func TestEdgeLimitOfARun(t *testing.T) {
	db := ledgertest.Open(t)
	c, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	lowerLimits(t, ledger.Limits{NewEntitiesPerRun: 1000, NewEdgesPerRun: 2, EntitiesPerCase: 1000, FindingsPerRun: 1000})
	var batch []ledger.DetectionMatch
	for i := 1; i <= 6; i++ {
		m := match("r1", int64(i), "FS01")
		a := fmt.Sprintf(`corp\u%02d`, i)
		m.Links = []ledger.EntityLink{{Entity: account(a), Role: "account"}}
		m.Edges = []ledger.EdgeInput{{Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: a}, Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "fs01"}, Kind: ledger.EdgeLoggedOnTo}}
		batch = append(batch, m)
	}
	res := add(t, db, run.ID, batch...)
	if res.ChangedEdges != 2 || !res.GraphLimited || res.GraphLimit != 2 {
		t.Errorf("result = %+v", res)
	}
	if n := count(t, db, `SELECT count(*) FROM edges WHERE case_id = $1`, c.ID); n != 2 {
		t.Errorf("edges = %d, want 2", n)
	}
	if n := count(t, db, `SELECT new_edges FROM detection_runs WHERE id = $1`, run.ID); n != 2 {
		t.Errorf("run counter new_edges = %d", n)
	}
	if res.NewMatches != 6 {
		t.Errorf("matches = %d, want 6", res.NewMatches)
	}
}

func TestEntityLimitOfACaseCountsEntitiesOfEarlierRuns(t *testing.T) {
	db := ledgertest.Open(t)
	c, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	lowerLimits(t, ledger.Limits{NewEntitiesPerRun: 1000, NewEdgesPerRun: 1000, EntitiesPerCase: 4, FindingsPerRun: 1000})
	var batch []ledger.DetectionMatch
	for i := 1; i <= 8; i++ {
		batch = append(batch, match("r1", int64(i), fmt.Sprintf("host%02d", i)))
	}
	res := add(t, db, run.ID, batch...)
	if res.NewEntities != 4 || !res.GraphLimited || res.GraphLimit != 4 {
		t.Errorf("result = %+v", res)
	}
	if n := count(t, db, `SELECT count(*) FROM entities WHERE case_id = $1`, c.ID); n != 4 {
		t.Errorf("entities = %d, want 4", n)
	}
	// Findings of hosts that could not be made have no host; they exist.
	if n := count(t, db, `SELECT count(*) FROM findings WHERE case_id = $1 AND host_entity_id IS NULL`, c.ID); n != 1 {
		t.Errorf("findings without a host = %d, want 1 (the four unmade hosts share one)", n)
	}
	if n := count(t, db, `SELECT sum(occurrence_count) FROM findings WHERE case_id = $1`, c.ID); n != 8 {
		t.Errorf("counts = %d, want 8", n)
	}
}

func TestFindingLimitOfARunSkipsTheMatchesOfNewFindings(t *testing.T) {
	db := ledgertest.Open(t)
	c, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	lowerLimits(t, ledger.Limits{NewEntitiesPerRun: 1000, NewEdgesPerRun: 1000, EntitiesPerCase: 1000, FindingsPerRun: 2})
	var batch []ledger.DetectionMatch
	for i := 1; i <= 5; i++ {
		batch = append(batch, match(fmt.Sprintf("rule%d", i), int64(i), "FS01"))
	}
	batch = append(batch, match("rule1", 6, "FS01"), match("rule5", 7, "FS01"))
	res := add(t, db, run.ID, batch...)
	if !res.FindingsLimited || res.NewFindings != 2 || res.DroppedByFindingLimit != 4 {
		t.Errorf("result = %+v, want 2 findings and 4 matches left out (rule3, rule4, rule5 twice)", res)
	}
	if n := count(t, db, `SELECT count(*) FROM findings WHERE run_id = $1`, run.ID); n != 2 {
		t.Errorf("findings = %d, want 2", n)
	}
	if n := count(t, db, `SELECT count(*) FROM detection_match_keys WHERE run_id = $1`, run.ID); n != 3 {
		t.Errorf("keys = %d, want 3: left-out matches write nothing, so a retry sees the same", n)
	}
	// The existing findings still count.
	res2 := add(t, db, run.ID, match("rule2", 20, "FS01"))
	if res2.NewMatches != 1 || res2.FindingsLimited {
		t.Errorf("second = %+v", res2)
	}
	if n := count(t, db, `SELECT finding_count FROM detection_runs WHERE id = $1`, run.ID); n != 2 {
		t.Errorf("run counter finding_count = %d", n)
	}
	_ = c
}

func TestHostMismatchAndTheSourceEndpoint(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, item := seedLog(t, db)
	// The log came from a collection of the endpoint "WS-ALPHA".
	endpoint, coll := ledger.NewID(), ledger.NewID()
	if _, err := db.Exec(ctx, `INSERT INTO endpoints (id, collector_client_id, hostname, os, first_seen_at, last_seen_at) VALUES ($1, 'C.1', 'WS-ALPHA', 'windows', now(), now())`, endpoint); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO collections (id, case_id, endpoint_id, profile, status, limits, requested_by, requested_at) VALUES ($1, $2, $3, 'triage', 'done', '{}', 'op', now())`, coll, c.ID, endpoint); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO collection_files (collection_id, key, original_path, status, evidence_id, at) VALUES ($1, 'k', 'p', 'stored', $2, now())`, coll, item.ID); err != nil {
		t.Fatal(err)
	}
	run := begin(t, db, item.ID)
	if run.SourceEndpoint != "WS-ALPHA" {
		t.Fatalf("source endpoint = %q", run.SourceEndpoint)
	}
	same, other := match("r1", 1, "ws-alpha"), match("r2", 2, "OTHERHOST")
	other.HostMismatch = true
	add(t, db, run.ID, same, other)
	var mismatchSame, mismatchOther bool
	if err := db.QueryRow(ctx, `SELECT host_mismatch FROM findings WHERE rule_id = 'r1'`).Scan(&mismatchSame); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `SELECT host_mismatch FROM findings WHERE rule_id = 'r2'`).Scan(&mismatchOther); err != nil {
		t.Fatal(err)
	}
	if mismatchSame || !mismatchOther {
		t.Errorf("host_mismatch = %v and %v, want false and true", mismatchSame, mismatchOther)
	}
	views, _, err := db.FindingsPage(ctx, c.ID, ledger.FindingsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	flags := map[string]bool{}
	for _, v := range views {
		flags[*v.RuleID] = v.HostMismatch
	}
	if flags["r1"] || !flags["r2"] {
		t.Errorf("view flags = %v", flags)
	}
	// A resumed run reports the same endpoint; an upload has none.
	if again := begin2(t, db, item.ID); again.SourceEndpoint != "WS-ALPHA" {
		t.Errorf("resumed source endpoint = %q", again.SourceEndpoint)
	}
	upload, _, err := db.AddEvidence(ctx, c.ID, meta("Upload.evtx"), "ee"+hashOf("upload " + c.ID)[2:], 1000)
	if err != nil {
		t.Fatal(err)
	}
	if r := begin(t, db, upload.ID); r.SourceEndpoint != "" {
		t.Errorf("an upload has source endpoint %q", r.SourceEndpoint)
	}
}

func begin2(t *testing.T, db *ledger.DB, evidenceID string) ledger.DetectionRun {
	t.Helper()
	run, _, err := db.BeginDetection(context.Background(), evidenceID, testEngine, testEngineV, testRules)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func TestEdgeCertaintyIsStoredAndObservedWins(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	_, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	edge := func(c string) ledger.EdgeInput {
		return ledger.EdgeInput{Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: "a"}, Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "fs01"}, Kind: ledger.EdgeLoggedOnTo, Certainty: c}
	}
	mk := func(record int64, c string) ledger.DetectionMatch {
		m := match("r1", record, "FS01")
		m.Links = []ledger.EntityLink{{Entity: account("a"), Role: "account"}}
		m.Edges = []ledger.EdgeInput{edge(c)}
		return m
	}
	add(t, db, run.ID, mk(1, "inferred"))
	var certainty string
	if err := db.QueryRow(ctx, `SELECT certainty FROM edges`).Scan(&certainty); err != nil || certainty != "inferred" {
		t.Fatalf("certainty = %q %v", certainty, err)
	}
	add(t, db, run.ID, mk(2, "observed"))
	if err := db.QueryRow(ctx, `SELECT certainty FROM edges`).Scan(&certainty); err != nil || certainty != "observed" {
		t.Errorf("after an observed event certainty = %q", certainty)
	}
	add(t, db, run.ID, mk(3, "inferred"))
	if err := db.QueryRow(ctx, `SELECT certainty FROM edges`).Scan(&certainty); err != nil || certainty != "observed" {
		t.Errorf("observed must not fall back: %q", certainty)
	}
	add(t, db, run.ID, mk(4, ""))
	if n := count(t, db, `SELECT count(*) FROM edges WHERE certainty = 'observed'`); n != 1 {
		t.Errorf("an empty certainty means observed")
	}
}

func TestTheFirstDisplayNameOfAnEntityStays(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	first := match("r1", 1, "FS01")
	add(t, db, run.ID, first)
	second := match("r1", 2, "FS01")
	second.Host = &ledger.EntityInput{Kind: ledger.EntityHost, Key: "fs01", Display: strings.Repeat(string(rune(0x202e)), 50000)}
	add(t, db, run.ID, second)
	var display string
	if err := db.QueryRow(ctx, `SELECT display FROM entities WHERE case_id = $1 AND key = 'fs01'`, c.ID).Scan(&display); err != nil {
		t.Fatal(err)
	}
	if display != "FS01" {
		t.Errorf("display = %q: a later form replaced the first", display)
	}
	// A hostile display on first sight is bounded.
	third := match("r1", 3, "x")
	third.Host = &ledger.EntityInput{Kind: ledger.EntityHost, Key: "huge", Display: strings.Repeat("é", 100000)}
	add(t, db, run.ID, third)
	if err := db.QueryRow(ctx, `SELECT display FROM entities WHERE case_id = $1 AND key = 'huge'`, c.ID).Scan(&display); err != nil {
		t.Fatal(err)
	}
	if len(display) > 512 || len(display) == 0 {
		t.Errorf("display is %d bytes", len(display))
	}
}

func TestARerunUnderANewRulesetKeepsTheOldFindingsAndAddsNew(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, item := seedLog(t, db)
	run1 := begin(t, db, item.ID)
	add(t, db, run1.ID, match("r1", 1, "FS01"), match("r2", 2, "FS01"))
	if err := db.FinishDetection(ctx, run1.ID, ledger.RunDone, "", nil); err != nil {
		t.Fatal(err)
	}
	run2, finished, err := db.BeginDetection(ctx, item.ID, testEngine, testEngineV, "sigma-newer")
	if err != nil || finished || run2.ID == run1.ID {
		t.Fatalf("second run = %+v %v %v", run2, finished, err)
	}
	add(t, db, run2.ID, match("r1", 1, "FS01"), match("r3", 3, "FS01"))
	if err := db.FinishDetection(ctx, run2.ID, ledger.RunDone, "", nil); err != nil {
		t.Fatal(err)
	}
	views, _, err := db.FindingsPage(ctx, c.ID, ledger.FindingsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 4 {
		t.Fatalf("findings = %d, want 2 old + 2 new", len(views))
	}
	byRuleset := map[string]int{}
	for _, v := range views {
		byRuleset[*v.RulesetVersion]++
	}
	if byRuleset[testRules] != 2 || byRuleset["sigma-newer"] != 2 {
		t.Errorf("by ruleset = %v", byRuleset)
	}
	refs := map[string]bool{}
	for _, v := range views {
		refs[*v.Ref] = true
	}
	if len(refs) != 4 {
		t.Errorf("refs are not unique: %v", refs)
	}
	// The entities are shared; nothing was deleted.
	if n := count(t, db, `SELECT count(*) FROM entities WHERE case_id = $1`, c.ID); n != 1 {
		t.Errorf("entities = %d, want 1 shared host", n)
	}
	// The older findings still hold their occurrences.
	if n := count(t, db, `SELECT count(*) FROM finding_occurrences o JOIN findings f ON f.id = o.finding_id WHERE f.run_id = $1`, run1.ID); n != 2 {
		t.Errorf("old occurrences = %d", n)
	}
}

func TestAFindingMustMatchItsKind(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	// A rule match without a run, and a manual finding with a run, are refused.
	_, err := db.Exec(ctx, `INSERT INTO findings (id, case_id, title, severity, certainty, summary, uncertainty_s, source, created_by, created_at, kind)
		VALUES ($1, $2, 't', 'low', 'observed', 's', 0, '{}', 'x', now(), 'rule_match')`, ledger.NewID(), c.ID)
	if err == nil || !strings.Contains(err.Error(), "findings_run_kind_ck") {
		t.Errorf("a rule_match finding without a run: %v, want findings_run_kind_ck to refuse it", err)
	}
}
