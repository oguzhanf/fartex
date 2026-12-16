package ledger_test

import (
	"context"
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// Compare logical identities across fresh runs. IDs, case-local sequence
// numbers and wall-clock creation times necessarily differ.
type admissionState struct {
	events, findings, entities       int
	keys, groups, hosts, occurrences []string
}

func readAdmission(t *testing.T, db *ledger.DB, run string) admissionState {
	t.Helper()
	var s admissionState
	err := db.QueryRow(t.Context(), `SELECT matched_events, finding_count, new_entities,
		ARRAY(SELECT concat_ws('/',rule_id,channel,record_id) FROM detection_match_keys WHERE run_id=r.id),
		ARRAY(SELECT concat_ws('/',f.rule_id,coalesce(h.key,'-'),f.occurrence_count)
		      FROM findings f LEFT JOIN entities h ON h.id=f.host_entity_id WHERE f.run_id=r.id),
		ARRAY(SELECT key FROM entities WHERE case_id=r.case_id),
		ARRAY(SELECT concat_ws('/',f.rule_id,o.channel,o.record_id,coalesce(h.key,'-'))
		      FROM finding_occurrences o JOIN findings f ON f.id=o.finding_id LEFT JOIN entities h ON h.id=f.host_entity_id
		      WHERE f.run_id=r.id)
		FROM detection_runs r WHERE r.id=$1`, run).Scan(&s.events, &s.findings, &s.entities,
		&s.keys, &s.groups, &s.hosts, &s.occurrences)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(s.keys)
	slices.Sort(s.groups)
	slices.Sort(s.hosts)
	slices.Sort(s.occurrences)
	return s
}

func TestAdmissionSplitReplay(t *testing.T) {
	write := func(split bool) admissionState {
		t.Helper()
		roles := ledgertest.OpenRoles(t)
		_, item := seedLog(t, roles.Owner)
		run := begin(t, roles.Detect, item.ID).ID
		all := []ledger.DetectionMatch{match("r", 1, "a"), match("s", 2, "b"), match("r", 3, "a"), match("s", 4, "b")}
		all[3].HappenedAt = time.Time{}
		parts := [][]ledger.DetectionMatch{all}
		if split {
			parts = [][]ledger.DetectionMatch{{all[3], all[2]}, {all[1], all[0]}}
		}
		var matches, findings, entities int
		for _, part := range parts {
			got := add(t, roles.Detect, run, part...)
			matches += got.NewMatches
			findings += got.NewFindings
			entities += got.NewEntities
			before := readAdmission(t, roles.Owner, run)
			if replay := add(t, roles.Detect, run, part...); replay != (ledger.AddMatchesResult{SkippedKnown: len(part)}) ||
				!reflect.DeepEqual(before, readAdmission(t, roles.Owner, run)) {
				t.Fatalf("replay changed state: %+v", replay)
			}
		}
		state := readAdmission(t, roles.Owner, run)
		if matches != 4 || findings != 2 || entities != 2 || state.events != 4 || state.findings != 2 || state.entities != 2 {
			t.Fatalf("writes %d/%d/%d, state %+v", matches, findings, entities, state)
		}
		for i, m := range all[:2] {
			if count(t, roles.Owner, `SELECT count(*) FROM findings f JOIN entities e ON e.id=f.host_entity_id
					WHERE f.run_id=$1 AND f.rule_id=$2 AND e.key=$3 AND f.first_seen=$4 AND e.first_seen=$4
					AND f.last_seen=$5 AND e.last_seen=$5 AND f.occurred_at=$4`,
				run, m.RuleID, m.Host.Key, m.HappenedAt, []time.Time{all[2].HappenedAt, all[1].HappenedAt}[i]) != 1 {
				t.Errorf("split=%v %s: finding and entity must use the full event range, occurred_at must equal %v", split, m.RuleID, m.HappenedAt)
			}
		}
		return state
	}
	if baseline, split := write(false), write(true); !reflect.DeepEqual(baseline, split) {
		t.Fatalf("split %+v, one batch %+v", split, baseline)
	}
}

// Replay is stable, but an over-capacity stream cannot be invariant to
// reordering: a later batch cannot evict the already committed winner.
func TestAdmissionFirstEventWins(t *testing.T) {
	a, b := match("r", 1, "a"), match("s", 2, "b")
	for _, split := range []bool{false, true} {
		db := ledgertest.Open(t)
		_, item := seedLog(t, db)
		run := begin(t, db, item.ID).ID
		parts, winner := [][]ledger.DetectionMatch{{a, b}}, "r/Security/1"
		if split {
			parts, winner = [][]ledger.DetectionMatch{{b}, {a}}, "s/Security/2"
		}
		for _, part := range parts {
			if _, err := db.AddDetectionMatches(t.Context(), run, part, 1); err != nil {
				t.Fatal(err)
			}
		}
		before := readAdmission(t, db, run)
		got, err := db.AddDetectionMatches(t.Context(), run, []ledger.DetectionMatch{a, b}, 1)
		if err != nil || got.SkippedKnown != 1 || got.DroppedByLimit != 1 || !slices.Equal(before.keys, []string{winner}) ||
			!reflect.DeepEqual(before, readAdmission(t, db, run)) {
			t.Fatalf("split=%v state=%+v replay=%+v err=%v", split, before, got, err)
		}
	}
}

// The two initial hosts fill the graph exactly. Thereafter the model can
// resolve hosts directly, independently of the writer's reservation/retry pass.
func TestAdmissionModel(t *testing.T) {
	for _, byCase := range []bool{false, true} {
		t.Run(fmt.Sprintf("caseLimit=%v", byCase), func(t *testing.T) {
			db := ledgertest.Open(t)
			_, item := seedLog(t, db)
			run := begin(t, db, item.ID).ID
			limits := ledger.Limits{NewEntitiesPerRun: 2, EntitiesPerCase: 9, FindingsPerRun: 6, NewEdgesPerRun: 9}
			if byCase {
				limits.NewEntitiesPerRun, limits.EntitiesPerCase = 9, 2
			}
			lowerLimits(t, limits)
			rng := rand.New(rand.NewSource(731))
			keys, events, groups := map[string]string{}, map[string]bool{}, map[string]int{}
			write := func(batch []ledger.DetectionMatch, capEvents int) {
				t.Helper()
				var want ledger.AddMatchesResult
				seen := map[string]bool{}
				for _, m := range batch {
					event := fmt.Sprintf("%s/%d", m.Channel, m.RecordID)
					key := m.RuleID + "/" + event
					if seen[key] {
						continue
					}
					seen[key] = true
					host := m.Host.Key
					if host != "a" && host != "b" {
						host = "-"
					}
					group := m.RuleID + "/" + host
					switch {
					case keys[key] != "":
						want.SkippedKnown++
					case groups[group] == 0 && len(groups) == limits.FindingsPerRun:
						want.DroppedByFindingLimit++
					case !events[event] && len(events) == capEvents:
						want.DroppedByLimit++
					default:
						if groups[group] == 0 {
							want.NewFindings++
						}
						want.NewMatches++
						keys[key], events[event] = host, true
						groups[group]++
					}
				}
				got, err := db.AddDetectionMatches(t.Context(), run, batch, capEvents)
				if err != nil {
					t.Fatal(err)
				}
				if got.NewMatches != want.NewMatches || got.NewFindings != want.NewFindings || got.SkippedKnown != want.SkippedKnown ||
					got.DroppedByFindingLimit != want.DroppedByFindingLimit || got.DroppedByLimit != want.DroppedByLimit ||
					got.Limited != (got.DroppedByLimit > 0) || got.FindingsLimited != (got.DroppedByFindingLimit > 0) ||
					got.NewMatches+got.SkippedKnown+got.DroppedByLimit+got.DroppedByFindingLimit != len(seen) {
					t.Fatalf("got %+v, want counts %+v for %d distinct matches", got, want, len(seen))
				}
				wantState := admissionState{events: len(events), findings: len(groups), entities: 2, hosts: []string{"a", "b"}}
				for k, h := range keys {
					wantState.keys = append(wantState.keys, k)
					wantState.occurrences = append(wantState.occurrences, k+"/"+h)
				}
				for g, n := range groups {
					wantState.groups = append(wantState.groups, fmt.Sprintf("%s/%d", g, n))
				}
				slices.Sort(wantState.keys)
				slices.Sort(wantState.occurrences)
				slices.Sort(wantState.groups)
				if state := readAdmission(t, db, run); !reflect.DeepEqual(state, wantState) {
					t.Fatalf("got %+v, want %+v", state, wantState)
				}
			}
			write([]ledger.DetectionMatch{match("r", 1, "a"), match("r", 2, "b")}, 2)
			// The new event must leave room for a second rule on a known event.
			retry := []ledger.DetectionMatch{match("q", 3, "c"), match("s", 1, "a")}
			write(retry, 2)
			write(retry, 7)
			full := []ledger.DetectionMatch{match("r", 4, "d"), match("r", 5, "e"), match("s", 6, "f"),
				match("x", 7, "g"), match("q", 7, "g"), match("q", 8, "h")}
			write(full, 7)
			write(full, 7)
			// A rejected rule can be admitted once finding room is restored.
			limits.FindingsPerRun++
			lowerLimits(t, limits)
			write([]ledger.DetectionMatch{match("x", 7, "g")}, 7)
			// With both budgets contested, named hosts can win before a
			// hostless retry. Isolate the two budgets for generated batches
			// so that this oracle need not duplicate that allocation policy.
			for round := range 20 {
				if round == 10 {
					limits.FindingsPerRun = 20
					lowerLimits(t, limits)
				}
				var batch []ledger.DetectionMatch
				for range 12 {
					record := rng.Intn(11) + 1
					m := match(string("qrsx"[rng.Intn(4)]), int64(record), string("abcdefghijk"[record-1]))
					if rng.Intn(3) == 0 {
						m.Channel = "Other"
					}
					batch = append(batch, m)
				}
				write(append(batch, batch[0]), 7+max(0, round-9))
			}
		})
	}
}

func TestAdmissionCaseRoomAcrossRuns(t *testing.T) {
	db := ledgertest.Open(t)
	_, item := seedLog(t, db)
	lowerLimits(t, ledger.Limits{NewEntitiesPerRun: 3, EntitiesPerCase: 2, FindingsPerRun: 2, NewEdgesPerRun: 9})
	first := begin(t, db, item.ID)
	add(t, db, first.ID, match("r", 1, "a"))
	if err := db.FinishDetection(t.Context(), first.ID, ledger.RunDone, "", nil); err != nil {
		t.Fatal(err)
	}
	next, done, err := db.BeginDetection(t.Context(), item.ID, testEngine, testEngineV, "revision-2")
	if err != nil || done {
		t.Fatalf("second run: done=%v err=%v", done, err)
	}
	// Exactly one slot remains. The accepted host b uses it. The absent
	// host c can then join the explicit hostless finding, while a cannot.
	unnamed := match("r", 2, "unused")
	unnamed.Host = nil
	batch := []ledger.DetectionMatch{match("r", 3, "b"), unnamed, match("r", 4, "c"), match("r", 1, "a")}
	got := add(t, db, next.ID, batch...)
	want := admissionState{events: 3, findings: 2, entities: 1,
		keys:   []string{"r/Security/2", "r/Security/3", "r/Security/4"},
		groups: []string{"r/-/2", "r/b/1"}, hosts: []string{"a", "b"},
		occurrences: []string{"r/Security/2/-", "r/Security/3/b", "r/Security/4/-"}}
	if got.NewEntities != 1 || got.NewMatches != 3 || !got.GraphLimited || got.GraphLimit != 2 ||
		got.DroppedByFindingLimit != 1 || !reflect.DeepEqual(readAdmission(t, db, next.ID), want) {
		t.Fatalf("second run: %+v, state %+v", got, readAdmission(t, db, next.ID))
	}
	if replay := add(t, db, next.ID, batch...); replay.SkippedKnown != 3 || replay.DroppedByFindingLimit != 1 ||
		!reflect.DeepEqual(readAdmission(t, db, next.ID), want) {
		t.Fatalf("replay: %+v", replay)
	}
}

func TestAdmissionConcurrent(t *testing.T) {
	db := ledgertest.Open(t)
	c, item := seedLog(t, db)
	run := begin(t, db, item.ID).ID
	lowerLimits(t, ledger.Limits{NewEntitiesPerRun: 2, EntitiesPerCase: 2, FindingsPerRun: 2, NewEdgesPerRun: 9})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	gate, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(t.Context())
	if _, err := gate.Exec(ctx, "SELECT id FROM cases WHERE id=$1 FOR NO KEY UPDATE", c.ID); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		got ledger.AddMatchesResult
		err error
	}
	done := make(chan outcome, 2)
	for i, host := range []string{"b", "c"} {
		batch := []ledger.DetectionMatch{match("r", 1, "a"), match("s", int64(i+2), host)}
		go func() {
			got, err := db.AddDetectionMatches(ctx, run, batch, 2)
			done <- outcome{got, err}
		}()
	}
	// The second waiter can queue behind the first waiter on the tuple.
	for {
		var waiting int
		if err := gate.QueryRow(ctx, `WITH RECURSIVE blocked(pid) AS (
			SELECT pg_backend_pid() UNION
			SELECT l.pid FROM pg_locks l JOIN blocked b ON b.pid=ANY(pg_blocking_pids(l.pid)) WHERE NOT l.granted
		) SELECT count(*)-1 FROM blocked`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 2 {
			break
		}
		select {
		case early := <-done:
			t.Fatalf("writer bypassed case lock: %+v", early)
		default:
		}
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var newMatches, known, dropped int
	for range 2 {
		out := <-done
		if out.err != nil {
			t.Fatal(out.err)
		}
		newMatches += out.got.NewMatches
		known += out.got.SkippedKnown
		dropped += out.got.DroppedByFindingLimit
	}
	state := readAdmission(t, db, run)
	if newMatches != 2 || known != 1 || dropped != 1 || state.events != 2 || state.findings != 2 || state.entities != 2 ||
		len(state.keys) != 2 || len(state.hosts) != 2 || len(state.groups) != 2 || len(state.occurrences) != 2 ||
		state.groups[0] != "r/a/1" || state.groups[1] != "s/"+state.hosts[1]+"/1" {
		t.Fatalf("new=%d known=%d dropped=%d state=%+v", newMatches, known, dropped, state)
	}
}
