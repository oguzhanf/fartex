package collector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oguzhanf/fartex/internal/collector/vr"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
)

const (
	// JobCollect, JobSync and JobCancelPending are the job kinds the collector takes.
	JobCollect       = ledger.JobCollect
	JobSync          = ledger.JobSync
	JobCancelPending = ledger.JobCancelPending

	maxTableBytes = int64(256) << 20
	// SyncEvery is how often the endpoint list is refreshed.
	SyncEvery = 30 * time.Second

	// DefaultWaitAllowance is how long a collection may wait for its endpoint to
	// connect. It starts when the collection is requested.
	DefaultWaitAllowance = 15 * time.Minute
	// DefaultDeadlineGrace is added to the profile timeout for the copy to
	// fartex. At the largest profile size (1 GiB) and about 1.7 MB/s, which is
	// what the transfer path gives, the copy needs about 10 minutes; the grace
	// is twice that, for slow disks and retries.
	DefaultDeadlineGrace = 20 * time.Minute
	// DefaultTimeoutCap is the longest profile timeout that counts toward the
	// overall deadline. A profile that asks for more is held to this.
	DefaultTimeoutCap = 12 * time.Hour
	// DefaultCancelPoll is how often a copy in progress looks at the collection
	// to see whether an analyst cancelled it.
	DefaultCancelPoll = time.Second

	// lightSlots is the number of jobs that only sync and cancel flows. They have
	// their own slots so that a busy copy cannot keep them from running.
	lightSlots = 2

	// flowCreator is the identity name that Velociraptor records as the creator
	// of a flow that the collector started.
	flowCreator = "collector"
	// intentSlack is how far before the recorded intent a flow may be dated and
	// still count as the one that was started for it (clock difference).
	intentSlack = 5 * time.Second
	// maxPathLength is the longest file path that is stored as a name.
	maxPathLength = 4096
)

// messageSizeLimit is the message of a collection that stopped at its limit.
func messageSizeLimit(stored, total int) string {
	return fmt.Sprintf("The collection reached its size limit. %d of %d files were stored.", stored, total)
}

// Velociraptor is what the worker needs from the collection service. *vr.Client
// implements it; tests use a fake.
type Velociraptor interface {
	Ping(ctx context.Context) error
	ArtifactNames(ctx context.Context) ([]string, error)
	ListClients(ctx context.Context) ([]vr.Endpoint, error)
	StartCollection(ctx context.Context, clientID string, p vr.Profile, limits vr.Limits) (string, error)
	FindFlows(ctx context.Context, clientID string) ([]vr.FlowRef, error)
	FlowStatus(ctx context.Context, clientID, flowID string) (vr.FlowState, error)
	CancelFlow(ctx context.Context, clientID, flowID string) error
	ListUploads(ctx context.Context, clientID, flowID string, maxBytes int64, maxFiles int) ([]vr.Upload, error)
	ReadUpload(ctx context.Context, clientID, flowID string, u vr.Upload, w io.Writer) (int64, error)
	ReadUploads(ctx context.Context, clientID, flowID string, batch []vr.Upload, fn func(u vr.Upload, data []byte) error) error
	Results(ctx context.Context, clientID, flowID, artifact string, fn func(row json.RawMessage) error) error
}

var _ Velociraptor = (*vr.Client)(nil)

// Worker takes jobs from the ledger queue and does them.
type Worker struct {
	DB       *ledger.DB
	Store    *evidence.Store
	VR       Velociraptor
	Profiles []Profile
	// Name tells the queue who holds a job. It should be unique per process.
	Name string
	Log  func(format string, args ...any)

	// Concurrency is how many collect jobs run at the same time. Zero means 4. A
	// collection that waits does not hold one: it gives its job back between two
	// looks at its flow. Sync and cancel jobs have their own slots.
	Concurrency int
	// PollInterval is the wait when the queue is empty. Zero means one second.
	PollInterval time.Duration
	// FlowPoll is the wait between two looks at a flow. Zero means five seconds.
	FlowPoll time.Duration
	// MonitorEvery is how often the collector looks at Velociraptor. Zero means ten seconds.
	MonitorEvery time.Duration
	// MinRetry and MaxRetry bound the wait before a job is tried again when
	// Velociraptor is not reachable. Zero means 5 and 60 seconds.
	MinRetry, MaxRetry time.Duration
	// WaitAllowance, DeadlineGrace and TimeoutCap make the overall deadline of a
	// collection: the time it was requested, plus WaitAllowance, plus the profile
	// timeout (at most TimeoutCap), plus DeadlineGrace. Zero means the defaults.
	WaitAllowance, DeadlineGrace, TimeoutCap time.Duration
	// CancelPoll is how often a copy looks at the collection. Zero means one second.
	CancelPoll time.Duration
	// Now gives the time. Nil means time.Now.
	Now func() time.Time

	claimed  atomic.Int64
	mu       sync.Mutex
	retries  map[string]int
	lastBeat atomic.Int64 // unix nanoseconds of the last loop turn
}

func (w *Worker) logf(format string, args ...any) {
	if w.Log != nil {
		w.Log(format, args...)
	}
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func orDefault(d, fallback time.Duration) time.Duration {
	if d <= 0 {
		return fallback
	}
	return d
}

func (w *Worker) flowPoll() time.Duration     { return orDefault(w.FlowPoll, 5*time.Second) }
func (w *Worker) pollInterval() time.Duration { return orDefault(w.PollInterval, time.Second) }
func (w *Worker) monitorEvery() time.Duration { return orDefault(w.MonitorEvery, 10*time.Second) }
func (w *Worker) waitAllowance() time.Duration {
	return orDefault(w.WaitAllowance, DefaultWaitAllowance)
}
func (w *Worker) grace() time.Duration      { return orDefault(w.DeadlineGrace, DefaultDeadlineGrace) }
func (w *Worker) timeoutCap() time.Duration { return orDefault(w.TimeoutCap, DefaultTimeoutCap) }
func (w *Worker) cancelPoll() time.Duration { return orDefault(w.CancelPoll, DefaultCancelPoll) }

// deadline is the time after which a collection is stopped, whatever it is doing.
func (w *Worker) deadline(col ledger.Collection, limits vr.Limits) time.Time {
	run := time.Duration(limits.TimeoutSeconds) * time.Second
	if run > w.timeoutCap() {
		run = w.timeoutCap()
	}
	return col.RequestedAt.Add(w.waitAllowance() + run + w.grace())
}

// backoff is the wait before the next try: it doubles with each try that found
// Velociraptor away, from MinRetry up to MaxRetry.
func (w *Worker) backoff(key string) time.Duration {
	min, max := orDefault(w.MinRetry, 5*time.Second), orDefault(w.MaxRetry, 60*time.Second)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.retries == nil {
		w.retries = map[string]int{}
	}
	n := w.retries[key]
	w.retries[key] = n + 1
	d := min
	for i := 0; i < n && d < max; i++ {
		d *= 2
	}
	if d > max {
		d = max
	}
	return d
}

func (w *Worker) resetBackoff(key string) {
	w.mu.Lock()
	delete(w.retries, key)
	w.mu.Unlock()
}

// LastBeat is when the main loop last ran. The health check uses it.
func (w *Worker) LastBeat() time.Time {
	n := w.lastBeat.Load()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}

// away is true only when Velociraptor cannot be reached: waiting is free then.
// A call that timed out is not "away". The server may be busy or the work too
// large, and retrying for ever without counting would hide that.
func away(err error) bool {
	return errors.Is(err, vr.ErrUnreachable)
}

// Run takes jobs until ctx ends. It runs a monitor, a lane for collect jobs and
// a lane for the short jobs (sync and flow cancel), so that a copy in progress
// never keeps the endpoint list or a cancel from running.
func (w *Worker) Run(ctx context.Context) error {
	if w.DB == nil || w.Store == nil || w.VR == nil {
		return errors.New("the worker is not set up")
	}
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); w.monitor(ctx) }()
	go func() { defer wg.Done(); w.lane(ctx, []string{JobCollect}, orInt(w.Concurrency, 4)) }()
	go func() { defer wg.Done(); w.lane(ctx, []string{JobSync, JobCancelPending}, lightSlots) }()
	wg.Wait()
	return nil
}

// lane takes jobs of the given kinds, at most slots at a time, until ctx ends.
func (w *Worker) lane(ctx context.Context, kinds []string, slots int) {
	var wg sync.WaitGroup
	defer wg.Wait()
	sem := make(chan struct{}, slots)
	for {
		w.lastBeat.Store(w.now().UnixNano())
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		name := fmt.Sprintf("%s-%d", w.Name, w.claimed.Add(1))
		job, err := w.DB.ClaimJob(ctx, kinds, name)
		if err != nil || job == nil {
			<-sem
			if err != nil && ctx.Err() == nil {
				w.logf("the job queue could not be read: %v", err)
			}
			select {
			case <-time.After(w.pollInterval()):
			case <-ctx.Done():
				return
			}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			w.runJob(ctx, job, name)
		}()
	}
}

func orInt(n, fallback int) int {
	if n <= 0 {
		return fallback
	}
	return n
}

// monitor looks at Velociraptor now and then, records whether it answers and
// keeps the periodic sync job queued. A probe that times out does not change the
// answer: the server may only be busy.
func (w *Worker) monitor(ctx context.Context) {
	last := false
	for {
		w.lastBeat.Store(w.now().UnixNano())
		ok, known := w.probe(ctx, !last)
		if ctx.Err() != nil {
			return
		}
		if known {
			last = ok
		}
		if err := w.DB.SetCollectorState(ctx, last); err != nil && ctx.Err() == nil {
			w.logf("the collector state could not be saved: %v", err)
		}
		if _, err := w.DB.EnsurePeriodicJob(ctx, JobSync, SyncEvery); err != nil && ctx.Err() == nil {
			w.logf("the sync job could not be queued: %v", err)
		}
		select {
		case <-time.After(w.monitorEvery()):
		case <-ctx.Done():
			return
		}
	}
}

// probe asks Velociraptor for its artifact list. That is the reachability test
// and the check of the reader identity in one call: Velociraptor answers a
// missing right with an empty list, not with an error, so an empty list counts
// as not reachable. known is false when the call timed out, which says nothing.
// When report is set, problems are written to the log.
func (w *Worker) probe(ctx context.Context, report bool) (ok, known bool) {
	names, err := w.VR.ArtifactNames(ctx)
	if err != nil {
		if errors.Is(err, vr.ErrTimeout) && ctx.Err() == nil {
			w.logf("the collection service was slow to answer; its state is not changed")
			return false, false
		}
		if report && ctx.Err() == nil {
			w.logf("the collection service does not answer: %v", err)
		}
		return false, true
	}
	if len(names) == 0 {
		if report {
			w.logf("the reader identity sees no artifacts; it may lack a right")
		}
		return false, true
	}
	if report {
		for _, problem := range CheckAgainstServer(w.Profiles, names) {
			w.logf("%s", problem)
		}
	}
	return true, true
}

type outcome struct {
	// retryAfter above zero puts the job back for that time.
	retryAfter time.Duration
	// free says the attempt does not count (waiting for Velociraptor).
	free bool
	// poll says the collection waits for something on the endpoint. The job goes
	// back to the queue for retryAfter, no attempt is counted and Velociraptor is
	// not marked as away. A waiting collection holds no worker slot.
	poll bool
	// err is a failure of this attempt.
	err error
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

	var out outcome
	switch job.Kind {
	case JobCollect:
		out = w.collect(jobCtx, job)
	case JobSync:
		out = w.sync(jobCtx)
	case JobCancelPending:
		out = w.cancelPending(jobCtx, job)
	default:
		out = outcome{err: fmt.Errorf("unknown job kind %q", job.Kind)}
	}
	close(stop)
	beat.Wait()

	// The end of the job is written even when the process is stopping.
	end, endCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer endCancel()
	var err error
	switch {
	case ctx.Err() != nil && (out.err == nil || errors.Is(out.err, context.Canceled)):
		err = w.DB.ReleaseJob(end, job.ID, name, time.Second)
	case out.err == nil && out.poll:
		err = w.DB.ReleaseJob(end, job.ID, name, orDefault(out.retryAfter, w.flowPoll()))
	case out.free:
		err = w.DB.ReleaseJob(end, job.ID, name, orDefault(out.retryAfter, 5*time.Second))
	case out.err == nil && out.retryAfter == 0:
		err = w.DB.CompleteJob(end, job.ID, name)
	case out.err != nil && job.Attempts >= ledger.MaxJobAttempts:
		w.logf("job %s (%s) ran out of attempts: %s", job.ID, job.Kind, errText(out.err))
		if job.Kind == JobCollect {
			// The job and its collection end in one transaction. The collection
			// gets a fixed message; the detail stays here and in the job row.
			err = w.DB.FailCollectJob(end, job.ID, name, errText(out.err))
		} else {
			err = w.DB.FailJob(end, job.ID, name, 0, errText(out.err))
		}
	default:
		retry := out.retryAfter
		if retry <= 0 {
			retry = 5 * time.Second
		}
		reason := "retry"
		if out.err != nil {
			reason = errText(out.err)
		}
		err = w.DB.FailJob(end, job.ID, name, retry, reason)
	}
	if err != nil && !errors.Is(err, ledger.ErrLeaseLost) {
		w.logf("job %s could not be closed: %v", job.ID, err)
	}
}

func errText(err error) string {
	text := ledger.CleanText(err.Error())
	if len(text) > 300 {
		text = text[:300]
	}
	return text
}

// sync copies the endpoint list into the ledger.
func (w *Worker) sync(ctx context.Context) outcome {
	clients, err := w.VR.ListClients(ctx)
	if err != nil {
		if away(err) {
			_ = w.DB.SetCollectorState(ctx, false)
			return outcome{}
		}
		return outcome{err: err}
	}
	items := make([]ledger.EndpointInput, 0, len(clients))
	for _, c := range clients {
		items = append(items, ledger.EndpointInput{
			ClientID: c.ClientID, Hostname: c.Hostname, OS: strings.ToLower(c.OS), LastSeen: c.LastSeen, Raw: c.Raw})
	}
	if err := w.DB.UpsertEndpoints(ctx, items); err != nil {
		return outcome{err: err}
	}
	return outcome{}
}

// cancelPending cancels one flow on the endpoint. The job exists because a
// collection ended while its flow may still run (an analyst's cancel, an expiry,
// a failure). A flow that already ended is left alone. A refusal or an error
// puts the job back for another try; the flow id is in the job.
func (w *Worker) cancelPending(ctx context.Context, job *ledger.Job) outcome {
	var p ledger.CancelPayload
	if err := json.Unmarshal(job.Payload, &p); err != nil || !vr.ValidClientID(p.ClientID) || !vr.ValidFlowID(p.FlowID) {
		return outcome{err: errors.New("the cancel job has no valid flow")}
	}
	state, err := w.VR.FlowStatus(ctx, p.ClientID, p.FlowID)
	if err != nil {
		if away(err) {
			return outcome{free: true, retryAfter: w.backoff(job.ID)}
		}
		return outcome{err: err}
	}
	if phase := state.Phase(); phase != vr.PhaseWaiting && phase != vr.PhaseRunning {
		return outcome{}
	}
	if err := w.VR.CancelFlow(ctx, p.ClientID, p.FlowID); err != nil {
		if away(err) {
			return outcome{free: true, retryAfter: w.backoff(job.ID)}
		}
		return outcome{err: err}
	}
	return outcome{}
}

// collect takes one step of one collection. The job goes back to the queue
// between two steps while the collection waits, so it holds a slot only while it
// does work. It can be stopped at any point and started again: the flow id and
// the files already stored are in the ledger.
func (w *Worker) collect(ctx context.Context, job *ledger.Job) outcome {
	var payload struct {
		CollectionID string `json:"collection_id"`
	}
	if err := json.Unmarshal(job.Payload, &payload); err != nil || !ledger.ValidID(payload.CollectionID) {
		return outcome{err: errors.New("the job has no valid collection id")}
	}
	id := payload.CollectionID
	o := w.drive(ctx, id)
	if o.free {
		o.retryAfter = w.backoff(id)
		_ = w.DB.SetCollectorState(context.WithoutCancel(ctx), false)
		return o
	}
	w.resetBackoff(id)
	return o
}

// finish moves a collection from any active state to a final one.
func (w *Worker) finish(ctx context.Context, id, status, message string) {
	_, _, err := w.DB.UpdateCollection(ctx, id, ledger.CollectionChange{From: ledger.ActiveStatuses, Status: status, Message: &message})
	if err != nil {
		w.logf("collection %s could not be set to %s: %v", id, status, err)
	}
}

func (w *Worker) limitsOf(col ledger.Collection, profile Profile) vr.Limits {
	var limits vr.Limits
	if err := json.Unmarshal(col.Limits, &limits); err != nil || limits.TimeoutSeconds <= 0 || limits.MaxBytes <= 0 {
		limits = profile.Limits
	}
	return limits
}

// drive takes one step of a collection and says what the job does next: wait
// (poll), try again (free or err), or end. A step is: stop it when its deadline
// has passed; start its flow when it has none; look at its flow once; copy the
// files when the flow has ended.
func (w *Worker) drive(ctx context.Context, id string) outcome {
	col, err := w.DB.GetCollection(ctx, id)
	if errors.Is(err, ledger.ErrNotFound) {
		return outcome{}
	}
	if err != nil {
		return outcome{err: err}
	}
	if !isActiveStatus(col.Status) {
		// Ended elsewhere (an analyst's cancel). The cancel of the flow is its own job.
		return outcome{}
	}
	profile, ok := FindProfile(w.Profiles, col.Profile)
	if !ok {
		w.finish(ctx, id, ledger.StatusFailed, "This collection profile is not available in this version of fartex.")
		return outcome{}
	}
	if !vr.ValidClientID(col.ClientID) {
		w.finish(ctx, id, ledger.StatusFailed, "The endpoint has no usable identifier.")
		return outcome{}
	}
	limits := w.limitsOf(col, profile)
	deadline := w.deadline(col, limits)
	if w.now().After(deadline) {
		return w.expire(ctx, col, false)
	}

	if col.FlowID == nil {
		started, o, stop := w.startFlow(ctx, col, profile)
		if stop {
			return o
		}
		col = started
	}
	flowID := *col.FlowID
	if !vr.ValidFlowID(flowID) {
		w.finish(ctx, id, ledger.StatusFailed, "The collection has no usable flow identifier.")
		return outcome{}
	}

	state, err := w.VR.FlowStatus(ctx, col.ClientID, flowID)
	if err != nil {
		return w.failure(ctx, id, err, "The collection status could not be read")
	}
	phase := state.Phase()
	switch phase {
	case vr.PhaseFinished, vr.PhaseLimit:
		return w.transfer(ctx, col, profile, limits, deadline, flowID, state)
	case vr.PhaseWaiting:
		if w.now().After(col.RequestedAt.Add(w.waitAllowance())) {
			return w.expire(ctx, col, true)
		}
	case vr.PhaseRunning:
		message := "Collecting on the endpoint"
		if _, _, err := w.DB.UpdateCollection(ctx, id, ledger.CollectionChange{
			From: []string{ledger.StatusQueued, ledger.StatusWaitingEndpoint, ledger.StatusRunning}, Status: ledger.StatusRunning, Message: &message}); err != nil {
			return outcome{err: err}
		}
	case vr.PhaseError:
		w.logf("collection %s: the endpoint reported an error: %s", id, shorten(state.Status, 300))
		w.finish(ctx, id, ledger.StatusFailed, "The endpoint reported an error while collecting. The details are in the collector log.")
		return outcome{}
	case vr.PhaseCancelled:
		w.finish(ctx, id, ledger.StatusFailed, "The collection was cancelled on the collection service.")
		return outcome{}
	default:
		return outcome{err: errors.New("the collection service reported a state that is not known")}
	}
	return outcome{poll: true, retryAfter: w.flowPoll()}
}

// startFlow starts the flow of a collection that has none. It records the intent
// first. When the intent was already recorded, an earlier attempt may have
// started a flow and been stopped before it wrote the flow id (a crash). The
// server is searched for such a flow before another one is started: Velociraptor
// has no way to tag a flow, so a flow counts as ours when its creator is the
// collector identity, its artifact list equals the profile's, it was created at
// or after the intent, and no collection holds it. One match is adopted. More
// than one cannot be told apart: they are cancelled and the collection fails.
// stop is true when the step ends here with o.
func (w *Worker) startFlow(ctx context.Context, col ledger.Collection, profile Profile) (started ledger.Collection, o outcome, stop bool) {
	id := col.ID
	intent, already, err := w.DB.MarkStartIntent(ctx, id)
	if err != nil {
		if errors.Is(err, ledger.ErrCollectionClosed) || errors.Is(err, ledger.ErrNotFound) {
			return col, outcome{}, true
		}
		return col, outcome{err: err}, true
	}
	var flowID string
	if already {
		refs, err := w.VR.FindFlows(ctx, col.ClientID)
		if err != nil {
			return col, w.failure(ctx, id, err, "The flows of the endpoint could not be listed"), true
		}
		var found []string
		for _, ref := range refs {
			if ref.Creator != flowCreator || !vr.ValidFlowID(ref.FlowID) ||
				ref.Created.Before(intent.Add(-intentSlack)) || !slices.Equal(ref.Artifacts, profile.VR().Artifacts) {
				continue
			}
			if recorded, err := w.DB.FlowRecorded(ctx, ref.FlowID); err != nil {
				return col, outcome{err: err}, true
			} else if recorded {
				continue
			}
			found = append(found, ref.FlowID)
		}
		switch {
		case len(found) > 1:
			for _, candidate := range found {
				if err := w.DB.EnqueueFlowCancel(ctx, col.CaseID, id, col.ClientID, candidate); err != nil {
					return col, outcome{err: err}, true
				}
			}
			w.finish(ctx, id, ledger.StatusFailed,
				"The collection was interrupted while it started, and fartex cannot tell which flow on the endpoint belongs to it. Those flows were cancelled. Start a new collection.")
			return col, outcome{}, true
		case len(found) == 1:
			flowID = found[0]
			w.logf("collection %s: found the flow %s that an earlier attempt started", id, flowID)
		}
	}
	if flowID == "" {
		flowID, err = w.VR.StartCollection(ctx, col.ClientID, profile.VR(), w.limitsOf(col, profile))
		if err != nil {
			return col, w.failure(ctx, id, err, "The collection could not be started"), true
		}
	}
	message := "Waiting for the endpoint"
	updated, changed, err := w.DB.UpdateCollection(ctx, id, ledger.CollectionChange{
		From: []string{ledger.StatusQueued}, Status: ledger.StatusWaitingEndpoint, FlowID: &flowID, Message: &message})
	if err != nil {
		return col, outcome{err: err}, true
	}
	if !changed && !isActiveStatus(updated.Status) {
		// Cancelled while the flow was being scheduled. The flow id is kept and
		// its cancel is queued, so a failed cancel is retried.
		if err := w.DB.AttachFlowToClosedCollection(context.WithoutCancel(ctx), id, flowID); err != nil {
			return col, outcome{err: err}, true
		}
		return col, outcome{}, true
	}
	return updated, outcome{}, false
}

// expire ends a collection whose time ran out. didNotConnect is true when the
// endpoint did not connect within the wait allowance. What was transferred is
// kept and the message says so. The cancel of the flow is queued in the same
// transaction, so a failed cancel is retried.
func (w *Worker) expire(ctx context.Context, col ledger.Collection, didNotConnect bool) outcome {
	status := ledger.StatusFailed
	var message string
	stored := col.Stats.FilesDone
	total := max(col.Stats.FilesTotal, stored+col.Stats.FilesFailed)
	switch {
	case stored > 0:
		status = ledger.StatusPartial
		message = fmt.Sprintf("The time allowed for this collection ran out. %d of %d files were stored and kept.", stored, total)
	case col.Status == ledger.StatusQueued || col.Status == ledger.StatusWaitingEndpoint:
		status = ledger.StatusExpired
		if col.FlowID == nil {
			message = "The collection did not start in the time allowed, so it was stopped."
		} else {
			message = fmt.Sprintf("The endpoint did not connect within %s, so the collection was stopped.", describeDuration(int(w.waitAllowance().Seconds())))
		}
	default:
		message = "The collection did not finish in the time allowed, so it was stopped. Nothing was collected."
	}
	_, _, err := w.DB.UpdateCollection(ctx, col.ID, ledger.CollectionChange{
		From: ledger.ActiveStatuses, Status: status, Message: &message, CancelFlow: true})
	if err != nil {
		return outcome{err: err}
	}
	return outcome{}
}

func isActiveStatus(status string) bool {
	switch status {
	case ledger.StatusQueued, ledger.StatusWaitingEndpoint, ledger.StatusRunning, ledger.StatusTransferring:
		return true
	}
	return false
}

func shorten(text string, n int) string {
	text = ledger.CleanText(text)
	if len(text) > n {
		cut := n
		for cut > 0 && !utf8Start(text[cut]) {
			cut--
		}
		text = text[:cut] + "..."
	}
	return text
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

func describeDuration(seconds int) string {
	switch {
	case seconds%3600 == 0 && seconds >= 3600:
		return fmt.Sprintf("%d hours", seconds/3600)
	case seconds%60 == 0 && seconds >= 60:
		return fmt.Sprintf("%d minutes", seconds/60)
	}
	return fmt.Sprintf("%d seconds", seconds)
}

// failure decides what a failed call to Velociraptor means. Not reachable: the
// job waits. No permission: the collection fails at once with a clear message.
// A timeout and anything else: this attempt failed and counts, and the job is
// tried again.
func (w *Worker) failure(ctx context.Context, id string, err error, what string) outcome {
	switch {
	case ctx.Err() != nil:
		return outcome{err: ctx.Err()}
	case away(err):
		return outcome{free: true}
	case errors.Is(err, vr.ErrPermission):
		w.finish(ctx, id, ledger.StatusFailed, "The collection service is not allowed to do this. Its access rights are wrong; see the collector log.")
		return outcome{}
	}
	if what == "" {
		what = "The collection service refused a request"
	}
	return outcome{err: fmt.Errorf("%s: %w", what, err)}
}

// copyState is what one run of the copy needs to know.
type copyState struct {
	ctx      context.Context // the job; ends when the process stops
	copyCtx  context.Context // ends also when the collection is cancelled or out of time
	col      ledger.Collection
	flowID   string
	deadline time.Time
	budget   int64 // bytes that may still be stored
	total    int   // files and tables, as far as known
	limitHit bool  // fartex stopped at the byte limit or the file limit
	// serverLimit says Velociraptor stopped the flow at the byte limit.
	serverLimit bool
	timedOut    bool
	// reason says why copyCtx ended: 0 not, 1 collection closed, 2 deadline.
	reason atomic.Int32
}

const (
	reasonClosed   = 1
	reasonDeadline = 2
)

// halt looks at why the copy must stop. It reports stop when the step ends and
// the outcome to return. The deadline is not a stop of the job: the copy ends
// and the collection concludes with what it has (timedOut).
func (cs *copyState) halt(w *Worker) (outcome, bool) {
	if cs.ctx.Err() != nil {
		return outcome{err: cs.ctx.Err()}, true
	}
	if cs.reason.Load() == reasonClosed {
		return outcome{}, true
	}
	if cs.reason.Load() == reasonDeadline || w.now().After(cs.deadline) {
		cs.timedOut = true
	}
	return outcome{}, false
}

// stopRequested is true when no more files may be copied.
func (cs *copyState) stopRequested() bool {
	return cs.limitHit || cs.timedOut
}

// errStopCopy ends a batch read early.
var errStopCopy = errors.New("the copy stops")

// transfer copies the files and tables of a finished flow into evidence and
// ends the collection. fartex enforces the byte limit and the file limit itself,
// on the bytes it reads, whatever the server says.
func (w *Worker) transfer(ctx context.Context, col ledger.Collection, profile Profile, limits vr.Limits, deadline time.Time, flowID string, state vr.FlowState) outcome {
	id := col.ID
	message := "Copying the collected files"
	moved, changed, err := w.DB.UpdateCollection(ctx, id, ledger.CollectionChange{
		From: ledger.ActiveStatuses, Status: ledger.StatusTransferring, Message: &message})
	if err != nil {
		return outcome{err: err}
	}
	if !changed && !isActiveStatus(moved.Status) {
		return outcome{}
	}
	col = moved

	fileCap := limits.FileCap()
	uploads, err := w.VR.ListUploads(ctx, col.ClientID, flowID, limits.MaxBytes, fileCap)
	if err != nil {
		return w.failure(ctx, id, err, "The uploaded files could not be listed")
	}
	listed := len(uploads)
	truncated := listed > fileCap
	if truncated {
		uploads = uploads[:fileCap]
	}
	if len(uploads) == 0 && state.FilesUploaded > 0 {
		// An empty answer is not trusted: Velociraptor also answers that way when a right is missing.
		return outcome{err: fmt.Errorf("the collection service listed no files, but %d were uploaded", state.FilesUploaded)}
	}
	limitHit := state.Phase() == vr.PhaseLimit || truncated
	if !limitHit && len(uploads) < state.FilesUploaded {
		return outcome{err: fmt.Errorf("the collection service listed %d of %d uploaded files", len(uploads), state.FilesUploaded)}
	}
	tables := tableSources(profile, state.Artifacts)
	total := max(listed, state.FilesUploaded) + len(tables)
	if _, _, err := w.DB.UpdateCollection(ctx, id, ledger.CollectionChange{
		From: []string{ledger.StatusTransferring}, Status: ledger.StatusTransferring, FilesTotal: &total}); err != nil {
		return outcome{err: err}
	}
	files, err := w.DB.CollectionFiles(ctx, id)
	if err != nil {
		return outcome{err: err}
	}

	copyCtx, stopCopy := context.WithCancel(ctx)
	cs := &copyState{ctx: ctx, copyCtx: copyCtx, col: col, flowID: flowID, deadline: deadline,
		budget: limits.MaxBytes - col.Stats.BytesDone, total: total, serverLimit: state.Phase() == vr.PhaseLimit}
	var watcher sync.WaitGroup
	watcher.Add(1)
	go func() { defer watcher.Done(); w.watch(cs, stopCopy) }()
	defer func() { stopCopy(); watcher.Wait() }()

	o, stop := w.copyUploads(cs, uploads, files)
	if stop {
		return o
	}
	if truncated {
		// There are more uploads than the file limit allows. Nothing more is stored.
		cs.limitHit = true
	}
	if !cs.stopRequested() {
		for _, source := range tables {
			if o, stop := cs.halt(w); stop {
				return o
			} else if cs.stopRequested() {
				break
			}
			key := tableKey(source)
			if _, done := files[key]; done {
				continue
			}
			if o, stop := w.transferTable(cs, source, key); stop {
				return o
			}
			if cs.stopRequested() {
				break
			}
		}
	}
	stopCopy()
	watcher.Wait()
	return w.conclude(ctx, id, cs)
}

// watch looks at the collection while a copy runs. It stops the copy when an
// analyst cancels the collection or the deadline passes, so a copy of a large
// file does not run on after that.
func (w *Worker) watch(cs *copyState, stop context.CancelFunc) {
	ticker := time.NewTicker(w.cancelPoll())
	defer ticker.Stop()
	for {
		select {
		case <-cs.copyCtx.Done():
			return
		case <-ticker.C:
			if w.now().After(cs.deadline) {
				cs.reason.Store(reasonDeadline)
				stop()
				return
			}
			current, err := w.DB.GetCollection(cs.copyCtx, cs.col.ID)
			if err == nil && !isActiveStatus(current.Status) {
				cs.reason.Store(reasonClosed)
				stop()
				return
			}
		}
	}
}

// pendingUpload is an upload that is still to be copied.
type pendingUpload struct {
	u   vr.Upload
	key string
}

// copyUploads copies the uploads in order. Files that are small and have a hash
// are read in batches, one server call for up to vr.MaxBatchFiles files; the
// others are read one by one. It reports stop with an outcome when the step
// ends (a cancel, a stop of the process, an error that is tried again).
func (w *Worker) copyUploads(cs *copyState, uploads []vr.Upload, files map[string]ledger.CollectionFile) (outcome, bool) {
	var batch []pendingUpload
	var batchBytes int64
	seen := map[string]bool{}
	flush := func() (outcome, bool) {
		if len(batch) == 0 {
			return outcome{}, false
		}
		current := batch
		batch, batchBytes = nil, 0
		return w.copyBatch(cs, current)
	}
	for i, u := range uploads {
		if o, stop := cs.halt(w); stop {
			return o, true
		}
		if cs.stopRequested() {
			break
		}
		key := fileKey(u.VfsPath)
		if reason := invalidUpload(u); reason != "" {
			// One bad entry fails that file only.
			key = fmt.Sprintf("file:invalid:%d", i)
			if _, done := files[key]; done {
				continue
			}
			if o, stop := w.failFile(cs, key, u.Path, reason); stop {
				return o, true
			}
			continue
		}
		if _, done := files[key]; done || seen[key] {
			continue
		}
		seen[key] = true
		if u.SHA256 == "" {
			if o, stop := w.failFile(cs, key, u.Path, "The collection service gave no hash for this file, so it was not stored."); stop {
				return o, true
			}
			continue
		}
		if u.Size <= vr.SmallFileMax {
			// A batch may not hold more bytes than the budget has left: the batch is
			// read first, then the next file is judged with the real budget.
			if batchBytes+u.Size > cs.budget {
				if o, stop := flush(); stop {
					return o, true
				}
				if cs.stopRequested() {
					break
				}
				if u.Size > cs.budget {
					cs.limitHit = true
					break
				}
			}
			batch = append(batch, pendingUpload{u, key})
			batchBytes += u.Size
			if len(batch) >= vr.MaxBatchFiles {
				if o, stop := flush(); stop {
					return o, true
				}
			}
			continue
		}
		if o, stop := flush(); stop {
			return o, true
		}
		if cs.stopRequested() {
			break
		}
		if o, stop := w.copyOne(cs, u, key); stop {
			return o, true
		}
	}
	if !cs.stopRequested() {
		return flush()
	}
	return outcome{}, false
}

// invalidUpload says why an upload entry cannot be stored, or returns "".
func invalidUpload(u vr.Upload) string {
	switch {
	case u.VfsPath == "":
		return "The collection service gave no storage path for this file, so it was not stored."
	case strings.TrimSpace(u.Path) == "":
		return "The collection service gave no name for this file, so it was not stored."
	case len(u.Path) > maxPathLength || len(u.VfsPath) > maxPathLength:
		return "The name of this file is too long, so it was not stored."
	case u.Size < 0:
		return "The collection service gave a size that is not valid for this file, so it was not stored."
	}
	return ""
}

// failFile records a file that was not stored and why.
func (w *Worker) failFile(cs *copyState, key, path, reason string) (outcome, bool) {
	if err := w.DB.FailCollectedFile(cs.ctx, cs.col.ID, key, shorten(path, 300), reason); err != nil {
		if errors.Is(err, ledger.ErrCollectionClosed) {
			return outcome{}, true
		}
		return outcome{err: err}, true
	}
	return outcome{}, false
}

// copyBatch reads a batch of small files with one call.
func (w *Worker) copyBatch(cs *copyState, batch []pendingUpload) (outcome, bool) {
	uploads := make([]vr.Upload, len(batch))
	byPath := make(map[string]pendingUpload, len(batch))
	for i, p := range batch {
		uploads[i] = p.u
		byPath[p.u.VfsPath] = p
	}
	handled := map[string]bool{}
	var inner outcome
	var innerStop bool
	err := w.VR.ReadUploads(cs.copyCtx, cs.col.ClientID, cs.flowID, uploads, func(u vr.Upload, data []byte) error {
		p, ok := byPath[u.VfsPath]
		if !ok {
			return nil
		}
		if o, stop := cs.halt(w); stop {
			inner, innerStop = o, true
			return errStopCopy
		}
		if cs.stopRequested() {
			return errStopCopy
		}
		if current, err := w.DB.GetCollection(cs.ctx, cs.col.ID); err == nil && !isActiveStatus(current.Status) {
			cs.reason.Store(reasonClosed)
			inner, innerStop = outcome{}, true
			return errStopCopy
		}
		if p.u.Size > cs.budget {
			cs.limitHit = true
			return errStopCopy
		}
		handled[u.VfsPath] = true
		switch {
		case int64(len(data)) > p.u.Size:
			inner, innerStop = w.failFile(cs, p.key, p.u.Path, "The file was longer than the collection service said. It was not stored.")
		case int64(len(data)) < p.u.Size:
			inner, innerStop = w.failFile(cs, p.key, p.u.Path, "The transfer stopped early. The file was not stored.")
		default:
			result, perr := w.Store.PutFileExpecting(cs.copyCtx, bytes.NewReader(data), p.u.Size, p.u.SHA256)
			inner, innerStop = w.afterPut(cs, p.u, p.key, result, perr, nil)
		}
		if innerStop {
			return errStopCopy
		}
		return nil
	})
	if innerStop {
		return inner, true
	}
	if err != nil && !errors.Is(err, errStopCopy) {
		switch {
		case cs.ctx.Err() != nil || cs.copyCtx.Err() != nil:
			if o, stop := cs.halt(w); stop {
				return o, true
			}
			return outcome{}, false
		case away(err):
			return outcome{free: true}, true
		case errors.Is(err, vr.ErrTimeout):
			return outcome{err: fmt.Errorf("reading small files: %w", err)}, true
		}
		// The batch call failed. Every file that is not done is tried on its own.
		w.logf("collection %s: a batch read failed, the files are read one by one: %s", cs.col.ID, errText(err))
		for _, p := range batch {
			if handled[p.u.VfsPath] {
				continue
			}
			if o, stop := cs.halt(w); stop {
				return o, true
			}
			if cs.stopRequested() {
				return outcome{}, false
			}
			if o, stop := w.copyOne(cs, p.u, p.key); stop {
				return o, true
			}
		}
		return outcome{}, false
	}
	if cs.stopRequested() {
		return outcome{}, false
	}
	// A file that the answer did not contain is not stored and is said to have failed.
	for _, p := range batch {
		if handled[p.u.VfsPath] {
			continue
		}
		if o, stop := w.failFile(cs, p.key, p.u.Path, "The collection service did not return this file. It was not stored."); stop {
			return o, true
		}
	}
	return outcome{}, false
}

// copyOne reads one file through a pipe into the store. The limit given to the
// store is the size the listing gave, so more bytes than that fail the file.
func (w *Worker) copyOne(cs *copyState, u vr.Upload, key string) (outcome, bool) {
	if current, err := w.DB.GetCollection(cs.ctx, cs.col.ID); err == nil && !isActiveStatus(current.Status) {
		return outcome{}, true
	}
	if u.Size > cs.budget {
		cs.limitHit = true
		return outcome{}, false
	}
	pr, pw := io.Pipe()
	readDone := make(chan error, 1)
	go func() {
		_, err := w.VR.ReadUpload(cs.copyCtx, cs.col.ClientID, cs.flowID, u, pw)
		pw.CloseWithError(err)
		readDone <- err
	}()
	result, err := w.Store.PutFileExpecting(cs.copyCtx, pr, u.Size, u.SHA256)
	pr.CloseWithError(errors.New("the transfer ended"))
	readErr := <-readDone
	return w.afterPut(cs, u, key, result, err, readErr)
}

// afterPut records what a copy of one file gave. A file that cannot be verified
// is recorded as failed and the next one is taken.
func (w *Worker) afterPut(cs *copyState, u vr.Upload, key string, result *evidence.PutResult, err, readErr error) (outcome, bool) {
	id := cs.col.ID
	if err != nil {
		switch {
		case cs.ctx.Err() != nil || cs.copyCtx.Err() != nil:
			if o, stop := cs.halt(w); stop {
				return o, true
			}
			return outcome{}, false
		case errors.Is(err, evidence.ErrHashMismatch):
			return w.failFile(cs, key, u.Path, "The bytes received did not match the hash that the collection service reported. The file was not stored.")
		case errors.Is(err, evidence.ErrTooLarge):
			return w.failFile(cs, key, u.Path, "The file was longer than the collection service said. It was not stored.")
		case errors.Is(err, vr.ErrTruncated), errors.Is(readErr, vr.ErrTruncated):
			return w.failFile(cs, key, u.Path, "The transfer stopped early. The file was not stored.")
		case away(err), away(readErr):
			return outcome{free: true}, true
		}
		return outcome{err: fmt.Errorf("copying a file: %w", err)}, true
	}
	defer result.Release()
	meta := ledger.EvidenceMeta{
		Kind:         "collected_file",
		OriginalName: u.Path,
		Actor:        "collector",
		Source: w.evidenceSource(cs.col, cs.flowID, map[string]any{
			"original_path": ledger.CleanText(u.Path), "vfs_path": ledger.CleanText(u.VfsPath), "reported_sha256": u.SHA256,
		}),
	}
	if _, _, err := w.DB.AddCollectedFile(cs.ctx, id, key, meta, result.Hash, result.Size); err != nil {
		w.discard(cs.ctx, result)
		if errors.Is(err, ledger.ErrCollectionClosed) {
			return outcome{}, true
		}
		return outcome{err: err}, true
	}
	cs.budget -= result.Size
	return outcome{}, false
}

func (w *Worker) evidenceSource(col ledger.Collection, flowID string, extra map[string]any) json.RawMessage {
	source := map[string]any{
		"collector":     "velociraptor",
		"collection_id": col.ID,
		"endpoint":      col.EndpointHostname,
		"endpoint_id":   col.EndpointID,
		"client_id":     col.ClientID,
		"flow_id":       flowID,
		"profile":       col.Profile,
		"hash_source":   "velociraptor-server",
	}
	for k, v := range extra {
		source[k] = v
	}
	data, _ := json.Marshal(source)
	return data
}

func (w *Worker) discard(ctx context.Context, result *evidence.PutResult) {
	if _, err := result.DiscardIfUnreferenced(context.WithoutCancel(ctx), w.DB.RemoveBlobIfUnreferenced); err != nil {
		w.logf("a stored file could not be checked after a failed write: %v", err)
	}
}

// transferTable stores the rows of one artifact as a JSON-lines evidence item.
// A table counts against the byte budget like a file.
func (w *Worker) transferTable(cs *copyState, source, key string) (outcome, bool) {
	col, flowID := cs.col, cs.flowID
	pr, pw := io.Pipe()
	var rows int64
	readDone := make(chan error, 1)
	go func() {
		err := w.VR.Results(cs.copyCtx, col.ClientID, flowID, source, func(row json.RawMessage) error {
			rows++
			if _, err := pw.Write(row); err != nil {
				return err
			}
			_, err := pw.Write([]byte("\n"))
			return err
		})
		pw.CloseWithError(err)
		readDone <- err
	}()
	room := min(maxTableBytes, max(cs.budget, 0))
	result, err := w.Store.PutFileExpecting(cs.copyCtx, pr, room, "")
	pr.CloseWithError(errors.New("the transfer ended"))
	readErr := <-readDone
	if err != nil {
		switch {
		case cs.ctx.Err() != nil || cs.copyCtx.Err() != nil:
			if o, stop := cs.halt(w); stop {
				return o, true
			}
			return outcome{}, false
		case errors.Is(err, evidence.ErrTooLarge):
			if room < maxTableBytes {
				// The byte limit of the collection, not the limit of one table.
				cs.limitHit = true
				return outcome{}, false
			}
			return w.failFile(cs, key, source, "The result table is larger than the limit. It was not stored.")
		case away(err), away(readErr):
			return outcome{free: true}, true
		}
		return outcome{err: fmt.Errorf("reading a result table: %w", err)}, true
	}
	defer result.Release()
	if rows == 0 {
		// The flow listed this result name, which Velociraptor does only for names
		// that have rows. No rows now means that reading failed without an error
		// (a missing right does that). Say so; do not report a clean collection.
		w.discard(cs.ctx, result)
		return w.failFile(cs, key, source, "The collection service reported results for this table but returned no rows. It was not stored.")
	}
	meta := ledger.EvidenceMeta{
		Kind:         "collected_table",
		OriginalName: strings.ReplaceAll(source, "/", ".") + ".jsonl",
		Actor:        "collector",
		Source: w.evidenceSource(col, flowID, map[string]any{
			"original_path": source, "artifact": strings.SplitN(source, "/", 2)[0], "result_source": source, "rows": rows, "hash_source": "fartex",
		}),
	}
	if _, _, err := w.DB.AddCollectedFile(cs.ctx, col.ID, key, meta, result.Hash, result.Size); err != nil {
		w.discard(cs.ctx, result)
		if errors.Is(err, ledger.ErrCollectionClosed) {
			return outcome{}, true
		}
		return outcome{err: err}, true
	}
	cs.budget -= result.Size
	return outcome{}, false
}

// conclude sets the final status from what was stored. Nothing stored is never
// "done": a collection that listed no file and no table failed.
func (w *Worker) conclude(ctx context.Context, id string, cs *copyState) outcome {
	col, err := w.DB.GetCollection(ctx, id)
	if err != nil {
		return outcome{err: err}
	}
	if !isActiveStatus(col.Status) {
		return outcome{}
	}
	files, err := w.DB.CollectionFiles(ctx, id)
	if err != nil {
		return outcome{err: err}
	}
	var failedKeys []string
	for key, f := range files {
		if f.Status == "failed" {
			failedKeys = append(failedKeys, key)
		}
	}
	sort.Strings(failedKeys)
	stats := col.Stats
	total := max(cs.total, stats.FilesDone+stats.FilesFailed)
	status := ledger.StatusDone
	message := fmt.Sprintf("Collected %d %s (%s)", stats.FilesDone, plural(stats.FilesDone, "item", "items"), formatBytes(stats.BytesDone))
	switch {
	case cs.timedOut:
		status = ledger.StatusPartial
		message = fmt.Sprintf("The time allowed for this collection ran out. %d of %d files were stored and kept.", stats.FilesDone, total)
		if stats.FilesDone == 0 {
			status = ledger.StatusFailed
			message = "The collection did not finish in the time allowed, so it was stopped. Nothing was collected."
		}
	case cs.limitHit || cs.serverLimit:
		status = ledger.StatusPartial
		message = messageSizeLimit(stats.FilesDone, total)
	case stats.FilesDone == 0 && len(failedKeys) == 0:
		status = ledger.StatusFailed
		message = "Nothing was collected. The endpoint returned no files and no tables."
	case len(failedKeys) > 0:
		status = ledger.StatusPartial
		message = fmt.Sprintf("Partly collected: %d of %d %s stored, %d failed. %s",
			stats.FilesDone, stats.FilesDone+stats.FilesFailed, plural(stats.FilesDone+stats.FilesFailed, "item", "items"), stats.FilesFailed,
			shorten(files[failedKeys[0]].Reason, 160))
	}
	_, _, err = w.DB.UpdateCollection(ctx, id, ledger.CollectionChange{
		From: []string{ledger.StatusTransferring}, Status: status, Message: &message, FilesTotal: &total})
	if err != nil {
		return outcome{err: err}
	}
	return outcome{}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTP"[exp])
}

// fileKey and tableKey name a file or table inside one collection. The key of a
// file is the hash of its path on the server, so an odd path (bytes that are not
// text, NUL) cannot collide with or break another key. The path itself is kept
// as text in original_path.
func fileKey(vfsPath string) string {
	sum := sha256.Sum256([]byte(vfsPath))
	return "file:" + hex.EncodeToString(sum[:])
}

func tableKey(artifact string) string { return "table:" + artifact }

// tableSources picks the result tables to store: every result source that the
// flow reported (artifacts_with_results) and whose artifact the profile lists in
// tables. A result name is "Artifact" or "Artifact/Source". Velociraptor only
// lists names that have rows, and it needs the exact name to read them.
func tableSources(profile Profile, reported []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, name := range reported {
		base, _, _ := strings.Cut(name, "/")
		if !slices.Contains(profile.Tables, base) || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
