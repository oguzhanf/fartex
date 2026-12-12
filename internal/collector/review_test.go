package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	assets "github.com/oguzhanf/fartex/deploy/collector"
	"github.com/oguzhanf/fartex/internal/collector/vr"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// Tests for the findings of the security review of part M1b (2026-12-12).

func (r *rig) requestWith(endpointID, limits string) ledger.Collection {
	r.t.Helper()
	col, _, err := r.db.CreateCollection(context.Background(), ledger.NewCollection{
		CaseID: r.caseID, EndpointID: endpointID, Profile: "triage-linux", Limits: json.RawMessage(limits), Actor: "operator"})
	if err != nil {
		r.t.Fatal(err)
	}
	return col
}

func limitsJSON(maxBytes int64, maxFiles int) string {
	return fmt.Sprintf(`{"timeout_seconds":900,"max_bytes":%d,"cpu_percent":25,"max_files":%d}`, maxBytes, maxFiles)
}

func (r *rig) addEndpoint(clientID, host string) ledger.Endpoint {
	r.t.Helper()
	r.vr.mu.Lock()
	r.vr.clients = append(r.vr.clients, vr.Endpoint{ClientID: clientID, Hostname: host, OS: "linux", LastSeen: time.Now(), Raw: json.RawMessage(`{}`)})
	r.vr.mu.Unlock()
	if o := r.worker.sync(context.Background()); o.err != nil {
		r.t.Fatal(o.err)
	}
	list, _ := r.db.ListEndpoints(context.Background())
	for _, e := range list {
		if e.ClientID == clientID {
			return e
		}
	}
	r.t.Fatal("endpoint was not synced")
	return ledger.Endpoint{}
}

func (r *rig) totalDeadline() time.Duration {
	return r.worker.waitAllowance() + 900*time.Second + r.worker.grace()
}

// --- Item 1: overall deadline and worker slots -----------------------------------

func TestStuckRunningFlowFailsAtTheOverallDeadline(t *testing.T) {
	r := newRig(t)
	r.vr.setPhase(vr.PhaseRunning)
	col := r.request()
	if o := r.drive(col.ID); o.err != nil || !o.poll {
		t.Fatalf("first look: %+v", o)
	}
	if got := r.get(col.ID); got.Status != ledger.StatusRunning || got.StartedAt == nil {
		t.Fatalf("collection = %s, want running and started", got.Status)
	}
	// The endpoint went away in the middle of the flow. Nothing changes for ever,
	// unless the collector stops waiting.
	r.worker.Now = func() time.Time { return col.RequestedAt.Add(r.totalDeadline() - time.Minute) }
	if o := r.drive(col.ID); !o.poll {
		t.Fatalf("before the deadline the collection still waits: %+v", o)
	}
	r.worker.Now = func() time.Time { return col.RequestedAt.Add(r.totalDeadline() + time.Second) }
	if o := r.drive(col.ID); o.err != nil || o.poll || o.free {
		t.Fatalf("after the deadline: %+v", o)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusFailed || !strings.Contains(got.Message, "did not finish") || got.FinishedAt == nil {
		t.Fatalf("collection = %s %q", got.Status, got.Message)
	}
	if n := r.runJobs(JobCancelPending); n != 1 || r.vr.cancels != 1 {
		t.Errorf("flow cancel jobs run = %d, cancels = %d, want 1 and 1", n, r.vr.cancels)
	}
	// The endpoint and profile are free again.
	if _, created, err := r.db.CreateCollection(context.Background(), ledger.NewCollection{
		CaseID: r.caseID, EndpointID: r.end.ID, Profile: "triage-linux", Limits: got.Limits, Actor: "operator"}); err != nil || !created {
		t.Errorf("a new request after the deadline: created=%v err=%v", created, err)
	}
}

func TestACollectionThatNeverStartedExpiresAtTheOverallDeadline(t *testing.T) {
	r := newRig(t)
	r.vr.setDown(true) // the collector cannot reach Velociraptor for a very long time
	col := r.request()
	r.worker.Now = func() time.Time { return col.RequestedAt.Add(r.totalDeadline() + time.Second) }
	if o := r.drive(col.ID); o.err != nil || o.poll || o.free {
		t.Fatalf("outcome = %+v: past the deadline the collector must not keep waiting for Velociraptor", o)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusExpired || got.FinishedAt == nil || !strings.Contains(got.Message, "did not start") {
		t.Fatalf("collection = %s %q", got.Status, got.Message)
	}
	if n := r.count(`SELECT count(*) FROM jobs WHERE kind = $1`, JobCancelPending); n != 0 {
		t.Errorf("a cancel job was queued for a collection without a flow")
	}
}

func TestDeadlineDuringTheCopyKeepsWhatWasStoredAndSaysSo(t *testing.T) {
	r := newRig(t)
	r.vr.files = []fakeFile{goodFile("/up/a", "/etc/a", "alpha"), goodFile("/up/b", "/etc/b", "bravo"), goodFile("/up/c", "/etc/c", "charlie")}
	col := r.request()
	r.vr.mu.Lock()
	r.vr.afterRead = func(vfs string) {
		if vfs == "/up/a" {
			r.worker.Now = func() time.Time { return col.RequestedAt.Add(r.totalDeadline() + time.Second) }
		}
	}
	r.vr.mu.Unlock()
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusPartial || got.Message != "The time allowed for this collection ran out. 1 of 3 files were stored and kept." {
		t.Fatalf("collection = %s %q", got.Status, got.Message)
	}
	if n := r.count(`SELECT count(*) FROM evidence WHERE case_id = $1`, r.caseID); n != 1 {
		t.Errorf("evidence rows = %d, want the one that was stored", n)
	}
}

func TestWaitingCollectionsDoNotHoldWorkerSlots(t *testing.T) {
	r := newRig(t)
	r.worker.Concurrency = 2
	r.vr.setPhase(vr.PhaseWaiting)
	var ids []string
	ids = append(ids, r.request().ID)
	for i := 2; i <= 5; i++ {
		e := r.addEndpoint(fmt.Sprintf("C.00000000000000a%d", i), fmt.Sprintf("host-%d", i))
		ids = append(ids, r.requestWith(e.ID, limitsJSON(1<<30, 100)).ID)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.worker.Run(ctx) }()
	defer func() { stop(); <-done }()

	deadline := time.Now().Add(8 * time.Second)
	for _, id := range ids {
		for {
			if got := r.get(id); got.Status == ledger.StatusWaitingEndpoint && got.FlowID != nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("collection %s is %s: five waiting collections and two slots must all be served", id, r.get(id).Status)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	// The endpoint list is still refreshed, and a cancel still reaches the flow.
	r.addEndpointToServerOnly("C.00000000000000b9", "late-host")
	if _, err := r.db.EnqueueJob(ctx, nil, JobSync, map[string]any{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "the sync job to run while five collections wait", func() bool {
		list, _ := r.db.ListEndpoints(ctx)
		for _, e := range list {
			if e.ClientID == "C.00000000000000b9" {
				return true
			}
		}
		return false
	})
	if _, changed, err := r.db.CancelCollection(ctx, ids[0], "operator"); err != nil || !changed {
		t.Fatal(changed, err)
	}
	waitUntil(t, 5*time.Second, "the flow of the cancelled collection to be cancelled", func() bool {
		r.vr.mu.Lock()
		defer r.vr.mu.Unlock()
		return r.vr.cancels >= 1
	})
}

func (r *rig) addEndpointToServerOnly(clientID, host string) {
	r.vr.mu.Lock()
	r.vr.clients = append(r.vr.clients, vr.Endpoint{ClientID: clientID, Hostname: host, OS: "linux", LastSeen: time.Now(), Raw: json.RawMessage(`{}`)})
	r.vr.mu.Unlock()
}

func waitUntil(t *testing.T, limit time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestSyncAndCancelRunWhileEverySlotIsCopying(t *testing.T) {
	r := newRig(t)
	r.worker.Concurrency = 1
	big := fakeFile{Upload: vr.Upload{VfsPath: "/up/big", Path: "/big", Size: 100 << 10, SHA256: sum("x")}, Content: "x"}
	r.vr.files = []fakeFile{big}
	r.vr.block = map[string]bool{"/up/big": true}
	col := r.request()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.worker.Run(ctx) }()
	defer func() { stop(); <-done }()
	waitUntil(t, 5*time.Second, "the copy to start", func() bool { return r.vr.readCount("/up/big") == 1 })

	r.addEndpointToServerOnly("C.00000000000000c1", "while-copying")
	if _, err := r.db.EnqueueJob(ctx, nil, JobSync, map[string]any{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "the sync job to run while the only slot copies", func() bool {
		list, _ := r.db.ListEndpoints(ctx)
		for _, e := range list {
			if e.ClientID == "C.00000000000000c1" {
				return true
			}
		}
		return false
	})
	_ = col
}

// --- Item 2: a timeout is not "away" ---------------------------------------------

func TestATimeoutCountsAsAnAttemptAndDoesNotMarkTheServiceAway(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	col := r.request()
	if err := r.db.SetCollectorState(ctx, true); err != nil {
		t.Fatal(err)
	}
	r.vr.statusErr = &vr.Error{Kind: vr.KindTimeout, Op: "flow status"}
	job, _ := r.db.ClaimJob(ctx, []string{JobCollect}, "w")
	r.worker.runJob(ctx, job, "w")
	var status string
	var attempts int
	if err := r.db.QueryRow(ctx, `SELECT status, attempts FROM jobs WHERE id = $1`, job.ID).Scan(&status, &attempts); err != nil {
		t.Fatal(err)
	}
	if status != "queued" || attempts != 1 {
		t.Errorf("after a timeout the job is %s with %d attempts, want queued with 1: a timeout is an attempt", status, attempts)
	}
	if state, _ := r.db.GetCollectorState(ctx); !state.Reachable {
		t.Error("a timeout set collector.reachable to false")
	}
	if got := r.get(col.ID); got.Status != ledger.StatusWaitingEndpoint && got.Status != ledger.StatusQueued {
		t.Errorf("collection ended as %s", got.Status)
	}

	// An unreachable server is a free retry and does mark the service away.
	r2 := newRig(t)
	r2.request()
	if err := r2.db.SetCollectorState(ctx, true); err != nil {
		t.Fatal(err)
	}
	r2.vr.statusErr = &vr.Error{Kind: vr.KindUnreachable, Op: "flow status"}
	job, _ = r2.db.ClaimJob(ctx, []string{JobCollect}, "w")
	r2.worker.runJob(ctx, job, "w")
	if err := r2.db.QueryRow(ctx, `SELECT status, attempts FROM jobs WHERE id = $1`, job.ID).Scan(&status, &attempts); err != nil {
		t.Fatal(err)
	}
	if status != "queued" || attempts != 0 {
		t.Errorf("after an unreachable server the job is %s with %d attempts, want queued with 0", status, attempts)
	}
	if state, _ := r2.db.GetCollectorState(ctx); state.Reachable {
		t.Error("an unreachable server did not set collector.reachable to false")
	}
}

func TestMonitorKeepsItsAnswerWhenTheProbeTimesOut(t *testing.T) {
	r := newRig(t)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.worker.Run(ctx) }()
	defer func() { stop(); <-done }()
	waitUntil(t, 5*time.Second, "reachable", func() bool { s, _ := r.db.GetCollectorState(ctx); return s.Reachable })
	before, _ := r.db.GetCollectorState(ctx)
	r.vr.mu.Lock()
	r.vr.artifactsErr = &vr.Error{Kind: vr.KindTimeout, Op: "artifact list"}
	r.vr.mu.Unlock()
	time.Sleep(200 * time.Millisecond)
	after, _ := r.db.GetCollectorState(ctx)
	if !after.Reachable || !after.Since.Equal(*before.Since) {
		t.Errorf("a slow answer changed the state: %+v then %+v", before, after)
	}
	if !after.Heartbeat.After(*before.Heartbeat) {
		t.Errorf("the heartbeat stopped while the probe timed out")
	}
	r.vr.mu.Lock()
	r.vr.artifactsErr = &vr.Error{Kind: vr.KindUnreachable, Op: "artifact list"}
	r.vr.mu.Unlock()
	waitUntil(t, 5*time.Second, "not reachable", func() bool { s, _ := r.db.GetCollectorState(ctx); return !s.Reachable })
}

// --- Item 3: limits that fartex enforces itself ------------------------------------

func TestFileCountCapStopsTheCopyAndSaysSo(t *testing.T) {
	r := newRig(t)
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		r.vr.files = append(r.vr.files, goodFile("/up/"+n, "/etc/"+n, "content "+n))
	}
	col := r.requestWith(r.end.ID, limitsJSON(1<<30, 3))
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusPartial || got.Message != "The collection reached its size limit. 3 of 5 files were stored." {
		t.Fatalf("collection = %s %q", got.Status, got.Message)
	}
	if n := r.count(`SELECT count(*) FROM evidence WHERE case_id = $1`, r.caseID); n != 3 {
		t.Errorf("evidence rows = %d, want 3", n)
	}
}

func TestDefaultFileCapIsTenThousandInTheProfileLimits(t *testing.T) {
	if vr.DefaultMaxFiles != 10000 {
		t.Fatalf("DefaultMaxFiles = %d, want 10000", vr.DefaultMaxFiles)
	}
	if got := (vr.Limits{}).FileCap(); got != 10000 {
		t.Errorf("a collection without max_files has a cap of %d", got)
	}
	profiles, err := LoadProfiles(assets.Files)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range profiles {
		if p.Limits.MaxFiles != vr.DefaultMaxFiles {
			t.Errorf("profile %s has max_files %d, want %d in its limits", p.ID, p.Limits.MaxFiles, vr.DefaultMaxFiles)
		}
	}
}

func TestByteBudgetStopsTheCopyAtTheLimit(t *testing.T) {
	r := newRig(t)
	r.vr.files = []fakeFile{goodFile("/up/a", "/etc/a", "1234"), goodFile("/up/b", "/etc/b", "5678"), goodFile("/up/c", "/etc/c", "9012")}
	col := r.requestWith(r.end.ID, limitsJSON(10, 100))
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusPartial || got.Message != "The collection reached its size limit. 2 of 3 files were stored." {
		t.Fatalf("collection = %s %q", got.Status, got.Message)
	}
	if got.Stats.BytesDone > 10 {
		t.Errorf("bytes stored = %d, more than the limit of 10", got.Stats.BytesDone)
	}
	if n := len(r.storedBlobs()); n != 2 {
		t.Errorf("blobs in the evidence store = %d, want 2", n)
	}
	if r.vr.readCount("/up/c") != 0 {
		t.Errorf("the file that does not fit was read")
	}
}

func (r *rig) storedBlobs() []string {
	var blobs []string
	for _, f := range r.storedFiles() {
		if strings.HasPrefix(f, "sha256/") {
			blobs = append(blobs, f)
		}
	}
	return blobs
}

// A server that reports a small size and delivers more is not believed: the
// bytes actually read decide.
func TestBytesActuallyReadAreCountedNotTheReportedSize(t *testing.T) {
	r := newRig(t)
	liar := "much more than three bytes"
	small := fakeFile{Upload: vr.Upload{VfsPath: "/up/liar", Path: "/etc/liar", Size: 3, SHA256: sum(liar)}, Content: liar}
	bigLiar := strings.Repeat("y", vr.SmallFileMax+50)
	large := fakeFile{Upload: vr.Upload{VfsPath: "/up/liar2", Path: "/etc/liar2", Size: vr.SmallFileMax + 10, SHA256: sum(bigLiar)}, Content: bigLiar}
	r.vr.files = []fakeFile{small, large, goodFile("/up/ok", "/etc/ok", "fine")}
	col := r.requestWith(r.end.ID, limitsJSON(1<<20, 100))
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusPartial || got.Stats.FilesDone != 1 || got.Stats.FilesFailed != 2 || got.Stats.BytesDone != 4 {
		t.Fatalf("collection = %s %+v %q", got.Status, got.Stats, got.Message)
	}
	files, _ := r.db.CollectionFiles(context.Background(), col.ID)
	for _, vfs := range []string{"/up/liar", "/up/liar2"} {
		if f := files[fileKey(vfs)]; f.Status != "failed" || !strings.Contains(f.Reason, "longer than the collection service said") {
			t.Errorf("%s = %+v", vfs, f)
		}
	}
	if n := len(r.storedBlobs()); n != 1 {
		t.Errorf("blobs in the evidence store = %d, want only the honest file", n)
	}
	for _, f := range r.storedFiles() {
		if strings.HasPrefix(f, "tmp/") {
			t.Errorf("temporary file left behind: %s", f)
		}
	}
}

func TestResultTablesCountAgainstTheByteBudget(t *testing.T) {
	r := newRig(t)
	r.vr.files = []fakeFile{goodFile("/up/a", "/etc/a", "alpha")}
	r.vr.tables["Linux.Sys.Pslist"] = []string{`{"Pid":1,"Name":"init"}`, `{"Pid":2,"Name":"kthreadd"}`}
	col := r.requestWith(r.end.ID, limitsJSON(12, 100))
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusPartial || got.Message != "The collection reached its size limit. 1 of 2 files were stored." {
		t.Fatalf("collection = %s %q", got.Status, got.Message)
	}
	if got.Stats.BytesDone > 12 {
		t.Errorf("bytes stored = %d", got.Stats.BytesDone)
	}
}

func TestSmallFilesAreReadInBatches(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 70; i++ {
		r.vr.files = append(r.vr.files, goodFile(fmt.Sprintf("/up/%03d", i), fmt.Sprintf("/etc/f%03d", i), fmt.Sprintf("content-%03d", i)))
	}
	bigContent := strings.Repeat("z", vr.SmallFileMax+1)
	r.vr.files = append(r.vr.files, goodFile("/up/big", "/etc/big", bigContent))
	col := r.request()
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusDone || got.Stats.FilesDone != 71 {
		t.Fatalf("collection = %s %q %+v", got.Status, got.Message, got.Stats)
	}
	if r.vr.batchCalls != 3 {
		t.Errorf("batch calls = %d, want 3 (32 + 32 + 6 files): one program call for each file is too slow", r.vr.batchCalls)
	}
	if r.vr.singleReads != 1 {
		t.Errorf("single reads = %d, want 1 (the file above SmallFileMax)", r.vr.singleReads)
	}
}

func TestABatchProblemFailsOnlyTheFilesConcerned(t *testing.T) {
	r := newRig(t)
	cut := goodFile("/up/cut", "/etc/cut", "a file that stops early")
	cut.CutAt = 4
	r.vr.files = []fakeFile{goodFile("/up/a", "/etc/a", "alpha"), cut, goodFile("/up/gone", "/etc/gone", "never delivered"), goodFile("/up/b", "/etc/b", "bravo")}
	r.vr.omitInBatch = map[string]bool{"/up/gone": true}
	col := r.request()
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusPartial || got.Stats.FilesDone != 2 || got.Stats.FilesFailed != 2 {
		t.Fatalf("collection = %s %q %+v", got.Status, got.Message, got.Stats)
	}
	files, _ := r.db.CollectionFiles(context.Background(), col.ID)
	if !strings.Contains(files[fileKey("/up/cut")].Reason, "stopped early") || !strings.Contains(files[fileKey("/up/gone")].Reason, "did not return") {
		t.Errorf("reasons: %+v / %+v", files[fileKey("/up/cut")], files[fileKey("/up/gone")])
	}

	// When the batch call itself fails, every file is tried on its own.
	r2 := newRig(t)
	r2.vr.files = []fakeFile{goodFile("/up/a", "/etc/a", "alpha"), goodFile("/up/b", "/etc/b", "bravo")}
	r2.vr.batchErr = &vr.Error{Kind: vr.KindProtocol, Op: "read uploads"}
	col2 := r2.request()
	if o := r2.run(col2.ID); o.err != nil {
		t.Fatal(o.err)
	}
	if got := r2.get(col2.ID); got.Status != ledger.StatusDone || got.Stats.FilesDone != 2 || r2.vr.singleReads != 2 {
		t.Fatalf("after a failed batch: %s %q %+v single reads %d", got.Status, got.Message, got.Stats, r2.vr.singleReads)
	}
}

// --- Item 6: the flow id window ------------------------------------------------------

func TestACrashAfterTheFlowStartedDoesNotStartASecondFlow(t *testing.T) {
	r := newRig(t)
	r.vr.files = []fakeFile{goodFile("/up/a", "/etc/a", "alpha")}
	col := r.request()
	crashCtx, crash := context.WithCancel(context.Background())
	r.vr.mu.Lock()
	r.vr.startHook = func(string) { crash() } // the process dies before the flow id is written
	r.vr.mu.Unlock()
	if o := r.worker.drive(crashCtx, col.ID); o.err == nil {
		t.Fatalf("the interrupted attempt reported success: %+v", o)
	}
	if got := r.get(col.ID); got.FlowID != nil || got.Status != ledger.StatusQueued {
		t.Fatalf("after the crash: %s flow %v", got.Status, got.FlowID)
	}
	r.vr.mu.Lock()
	r.vr.startHook = nil
	r.vr.mu.Unlock()
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	final := r.get(col.ID)
	if final.Status != ledger.StatusDone || final.FlowID == nil || *final.FlowID != "F.ABCDEF1" {
		t.Fatalf("final = %s %v %q", final.Status, final.FlowID, final.Message)
	}
	if r.vr.starts != 1 {
		t.Errorf("flows started = %d, want 1: the retry must find the flow, not start another", r.vr.starts)
	}
}

func TestAmbiguousFlowsAfterACrashAreCancelledAndTheCollectionFails(t *testing.T) {
	r := newRig(t)
	r.vr.setPhase(vr.PhaseRunning) // the candidate flows are still running
	col := r.request()
	if _, _, err := r.db.MarkStartIntent(context.Background(), col.ID); err != nil {
		t.Fatal(err)
	}
	artifacts := []string{"Generic.Collectors.File", "Linux.Sys.Pslist", "Linux.Network.Netstat", "Linux.Sys.Crontab"}
	now := time.Now()
	r.vr.flows = []fakeFlow{
		{ID: "F.AAAA0001", Client: testClientID, Artifacts: artifacts, Created: now, Creator: "collector"},
		{ID: "F.AAAA0002", Client: testClientID, Artifacts: artifacts, Created: now, Creator: "collector"},
	}
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusFailed || !strings.Contains(got.Message, "interrupted while it started") {
		t.Fatalf("collection = %s %q", got.Status, got.Message)
	}
	if r.vr.starts != 0 {
		t.Errorf("a flow was started although two candidates exist")
	}
	r.runJobs(JobCancelPending)
	if len(r.vr.cancelled) != 2 {
		t.Errorf("cancelled flows = %v, want both candidates", r.vr.cancelled)
	}
}

func TestFlowsThatAreNotOursAreNotAdopted(t *testing.T) {
	r := newRig(t)
	r.vr.files = []fakeFile{goodFile("/up/a", "/etc/a", "alpha")}
	other := r.addEndpoint("C.00000000000000d1", "other")
	first := r.requestWith(other.ID, limitsJSON(1<<30, 100))
	flow := "F.KNOWN0001"
	msg := "Waiting for the endpoint"
	if _, _, err := r.db.UpdateCollection(context.Background(), first.ID, ledger.CollectionChange{
		From: []string{ledger.StatusQueued}, Status: ledger.StatusWaitingEndpoint, FlowID: &flow, Message: &msg}); err != nil {
		t.Fatal(err)
	}
	col := r.request()
	intent, _, err := r.db.MarkStartIntent(context.Background(), col.ID)
	if err != nil {
		t.Fatal(err)
	}
	artifacts := []string{"Generic.Collectors.File", "Linux.Sys.Pslist", "Linux.Network.Netstat", "Linux.Sys.Crontab"}
	r.vr.flows = []fakeFlow{
		{ID: "F.OLD00001", Client: testClientID, Artifacts: artifacts, Created: intent.Add(-time.Hour), Creator: "collector"},
		{ID: "F.OTHER001", Client: testClientID, Artifacts: artifacts, Created: intent.Add(time.Second), Creator: "InterrogationService"},
		{ID: "F.ARTIFACT1", Client: testClientID, Artifacts: []string{"Generic.Client.Info"}, Created: intent.Add(time.Second), Creator: "collector"},
		{ID: flow, Client: testClientID, Artifacts: artifacts, Created: intent.Add(time.Second), Creator: "collector"},
	}
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusDone || r.vr.starts != 1 || got.FlowID == nil || *got.FlowID == flow {
		t.Fatalf("collection = %s flow %v starts %d: only an unrecorded flow of ours, made after the intent, may be adopted", got.Status, got.FlowID, r.vr.starts)
	}
}

func TestACancelWhileTheFlowIsBeingStartedStillCancelsTheFlow(t *testing.T) {
	r := newRig(t)
	r.vr.setPhase(vr.PhaseWaiting)
	col := r.request()
	r.vr.mu.Lock()
	r.vr.startHook = func(string) { r.db.CancelCollection(context.Background(), col.ID, "operator") }
	r.vr.mu.Unlock()
	if o := r.drive(col.ID); o.err != nil || o.poll {
		t.Fatalf("outcome = %+v", o)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusCancelled || got.FlowID == nil {
		t.Fatalf("collection = %s flow %v: the flow id must be kept", got.Status, got.FlowID)
	}
	if r.runJobs(JobCancelPending) != 1 || len(r.vr.cancelled) != 1 || r.vr.cancelled[0] != *got.FlowID {
		t.Errorf("cancelled flows = %v", r.vr.cancelled)
	}
}

// --- Item 7: a failed cancel is retried as a job -------------------------------------

func TestAFailedFlowCancelIsRetriedByItsJob(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.vr.setPhase(vr.PhaseWaiting)
	col := r.request()
	r.drive(col.ID)
	r.db.CancelCollection(ctx, col.ID, "operator")
	r.vr.mu.Lock()
	r.vr.cancelErr = &vr.Error{Kind: vr.KindFailed, Op: "cancel flow"}
	r.vr.mu.Unlock()
	job, _ := r.db.ClaimJob(ctx, []string{JobCancelPending}, "w")
	r.worker.runJob(ctx, job, "w")
	var status string
	var attempts int
	if err := r.db.QueryRow(ctx, `SELECT status, attempts FROM jobs WHERE id = $1`, job.ID).Scan(&status, &attempts); err != nil {
		t.Fatal(err)
	}
	if status != "queued" || attempts != 1 {
		t.Fatalf("the cancel job is %s after %d attempts, want queued for a retry", status, attempts)
	}
	if got := r.get(col.ID); got.FlowID == nil {
		t.Fatal("the flow id was lost")
	}
	r.vr.mu.Lock()
	r.vr.cancelErr = nil
	r.vr.mu.Unlock()
	if _, err := r.db.Exec(ctx, `UPDATE jobs SET run_after = now() WHERE id = $1`, job.ID); err != nil {
		t.Fatal(err)
	}
	if n := r.runJobs(JobCancelPending); n != 1 || r.vr.cancels != 1 {
		t.Errorf("retry: jobs run = %d, cancels = %d", n, r.vr.cancels)
	}
}

// --- Item 8: one bad upload ------------------------------------------------------------

func TestOneBadUploadFailsOnlyThatFile(t *testing.T) {
	r := newRig(t)
	sh := sum("x")
	r.vr.files = []fakeFile{
		goodFile("/up/good", "/etc/good", "good bytes"),
		{Upload: vr.Upload{VfsPath: "/up/neg", Path: "/etc/neg", Size: -5, SHA256: sh}, Content: "x"},
		{Upload: vr.Upload{VfsPath: "", Path: "/etc/nopath", Size: 1, SHA256: sh}, Content: "x"},
		{Upload: vr.Upload{VfsPath: "", Path: "", Size: 1, SHA256: sh}, Content: "x"},
		{Upload: vr.Upload{VfsPath: "/up/longname", Path: "/" + strings.Repeat("n", 5000), Size: 1, SHA256: sh}, Content: "x"},
	}
	col := r.request()
	if o := r.run(col.ID); o.err != nil {
		t.Fatalf("one bad upload must not fail the job: %v", o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusPartial || got.Stats.FilesDone != 1 || got.Stats.FilesFailed != 4 || got.Stats.FilesTotal != 5 {
		t.Fatalf("collection = %s %q %+v", got.Status, got.Message, got.Stats)
	}
	files, _ := r.db.CollectionFiles(context.Background(), col.ID)
	failed := 0
	for _, f := range files {
		if f.Status == "failed" {
			failed++
			if f.Reason == "" {
				t.Errorf("a failed file has no reason: %+v", f)
			}
		}
	}
	if failed != 4 {
		t.Errorf("failed rows = %d, want 4: two uploads with an empty path must not share one row", failed)
	}
}

// --- Item 10: honesty --------------------------------------------------------------------

func TestNothingCollectedIsNotDone(t *testing.T) {
	r := newRig(t)
	col := r.request()
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusFailed || !strings.HasPrefix(got.Message, "Nothing was collected.") {
		t.Fatalf("collection = %s %q, want failed with %q", got.Status, got.Message, "Nothing was collected.")
	}
}

func TestACancelInterruptsACopyInProgress(t *testing.T) {
	r := newRig(t)
	big := fakeFile{Upload: vr.Upload{VfsPath: "/up/big", Path: "/big", Size: 100 << 10, SHA256: sum("x")}, Content: "x"}
	r.vr.files = []fakeFile{big}
	r.vr.block = map[string]bool{"/up/big": true}
	col := r.request()
	done := make(chan outcome, 1)
	go func() { done <- r.run(col.ID) }()
	waitUntil(t, 5*time.Second, "the copy to start", func() bool { return r.vr.readCount("/up/big") == 1 })
	started := time.Now()
	if _, changed, err := r.db.CancelCollection(context.Background(), col.ID, "operator"); err != nil || !changed {
		t.Fatal(changed, err)
	}
	select {
	case o := <-done:
		if o.err != nil {
			t.Fatalf("outcome = %+v", o)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the copy was not interrupted by the cancel")
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("the cancel took %v to reach the copy", elapsed)
	}
	if got := r.get(col.ID); got.Status != ledger.StatusCancelled {
		t.Errorf("status = %s", got.Status)
	}
	for _, f := range r.storedFiles() {
		t.Errorf("a file is left in the store: %s", f)
	}
}

// --- Item 12 -------------------------------------------------------------------------------

func TestJobFailureMessageHidesTheServiceText(t *testing.T) {
	r := newRig(t)
	col := r.request()
	job, _ := r.db.ClaimJob(context.Background(), []string{JobCollect}, "w")
	job.Attempts = ledger.MaxJobAttempts
	r.vr.statusErr = &vr.Error{Kind: vr.KindFailed, Op: "flow status", Detail: "rpc error: desc = SECRET-STDERR-TEXT /etc/shadow"}
	r.worker.runJob(context.Background(), job, "w")
	got := r.get(col.ID)
	if got.Status != ledger.StatusFailed || strings.Contains(got.Message, "SECRET-STDERR-TEXT") || strings.Contains(got.Message, "rpc error") {
		t.Fatalf("message = %q: text of the collection service must stay in the log", got.Message)
	}
}
