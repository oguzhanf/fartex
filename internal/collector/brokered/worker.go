// Package brokered runs fixed collection profiles through a restricted session.
package brokered

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/reach"
)

var (
	ErrCollectionFailed   = errors.New("brokered collection failed")
	ErrStopped            = errors.New("brokered collection stopped")
	ErrClosureUnconfirmed = errors.New("source session closure could not be confirmed")
)

type Ledger interface {
	ClaimBrokered(context.Context, string) (*reach.Attempt, error)
	VerifyReach(context.Context, string, reach.Execution) (reach.Scope, error)
	TouchBrokered(context.Context, string, reach.Execution) error
	BeginBrokeredSession(context.Context, string, reach.Execution, time.Time) error
	EndBrokeredSession(context.Context, string, reach.Execution) error
	ReserveBrokered(context.Context, string, reach.Execution, reach.Usage) error
}

type Connector interface {
	Collect(context.Context, broker.Connection, reach.Scope, reach.Sink) error
}

type Profile struct {
	ID        string
	Revision  int64
	Connector Connector
}

type CustodyClient interface {
	Capture(context.Context, reach.Attempt, string, reach.Item, io.Reader) error
	SaveCheckpoint(context.Context, reach.Attempt, reach.Checkpoint) error
	Finish(context.Context, reach.Attempt, string, reach.Outcome, error) error
}

type Worker struct {
	Ledger            Ledger
	Broker            broker.Opener
	Custody           CustodyClient
	Profiles          []Profile
	Identity, Version string
	Heartbeat         time.Duration
}

const cleanupTimeout = 5 * time.Second

// Run polls for background work until the caller cancels the service context.
// Each reported error is a bounded worker status and is safe for diagnostics.
func (w *Worker) Run(ctx context.Context, report func(error)) {
	for ctx.Err() == nil {
		claimed, err := w.RunOne(ctx)
		if err != nil && report != nil && ctx.Err() == nil {
			report(err)
		}
		if claimed && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// RunOne attempts to collect one ready job. The caller can poll again even
// when the previous attempt stopped. Queue eligibility remains in the ledger.
func (w *Worker) RunOne(ctx context.Context) (bool, error) {
	if w.Ledger == nil || w.Broker == nil || w.Custody == nil || w.Identity == "" || w.Version == "" {
		return false, ErrCollectionFailed
	}
	a, err := w.Ledger.ClaimBrokered(ctx, w.Identity)
	if err != nil {
		return false, ErrCollectionFailed
	}
	if a == nil {
		return false, nil
	}
	return true, w.collect(ctx, *a)
}

func (w *Worker) collect(ctx context.Context, a reach.Attempt) error {
	if err := w.check(ctx, a); err != nil {
		return ErrStopped
	}
	deadline := a.Deadline
	if deadline.IsZero() {
		deadline = time.Now().Add(a.Scope.Limits.Deadline)
	}
	if a.Scope.ExpiresAt.Before(deadline) {
		deadline = a.Scope.ExpiresAt
	}
	ctx, cancelDeadline := context.WithDeadline(ctx, deadline)
	defer cancelDeadline()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go w.watchLease(ctx, cancel, a)

	index := slices.IndexFunc(w.Profiles, func(p Profile) bool {
		return p.ID == a.Scope.Target.ProfileID && p.Revision == a.Scope.Target.ProfileRevision
	})
	sink := &attemptSink{worker: w, attempt: a, ctx: ctx, charged: a.Usage, hasEvidence: a.HasEvidence}
	if index < 0 || w.Profiles[index].Connector == nil {
		return w.finish(ctx, sink, reach.ErrUnsupported)
	}
	if a.Previous == nil {
		start := reach.Checkpoint{Coverage: reach.Coverage{State: reach.CoverageUnknown}}
		if err := w.Custody.SaveCheckpoint(ctx, a, start); err != nil {
			return w.finish(ctx, sink, err)
		}
	}
	if err := w.Ledger.BeginBrokeredSession(ctx, a.CaseID, a.Execution, a.Scope.ExpiresAt); err != nil {
		return w.finish(ctx, sink, err)
	}
	if err := w.check(ctx, a); err != nil {
		// Open has not been attempted. Clearing the exact intent permits recovery.
		_ = w.endSession(ctx, a)
		return ErrStopped
	}
	connection, err := w.Broker.Open(ctx, a.Execution)
	if connection == nil {
		if !errors.Is(err, reach.ErrNoSession) || w.endSession(ctx, a) != nil {
			return ErrClosureUnconfirmed
		}
		return w.finish(ctx, sink, err)
	}
	session := &closingSession{done: make(chan struct{}), close: func() error {
		if err := connection.Close(); err != nil {
			return ErrClosureUnconfirmed
		}
		return w.endSession(ctx, a)
	}}
	unregister := context.AfterFunc(ctx, session.start)
	defer unregister()
	verified, hasSource := connection.(interface{ Source() string })
	if err == nil && (!hasSource || verified.Source() != a.Scope.Target.Source) {
		err = reach.ErrDenied
	}
	if err == nil {
		err = w.check(ctx, a)
	}
	if err == nil {
		result := make(chan error, 1)
		go func() { result <- w.Profiles[index].Connector.Collect(ctx, connection, a.Scope, sink) }()
		select {
		case err = <-result:
		case <-ctx.Done():
			err = ErrStopped
		}
	}
	sink.closed.Store(true)
	session.start()
	select {
	case <-session.done:
		if session.err != nil {
			return ErrClosureUnconfirmed
		}
	case <-time.After(cleanupTimeout):
		return ErrClosureUnconfirmed
	}
	if ctx.Err() != nil {
		return ErrStopped
	}
	return w.finish(ctx, sink, err)
}

type closingSession struct {
	once  sync.Once
	done  chan struct{}
	close func() error
	err   error
}

func (s *closingSession) start() {
	s.once.Do(func() {
		go func() {
			s.err = s.close()
			close(s.done)
		}()
	})
}

func (w *Worker) endSession(ctx context.Context, a reach.Attempt) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	return w.Ledger.EndBrokeredSession(cleanup, a.CaseID, a.Execution)
}

func (w *Worker) check(ctx context.Context, a reach.Attempt) error {
	if ctx.Err() != nil {
		return ErrStopped
	}
	scope, err := w.Ledger.VerifyReach(ctx, a.CaseID, a.Execution)
	if err != nil || scope != a.Scope {
		return ErrStopped
	}
	return nil
}

func (w *Worker) watchLease(ctx context.Context, cancel context.CancelCauseFunc, a reach.Attempt) {
	interval := w.Heartbeat
	if interval <= 0 {
		interval = time.Second
	}
	timer := time.NewTicker(interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if w.Ledger.TouchBrokered(ctx, a.CaseID, a.Execution) != nil {
				cancel(ErrStopped)
				return
			}
		}
	}
}

func (w *Worker) finish(ctx context.Context, sink *attemptSink, collectErr error) error {
	sink.closed.Store(true)
	if w.check(ctx, sink.attempt) != nil {
		return ErrStopped
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if collectErr == nil {
		collectErr = sink.failure
	}
	coverage := sink.coverage
	if coverage.State == "" {
		coverage.State = reach.CoverageUnknown
	}
	outcome := reach.Outcome{Coverage: coverage}
	switch {
	case errors.Is(collectErr, ErrStopped):
		outcome.State = reach.OutcomeStopped
	case errors.Is(collectErr, reach.ErrDenied) && !sink.hasEvidence:
		outcome.State = reach.OutcomeDenied
	case errors.Is(collectErr, reach.ErrUnsupported) && !sink.hasEvidence:
		outcome.State = reach.OutcomeUnsupported
	case collectErr != nil && !sink.hasEvidence:
		outcome.State = reach.OutcomeFailed
	case collectErr != nil || coverage.State == reach.CoveragePartial:
		outcome.State = reach.OutcomePartial
	case coverage.State == reach.CoverageUnknown:
		outcome.State = reach.OutcomeUnknownCoverage
	case sink.hasEvidence:
		outcome.State = reach.OutcomeComplete
	default:
		outcome.State = reach.OutcomeEmpty
	}
	if collectErr != nil && outcome.Coverage.State == reach.CoverageVerified {
		outcome.Coverage.State = reach.CoveragePartial
	}
	if err := w.Custody.Finish(ctx, sink.attempt, w.Version, outcome, sink.failure); err != nil {
		if w.check(ctx, sink.attempt) != nil {
			return ErrStopped
		}
		return ErrCollectionFailed
	}
	if collectErr != nil {
		return ErrCollectionFailed
	}
	return nil
}

type attemptSink struct {
	worker      *Worker
	attempt     reach.Attempt
	ctx         context.Context
	closed      atomic.Bool
	mu          sync.Mutex
	charged     reach.Usage
	readCredit  int64
	coverage    reach.Coverage
	hasEvidence bool
	failure     error
}

func (s *attemptSink) check(ctx context.Context) error {
	if s.closed.Load() || s.ctx.Err() != nil || ctx.Err() != nil {
		return ErrStopped
	}
	return s.worker.check(s.ctx, s.attempt)
}

func (s *attemptSink) reserve(ctx context.Context, usage reach.Usage) error {
	if err := s.check(ctx); err != nil {
		return err
	}
	return s.worker.Ledger.ReserveBrokered(s.ctx, s.attempt.CaseID, s.attempt.Execution, usage)
}

func (s *attemptSink) admit(ctx context.Context, usage reach.Usage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reserve(ctx, usage); err != nil {
		s.failure = err
		return safeSinkError(err)
	}
	return nil
}

func (s *attemptSink) Request(ctx context.Context) error {
	return s.admit(ctx, reach.Usage{Requests: 1})
}

func (s *attemptSink) Page(ctx context.Context) error { return s.admit(ctx, reach.Usage{Pages: 1}) }

func (s *attemptSink) Put(ctx context.Context, item reach.Item, input io.Reader) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return safeSinkError(s.failure)
	}
	if !validItem(s.attempt, item) || input == nil || item.Size > s.available() {
		s.failure = reach.ErrBounds
		return s.failure
	}
	if err := s.reserve(ctx, reach.Usage{Objects: 1}); err != nil {
		s.failure = err
		return safeSinkError(err)
	}
	reader := &boundedReader{ctx: ctx, sink: s, input: input, remaining: item.Size}
	if err := s.worker.Custody.Capture(s.ctx, s.attempt, s.worker.Version, item, reader); err != nil {
		s.failure = err
		return safeSinkError(err)
	}
	s.hasEvidence = true
	return nil
}

func (s *attemptSink) available() int64 {
	return s.attempt.Scope.Limits.Bytes - s.charged.Bytes + s.readCredit
}

const readChunk = 32 * 1024

type boundedReader struct {
	ctx       context.Context
	sink      *attemptSink
	input     io.Reader
	remaining int64
}

func (r *boundedReader) Read(p []byte) (int, error) {
	if err := r.sink.check(r.ctx); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	// One extra byte, if authority permits it, distinguishes an exact object
	// from an overlong stream. At the budget edge require EOF from the source.
	nmax := min(int64(len(p)), int64(readChunk), r.sink.available())
	if r.remaining < nmax {
		nmax = r.remaining + 1
	}
	if nmax <= 0 {
		return 0, reach.ErrBounds
	}
	if extra := nmax - r.sink.readCredit; extra > 0 {
		if err := r.sink.reserve(r.ctx, reach.Usage{Bytes: extra}); err != nil {
			return 0, safeSinkError(err)
		}
		r.sink.charged.Bytes += extra
		r.sink.readCredit += extra
	}
	n, err := r.input.Read(p[:nmax])
	if n < 0 || int64(n) > nmax {
		return 0, ErrCollectionFailed
	}
	r.sink.readCredit -= int64(n)
	if checkErr := r.sink.check(r.ctx); checkErr != nil {
		return 0, checkErr
	}
	if int64(n) > r.remaining {
		return 0, reach.ErrBounds
	}
	r.remaining -= int64(n)
	if errors.Is(err, io.EOF) && r.remaining != 0 {
		return n, io.ErrUnexpectedEOF
	}
	if n == 0 && err == nil {
		return 0, io.ErrNoProgress
	}
	return n, err
}

func (s *attemptSink) Checkpoint(ctx context.Context, cursor reach.Cursor, coverage reach.Coverage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx); err != nil {
		return err
	}
	if s.failure != nil {
		return safeSinkError(s.failure)
	}
	if len(cursor) > 4096 || !validCoverage(s.attempt, coverage) {
		s.failure = ErrCollectionFailed
		return s.failure
	}
	checkpoint := reach.Checkpoint{Cursor: cursor, Coverage: cloneCoverage(coverage)}
	if err := s.worker.Custody.SaveCheckpoint(s.ctx, s.attempt, checkpoint); err != nil {
		s.failure = err
		return safeSinkError(err)
	}
	s.coverage = checkpoint.Coverage
	return nil
}

func (s *attemptSink) Resume() (reach.Checkpoint, bool) {
	if s.attempt.Previous == nil || s.closed.Load() || s.worker.check(s.ctx, s.attempt) != nil {
		return reach.Checkpoint{}, false
	}
	previous := *s.attempt.Previous
	previous.Coverage = cloneCoverage(previous.Coverage)
	return previous, true
}

func cloneCoverage(c reach.Coverage) reach.Coverage {
	c.ExpectedClasses = slices.Clone(c.ExpectedClasses)
	c.Gaps = slices.Clone(c.Gaps)
	return c
}

func validItem(a reach.Attempt, item reach.Item) bool {
	return item.Source == a.Scope.Target.Source && item.Size >= 0 &&
		item.Version != "" && len(item.Version) <= 256 && len(item.ProviderReceipt) <= 4096 &&
		evidence.ValidAcquisitionName(item.OriginalName) && evidence.ValidAcquisitionObjectKey(item.ObjectKey) &&
		!item.SourceTime.IsZero() && !item.SourceTime.Before(a.Scope.WindowStart) && item.SourceTime.Before(a.Scope.WindowEnd)
}

func validCoverage(a reach.Attempt, c reach.Coverage) bool {
	if c.ClockUncertainty < 0 || len(c.ExpectedClasses) > 32 || len(c.Gaps) > 12 {
		return false
	}
	if c.State != reach.CoveragePartial && c.State != reach.CoverageVerified && c.State != reach.CoverageUnknown {
		return false
	}
	if len(c.Gaps) != 0 && (c.WindowStart.IsZero() || c.WindowEnd.IsZero()) {
		return false
	}
	if !c.WindowStart.IsZero() || !c.WindowEnd.IsZero() {
		if c.WindowStart.Before(a.Scope.WindowStart) || c.WindowEnd.After(a.Scope.WindowEnd) || !c.WindowEnd.After(c.WindowStart) {
			return false
		}
	}
	for _, class := range c.ExpectedClasses {
		if !evidence.ValidAcquisitionName(class) {
			return false
		}
	}
	for _, gap := range c.Gaps {
		switch gap {
		case reach.GapAccessDenied, reach.GapQueryFailed, reach.GapTruncated, reach.GapUnavailable, reach.GapRetention, reach.GapVerificationFailed:
		default:
			return false
		}
	}
	if c.State == reach.CoverageVerified {
		return c.SourceLive && len(c.Gaps) == 0 && a.ExpectedCoverage != "" && slices.Contains(c.ExpectedClasses, a.ExpectedCoverage) &&
			!c.EarliestAvailable.IsZero() && !c.EarliestAvailable.After(a.Scope.WindowStart) &&
			c.WindowStart.Equal(a.Scope.WindowStart) && c.WindowEnd.Equal(a.Scope.WindowEnd)
	}
	return true
}

func safeSinkError(err error) error {
	for _, safe := range []error{reach.ErrBounds, reach.ErrDenied, reach.ErrUnsupported, ErrStopped} {
		if errors.Is(err, safe) {
			return safe
		}
	}
	return ErrCollectionFailed
}
