package ledger_test

import (
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestEventLimitDoesNotConsumeFindingSlot(t *testing.T) {
	db := ledgertest.Open(t)
	_, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	lowerLimits(t, ledger.Limits{NewEntitiesPerRun: 10, NewEdgesPerRun: 10, EntitiesPerCase: 10, FindingsPerRun: 2})
	add(t, db, run.ID, match("first", 1, "fixture"))

	// One event already fills the event budget. The rejected event must
	// leave the last finding slot available for another rule on event 1.
	batch := []ledger.DetectionMatch{match("excluded", 2, "fixture"), match("second", 1, "fixture")}
	got, err := db.AddDetectionMatches(t.Context(), run.ID, batch, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.NewMatches != 1 || got.NewFindings != 1 || got.DroppedByLimit != 1 || !got.Limited ||
		got.FindingsLimited || got.DroppedByFindingLimit != 0 {
		t.Fatalf("expected only the new event to be excluded, got %+v", got)
	}
	if n := count(t, db, `SELECT count(*) FROM findings WHERE run_id = $1 AND rule_id = 'second'`, run.ID); n != 1 {
		t.Fatal("missing finding for the second rule on the existing event")
	}
	retry, err := db.AddDetectionMatches(t.Context(), run.ID, batch, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Both limits are full now. Attribute the first rejection to findings as before.
	if retry.SkippedKnown != 1 || retry.NewMatches != 0 || retry.DroppedByFindingLimit != 1 || retry.DroppedByLimit != 0 {
		t.Fatalf("unexpected retry counters: %+v", retry)
	}
}

func TestFindingLimitDoesNotConsumeEventSlot(t *testing.T) {
	db := ledgertest.Open(t)
	_, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	lowerLimits(t, ledger.Limits{NewEntitiesPerRun: 10, NewEdgesPerRun: 10, EntitiesPerCase: 10, FindingsPerRun: 1})
	add(t, db, run.ID, match("first", 1, "fixture"))
	batch := []ledger.DetectionMatch{match("excluded", 2, "fixture"), match("first", 3, "fixture")}
	for attempt := 0; attempt < 2; attempt++ {
		got, err := db.AddDetectionMatches(t.Context(), run.ID, batch, 2)
		if err != nil {
			t.Fatal(err)
		}
		if got.NewMatches != 1-attempt || got.SkippedKnown != attempt || got.NewFindings != 0 ||
			got.DroppedByLimit != 0 || got.Limited || !got.FindingsLimited || got.DroppedByFindingLimit != 1 {
			t.Fatalf("attempt %d: expected only the new rule to be excluded, got %+v", attempt, got)
		}
	}
}

func TestUnresolvedHostsShareFindingSlot(t *testing.T) {
	db := ledgertest.Open(t)
	_, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	lowerLimits(t, ledger.Limits{NewEntitiesPerRun: 1, NewEdgesPerRun: 10, EntitiesPerCase: 10, FindingsPerRun: 2})
	batch := []ledger.DetectionMatch{match("first", 1, "a"), match("first", 2, "b"), match("first", 3, "c")}
	got := add(t, db, run.ID, batch...)
	if got.NewMatches != 3 || got.NewFindings != 2 || got.FindingsLimited || got.NewEntities != 1 || !got.GraphLimited {
		t.Fatalf("expected two findings for three matches, got %+v", got)
	}
	retry := add(t, db, run.ID, batch...)
	if retry.SkippedKnown != 3 || retry.NewMatches != 0 || retry.FindingsLimited {
		t.Fatalf("replay of accepted matches: %+v", retry)
	}
	next := add(t, db, run.ID, match("first", 4, "d"), match("excluded", 5, "e"))
	if next.NewMatches != 1 || next.NewFindings != 0 || next.DroppedByFindingLimit != 1 {
		t.Fatalf("expected only the existing hostless finding to grow, got %+v", next)
	}
	if n := count(t, db, `SELECT occurrence_count FROM findings WHERE run_id = $1 AND host_entity_id IS NULL`, run.ID); n != 3 {
		t.Fatalf("hostless occurrence count = %d, want 3", n)
	}
}

func TestFindingRetryPreservesEntityAllocation(t *testing.T) {
	db := ledgertest.Open(t)
	c, item := seedLog(t, db)
	run := begin(t, db, item.ID)
	lowerLimits(t, ledger.Limits{NewEntitiesPerRun: 10, NewEdgesPerRun: 10, EntitiesPerCase: 2, FindingsPerRun: 3})
	seed := match("seed", 1, "z")
	add(t, db, run.ID, seed)

	// Of the two initially admitted hosts, m sorts before n. Reconsidering
	// a can extend the hostless finding but must not take m's slot. Existing
	// host z still requires a separate finding for this rule, so it is omitted.
	batch := []ledger.DetectionMatch{
		match("next", 2, "n"), match("next", 3, "m"),
		match("next", 4, "a"), match("next", 5, "z"),
	}
	for attempt := 0; attempt < 2; attempt++ {
		got := add(t, db, run.ID, batch...)
		if got.NewMatches != 3*(1-attempt) || got.SkippedKnown != 3*attempt ||
			got.NewEntities != 1-attempt || got.NewFindings != 2*(1-attempt) || got.DroppedByFindingLimit != 1 {
			t.Fatalf("attempt %d: unexpected allocation %+v", attempt, got)
		}
		if n := count(t, db, `SELECT count(*) FROM entities WHERE case_id = $1`, c.ID); n != 2 {
			t.Fatalf("entity count = %d, want 2", n)
		}
		if n := count(t, db, `SELECT count(*) FROM findings f JOIN entities e ON f.host_entity_id = e.id
			WHERE f.run_id = $1 AND f.rule_id = 'next' AND e.key = 'm'`, run.ID); n != 1 {
			t.Fatal("the initially selected host lost its slot")
		}
		if n := count(t, db, `SELECT count(*) FROM entities WHERE case_id = $1 AND key = 'z' AND last_seen = $2`, c.ID, seed.HappenedAt); n != 1 {
			t.Fatal("an omitted match changed the existing host")
		}
		if n := count(t, db, `SELECT count(*) FROM detection_match_keys WHERE run_id = $1 AND record_id = 5`, run.ID); n != 0 {
			t.Fatal("an omitted match left a key behind")
		}
	}
}
