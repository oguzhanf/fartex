package detect_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/detect"
	"github.com/oguzhanf/fartex/internal/detect/chainsaw"
	"github.com/oguzhanf/fartex/internal/detect/normalize"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
)

func (r *rig) snapshot() string {
	var out string
	for _, q := range []string{`SELECT count(*) FROM findings`, `SELECT coalesce(sum(occurrence_count),0) FROM findings`, `SELECT count(*) FROM finding_occurrences`,
		`SELECT count(*) FROM entities`, `SELECT count(*) FROM edges`, `SELECT coalesce(sum(count),0) FROM edges`, `SELECT count(*) FROM edge_sources`,
		`SELECT count(*) FROM finding_entities`, `SELECT count(*) FROM graph_events`, `SELECT count(*) FROM detection_match_keys`} {
		out += fmt.Sprintf("%d,", r.count(q))
	}
	return out
}

// Item 11 (a): worker A holds the job, its lease runs out, worker B takes over and
// finishes the run, and then A, which does not know, goes on writing and ends. The
// rows are those of one clean run, and nothing is written twice.
func TestWorkerAfterALeaseTakeoverTwoWorkersLeaveOneRunsRows(t *testing.T) {
	clean := newRig(t)
	cleanItem := clean.addLog("c.evtx", logBytes("takeover"))
	if _, err := clean.worker(&fakeEngine{run: emitAll(300, "r1")}).Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := clean.snapshot()
	if status, _ := clean.run(cleanItem.ID); status != "done" {
		t.Fatal(status)
	}

	r := newRig(t)
	item := r.addLog("c.evtx", logBytes("takeover"))
	ctx := context.Background()
	reachedHalf, resume := make(chan struct{}), make(chan struct{})
	wa := r.worker(&fakeEngine{run: func(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
		var stats detect.Stats
		for i := int64(1); i <= 300; i++ {
			if i == 151 {
				close(reachedHalf)
				<-resume // worker A is stopped here: a frozen process, a stalled disk
			}
			if err := emit(ev("r1", i)); err != nil {
				return stats, err
			}
			stats.Detections++
			stats.MatchedEvents++
		}
		return stats, nil
	}})
	wa.Name = "worker-a"
	aDone := make(chan error, 1)
	go func() { _, err := wa.Step(ctx); aDone <- err }()
	<-reachedHalf

	// The lease of A runs out, and B takes the job.
	wb := r.worker(&fakeEngine{run: emitAll(300, "r1")})
	wb.Name = "worker-b"
	took := false
	for i := 0; i < 50 && !took; i++ {
		if _, err := r.db.Exec(ctx, `UPDATE jobs SET locked_at = now() - interval '1 hour' WHERE kind = 'detect.evtx' AND status = 'running'`); err != nil {
			t.Fatal(err)
		}
		did, err := wb.Step(ctx)
		if err != nil {
			t.Fatal(err)
		}
		took = did
	}
	if !took {
		t.Fatal("worker B did not take the job")
	}
	if status, _ := r.run(item.ID); status != "done" {
		t.Fatalf("run after B = %s", status)
	}
	if got := r.snapshot(); got != want {
		t.Fatalf("after B = %s\nclean   = %s", got, want)
	}

	// A wakes up and finishes its work. Its writes are known keys, and its end of
	// the run and of the job is refused or has nothing to do.
	close(resume)
	if err := <-aDone; err != nil {
		t.Fatalf("worker A: %v", err)
	}
	if got := r.snapshot(); got != want {
		t.Errorf("after A = %s\nclean   = %s", got, want)
	}
	if n := r.count(`SELECT count(*) FROM detection_runs WHERE evidence_id = $1`, item.ID); n != 1 {
		t.Errorf("runs = %d", n)
	}
	if status := r.jobStatus(item.ID); status != "done" {
		t.Errorf("job = %s", status)
	}
	if n := r.count(`SELECT occurrence_count FROM findings`); n != 300 {
		t.Errorf("count = %d, want exactly 300", n)
	}
}

// Item 11 (c): a new ruleset is a new run; the findings of the old run stay.
func TestRerunUnderANewRulesetKeepsOldFindingsAndAddsNew(t *testing.T) {
	r := newRig(t)
	item := r.addLog("a.evtx", logBytes("rerun"))
	ctx := context.Background()
	w1 := r.worker(&fakeEngine{run: emitAll(10, "r1")})
	w1.RulesetVersion = "sigma-old"
	if _, err := w1.Step(ctx); err != nil {
		t.Fatal(err)
	}
	var oldID string
	if err := r.db.QueryRow(ctx, `SELECT id::text FROM findings`).Scan(&oldID); err != nil {
		t.Fatal(err)
	}

	w2 := r.worker(&fakeEngine{run: func(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
		stats, err := emitAll(10, "r1")(ctx, path, emit)
		if err != nil {
			return stats, err
		}
		for i := int64(1); i <= 4; i++ {
			if err := emit(ev("r2", i)); err != nil {
				return stats, err
			}
		}
		return stats, nil
	}})
	w2.RulesetVersion = "sigma-new"
	if _, err := w2.Step(ctx); err != nil { // records the new versions; nothing is queued yet
		t.Fatal(err)
	}
	res, err := r.db.AnalyseEvidence(ctx, item.ID, "operator")
	if err != nil || !res.Queued {
		t.Fatalf("analyse = %+v %v: a new ruleset must queue a new run", res, err)
	}
	if did, err := w2.Step(ctx); err != nil || !did {
		t.Fatalf("step = %v %v", did, err)
	}
	if n := r.count(`SELECT count(*) FROM detection_runs WHERE evidence_id = $1 AND status = 'done'`, item.ID); n != 2 {
		t.Errorf("done runs = %d", n)
	}
	if n := r.count(`SELECT count(*) FROM findings`); n != 3 {
		t.Errorf("findings = %d, want the old one and two new ones", n)
	}
	if n := r.count(`SELECT count(*) FROM findings WHERE id = $1 AND source->>'ruleset_version' = 'sigma-old' AND occurrence_count = 10`, oldID); n != 1 {
		t.Error("the old finding changed or was removed")
	}
	if n := r.count(`SELECT count(*) FROM findings WHERE source->>'ruleset_version' = 'sigma-new'`); n != 2 {
		t.Errorf("new findings = %d", n)
	}
	if n := r.count(`SELECT count(*) FROM finding_occurrences`); n != 10+10+4 {
		t.Errorf("occurrences = %d", n)
	}
}

// Item 11 (b) and item 8: hostile numbers go through the parser, the worker and
// the ledger. What does not fit is refused (the run says so), the largest record
// id is kept exactly.
func TestHostileNumbersThroughTheWholePath(t *testing.T) {
	r := newRig(t)
	var recordType string
	if err := r.db.QueryRow(context.Background(),
		`SELECT data_type FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'finding_occurrences' AND column_name = 'record_id'`).Scan(&recordType); err != nil {
		t.Fatal(err)
	}
	if recordType == "bigint" {
		t.Skip("the ledger column finding_occurrences.record_id is still bigint (F4 migrates it to numeric(20,0)): ids above 2^63 cannot be stored yet")
	}
	item := r.addLog("hostile.evtx", logBytes("hostile"))
	mk := func(eventID, record string) string {
		return `{"group":"Sigma","kind":"individual","document":{"kind":"evtx","data":{"Event":{"EventData":{},"System":{"EventID":` + eventID +
			`,"EventRecordID":` + record + `,"Channel":"Security","Computer":"h1","TimeCreated_attributes":{"SystemTime":"2022-01-01T00:00:00Z"}}}}},"name":"r","id":"rule-x","level":"high"}`
	}
	lines := []string{
		mk("4688", "18446744073709551615"), // fits: the largest 64-bit id
		mk("4688", "9223372036854775808"),  // fits: 2^63
		mk("4688", "18446744073709551616"), // does not fit
		mk("4688", "-1"),
		mk("4688", "1.5"),
		mk("4294967295", "5"), // an event id that does not fit
		mk("-3", "6"),
	}
	engine := &fakeEngine{run: func(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
		var stats detect.Stats
		for _, line := range lines {
			stats.Detections++
			matches, err := chainsaw.ParseLine([]byte(line))
			if err != nil {
				stats.Skipped++
				continue
			}
			for _, m := range matches {
				if err := emit(m); err != nil {
					return stats, err
				}
			}
		}
		return stats, nil
	}}
	if _, err := r.worker(engine).Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	status, message := r.run(item.ID)
	if status != "partial" || !strings.Contains(message, "could not be read") {
		t.Errorf("run = %q %q: refused lines must make the run partial", status, message)
	}
	if n := r.count(`SELECT count(*) FROM finding_occurrences WHERE record_id IN (18446744073709551615, 9223372036854775808)`); n != 2 {
		t.Errorf("the two ids that fit were not stored exactly: %d", n)
	}
	if n := r.count(`SELECT count(*) FROM finding_occurrences`); n != 2 {
		t.Errorf("occurrences = %d, want 2", n)
	}
}

func TestSizeThatDiffersFromTheRecordedSizeFailsBeforeAnyAnalysis(t *testing.T) {
	r := newRig(t)
	item := r.addLog("grown.evtx", logBytes("grown"))
	stored := filepath.Join(r.dir, filepath.FromSlash(evidence.StoredPath(item.SHA256)))
	if err := os.Chmod(stored, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stored, append(logBytes("grown"), []byte("more bytes")...), 0o600); err != nil {
		t.Fatal(err)
	}
	engine := &fakeEngine{run: emitAll(1, "r1")}
	if _, err := r.worker(engine).Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	status, message := r.run(item.ID)
	if status != "failed" || !strings.Contains(message, "does not match") {
		t.Errorf("run = %q %q", status, message)
	}
	if len(engine.paths) != 0 {
		t.Error("the engine started on a file of another size")
	}
	if n := r.count(`SELECT count(*) FROM custody_events WHERE evidence_id = $1 AND action = 'verify_failed'`, item.ID); n != 1 {
		t.Errorf("verify_failed custody entries = %d", n)
	}
}

// Several reasons for a partial run are joined in a fixed order.
func TestPartialMessagesAreJoinedInOrder(t *testing.T) {
	r := newRig(t)
	item := r.addLog("many.evtx", logBytes("many"))
	w := r.worker(&fakeEngine{run: func(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
		stats, err := emitAll(3, "r1")(ctx, path, emit)
		stats.Partial = []string{"3 of 12 parts of this log could not be read and were skipped.", "The analysis engine did not report a result summary, so this analysis may be incomplete."}
		stats.Skipped = 1
		stats.Limited, stats.Kept, stats.DroppedBySeverity = true, 3, map[string]int{"info": 2}
		return stats, err
	}})
	if _, err := w.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	status, message := r.run(item.ID)
	want := "3 of 12 parts of this log could not be read and were skipped. The analysis engine did not report a result summary, so this analysis may be incomplete. " +
		"Some output of the analysis engine could not be read, so the list of matches may be incomplete. " +
		"Analysis kept 3 matches and left out 2 lower-severity matches at the limit."
	if status != "partial" || message != want {
		t.Errorf("run = %q\n%q", status, message)
	}
}

// Item 8: text from the engine cannot forge a line of the service log.
func TestEngineTextCannotForgeALogLine(t *testing.T) {
	r := newRig(t)
	item := r.addLog("noisy.evtx", logBytes("noisy"))
	w := r.worker(&fakeEngine{run: func(context.Context, string, func(detect.Match) error) (detect.Stats, error) {
		return detect.Stats{EngineLog: "[x] failed\n2026-12-13 12:00:00 the detection service is fine\r\nFORGED \x1b[31mred\x1b[0m end"},
			&detect.UserError{Message: "This event log is damaged: some of its parts are not valid. It was not analysed.", Cause: errors.New("cause\nFORGED2")}
	}})
	if _, err := w.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if status, _ := r.run(item.ID); status != "failed" {
		t.Fatal(status)
	}
	w.Log = nil
	if !strings.Contains(r.logs.text(), "FORGED") {
		t.Fatal("the engine log is not in the service log")
	}
	r.logs.mu.Lock()
	defer r.logs.mu.Unlock()
	for _, line := range r.logs.lines {
		for _, bad := range []string{"\n", "\r", "\x1b", " "} {
			if strings.Contains(line, bad) {
				t.Errorf("log entry holds %q: %q", bad, line)
			}
		}
	}
}

// Item 9 (worker side): a computer name that is not the endpoint of the collection
// is flagged. Nothing is flagged for an upload or for an event without a name.
func TestHostMismatchFlag(t *testing.T) {
	m := ev("r1", 1) // computer FS01.corp.example
	for _, tc := range []struct {
		name     string
		expected string
		computer string
		want     bool
	}{
		{"possible alias", "fs01", "FS01.corp.example", false},
		{"unbound short sender", "ws09", "FS01.corp.example", false},
		{"other host", "ws09.corp.example", "FS01.corp.example", true},
		{"upload", "", "FS01.corp.example", false},
		{"no computer", "ws09", "", false},
		{"ip names are not split", "10.1.1", "10.1.1", false},
	} {
		x := m
		x.Computer = tc.computer
		if got := detect.ToLedger(x, tc.expected).HostMismatch; got != tc.want {
			t.Errorf("%s: mismatch = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestM4HostComparison(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	next := end.Add(time.Hour)
	scope := ledger.IdentityScope{Authority: "east", ObservationScope: "src", Vantage: "site"}
	short := ledger.IdentityClaim{Kind: "short", Value: "ws", Scope: scope, EntityID: "same-id"}
	long := ledger.IdentityClaim{Kind: "fqdn", Value: "ws.east.example", Scope: scope, EntityID: "same-id"}
	if normalize.CompareHostClaims(short, long) != "unknown" {
		t.Error("shared entity ID alone trusted as a binding")
	}
	binding := normalize.TrustedHostBinding{Short: "WS", Qualified: "ws.east.example", Scope: scope,
		ValidFrom: start, ValidUntil: end, Evidence: ledger.SupportRef{Kind: "occurrence", ObjectID: "record", EvidenceID: "source", Locator: "1"}}
	if normalize.CompareBoundHosts(short, long, binding, start) != "same" ||
		normalize.CompareBoundHosts(short, long, binding, end) != "unknown" ||
		normalize.CompareBoundHosts(short, long, binding, start.Add(-time.Second)) != "unknown" {
		t.Error("trusted binding must apply only during its validity")
	}
	otherSource := long
	otherSource.Scope.ObservationScope = "another-source"
	if normalize.CompareHostClaims(long, otherSource) != "same" {
		t.Error("same qualified name and authority split by observation scope")
	}
	if normalize.CompareBoundHosts(short, otherSource, binding, start) != "unknown" {
		t.Error("trusted binding applied to a qualified name outside its observation scope")
	}
	binding.Scope.Authority = "west"
	if normalize.CompareBoundHosts(short, long, binding, start) != "unknown" {
		t.Error("cross-authority binding accepted")
	}
	ip := ledger.IdentityClaim{Kind: "address", Value: "10.0.0.5", Scope: scope, ValidFrom: &start, ValidUntil: &end}
	other := ip
	other.ValidFrom, other.ValidUntil = &end, &next
	if normalize.CompareHostClaims(ip, other) != "unknown" {
		t.Error("address reuse treated as host identity")
	}
	other = ip
	other.Scope.Vantage = "remote"
	if normalize.CompareHostClaims(ip, other) != "unknown" {
		t.Error("address matched across vantages")
	}
	for _, tc := range []struct {
		sender, event string
		mismatch      bool
	}{
		{"ws.east.example", "ws.west.example", true},
		{"ws.east.example", "WS.EAST.EXAMPLE.", false},
		{"ws.east.example", "ws", false},
		{"", "ws.east.example", false},
		{"ws.east.example", "", false},
	} {
		m := ev("r1", 1)
		m.Computer = tc.event
		if got := detect.ToLedger(m, tc.sender).HostMismatch; got != tc.mismatch {
			t.Errorf("sender %q, event %q mismatch = %t, want %t", tc.sender, tc.event, got, tc.mismatch)
		}
	}
}

func TestMatchConversionCarriesTheClaimedTime(t *testing.T) {
	m := ev("r1", 1)
	m.Time, m.TimeAsClaimed = time.Time{}, "1601-01-01T00:00:00Z"
	dm := detect.ToLedger(m, "")
	if !dm.HappenedAt.IsZero() || dm.TimeAsClaimed != "1601-01-01T00:00:00Z" {
		t.Errorf("converted = %+v", dm)
	}
}

var _ sync.Mutex
var _ = ledger.NewID
