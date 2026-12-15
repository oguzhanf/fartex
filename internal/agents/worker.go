package agents

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oguzhanf/fartex/internal/agents/playbook"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// Worker takes investigation jobs from the ledger queue and runs them, one at a time.
type Worker struct {
	Jobs   JobStore
	Runner *Runner
	// Name tells the queue who holds a job.
	Name string
	Log  func(format string, args ...any)
	// PollInterval is the wait when the queue is empty. Zero means one second.
	PollInterval time.Duration
	// RetryDelay is the wait before a job is tried again after an error. Zero means ten seconds.
	RetryDelay time.Duration
	// Heartbeat is how often the lease of a job is renewed. Zero means a third of
	// the visibility timeout of the queue.
	Heartbeat time.Duration

	claimed  atomic.Int64
	suffix   string
	suffixed sync.Once
	lastBeat atomic.Int64
	busy     atomic.Int64
}

func (w *Worker) logf(format string, args ...any) {
	if w.Log != nil {
		w.Log(format, args...)
	}
}

// Busy reports whether an investigation is running now.
func (w *Worker) Busy() bool { return w.busy.Load() > 0 }

// LastBeat is when the worker last looked at the queue. The health check reads it.
func (w *Worker) LastBeat() time.Time {
	n := w.lastBeat.Load()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}

// staleSweeper ends runs that no process works on. *ledger.DB implements it.
type staleSweeper interface {
	FailStaleAgentRuns(ctx context.Context) (int, error)
}

// workerName is the name under which this process claims jobs: the configured name,
// a random part chosen once for the process, and a counter. Two processes that were
// given the same name (a container that restarts, two replicas) never hold each
// other's jobs, and a job whose worker died is told apart from one that is alive.
func (w *Worker) workerName() string {
	w.suffixed.Do(func() {
		var b [4]byte
		if _, err := rand.Read(b[:]); err != nil {
			binary.BigEndian.PutUint32(b[:], uint32(time.Now().UnixNano()))
		}
		w.suffix = hex.EncodeToString(b[:])
	})
	return fmt.Sprintf("%s-%s-%d", w.Name, w.suffix, w.claimed.Add(1))
}

// Run takes jobs until ctx ends. When it starts it ends the runs that were left
// running by a service that stopped (their jobs have no heartbeat), so that such a
// run does not hold its case until somebody cancels it.
func (w *Worker) Run(ctx context.Context) error {
	if w.Jobs == nil || w.Runner == nil || w.Runner.FixtureTree != nil {
		return errors.New("the worker is not set up")
	}
	if sweeper, ok := w.Jobs.(staleSweeper); ok {
		if n, err := sweeper.FailStaleAgentRuns(ctx); err != nil {
			w.logf("the investigation worker could not check for stale runs: %v", err)
		} else if n > 0 {
			w.logf("the investigation worker ended %d runs that no process was working on", n)
		}
	}
	poll := w.PollInterval
	if poll <= 0 {
		poll = time.Second
	}
	for ctx.Err() == nil {
		did, err := w.Step(ctx)
		if err != nil && ctx.Err() == nil {
			w.logf("the investigation worker could not take a job: %v", err)
		}
		if did && err == nil {
			continue
		}
		select {
		case <-time.After(poll):
		case <-ctx.Done():
		}
	}
	return nil
}

// Step takes at most one job and does it. It reports whether it found one.
func (w *Worker) Step(ctx context.Context) (bool, error) {
	if w.Runner != nil && w.Runner.FixtureTree != nil {
		return false, errTree
	}
	w.lastBeat.Store(time.Now().UnixNano())
	name := w.workerName()
	job, err := w.Jobs.ClaimJob(ctx, []string{ledger.JobInvestigate}, name)
	if err != nil || job == nil {
		return false, err
	}
	w.busy.Add(1)
	w.runJob(ctx, job, name)
	w.busy.Add(-1)
	w.lastBeat.Store(time.Now().UnixNano())
	return true, nil
}

// The dedicated queue is claimed with the lead lease. Saving the child
// result closes the job atomically. There is deliberately no heartbeat or
// legacy CompleteJob call on this path.
func (w *Worker) runTreeJob(ctx context.Context, parent ledger.AgentRunLease, id string, def playbook.Definition, slot string) error {
	child, _, err := w.Runner.FixtureTree.Ledger.ClaimAgentChild(ctx, parent, id)
	if err != nil {
		return err
	}
	if child.RunID != id || child.ParentID != parent.RunID {
		return errTree
	}
	_, err = w.Runner.ExecutePlaybookStep(ctx, child, def, slot)
	return err
}

type fallbackReader interface {
	AgentFallbackActive(context.Context, ledger.AgentRunLease) (bool, error)
}

// A read-only lease check catches cancellation during a blocked gateway
// call. The ledger still checks every save, including after this poll.
func (r *Runner) watchTree(ctx context.Context, reader leaseReader, lease ledger.AgentRunLease, cancel context.CancelFunc) func() {
	ctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		every := r.StopPoll
		if every <= 0 || every > 250*time.Millisecond {
			every = 250 * time.Millisecond
		}
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				now, _, err := reader.AgentLease(ctx, lease.RunID, lease.Generation)
				if err != nil || now != lease {
					// A fallback retires the fixture lead while its scoped HTTP
					// call is still waiting for the successor's terminal handoff.
					// Keep polling without acquiring a successor lease. The old
					// lease remains invalid for all reads, saves and new turns.
					if f, ok := reader.(fallbackReader); ok && r.FixtureTree != nil &&
						lease == r.FixtureTree.Lead && lease.Role == "lead" && lease.RunID == lease.RootID && lease.ParentID == "" {
						if active, err := f.AgentFallbackActive(ctx, lease); err == nil && active {
							continue
						}
					}
					cancel()
					return
				}
			}
		}
	}()
	return func() { stop(); <-done }
}

func (w *Worker) runJob(ctx context.Context, job *ledger.Job, name string) {
	jobCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop := make(chan struct{})
	var beat sync.WaitGroup
	beat.Add(1)
	go func() {
		defer beat.Done()
		every := w.Heartbeat
		if every <= 0 {
			every = ledger.JobVisibilityTimeout / 3
		}
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-jobCtx.Done():
				return
			case <-ticker.C:
				if err := w.Jobs.TouchJob(context.WithoutCancel(ctx), job.ID, name); errors.Is(err, ledger.ErrLeaseLost) {
					w.logf("job %s was taken over by another worker", job.ID)
					cancel(ledger.ErrLeaseLost)
					return
				}
			}
		}
	}()

	var payload struct {
		RunID string `json:"run_id"`
	}
	var outcome Outcome
	var err error
	if perr := json.Unmarshal(job.Payload, &payload); perr != nil || !ledger.ValidID(payload.RunID) {
		err = permanent{errors.New("the job has no valid run id")}
	} else {
		outcome, err = w.Runner.Run(jobCtx, payload.RunID)
	}
	close(stop)
	beat.Wait()

	// The end of the job is written even when the process is stopping.
	endCtx, endCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer endCancel()
	retry := w.RetryDelay
	if retry <= 0 {
		retry = 10 * time.Second
	}
	var closeErr error
	var perm permanent
	switch {
	case err == nil:
		w.logf("investigation %s ended: %s (%s)", payload.RunID, outcome.Status, outcome.Reason)
		closeErr = w.Jobs.CompleteJob(endCtx, job.ID, name)
	case errors.Is(err, ledger.ErrLeaseLost):
		// Another worker holds the job now. It is not ours to end.
	case errors.As(err, &perm):
		w.logf("job %s failed for good: %v", job.ID, err)
		closeErr = w.Jobs.FailJob(endCtx, job.ID, name, 0, perm.Error())
	default:
		// The ledger could not be reached. The job goes back to the queue; when it is
		// claimed again, a run that is still running is ended as interrupted.
		w.logf("job %s failed, it will be tried again: %v", job.ID, err)
		closeErr = w.Jobs.FailJob(endCtx, job.ID, name, retry, "The investigation could not be completed. It will be tried again.")
	}
	if closeErr != nil && !errors.Is(closeErr, ledger.ErrLeaseLost) {
		w.logf("job %s could not be closed: %v", job.ID, closeErr)
	}
}

// permanent marks a failure that a retry cannot fix.
type permanent struct{ error }

func (p permanent) Unwrap() error { return p.error }
