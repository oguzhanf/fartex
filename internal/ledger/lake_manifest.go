package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/analysis/parquet"
)

var (
	ErrLakeRootRequired = errors.New("a derived lake storage root is required")
	errLakeCoverage     = errors.New("invalid lake coverage")
	lakeReason          = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

func marshalLakeCoverage(coverage analysis.Coverage) (string, error) {
	if coverage.Parsed > math.MaxInt64 || coverage.Fallback > math.MaxInt64-coverage.Parsed ||
		coverage.Skipped > math.MaxInt64-coverage.Parsed-coverage.Fallback ||
		len(coverage.VerifiedRanges) > 1024 || len(coverage.ReasonCodes) > 32 ||
		coverage.Skipped > 0 && len(coverage.ReasonCodes) == 0 {
		return "", errLakeCoverage
	}
	coverage.VerifiedRanges = append([]analysis.CoverageRange(nil), coverage.VerifiedRanges...)
	for i, interval := range coverage.VerifiedRanges {
		from, to := interval.FromUTC.UTC(), interval.ToUTC.UTC()
		if from.Year() < 1 || to.Year() > 9999 || to.Before(from) {
			return "", errLakeCoverage
		}
		coverage.VerifiedRanges[i] = analysis.CoverageRange{FromUTC: from, ToUTC: to}
	}
	slices.SortFunc(coverage.VerifiedRanges, func(a, b analysis.CoverageRange) int {
		if order := a.FromUTC.Compare(b.FromUTC); order != 0 {
			return order
		}
		return a.ToUTC.Compare(b.ToUTC)
	})
	coverage.ReasonCodes = append([]analysis.CoverageReason(nil), coverage.ReasonCodes...)
	for _, reason := range coverage.ReasonCodes {
		if !lakeReason.MatchString(string(reason)) {
			return "", errLakeCoverage
		}
	}
	slices.Sort(coverage.ReasonCodes)
	coverage.ReasonCodes = slices.Compact(coverage.ReasonCodes)
	data, err := json.Marshal(coverage)
	return string(data), err
}

type lakeRootKey struct{}

// WithLakeRoot binds the worker's opened derived storage to its publication
// calls. The root remains owned by the worker.
func WithLakeRoot(ctx context.Context, root *os.Root) context.Context {
	return context.WithValue(ctx, lakeRootKey{}, root)
}

// DeferLakeStorage records a retry under the same normalizer fence as a
// successful publication. It is used as the Parquet writer's deferral callback.
func (db *DB) DeferLakeStorage(ctx context.Context, lease analysis.Lease) error {
	if lease.Kind != analysis.KindNormalize {
		return ErrLeaseLost
	}
	return db.FinishAnalysis(ctx, lease, analysis.Outcome{State: "retry", Reason: "storage_pressure"})
}

// PublishSegment records a verified immutable file. Only activation exposes it
// to a reader. Repeating an identical publication is safe under a live lease.
func (db *DB) PublishSegment(ctx context.Context, lease analysis.Lease, segment analysis.Segment, coverage analysis.Coverage) error {
	if lease.Kind != analysis.KindNormalize || segment.CaseID != lease.CaseID ||
		segment.EvidenceID != lease.EvidenceID || segment.ScopeRevision != lease.Revision {
		return ErrLeaseLost
	}
	coverageJSON, err := marshalLakeCoverage(coverage)
	if err != nil {
		return err
	}
	if segment.Rows <= 0 || uint64(segment.Rows) != coverage.Parsed+coverage.Fallback {
		return errLakeCoverage
	}
	if err := segment.Validate(); err != nil {
		return err
	}
	manifest, err := json.Marshal(segment)
	if err != nil {
		return err
	}
	root, _ := ctx.Value(lakeRootKey{}).(*os.Root)
	if root == nil {
		return ErrLakeRootRequired
	}
	return db.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockLakeObject(ctx, tx, segment.StorageKey); err != nil {
			return err
		}
		if err := parquet.VerifySegment(ctx, root, segment); err != nil {
			return err
		}
		var ok bool
		err := tx.QueryRow(ctx, "SELECT lake_publish_segment($1,$2,$3,$4,$5,$6,$7,$8,$9)",
			lease.JobID, lease.CaseID, lease.EvidenceID, lease.Kind, lease.Worker, lease.Revision, lease.Generation,
			string(manifest), coverageJSON).Scan(&ok)
		if err == nil && !ok {
			return ErrLeaseLost
		}
		return err
	})
}

func lockLakeObject(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('fartex/lake-object/v1/'||$1,0))", key)
	return err
}

// GuardLakeOrphan is the migration owner's synchronous orphan-sweep adapter.
// It protects every manifested path through the same lock as publication.
// unprotected must check the caller's active staging, reader and hold policy.
func (db *DB) GuardLakeOrphan(ctx context.Context, key string,
	unprotected func(context.Context, string) (bool, error), remove func() error,
) error {
	if !parquet.IsGeneratedObjectKey(key) || unprotected == nil || remove == nil {
		return errors.New("invalid lake orphan guard")
	}
	return db.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockLakeObject(ctx, tx, key); err != nil {
			return err
		}
		id, _, _ := strings.Cut(key, "-")
		var referenced bool
		err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM lake_segments WHERE id=$1 AND segment->>'StorageKey'=$2)",
			id, key).Scan(&referenced)
		if err != nil || referenced {
			return err
		}
		allowed, err := unprotected(ctx, key)
		if err != nil || !allowed {
			return err
		}
		return remove()
	})
}

type lakePending struct {
	Committed   bool
	Fingerprint string
	Segments    []analysis.Segment
}

func (db *DB) pendingLakeGeneration(ctx context.Context, lease analysis.Lease, id string, coverage string) (*lakePending, error) {
	var pending *lakePending
	err := db.QueryRow(ctx, "SELECT lake_pending_generation($1,$2,$3,$4,$5,$6,$7,$8,$9)",
		lease.JobID, lease.CaseID, lease.EvidenceID, lease.Kind, lease.Worker, lease.Revision, lease.Generation,
		id, coverage).Scan(&pending)
	return pending, err
}

// ActivateLakeGeneration verifies the current ordered files before requesting
// a single atomic activation. The server rechecks the manifest fingerprint
// and lease after verification.
func (db *DB) ActivateLakeGeneration(ctx context.Context, lease analysis.Lease, generationID string, coverage analysis.Coverage) error {
	if lease.Kind != analysis.KindNormalize {
		return ErrLeaseLost
	}
	coverageJSON, err := marshalLakeCoverage(coverage)
	if err != nil {
		return err
	}
	pending, err := db.pendingLakeGeneration(ctx, lease, generationID, coverageJSON)
	if err != nil {
		return err
	}
	if pending == nil {
		return ErrLeaseLost
	}
	if pending.Committed {
		return nil
	}
	root, _ := ctx.Value(lakeRootKey{}).(*os.Root)
	if len(pending.Segments) != 0 && root == nil {
		return ErrLakeRootRequired
	}
	err = db.inTx(ctx, func(tx pgx.Tx) error {
		keys := make([]string, 0, len(pending.Segments))
		for _, segment := range pending.Segments {
			if err := segment.Validate(); err != nil {
				return err
			}
			keys = append(keys, segment.StorageKey)
		}
		slices.Sort(keys)
		for _, key := range keys {
			if err := lockLakeObject(ctx, tx, key); err != nil {
				return err
			}
		}
		for _, segment := range pending.Segments {
			if err := parquet.VerifySegment(ctx, root, segment); err != nil {
				return err
			}
		}
		var ok bool
		err := tx.QueryRow(ctx, "SELECT lake_activate_generation($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)",
			lease.JobID, lease.CaseID, lease.EvidenceID, lease.Kind, lease.Worker, lease.Revision, lease.Generation,
			generationID, coverageJSON, pending.Fingerprint).Scan(&ok)
		if err == nil && !ok {
			return ErrLeaseLost
		}
		return err
	})
	if err == nil {
		return nil
	}

	// A lost reply can leave a committed transaction. The receipt is scoped to
	// the exact job, attempt, worker, coverage and generation.
	verifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if receipt, verifyErr := db.pendingLakeGeneration(verifyCtx, lease, generationID, coverageJSON); verifyErr == nil &&
		receipt != nil && receipt.Committed {
		return nil
	}
	return err
}

// LakeGeneration identifies the ordered, retained manifests visible to a
// caller explicitly authorized for this original.
type LakeGeneration struct {
	ID, Status string
	Coverage   analysis.Coverage
	Segments   []analysis.Segment
}

// ReadLakeGeneration resolves an authorized retained generation. An empty ID
// resolves the source's current generation.
func (db *DB) ReadLakeGeneration(ctx context.Context, caseID, evidenceID, actorID, generationID string) (LakeGeneration, error) {
	if !ValidID(caseID) || !ValidID(evidenceID) || !ValidID(actorID) {
		return LakeGeneration{}, ErrNotFound
	}
	var result *LakeGeneration
	err := db.QueryRow(ctx, "SELECT lake_read_generation($1,$2,$3,$4)", caseID, evidenceID, actorID, generationID).Scan(&result)
	if err != nil {
		return LakeGeneration{}, err
	}
	if result == nil {
		return LakeGeneration{}, ErrNotFound
	}
	return *result, nil
}
