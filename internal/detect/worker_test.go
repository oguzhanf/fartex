package detect_test

import (
	"bytes"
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
	"github.com/oguzhanf/fartex/internal/detect/evtx"
	"github.com/oguzhanf/fartex/internal/detect/normalize"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// fakeEngine is an Engine whose behaviour a test sets.
type fakeEngine struct {
	mu       sync.Mutex
	paths    []string
	contents [][]byte
	run      func(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error)
}

func (f *fakeEngine) Name() string                            { return "fake" }
func (f *fakeEngine) Version(context.Context) (string, error) { return "1.0.0", nil }
func (f *fakeEngine) Analyse(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
	data, _ := os.ReadFile(path)
	f.mu.Lock()
	f.paths, f.contents = append(f.paths, path), append(f.contents, data)
	f.mu.Unlock()
	return f.run(ctx, path, emit)
}

func ev(rule string, record int64) detect.Match {
	return detect.Match{
		RuleID: rule, Title: "Rule " + rule, Level: "high", Authors: []string{"A"}, Tags: []string{"attack.execution", "attack.t1059.001"},
		Channel: "Security", EventID: 4688, RecordID: uint64(record), Time: time.Date(2021, 6, 10, 21, 0, 0, 0, time.UTC).Add(time.Duration(record) * time.Second),
		Computer: "FS01.corp.example",
		Fields: map[string]string{"NewProcessName": `C:\Windows\System32\cmd.exe`, "ParentProcessName": `C:\Windows\explorer.exe`,
			"SubjectUserName": "alice", "SubjectDomainName": "CORP", "CommandLine": "cmd /c whoami"},
	}
}

func emitAll(n int, rule string) func(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
	return func(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
		var stats detect.Stats
		for i := int64(1); i <= int64(n); i++ {
			if err := ctx.Err(); err != nil {
				return stats, err
			}
			if err := emit(ev(rule, i)); err != nil {
				return stats, err
			}
			stats.Detections++
			stats.MatchedEvents++
		}
		return stats, nil
	}
}

type rig struct {
	t       *testing.T
	db      *ledger.DB // owner: seeds and inspects
	wdb     *ledger.DB // the pool of the service role under test
	store   *evidence.Store
	dir     string
	scratch string
	caseID  string
	logs    *logBuffer
}

type logBuffer struct {
	mu    sync.Mutex
	lines []string
}

func (l *logBuffer) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logBuffer) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

func newRig(t *testing.T) *rig {
	t.Helper()
	roles := ledgertest.OpenRoles(t)
	db := roles.Owner
	dir := filepath.Join(t.TempDir(), "evidence")
	store, err := evidence.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	db.SetBlobCheck(func(_ context.Context, hash string) (bool, error) { return store.HasBlob(hash), nil })
	db.SetEvtxCheck(evtx.StoreCheck(store))
	ctx := context.Background()
	operator := ledger.NewID()
	if _, err := db.Exec(ctx, `INSERT INTO operators (id, name) VALUES ($1, 'operator')`, operator); err != nil {
		t.Fatal(err)
	}
	c, err := db.CreateCase(ctx, operator, "operator", "Test case")
	if err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(t.TempDir(), "scratch")
	if err := os.Mkdir(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, db: db, wdb: roles.Detect, store: store, dir: dir, scratch: scratch, caseID: c.ID, logs: &logBuffer{}}
}

// addLog stores bytes as evidence. Bytes that start with the event-log magic are
// queued for analysis by AddEvidence.
func (r *rig) addLog(name string, content []byte) ledger.EvidenceItem {
	r.t.Helper()
	res, err := r.store.PutFile(context.Background(), bytes.NewReader(content), 1<<20)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Release()
	item, _, err := r.db.AddEvidence(context.Background(), r.caseID, ledger.EvidenceMeta{Kind: "file", OriginalName: name, Actor: "operator"}, res.Hash, res.Size)
	if err != nil {
		r.t.Fatal(err)
	}
	return item
}

func logBytes(tag string) []byte { return append([]byte(evtx.Magic), []byte(tag)...) }

func (r *rig) worker(engine detect.Engine) *detect.Worker {
	return &detect.Worker{DB: r.wdb, Store: r.store, Engine: engine, ScratchDir: r.scratch, RulesetVersion: "sigma-test", Name: "w", Log: r.logs.logf,
		BatchSize: 50, MaxEvents: detect.MaxMatchedEvents, PollInterval: 20 * time.Millisecond}
}

func (r *rig) count(query string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.db.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *rig) run(evidenceID string) (status, message string) {
	r.t.Helper()
	if err := r.db.QueryRow(context.Background(), `SELECT status, message FROM detection_runs WHERE evidence_id = $1 ORDER BY created_at DESC LIMIT 1`, evidenceID).Scan(&status, &message); err != nil {
		r.t.Fatal(err)
	}
	return
}

func (r *rig) jobStatus(evidenceID string) string {
	r.t.Helper()
	var status string
	if err := r.db.QueryRow(context.Background(), `SELECT status FROM jobs WHERE kind = 'detect.evtx' AND payload->>'evidence_id' = $1 ORDER BY created_at DESC LIMIT 1`, evidenceID).Scan(&status); err != nil {
		r.t.Fatal(err)
	}
	return status
}

func TestWorkerAnalysesAFileAndRemovesItsScratch(t *testing.T) {
	r := newRig(t)
	content := logBytes("content-1")
	item := r.addLog("../Secret Name <b>.evtx", content)
	engine := &fakeEngine{run: emitAll(120, "r1")}
	w := r.worker(engine)
	ctx := context.Background()
	if did, err := w.Step(ctx); err != nil || !did {
		t.Fatalf("Step = %v %v", did, err)
	}
	status, message := r.run(item.ID)
	if status != "done" || message != "" {
		t.Fatalf("run = %q %q", status, message)
	}
	if r.jobStatus(item.ID) != "done" {
		t.Errorf("job = %s", r.jobStatus(item.ID))
	}
	if n := r.count(`SELECT count(*) FROM findings`); n != 1 {
		t.Errorf("findings = %d", n)
	}
	if n := r.count(`SELECT occurrence_count FROM findings`); n != 120 {
		t.Errorf("count = %d", n)
	}
	// The engine got a path that fartex chose, inside the private scratch, with the evidence bytes.
	if len(engine.paths) != 1 || filepath.Base(engine.paths[0]) != "input.evtx" || !strings.HasPrefix(engine.paths[0], r.scratch) {
		t.Fatalf("engine path = %v", engine.paths)
	}
	if strings.Contains(engine.paths[0], "Secret") || !bytes.Equal(engine.contents[0], content) {
		t.Errorf("the engine saw the original name or other bytes: %v", engine.paths)
	}
	entries, _ := os.ReadDir(r.scratch)
	if len(entries) != 0 {
		t.Errorf("scratch holds %d entries after the run", len(entries))
	}
	// Versions are recorded.
	e, ev, rs, ok, err := r.db.DetectVersions(ctx)
	if err != nil || !ok || e != "fake" || ev != "1.0.0" || rs != "sigma-test" {
		t.Errorf("versions = %q %q %q %v %v", e, ev, rs, ok, err)
	}
	// Nothing left to do.
	if did, err := w.Step(ctx); err != nil || did {
		t.Errorf("a second Step found work: %v %v", did, err)
	}
}

func TestWorkerSameFileAgainCreatesNothingNew(t *testing.T) {
	r := newRig(t)
	item := r.addLog("a.evtx", logBytes("same"))
	w := r.worker(&fakeEngine{run: emitAll(30, "r1")})
	ctx := context.Background()
	if _, err := w.Step(ctx); err != nil {
		t.Fatal(err)
	}
	before := r.count(`SELECT count(*) FROM findings`) + r.count(`SELECT count(*) FROM finding_occurrences`) + r.count(`SELECT count(*) FROM entities`) + r.count(`SELECT count(*) FROM edges`)
	// The analyst asks again: the job is queued and ends at once, as the run is done.
	if res, err := r.db.AnalyseEvidence(ctx, item.ID, "operator"); err != nil || res.Queued {
		t.Fatalf("analyse = %+v %v (the same versions must not queue)", res, err)
	}
	// A duplicate upload queues nothing either.
	if _, created, err := r.db.AddEvidence(ctx, r.caseID, ledger.EvidenceMeta{Kind: "file", OriginalName: "b.evtx", Actor: "operator"}, item.SHA256, item.SizeBytes); err != nil || created {
		t.Fatal(created, err)
	}
	if did, _ := w.Step(ctx); did {
		t.Error("work was found")
	}
	after := r.count(`SELECT count(*) FROM findings`) + r.count(`SELECT count(*) FROM finding_occurrences`) + r.count(`SELECT count(*) FROM entities`) + r.count(`SELECT count(*) FROM edges`)
	if before != after {
		t.Errorf("rows %d -> %d", before, after)
	}
}

func TestWorkerEngineFailureWithAPlainMessageEndsTheRunAndTheWorkerGoesOn(t *testing.T) {
	r := newRig(t)
	bad := r.addLog("bad.evtx", logBytes("bad"))
	good := r.addLog("good.evtx", logBytes("good"))
	engine := &fakeEngine{}
	engine.run = func(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
		data, _ := os.ReadFile(path)
		if bytes.Contains(data, []byte("bad")) {
			return detect.Stats{}, &detect.UserError{Message: "This event log is damaged: some of its parts are not valid. It was not analysed.", Cause: errors.New("engine text with a secret")}
		}
		return emitAll(5, "r1")(ctx, path, emit)
	}
	w := r.worker(engine)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if did, err := w.Step(ctx); err != nil || !did {
			t.Fatalf("step %d = %v %v", i, did, err)
		}
	}
	status, message := r.run(bad.ID)
	if status != "failed" || message != "This event log is damaged: some of its parts are not valid. It was not analysed." {
		t.Errorf("bad run = %q %q", status, message)
	}
	if strings.Contains(message, "secret") {
		t.Error("engine text reached the message")
	}
	if r.jobStatus(bad.ID) != "done" || r.jobStatus(good.ID) != "done" {
		t.Errorf("jobs = %s %s; a definite failure ends the job", r.jobStatus(bad.ID), r.jobStatus(good.ID))
	}
	if status, _ := r.run(good.ID); status != "done" {
		t.Errorf("the next file was not analysed: %s", status)
	}
}

// The limit: exact words, a partial run, and the earlier matches are kept.
func TestWorkerLimitGivesPartialWithTheExactMessage(t *testing.T) {
	r := newRig(t)
	item := r.addLog("big.evtx", logBytes("big"))
	w := r.worker(&fakeEngine{run: func(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
		stats, err := emitAll(80, "r1")(ctx, path, emit)
		stats.Limited = true
		stats.Kept, stats.DroppedBySeverity = 80, map[string]int{"low": 12}
		return stats, err
	}})
	if _, err := w.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	status, message := r.run(item.ID)
	if status != "partial" || message != "Analysis kept 80 matches and left out 12 lower-severity matches at the limit." {
		t.Errorf("run = %q %q", status, message)
	}
	if n := r.count(`SELECT occurrence_count FROM findings`); n != 80 {
		t.Errorf("matches kept = %d", n)
	}
}

func TestWorkerLedgerLimitAlsoGivesPartial(t *testing.T) {
	r := newRig(t)
	item := r.addLog("big.evtx", logBytes("big2"))
	w := r.worker(&fakeEngine{run: emitAll(80, "r1")})
	w.MaxEvents = 30 // the ledger backstop is twice this
	if _, err := w.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	status, message := r.run(item.ID)
	if status != "partial" || message != "Analysis kept 60 matches and left out 20 lower-severity matches at the limit." {
		t.Errorf("run = %q %q", status, message)
	}
	if n := r.count(`SELECT occurrence_count FROM findings`); n != 60 {
		t.Errorf("matches kept = %d, want 60", n)
	}
}

func TestWorkerSkippedOutputGivesPartial(t *testing.T) {
	r := newRig(t)
	item := r.addLog("odd.evtx", logBytes("odd"))
	w := r.worker(&fakeEngine{run: func(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
		stats, err := emitAll(3, "r1")(ctx, path, emit)
		stats.Skipped = 2
		return stats, err
	}})
	if _, err := w.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	status, message := r.run(item.ID)
	if status != "partial" || !strings.Contains(message, "could not be read") {
		t.Errorf("run = %q %q", status, message)
	}
}

// Review Focus 6: a worker that is stopped between batches, and a retry.
func TestWorkerStoppedBetweenBatchesThenRetriedGivesTheSameRows(t *testing.T) {
	snapshot := func(r *rig) string {
		var out string
		for _, q := range []string{`SELECT count(*) FROM findings`, `SELECT coalesce(sum(occurrence_count),0) FROM findings`, `SELECT count(*) FROM finding_occurrences`,
			`SELECT count(*) FROM entities`, `SELECT count(*) FROM edges`, `SELECT coalesce(sum(count),0) FROM edges`, `SELECT count(*) FROM edge_sources`,
			`SELECT count(*) FROM finding_entities`, `SELECT count(*) FROM graph_events`, `SELECT count(*) FROM detection_match_keys`} {
			out += fmt.Sprintf("%d,", r.count(q))
		}
		return out
	}
	// A clean run for the reference.
	clean := newRig(t)
	cleanItem := clean.addLog("c.evtx", logBytes("kill"))
	if _, err := clean.worker(&fakeEngine{run: emitAll(300, "r1")}).Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := snapshot(clean)
	if status, _ := clean.run(cleanItem.ID); status != "done" {
		t.Fatal(status)
	}

	r := newRig(t)
	item := r.addLog("c.evtx", logBytes("kill"))
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	w := r.worker(&fakeEngine{run: func(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
		for i := int64(1); i <= 170; i++ {
			if err := emit(ev("r1", i)); err != nil {
				return detect.Stats{}, err
			}
		}
		close(started)
		<-ctx.Done() // the process is killed here
		return detect.Stats{}, ctx.Err()
	}})
	done := make(chan struct{})
	go func() { defer close(done); _, _ = w.Step(ctx) }()
	<-started
	cancel()
	<-done
	// Batches of 50: three were written, 20 were still in memory.
	if n := r.count(`SELECT occurrence_count FROM findings`); n != 150 {
		t.Fatalf("after the stop, matches written = %d, want 150", n)
	}
	if status := r.jobStatus(item.ID); status != "queued" {
		t.Fatalf("job after the stop = %s, want queued (released)", status)
	}
	if status, _ := r.run(item.ID); status != "running" {
		t.Errorf("run after the stop = %s", status)
	}
	// The worker starts again and does the whole file.
	w2 := r.worker(&fakeEngine{run: emitAll(300, "r1")})
	time.Sleep(1100 * time.Millisecond) // the job was released with a one second delay
	if did, err := w2.Step(context.Background()); err != nil || !did {
		t.Fatalf("retry = %v %v", did, err)
	}
	if got := snapshot(r); got != want {
		t.Errorf("after the retry = %s\nclean run        = %s", got, want)
	}
	if status, _ := r.run(item.ID); status != "done" {
		t.Errorf("run = %s", status)
	}
}

func TestWorkerRefusesAFileThatIsTooLarge(t *testing.T) {
	r := newRig(t)
	item := r.addLog("huge.evtx", logBytes(strings.Repeat("x", 5000)))
	engine := &fakeEngine{run: emitAll(1, "r1")}
	w := r.worker(engine)
	w.MaxFileBytes = 1000
	if _, err := w.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	status, message := r.run(item.ID)
	if status != "failed" || !strings.Contains(message, "too large") {
		t.Errorf("run = %q %q", status, message)
	}
	if len(engine.paths) != 0 {
		t.Error("the engine saw a file that is too large")
	}
}

func TestWorkerReportsEvidenceThatNoLongerMatchesItsHash(t *testing.T) {
	r := newRig(t)
	item := r.addLog("tampered.evtx", logBytes("tamper"))
	stored := filepath.Join(r.dir, filepath.FromSlash(evidence.StoredPath(item.SHA256)))
	if err := os.Chmod(stored, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stored, logBytes("TAMPER"), 0o600); err != nil {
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
		t.Error("the engine saw changed bytes")
	}
	if n := r.count(`SELECT count(*) FROM custody_events WHERE evidence_id = $1 AND action = 'verify_failed'`, item.ID); n != 1 {
		t.Errorf("verify_failed custody entries = %d, want 1", n)
	}
}

func TestWorkerRetriesAnEngineThatCannotStartAndFailsThePoisonJob(t *testing.T) {
	r := newRig(t)
	item := r.addLog("x.evtx", logBytes("retry"))
	engine := &fakeEngine{run: func(context.Context, string, func(detect.Match) error) (detect.Stats, error) {
		return detect.Stats{}, errors.New("fork/exec chainsaw: no such file")
	}}
	w := r.worker(engine)
	w.RetryDelay = 10 * time.Millisecond
	ledger.MaxJobAttempts = 3
	t.Cleanup(func() { ledger.MaxJobAttempts = 20 })
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if did, err := w.Step(ctx); err != nil || !did {
			t.Fatalf("step %d = %v %v", i, did, err)
		}
		if i < 2 {
			if status := r.jobStatus(item.ID); status != "queued" {
				t.Fatalf("job after failure %d = %s, want queued for a retry", i+1, status)
			}
			time.Sleep(30 * time.Millisecond)
		}
	}
	if status := r.jobStatus(item.ID); status != "failed" {
		t.Errorf("job after the last attempt = %s", status)
	}
	status, message := r.run(item.ID)
	if status != "failed" || strings.Contains(message, "fork/exec") || message == "" {
		t.Errorf("run = %q %q (the message must be plain, with no engine text)", status, message)
	}
	if !strings.Contains(r.logs.text(), "fork/exec") {
		t.Error("the engine error is not in the service log")
	}
}

func TestWorkerOnAJobForUnknownEvidenceFailsTheJobAndGoesOn(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	caseID := r.caseID
	if _, err := r.db.EnqueueJob(ctx, &caseID, ledger.JobDetect, map[string]any{"evidence_id": ledger.NewID()}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	item := r.addLog("ok.evtx", logBytes("fine"))
	w := r.worker(&fakeEngine{run: emitAll(2, "r1")})
	for i := 0; i < 2; i++ {
		if _, err := w.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := r.count(`SELECT count(*) FROM jobs WHERE kind = 'detect.evtx' AND status = 'failed'`); n != 1 {
		t.Errorf("failed jobs = %d", n)
	}
	if status, _ := r.run(item.ID); status != "done" {
		t.Errorf("the good file: %s", status)
	}
}

func TestMatchConversionUsesTheNormaliser(t *testing.T) {
	m := ev("r1", 7)
	dm := detect.ToLedger(m, "")
	if dm.Host == nil || dm.Host.Key != normalize.HostKey("fs01.corp.example") || dm.Severity != "high" || dm.RecordID != 7 || dm.EventID != 4688 {
		t.Fatalf("converted = %+v", dm)
	}
	if len(dm.Tactics) != 1 || dm.Tactics[0] != "execution" || len(dm.Techniques) != 1 || dm.Techniques[0] != "T1059.001" {
		t.Errorf("tags = %v %v", dm.Tactics, dm.Techniques)
	}
	if len(dm.Edges) == 0 || len(dm.Links) == 0 {
		t.Errorf("no graph from a 4688 event: %+v", dm)
	}
}

func TestSplitTagsAndSeverity(t *testing.T) {
	tactics, techniques := detect.SplitTags([]string{"attack.discovery", "attack.t1033", "attack.t1059.001", "attack.s0106", "attack.g0016", "car.2016-03-001", "ATTACK.Persistence", "attack.discovery", "attack.t1033"})
	if strings.Join(tactics, ",") != "discovery,persistence" || strings.Join(techniques, ",") != "T1033,T1059.001" {
		t.Errorf("tags = %v %v", tactics, techniques)
	}
	for in, want := range map[string]string{"informational": "info", "INFO": "info", "low": "low", "Medium": "medium", "high": "high", "critical": "critical", "": "info", "weird": "info"} {
		if got := detect.SeverityOf(in); got != want {
			t.Errorf("SeverityOf(%q) = %q, want %q", in, got, want)
		}
	}
}
