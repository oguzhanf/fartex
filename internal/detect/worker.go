package detect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oguzhanf/fartex/internal/detect/normalize"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// Messages for the analyst. They hold no text from evidence or from the engine.
const (
	msgTooLarge   = "This file is too large to analyse (the limit is 1 GiB). It is kept as evidence and was not analysed."
	msgIntegrity  = "The stored file does not match its recorded hash, so it was not analysed. This is recorded in the chain of custody."
	msgSkipped    = "Some output of the analysis engine could not be read, so the list of matches may be incomplete."
	msgEngineDown = "The analysis engine could not run on this file. The file is kept as evidence. Ask for the analysis again."
)

// permanent marks a failure that a retry cannot fix.
type permanent struct{ error }

func (p permanent) Unwrap() error { return p.error }

// Worker takes detect jobs from the ledger queue and runs them, one at a time.
// One at a time keeps the memory of the container bounded: the engine and the
// copy of the file are the large parts.
type Worker struct {
	DB     *ledger.DB
	Store  *evidence.Store
	Engine Engine
	// ScratchDir is a private directory in memory (a size-limited tmpfs). Each run
	// gets its own folder in it, and the file is copied there under the name
	// input.evtx, which fartex chose.
	ScratchDir string
	// RulesetVersion names the rules the engine runs with, for example "sigma-552f3fe".
	RulesetVersion string
	// Name tells the queue who holds a job.
	Name string
	Log  func(format string, args ...any)

	// BatchSize is how many matches are written in one transaction. Zero means 500.
	BatchSize int
	// BatchPause is a wait after each batch. It exists so that a test can stop the
	// worker between two batches. Zero means none.
	BatchPause time.Duration
	// MaxEvents is the most distinct events one run keeps. Zero means MaxMatchedEvents.
	MaxEvents int
	// MaxFileBytes is the largest file that is copied to scratch. Zero means MaxEvidenceBytes.
	MaxFileBytes int64
	// PollInterval is the wait when the queue is empty. Zero means one second.
	PollInterval time.Duration
	// RetryDelay is the wait before a job is tried again after an error. Zero means ten seconds.
	RetryDelay time.Duration

	claimed  atomic.Int64
	lastBeat atomic.Int64
	busy     atomic.Int64
	setupMu  sync.Mutex
	ready    bool
}

func (w *Worker) logf(format string, args ...any) {
	if w.Log != nil {
		w.Log(format, args...)
	}
}

func orDuration(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}

func (w *Worker) batchSize() int {
	if w.BatchSize > 0 {
		return w.BatchSize
	}
	return 500
}

func (w *Worker) maxEvents() int {
	if w.MaxEvents > 0 {
		return w.MaxEvents
	}
	return MaxMatchedEvents
}

func (w *Worker) maxFile() int64 {
	if w.MaxFileBytes > 0 {
		return w.MaxFileBytes
	}
	return MaxEvidenceBytes
}

// Busy reports whether a job is running now.
func (w *Worker) Busy() bool { return w.busy.Load() > 0 }

// LastBeat is when the worker last looked at the queue. The health check reads it.
func (w *Worker) LastBeat() time.Time {
	n := w.lastBeat.Load()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}

// Run takes jobs until ctx ends.
func (w *Worker) Run(ctx context.Context) error {
	if w.DB == nil || w.Store == nil || w.Engine == nil || w.ScratchDir == "" {
		return errors.New("the worker is not set up")
	}
	w.removeStaleScratch()
	for ctx.Err() == nil {
		did, err := w.Step(ctx)
		if err != nil && ctx.Err() == nil {
			w.logf("the detection worker could not take a job: %v", err)
		}
		if did && err == nil {
			continue
		}
		select {
		case <-time.After(orDuration(w.PollInterval, time.Second)):
		case <-ctx.Done():
		}
	}
	return nil
}

// removeStaleScratch removes the run folders that a stopped process left. The
// scratch directory is memory, so a restart of the container empties it anyway.
func (w *Worker) removeStaleScratch() {
	entries, err := os.ReadDir(w.ScratchDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "run-") {
			_ = os.RemoveAll(filepath.Join(w.ScratchDir, e.Name()))
		}
	}
}

// setup records the engine and ruleset versions. It runs once, before the first job.
func (w *Worker) setup(ctx context.Context) error {
	w.setupMu.Lock()
	defer w.setupMu.Unlock()
	if w.ready {
		return nil
	}
	version, err := w.Engine.Version(ctx)
	if err != nil {
		return fmt.Errorf("the engine version is not known: %w", err)
	}
	if err := w.DB.SetDetectVersions(ctx, w.Engine.Name(), version, w.RulesetVersion); err != nil {
		return err
	}
	w.ready = true
	return nil
}

// Step takes at most one job and does it. It reports whether it found one.
func (w *Worker) Step(ctx context.Context) (bool, error) {
	w.lastBeat.Store(time.Now().UnixNano())
	if err := w.setup(ctx); err != nil {
		return false, err
	}
	name := fmt.Sprintf("%s-%d", w.Name, w.claimed.Add(1))
	job, err := w.DB.ClaimJob(ctx, []string{ledger.JobDetect}, name)
	if err != nil || job == nil {
		return false, err
	}
	w.busy.Add(1)
	w.runJob(ctx, job, name)
	w.busy.Add(-1)
	w.lastBeat.Store(time.Now().UnixNano())
	return true, nil
}

// finish is a definite end of a run: the run is closed with this state, and the
// job is done. A retry would give the same answer.
type finish struct {
	status  string
	message string
	stats   any
}

func (w *Worker) runJob(ctx context.Context, job *ledger.Job, name string) {
	jobCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := make(chan struct{})
	var beat sync.WaitGroup
	beat.Add(1)
	go func() {
		defer beat.Done()
		ticker := time.NewTicker(ledger.JobVisibilityTimeout / 3)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if err := w.DB.TouchJob(context.WithoutCancel(ctx), job.ID, name); errors.Is(err, ledger.ErrLeaseLost) {
					w.logf("job %s was taken over by another worker", job.ID)
					cancel()
					return
				}
			}
		}
	}()
	end, runID, err := w.process(jobCtx, job)
	close(stop)
	beat.Wait()

	// The end of the job is written even when the process is stopping.
	endCtx, endCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer endCancel()
	var closeErr error
	switch {
	case ctx.Err() != nil && (err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		// Stopped: the job goes back to the queue. The matches written so far stay.
		closeErr = w.DB.ReleaseJob(endCtx, job.ID, name, time.Second)
	case errors.Is(err, ledger.ErrRunNotActive):
		// The run was ended by someone else (a poison job). There is nothing to add.
		closeErr = w.DB.CompleteJob(endCtx, job.ID, name)
	case err == nil && end != nil:
		ferr := w.DB.FinishDetection(endCtx, runID, end.status, end.message, end.stats)
		if ferr != nil && !errors.Is(ferr, ledger.ErrRunNotActive) {
			w.logf("job %s: the run could not be closed: %v", job.ID, ferr)
			closeErr = w.DB.FailJob(endCtx, job.ID, name, orDuration(w.RetryDelay, 10*time.Second), errText(ferr))
			break
		}
		closeErr = w.DB.CompleteJob(endCtx, job.ID, name)
	case err == nil:
		closeErr = w.DB.CompleteJob(endCtx, job.ID, name)
	default:
		var perm permanent
		switch {
		case errors.As(err, &perm):
			w.logf("job %s failed for good: %s", job.ID, errText(err))
			closeErr = w.DB.FailJob(endCtx, job.ID, name, 0, errText(err))
		case job.Attempts >= ledger.MaxJobAttempts:
			w.logf("job %s ran out of attempts: %s", job.ID, errText(err))
			closeErr = w.DB.FailDetectJob(endCtx, job.ID, name, errText(err), msgEngineDown)
		default:
			w.logf("job %s failed, it will be tried again: %s", job.ID, errText(err))
			closeErr = w.DB.FailJob(endCtx, job.ID, name, orDuration(w.RetryDelay, 10*time.Second), errText(err))
		}
	}
	if closeErr != nil && !errors.Is(closeErr, ledger.ErrLeaseLost) {
		w.logf("job %s could not be closed: %v", job.ID, closeErr)
	}
}

func errText(err error) string {
	return LogText(ledger.CleanText(err.Error()), 300)
}

// process does one job. It returns a definite end for the run, or an error.
func (w *Worker) process(ctx context.Context, job *ledger.Job) (*finish, string, error) {
	var payload struct {
		EvidenceID string `json:"evidence_id"`
	}
	if err := json.Unmarshal(job.Payload, &payload); err != nil || !ledger.ValidID(payload.EvidenceID) {
		return nil, "", permanent{errors.New("the job has no valid evidence id")}
	}
	item, err := w.DB.GetEvidence(ctx, payload.EvidenceID)
	if errors.Is(err, ledger.ErrNotFound) {
		return nil, "", permanent{errors.New("the evidence of the job does not exist")}
	}
	if err != nil {
		return nil, "", err
	}
	if !item.EventLog {
		return nil, "", nil // not an event log: nothing to do, and no noise
	}
	engineVersion, err := w.Engine.Version(ctx)
	if err != nil {
		return nil, "", err
	}
	run, finished, err := w.DB.BeginDetection(ctx, item.ID, w.Engine.Name(), engineVersion, w.RulesetVersion)
	if err != nil {
		return nil, "", err
	}
	if finished {
		return nil, run.ID, nil
	}

	dir, err := os.MkdirTemp(w.ScratchDir, "run-")
	if err != nil {
		return nil, run.ID, fmt.Errorf("the scratch folder could not be made: %w", err)
	}
	defer os.RemoveAll(dir)
	input := filepath.Join(dir, "input.evtx")
	// The size that the ledger recorded is checked before the file is hashed.
	if _, err := w.Store.CopyToExpect(ctx, item.SHA256, input, w.maxFile(), item.SizeBytes); err != nil {
		switch {
		case errors.Is(err, evidence.ErrTooLarge):
			return &finish{status: ledger.RunFailed, message: msgTooLarge}, run.ID, nil
		case errors.Is(err, evidence.ErrIntegrity):
			if _, cerr := w.DB.AppendCustody(context.WithoutCancel(ctx), item.ID, "detect", "verify_failed",
				map[string]any{"reason": "the copy for analysis did not match the recorded size or hash", "error": errText(err)}); cerr != nil {
				w.logf("the custody entry could not be written: %s", errText(cerr))
			}
			return &finish{status: ledger.RunFailed, message: msgIntegrity}, run.ID, nil
		case ctx.Err() != nil:
			return nil, run.ID, ctx.Err()
		}
		w.logf("evidence %s could not be copied: %s", item.ID, errText(err))
		return nil, run.ID, err
	}

	// Even on a collected log, a forwarded event may name a different host.
	// Never supply the sender's DNS authority as if it belonged to that event.
	scope := ledger.IdentityScope{ObservationScope: item.ID, Vantage: item.ID}

	var buffer []ledger.DetectionMatch
	var (
		graphLimit      int
		findingsLimited bool
		backstopDropped int
		written         int
	)
	flush := func() error {
		if len(buffer) == 0 {
			return nil
		}
		// The ledger's own limit is a backstop at twice the limit of the engine: the
		// engine already keeps the most severe events, and a retry after a stop may
		// have written other events before.
		result, err := w.DB.AddDetectionMatches(ctx, run.ID, buffer, w.maxEvents()*2)
		buffer = buffer[:0]
		if err != nil {
			return err
		}
		written += result.NewMatches
		backstopDropped += result.DroppedByLimit
		if result.Limited {
			w.logf("ERROR the run %s reached the backstop limit of the ledger and left out %d matches", run.ID, result.DroppedByLimit)
		}
		if result.GraphLimited {
			graphLimit = result.GraphLimit
		}
		if result.FindingsLimited {
			findingsLimited = true
		}
		if w.BatchPause > 0 {
			select {
			case <-time.After(w.BatchPause):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	emit := func(m Match) error {
		buffer = append(buffer, toLedgerScoped(m, run.SourceEndpoint, scope))
		if len(buffer) >= w.batchSize() {
			return flush()
		}
		return nil
	}
	stats, err := w.Engine.Analyse(ctx, input, emit)
	if err != nil {
		if ctx.Err() != nil {
			return nil, run.ID, ctx.Err()
		}
		if stats.EngineLog != "" {
			w.logf("engine output for evidence %s: %s", item.ID, LogText(stats.EngineLog, 2000))
		}
		if user, ok := AsUserError(err); ok {
			w.logf("evidence %s could not be analysed: %s", item.ID, errText(err))
			return &finish{status: ledger.RunFailed, message: user.Message, stats: stats}, run.ID, nil
		}
		return nil, run.ID, err
	}
	if err := flush(); err != nil {
		return nil, run.ID, err
	}
	if message := partialMessage(stats, backstopDropped, written, findingsLimited, graphLimit); message != "" {
		return &finish{status: ledger.RunPartial, message: message, stats: stats}, run.ID, nil
	}
	return &finish{status: ledger.RunDone, stats: stats}, run.ID, nil
}

// partialMessage joins the reasons why a run is not complete, in a fixed order:
// parts of the log that were skipped and other reasons from the engine (the
// engine's own list), output that could not be read, the match limit, the limit
// of findings, the limit of graph items. It is empty for a complete run.
func partialMessage(stats Stats, backstopDropped, written int, findingsLimited bool, graphLimit int) string {
	parts := append([]string(nil), stats.Partial...)
	if stats.Skipped > 0 {
		parts = append(parts, msgSkipped)
	}
	switch {
	case stats.Limited:
		parts = append(parts, LimitMessage(stats.Kept, stats.DroppedBySeverity))
	case backstopDropped > 0:
		parts = append(parts, LimitMessage(written, map[string]int{"low": backstopDropped}))
	}
	if findingsLimited {
		parts = append(parts, MessageFindingLimit)
	}
	if graphLimit > 0 {
		parts = append(parts, MessageGraphLimit(graphLimit))
	}
	return strings.Join(parts, " ")
}

// ToLedger accepts a sender name or an empty string for an upload.
func ToLedger(m Match, sender string) ledger.DetectionMatch {
	return toLedgerScoped(m, sender, ledger.IdentityScope{})
}

func toLedgerScoped(m Match, sender string, scope ledger.IdentityScope) ledger.DetectionMatch {
	tactics, techniques := SplitTags(m.Tags)
	comparison := normalize.CompareHostClaims(ledger.IdentityClaim{Value: sender, Scope: scope},
		ledger.IdentityClaim{Value: m.Computer, Scope: scope})
	extracted := normalize.ExtractWithScope(normalize.Event{Channel: m.Channel, EventID: m.EventID, Computer: m.Computer,
		Fields: m.Fields, RecordID: m.RecordID}, scope)
	return ledger.DetectionMatch{
		RuleID: m.RuleID, Title: m.Title, Severity: SeverityOf(m.Level), Authors: m.Authors, References: m.References,
		Tactics: tactics, Techniques: techniques, Channel: m.Channel, EventID: m.EventID, RecordID: m.RecordID,
		HappenedAt: m.Time, TimeAsClaimed: m.TimeAsClaimed,
		HostMismatch: comparison == "different", HostComparison: comparison,
		SenderHost: sender, EventHost: m.Computer,
		Host: extracted.Host, Fields: m.Fields, Links: extracted.Links, Edges: extracted.Edges,
	}
}
