package ledger_test

import (
	"context"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func enqueue(t *testing.T, db *ledger.DB, kind string, payload any) string {
	t.Helper()
	id, err := db.EnqueueJob(context.Background(), nil, kind, payload, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// A job is claimed by one worker only, however many workers ask at once.
func TestJobClaimIsExclusiveUnderConcurrency(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	const jobs, workers = 40, 8
	for i := 0; i < jobs; i++ {
		enqueue(t, db, "collector.collect", map[string]int{"n": i})
	}
	var mu sync.Mutex
	claimed := map[string]int{}
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			name := "worker-" + string(rune('a'+w))
			for {
				job, err := db.ClaimJob(ctx, []string{"collector.collect"}, name)
				if err != nil {
					t.Error(err)
					return
				}
				if job == nil {
					return
				}
				mu.Lock()
				claimed[job.ID]++
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()
	if len(claimed) != jobs {
		t.Errorf("%d jobs were claimed, want %d", len(claimed), jobs)
	}
	for id, n := range claimed {
		if n != 1 {
			t.Errorf("job %s was claimed %d times", id, n)
		}
	}
}

func TestClaimOnlyTakesTheKindsAskedForAndRespectsRunAfter(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	enqueue(t, db, "other.kind", nil)
	later, err := db.EnqueueJob(ctx, nil, "collector.collect", map[string]string{"x": "y"}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if job, err := db.ClaimJob(ctx, []string{"collector.collect"}, "w"); err != nil || job != nil {
		t.Fatalf("claim = %+v err = %v, want nothing yet", job, err)
	}
	mustExec(t, db, `UPDATE jobs SET run_after = now() - interval '1 second' WHERE id = $1`, later)
	job, err := db.ClaimJob(ctx, []string{"collector.collect"}, "w")
	if err != nil || job == nil || job.ID != later || job.Attempts != 1 || job.Kind != "collector.collect" {
		t.Fatalf("claim = %+v err = %v", job, err)
	}
	if string(job.Payload) != `{"x": "y"}` {
		t.Errorf("payload = %s", job.Payload)
	}
}

// Review Focus 4: a worker that stops mid-job loses its lease; the job comes back.
func TestJobLeaseExpiresAndHeartbeatKeepsIt(t *testing.T) {
	old := ledger.JobVisibilityTimeout
	ledger.JobVisibilityTimeout = 300 * time.Millisecond
	defer func() { ledger.JobVisibilityTimeout = old }()
	db := ledgertest.Open(t)
	ctx := context.Background()
	id := enqueue(t, db, "collector.collect", nil)
	job, err := db.ClaimJob(ctx, []string{"collector.collect"}, "dead-worker")
	if err != nil || job == nil {
		t.Fatal(job, err)
	}
	if other, _ := db.ClaimJob(ctx, []string{"collector.collect"}, "second"); other != nil {
		t.Fatalf("a job under a live lease was claimed again: %+v", other)
	}
	for i := 0; i < 3; i++ {
		time.Sleep(150 * time.Millisecond)
		if err := db.TouchJob(ctx, id, "dead-worker"); err != nil {
			t.Fatalf("heartbeat: %v", err)
		}
	}
	if other, _ := db.ClaimJob(ctx, []string{"collector.collect"}, "second"); other != nil {
		t.Fatalf("a job with heartbeats was claimed: %+v", other)
	}
	time.Sleep(450 * time.Millisecond) // the worker is gone: no heartbeat
	again, err := db.ClaimJob(ctx, []string{"collector.collect"}, "second")
	if err != nil || again == nil || again.ID != id || again.Attempts != 2 {
		t.Fatalf("after the lease ran out: %+v err = %v, want the same job with attempts 2", again, err)
	}
	// The first worker comes back late. It has lost the job.
	if err := db.TouchJob(ctx, id, "dead-worker"); err != ledger.ErrLeaseLost {
		t.Errorf("late heartbeat: err = %v, want ErrLeaseLost", err)
	}
	if err := db.CompleteJob(ctx, id, "dead-worker"); err != ledger.ErrLeaseLost {
		t.Errorf("late complete: err = %v, want ErrLeaseLost", err)
	}
	if err := db.CompleteJob(ctx, id, "second"); err != nil {
		t.Errorf("complete: %v", err)
	}
}

func TestReleaseFailAndPoisonJobs(t *testing.T) {
	old := ledger.JobVisibilityTimeout
	ledger.JobVisibilityTimeout = time.Millisecond
	oldMax := ledger.MaxJobAttempts
	ledger.MaxJobAttempts = 3
	defer func() { ledger.JobVisibilityTimeout, ledger.MaxJobAttempts = old, oldMax }()
	db := ledgertest.Open(t)
	ctx := context.Background()

	id := enqueue(t, db, "collector.collect", nil)
	job, _ := db.ClaimJob(ctx, []string{"collector.collect"}, "w")
	// Waiting for the service is not a failed attempt.
	if err := db.ReleaseJob(ctx, id, "w", time.Hour); err != nil {
		t.Fatal(err)
	}
	var attempts int
	var status string
	row := func() {
		if err := db.QueryRow(ctx, `SELECT attempts, status FROM jobs WHERE id = $1`, id).Scan(&attempts, &status); err != nil {
			t.Fatal(err)
		}
	}
	row()
	if attempts != job.Attempts-1 || status != "queued" {
		t.Errorf("after release: attempts %d status %s", attempts, status)
	}
	if again, _ := db.ClaimJob(ctx, []string{"collector.collect"}, "w"); again != nil {
		t.Errorf("a released job came back before its time: %+v", again)
	}
	// A failure with a retry time goes back to the queue with its attempts counted.
	mustExec(t, db, `UPDATE jobs SET run_after = now() WHERE id = $1`, id)
	job, _ = db.ClaimJob(ctx, []string{"collector.collect"}, "w")
	if err := db.FailJob(ctx, id, "w", time.Millisecond, "boom"); err != nil {
		t.Fatal(err)
	}
	row()
	if status != "queued" || attempts != job.Attempts {
		t.Errorf("after fail with retry: attempts %d status %s", attempts, status)
	}
	// Without a retry the job is failed and stays failed.
	time.Sleep(5 * time.Millisecond)
	job, _ = db.ClaimJob(ctx, []string{"collector.collect"}, "w")
	if err := db.FailJob(ctx, id, "w", 0, "final"); err != nil {
		t.Fatal(err)
	}
	row()
	if status != "failed" {
		t.Errorf("status = %s, want failed", status)
	}
	if again, _ := db.ClaimJob(ctx, []string{"collector.collect"}, "w"); again != nil {
		t.Errorf("a failed job was claimed: %+v", again)
	}

	// A job whose worker keeps dying is failed after MaxJobAttempts, not claimed for ever.
	poison := enqueue(t, db, "collector.collect", nil)
	for i := 0; i < ledger.MaxJobAttempts; i++ {
		got, err := db.ClaimJob(ctx, []string{"collector.collect"}, "crashy")
		if err != nil || got == nil || got.ID != poison {
			t.Fatalf("claim %d = %+v err = %v", i+1, got, err)
		}
		time.Sleep(5 * time.Millisecond) // the lease runs out: the worker "crashed"
	}
	if got, _ := db.ClaimJob(ctx, []string{"collector.collect"}, "crashy"); got != nil {
		t.Fatalf("a job past its attempts was claimed: %+v", got)
	}
	if err := db.QueryRow(ctx, `SELECT status FROM jobs WHERE id = $1`, poison).Scan(&status); err != nil || status != "failed" {
		t.Errorf("poison job status = %q err = %v, want failed", status, err)
	}
}

func TestEnsurePeriodicJobQueuesOneAtATime(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := db.EnsurePeriodicJob(ctx, "collector.sync_endpoints", 0); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, db, `SELECT count(*) FROM jobs WHERE kind = 'collector.sync_endpoints'`); n != 1 {
		t.Fatalf("queued sync jobs = %d, want 1", n)
	}
	job, err := db.ClaimJob(ctx, []string{"collector.sync_endpoints"}, "w")
	if err != nil || job == nil {
		t.Fatal(job, err)
	}
	// While one runs, no second one is added.
	if created, _ := db.EnsurePeriodicJob(ctx, "collector.sync_endpoints", 0); created {
		t.Error("a sync job was queued while another runs")
	}
	if err := db.CompleteJob(ctx, job.ID, "w"); err != nil {
		t.Fatal(err)
	}
	created, err := db.EnsurePeriodicJob(ctx, "collector.sync_endpoints", time.Hour)
	if err != nil || !created {
		t.Fatalf("created = %v err = %v", created, err)
	}
	// Finished periodic jobs do not pile up.
	mustExec(t, db, `UPDATE jobs SET finished_at = now() - interval '2 hours' WHERE status = 'done'`)
	if _, err := db.EnsurePeriodicJob(ctx, "collector.sync_endpoints", time.Hour); err != nil {
		t.Fatal(err)
	}
	var statuses []string
	rows, _ := db.Query(ctx, `SELECT status FROM jobs WHERE kind = 'collector.sync_endpoints'`)
	for rows.Next() {
		var s string
		rows.Scan(&s)
		statuses = append(statuses, s)
	}
	rows.Close()
	sort.Strings(statuses)
	if len(statuses) != 1 || statuses[0] != "queued" {
		t.Errorf("sync jobs = %v, want one queued job and no old done ones", statuses)
	}
}
