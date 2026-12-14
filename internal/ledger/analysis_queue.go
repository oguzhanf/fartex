package ledger

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oguzhanf/fartex/internal/analysis"
)

var ErrAnalysisQueueRequired = errors.New("analysis jobs require the fenced queue")

// CheckAnalysisIntake rejects originals before the caller acknowledges an
// upload. Admission rechecks original quotas under its reservation lock.
func (db *DB) CheckAnalysisIntake(ctx context.Context, caseID string, originalBytes int64, pressure analysis.Pressure) (analysis.Admission, error) {
	var admission analysis.Admission
	err := db.QueryRow(ctx, `SELECT analysis_check_intake($1,$2,$3,$4,$5)`, caseID, originalBytes,
		pressure.FreeBytes, pressure.ReservedBytes, pressure.Healthy).Scan(&admission)
	admission.RetryAt = analysisUTC(admission.RetryAt)
	return admission, err
}

func (db *DB) AdmitAnalysis(ctx context.Context, spec analysis.WorkSpec) (analysis.Admission, error) {
	var admission analysis.Admission
	err := db.QueryRow(ctx, `SELECT analysis_admit($1,$2,$3,$4,$5)`, spec.CaseID, spec.EvidenceID,
		spec.Kind, spec.Revision, spec.EstimatedBytes).Scan(&admission)
	admission.RetryAt = analysisUTC(admission.RetryAt)
	return admission, err
}

func (db *DB) ClaimAnalysis(ctx context.Context, kind, worker string, limits analysis.Pressure) (*analysis.Lease, error) {
	var lease *analysis.Lease
	err := db.QueryRow(ctx, `SELECT analysis_claim($1,$2,$3,$4,$5)`,
		kind, worker, limits.FreeBytes, limits.ReservedBytes, limits.Healthy).Scan(&lease)
	if lease != nil {
		lease.ExpiresAt = lease.ExpiresAt.UTC()
	}
	return lease, err
}

func (db *DB) RenewAnalysis(ctx context.Context, lease analysis.Lease) (analysis.Lease, error) {
	var expires *time.Time
	err := db.QueryRow(ctx, `SELECT analysis_renew($1,$2,$3,$4,$5,$6,$7)`,
		lease.JobID, lease.CaseID, lease.EvidenceID, lease.Kind, lease.Worker, lease.Revision, lease.Generation).Scan(&expires)
	if err != nil {
		return analysis.Lease{}, err
	}
	if expires == nil {
		return analysis.Lease{}, ErrLeaseLost
	}
	lease.ExpiresAt = expires.UTC()
	return lease, nil
}

func (db *DB) FinishAnalysis(ctx context.Context, lease analysis.Lease, result analysis.Outcome) error {
	var committed bool
	err := db.QueryRow(ctx, `SELECT analysis_finish($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		lease.JobID, lease.CaseID, lease.EvidenceID, lease.Kind, lease.Worker, lease.Revision, lease.Generation,
		result.State, result.Reason, result.RetryAt).Scan(&committed)
	if err != nil {
		return err
	}
	if !committed {
		return ErrLeaseLost
	}
	return nil
}

func (db *DB) AnalysisProgress(ctx context.Context, caseID, actorID string) (analysis.Progress, error) {
	if !ValidID(caseID) || !ValidID(actorID) {
		return analysis.Progress{}, ErrNotFound
	}
	var progress *analysis.Progress
	if err := db.QueryRow(ctx, `SELECT analysis_progress($1,$2)`, caseID, actorID).Scan(&progress); err != nil {
		var denied *pgconn.PgError
		if errors.As(err, &denied) && denied.Code == "42501" {
			return analysis.Progress{}, err
		}
		return analysis.Progress{Stale: true}, err
	}
	if progress == nil {
		return analysis.Progress{}, ErrNotFound
	}
	progress.OldestPendingAt = analysisUTC(progress.OldestPendingAt)
	progress.LastCoveredAt = analysisUTC(progress.LastCoveredAt)
	progress.InvalidatedAt = analysisUTC(progress.InvalidatedAt)
	return *progress, nil
}

func analysisUTC(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	utc := at.UTC()
	return &utc
}
