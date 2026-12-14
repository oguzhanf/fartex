// Package worker runs one bounded, PostgreSQL-fenced analysis lane per worker.
package worker

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/analysis/ocsf"
	"github.com/oguzhanf/fartex/internal/analysis/parquet"
	"github.com/oguzhanf/fartex/internal/detect/chainsaw"
	"github.com/oguzhanf/fartex/internal/detect/lakesigma"
	"github.com/oguzhanf/fartex/internal/detect/yara"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/lakequery"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

const (
	// Leave the configured ten percent reserve and filesystem overhead in
	// the normalizer's 256 MiB staging mount.
	maxSourceBytes  = 224 << 20
	maxSegmentBytes = 256 << 20
	maxSegmentRows  = 1_000_000
	workTimeout     = 2 * time.Minute
	workRetry       = time.Second
	reconcilePeriod = 5 * time.Second
	sweepPeriod     = time.Minute
	sweepGrace      = 10 * time.Minute
)

type Worker struct {
	DB                *ledger.DB
	Store             *evidence.Store
	Brokered          *evidence.Store
	Lake              *os.Root
	Scratch, ID, Kind string
	LakePressure      func(context.Context) analysis.Pressure
	ScratchPressure   func(context.Context) analysis.Pressure
	Dumper            *chainsaw.Dumper
	YARA              *yara.Runner
	Query             lakequery.Engine
	Sigma             lakesigma.Program
	QueryLimits       lakequery.Limits
	Report            func(string)
	checkpoint        func(context.Context, string)
}

func (w *Worker) validate() error {
	if w == nil || w.DB == nil || w.Store == nil || w.Lake == nil || !filepath.IsAbs(w.Scratch) || w.ID == "" ||
		w.LakePressure == nil || w.ScratchPressure == nil ||
		(w.Kind != analysis.KindNormalize && (w.Kind != analysis.KindScan || w.YARA == nil)) {
		return errors.New("invalid analysis worker configuration")
	}
	return nil
}

// Run polls the fair service-wide queue. Its storage measurements and
// maintenance are independent of the case and custody request paths.
func (w *Worker) Run(ctx context.Context) error {
	if err := w.validate(); err != nil {
		return err
	}
	var nextReconcile, nextSweep time.Time
	var sweep *parquet.OrphanSweep
	defer func() {
		if sweep != nil {
			_ = sweep.Close()
		}
	}()
	for ctx.Err() == nil {
		now := time.Now()
		if w.Kind == analysis.KindNormalize && !now.Before(nextReconcile) {
			maintenance, cancel := context.WithTimeout(ctx, 3*time.Second)
			var reconciled int
			err := w.DB.QueryRow(maintenance, `SELECT analysis_reconcile(16,NULL,NULL)`).Scan(&reconciled)
			cancel()
			if err != nil {
				w.report("analysis_reconcile_unavailable")
			}
			nextReconcile = now.Add(reconcilePeriod)
		}
		worked, err := w.RunOne(ctx)
		if err != nil && ctx.Err() == nil {
			w.report("analysis_attempt_unavailable")
		}
		if worked && err == nil {
			continue
		}
		if w.Kind == analysis.KindNormalize && !now.Before(nextSweep) && err == nil {
			maintenance, cancel := context.WithTimeout(ctx, 3*time.Second)
			sweep = w.sweepOrphans(maintenance, sweep, now.Add(-sweepGrace))
			cancel()
			nextSweep = now.Add(sweepPeriod)
		}
		timer := time.NewTimer(workRetry)
		select {
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
	}
	return ctx.Err()
}

func (w *Worker) report(code string) {
	if w.Report != nil {
		w.Report(code)
	}
}

// RunOne claims at most one job. A failed process leaves its lease to expire.
// Successful activation is the normalizer's fenced terminal write.
func (w *Worker) RunOne(ctx context.Context) (bool, error) {
	if err := w.validate(); err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, workTimeout)
	defer cancel()
	space := w.LakePressure(ctx)
	paused := !hasSpace(w.ScratchPressure(ctx), 1<<20) || !space.Healthy ||
		space.FreeBytes < max(space.ReservedBytes, 1<<30)
	if _, err := w.DB.Exec(ctx, `SELECT analysis_fleet_pressure($1,$2)`, w.Kind, paused); err != nil {
		return false, err
	}
	if paused {
		// The queue still performs its exhausted-attempt cleanup while paused.
		space.Healthy = false
	}
	lease, err := w.DB.ClaimAnalysis(ctx, w.Kind, w.ID, space)
	if err != nil || lease == nil {
		return false, err
	}
	attempt, stop := context.WithCancelCause(ctx)
	done := make(chan struct{})
	go w.heartbeat(attempt, *lease, stop, done)
	defer func() {
		stop(context.Canceled)
		<-done
	}()
	source, err := w.source(attempt, *lease)
	if err != nil {
		return true, err
	}
	if w.Kind == analysis.KindScan {
		return true, w.scan(attempt, *lease, source)
	}
	return true, w.normalize(attempt, *lease, source)
}

func (w *Worker) heartbeat(ctx context.Context, lease analysis.Lease, stop context.CancelCauseFunc, done chan<- struct{}) {
	defer close(done)
	period := min(analysis.DefaultHeartbeat, max(100*time.Millisecond, time.Until(lease.ExpiresAt)/3))
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			beat, cancel := context.WithTimeout(ctx, 3*time.Second)
			_, err := w.DB.RenewAnalysis(beat, lease)
			cancel()
			if err != nil {
				stop(err)
				return
			}
		}
	}
}

type workSource struct {
	SHA256, Profile, Format, ResultSource, ManifestSHA256 string
	SourceID, ObjectID                                    string
	Brokered                                              bool
	Size                                                  int64
	ObservedAt, IngestedAt                                time.Time
	EventLog, NormalizationPending                        bool
	Generation                                            *ledger.LakeGeneration
}

func (w *Worker) source(ctx context.Context, l analysis.Lease) (workSource, error) {
	var source *workSource
	err := w.DB.QueryRow(ctx, `SELECT analysis_work_source($1,$2,$3,$4,$5,$6,$7)`, l.JobID, l.CaseID,
		l.EvidenceID, l.Kind, l.Worker, l.Revision, l.Generation).Scan(&source)
	if err != nil {
		return workSource{}, err
	}
	if source == nil {
		return workSource{}, ledger.ErrLeaseLost
	}
	return *source, nil
}

func (s workSource) projection() (format, profile string) {
	if s.EventLog {
		return ocsf.FormatEVTX, "windows-event-log"
	}
	switch s.ResultSource {
	case "Windows.System.Pslist", "Windows.Network.Netstat", "Windows.System.TaskScheduler/Analysis":
		return ocsf.FormatWindowsExport, "velociraptor:" + s.ResultSource
	}
	switch s.Format {
	case ocsf.FormatWindowsExport:
		switch s.Profile {
		case "windows-event-log", "windows-wef", "velociraptor:windows-event-log":
			return s.Format, s.Profile
		}
	case ocsf.FormatJournal, ocsf.FormatAudit, ocsf.FormatLinuxState:
		if s.Profile == "brokered:linux-ssh" {
			return s.Format, s.Profile
		}
	case ocsf.FormatKubernetes:
		if s.Profile == "brokered:kubernetes-workloads" {
			return s.Format, s.Profile
		}
	case ocsf.FormatImported:
		if s.Profile == "kubernetes-audit" || s.Profile == "cloudtrail-management" {
			return s.Format, s.Profile
		}
	}
	return "", ""
}

func (w *Worker) normalize(ctx context.Context, lease analysis.Lease, source workSource) error {
	format, profile := source.projection()
	if format == "" || source.Size <= 0 {
		return w.finish(ctx, lease, "failed", "unsupported")
	}
	if source.Size > maxSourceBytes {
		return w.finish(ctx, lease, "failed", "resource_limit")
	}
	if !hasSpace(w.ScratchPressure(ctx), source.Size) {
		return w.finish(ctx, lease, "retry", "storage_pressure")
	}
	ctx = ledger.WithLakeRoot(ctx, w.Lake)
	ref := analysis.RawRef{CaseID: lease.CaseID, EvidenceID: lease.EvidenceID, SHA256: source.SHA256, Size: source.Size, Format: format}
	sourceID := source.SourceID
	if sourceID == "" {
		sourceID = lease.EvidenceID
	}
	input := ocsf.Input{Ref: ref, SourceID: sourceID, SourceVersion: source.SHA256,
		ManifestSHA256: source.ManifestSHA256, Format: format, Profile: profile, Mapping: ocsf.CurrentMapping(),
		Clock:          analysis.TimeInput{ObservedAt: source.ObservedAt, IngestedAt: source.IngestedAt},
		Classification: reach.Ordinary, Dumper: w.Dumper, Authorize: func(ctx context.Context, got analysis.RawRef) error {
			if got != ref {
				return ledger.ErrLeaseLost
			}
			_, err := w.DB.RenewAnalysis(ctx, lease)
			return err
		}}
	ctx, file, err := w.reader(lease, source).stage(ctx, input, w.Scratch)
	if err != nil {
		return w.fail(ctx, lease, err)
	}
	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
		_ = os.Remove(filepath.Dir(file.Name()))
	}()
	var writer *parquet.Writer
	defer func() {
		if writer != nil {
			_ = writer.Abort()
		}
	}()
	coverage, err := ocsf.Normalize(ctx, input, file, ref.Size, func(row analysis.Event) error {
		if writer == nil {
			spec := parquet.BuildSpec{Lease: lease, GenerationID: lease.JobID, ScopeRevision: lease.Revision,
				SourceSHA256: ref.SHA256, SourceSize: ref.Size, SourceFormat: ref.Format, ParserVersion: row.ParserVersion,
				SchemaVersion: row.SchemaVersion, MappingVersion: row.MappingVersion, MaxRows: maxSegmentRows,
				MaxBytes: maxSegmentBytes, StoragePressure: w.LakePressure, RecordDeferral: w.DB.DeferLakeStorage}
			var err error
			writer, err = parquet.OpenWriter(ctx, w.Lake, spec)
			if err != nil {
				return err
			}
		}
		return writer.Append(ctx, []analysis.Event{row})
	})
	if err != nil {
		return w.fail(ctx, lease, err)
	}
	if writer != nil {
		segment, err := writer.Seal(ctx)
		if err != nil {
			return w.fail(ctx, lease, err)
		}
		w.at(ctx, "sealed")
		if err := w.DB.PublishSegment(ctx, lease, segment, coverage); err != nil {
			return err
		}
	}
	if err := w.DB.ActivateLakeGeneration(ctx, lease, lease.JobID, coverage); err != nil {
		return err
	}
	w.at(ctx, "activated")
	return nil
}

func (w *Worker) at(ctx context.Context, point string) {
	if w.checkpoint != nil {
		w.checkpoint(ctx, point)
	}
}

func hasSpace(p analysis.Pressure, bytes int64) bool {
	return p.Healthy && p.ReservedBytes >= 0 && bytes >= 0 && p.FreeBytes >= p.ReservedBytes &&
		p.FreeBytes-p.ReservedBytes >= bytes
}

func (w *Worker) fail(ctx context.Context, lease analysis.Lease, err error) error {
	switch {
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case errors.Is(err, parquet.ErrStorageDeferred):
		return nil
	case errors.Is(err, parquet.ErrStorageDeferralRecord), errors.Is(err, ledger.ErrLeaseLost), errors.Is(err, ocsf.ErrSourceDenied):
		return err
	case errors.Is(err, syscall.ENOSPC):
		return w.finish(ctx, lease, "retry", "storage_pressure")
	case errors.Is(err, evidence.ErrIntegrity):
		return w.finish(ctx, lease, "failed", "source_unavailable")
	case errors.Is(err, evidence.ErrTooLarge), errors.Is(err, parquet.ErrSegmentLimit), errors.Is(err, ocsf.ErrSourceLimit):
		return w.finish(ctx, lease, "failed", "resource_limit")
	default:
		return w.finish(ctx, lease, "retry", "processing_failed")
	}
}

func (w *Worker) finish(ctx context.Context, lease analysis.Lease, state, reason string) error {
	return w.DB.FinishAnalysis(ctx, lease, analysis.Outcome{State: state, Reason: reason})
}

func (w *Worker) scan(ctx context.Context, lease analysis.Lease, source workSource) error {
	if source.Size <= 0 {
		return w.finish(ctx, lease, "failed", "unsupported")
	}
	format, _ := source.projection()
	if format == "" {
		format = "opaque"
	}
	ref := analysis.RawRef{CaseID: lease.CaseID, EvidenceID: lease.EvidenceID, SHA256: source.SHA256,
		Size: source.Size, Format: format, Locator: "offset:0"}
	var matches []analysis.FindingMatch
	collect := func(match analysis.FindingMatch) error {
		if len(matches) >= 128 {
			return analysis.ErrInvalidDetection
		}
		matches = append(matches, match)
		return nil
	}
	var yaraErr error
	if ref.Size <= yara.MaxInputBytes {
		if !hasSpace(w.ScratchPressure(ctx), ref.Size) {
			return w.finish(ctx, lease, "retry", "storage_pressure")
		}
		reader, err := w.reader(lease, source).open(ctx, ref)
		if err != nil {
			return w.fail(ctx, lease, err)
		}
		_, yaraErr = w.YARA.Scan(ctx, ref, io.LimitReader(reader, ref.Size+1), collect)
		_ = reader.Close()
	}
	var sigmaErr error
	needsSigma := w.Query != nil && slices.ContainsFunc(w.Sigma.Rules, func(rule analysis.RulePlan) bool {
		return rule.SourceFormat == format
	})
	if needsSigma && source.Generation != nil {
		gen := source.Generation
		snapshot := analysis.Snapshot{CaseID: lease.CaseID, ActorID: lease.Worker, ID: lease.JobID, ScopeRevision: lease.Revision,
			Segments: gen.Segments, Coverage: gen.Coverage, Incomplete: gen.Status != "complete",
			Generations: []analysis.QueryGeneration{{EvidenceID: lease.EvidenceID, ID: gen.ID, Status: gen.Status, Coverage: gen.Coverage}}}
		broker := &lakequery.Broker{Authority: scanAuthority{w, lease, gen.ID}, Root: w.Lake, Engine: w.Query, Limits: w.QueryLimits}
		scanner := lakesigma.Engine{Client: &lakequery.Client{Broker: broker}}
		_, sigmaErr = scanner.Evaluate(ctx, snapshot, w.Sigma, collect)
	}
	if err := w.DB.AddLakeMatches(ctx, lease, matches); err != nil {
		return err
	}
	if yaraErr != nil || sigmaErr != nil || needsSigma && source.NormalizationPending && source.Generation == nil {
		return w.finish(ctx, lease, "retry", "processing_failed")
	}
	if needsSigma && source.Generation == nil {
		return w.finish(ctx, lease, "failed", "source_unavailable")
	}
	if ref.Size > yara.MaxInputBytes {
		return w.finish(ctx, lease, "failed", "resource_limit")
	}
	return w.finish(ctx, lease, "covered", "")
}

type scanAuthority struct {
	worker     *Worker
	lease      analysis.Lease
	generation string
}

func (a scanAuthority) RecheckQuerySnapshot(ctx context.Context, snapshot analysis.Snapshot) error {
	source, err := a.worker.source(ctx, a.lease)
	if err != nil {
		return err
	}
	if source.Generation == nil || source.Generation.ID != a.generation || snapshot.ID != a.lease.JobID ||
		snapshot.CaseID != a.lease.CaseID || snapshot.ActorID != a.lease.Worker || snapshot.ScopeRevision != a.lease.Revision {
		return ledger.ErrLeaseLost
	}
	return nil
}

func (w *Worker) sweepOrphans(ctx context.Context, sweep *parquet.OrphanSweep, olderThan time.Time) *parquet.OrphanSweep {
	if sweep == nil {
		var err error
		sweep, err = parquet.OpenOrphanSweep(w.Lake)
		if err != nil {
			w.report("analysis_sweep_unavailable")
			return nil
		}
	}
	_, done, err := sweep.Sweep(ctx, 128, olderThan, func(ctx context.Context, key string, remove func() error) error {
		return pgx.BeginFunc(ctx, w.DB.Pool, func(tx pgx.Tx) error {
			var safe bool
			if err := tx.QueryRow(ctx, `SELECT analysis_orphan_guard($1)`, key).Scan(&safe); err != nil || !safe {
				return err
			}
			return remove()
		})
	})
	if err != nil {
		w.report("analysis_sweep_unavailable")
	}
	if done || err != nil {
		_ = sweep.Close()
		return nil
	}
	return sweep
}
