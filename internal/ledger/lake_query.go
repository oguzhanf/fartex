package ledger

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/oguzhanf/fartex/internal/analysis"
)

// A snapshot is local to the issuing API process. The seal authenticates
// the complete view, including its manifest membership and coverage.
var querySnapshotKey = func() [32]byte {
	var key [32]byte
	rand.Read(key[:])
	return key
}()

func snapshotSeal(snap analysis.Snapshot) string {
	snap.ID = ""
	body, err := json.Marshal(snap)
	if err != nil {
		return ""
	}
	mac := hmac.New(sha256.New, querySnapshotKey[:])
	mac.Write([]byte("fartex/lake-snapshot/v1\x00"))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// QuerySnapshot captures active generations and their coverage in one read
// transaction. The filter selects rows within the captured view.
func (db *DB) QuerySnapshot(ctx context.Context, caseID, actorID string, q analysis.Query) (analysis.Snapshot, error) {
	if !ValidID(caseID) || !ValidID(actorID) {
		return analysis.Snapshot{}, ErrNotFound
	}
	snap := analysis.Snapshot{CaseID: caseID, ActorID: actorID}
	err := db.lakeQueryTx(ctx, pgx.ReadOnly, func(ctx context.Context, tx pgx.Tx) error {
		progress, err := lakeQueryScope(ctx, tx, caseID, actorID)
		if err != nil {
			return err
		}
		if err := q.Validate(); err != nil {
			return err
		}
		snap.ScopeRevision = progress.ScopeToken
		snap.Incomplete = progress.Pending > 0 || progress.Active > 0 || progress.Deferred > 0 || progress.Failed > 0
		// Apply the result limit after the existing function checks the case
		// membership and live processing grant for each possible generation.
		rows, err := tx.Query(ctx, `
			SELECT e.id::text, CASE WHEN jsonb_array_length(g.value->'Segments') <= $3 THEN g.value END
			FROM analysis_visible_sources($1,$2) e
			CROSS JOIN LATERAL (SELECT lake_read_generation(e.case_id,e.id,$2,'') AS value OFFSET 0) g
			WHERE e.case_id=$1 AND g.value IS NOT NULL
			ORDER BY e.id LIMIT $4`, caseID, actorID, analysis.MaxQuerySegments, analysis.MaxQuerySegments+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var source string
			var gen *LakeGeneration
			if err := rows.Scan(&source, &gen); err != nil {
				return err
			}
			if err := addQueryGeneration(&snap, source, gen); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		return analysis.Snapshot{}, err
	}
	snap.Incomplete = snap.Incomplete || len(snap.Generations) == 0
	snap.Coverage.Unknown = snap.Coverage.Unknown || snap.Incomplete
	snap.ID = snapshotSeal(snap)
	if snap.ID == "" {
		return analysis.Snapshot{}, ErrNotFound
	}
	return snap, nil
}

func (db *DB) lakeQueryTx(ctx context.Context, mode pgx.TxAccessMode, fn func(context.Context, pgx.Tx) error) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := pgx.BeginTxFunc(ctx, db.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: mode}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '1500ms'"); err != nil {
			return err
		}
		return fn(ctx, tx)
	})
	for _, code := range []error{ErrNotFound, analysis.ErrInvalidQuery, analysis.ErrQueryLimit} {
		if errors.Is(err, code) {
			return code
		}
	}
	if err != nil {
		return analysis.ErrQueryUnavailable
	}
	return nil
}

func lakeQueryScope(ctx context.Context, tx pgx.Tx, caseID, actorID string) (*analysis.Progress, error) {
	var progress *analysis.Progress
	if err := tx.QueryRow(ctx, "SELECT analysis_progress($1,$2)", caseID, actorID).Scan(&progress); err != nil {
		return nil, err
	}
	if progress == nil || progress.ScopeToken == "" {
		return nil, ErrNotFound
	}
	return progress, nil
}

func addQueryGeneration(snap *analysis.Snapshot, evidenceID string, gen *LakeGeneration) error {
	if gen == nil || len(snap.Generations) >= analysis.MaxQuerySegments || len(gen.Segments) > analysis.MaxQuerySegments-len(snap.Segments) {
		return analysis.ErrQueryLimit
	}
	if !ValidID(evidenceID) || gen.ID == "" || (gen.Status != "complete" && gen.Status != "partial") {
		return ErrNotFound
	}
	var rowCount uint64
	for i, segment := range gen.Segments {
		if segment.Validate() != nil || segment.CaseID != snap.CaseID || segment.EvidenceID != evidenceID ||
			segment.GenerationID != gen.ID || segment.Ordinal != int64(i) || uint64(segment.Rows) > math.MaxInt64-rowCount {
			return ErrNotFound
		}
		rowCount += uint64(segment.Rows)
	}
	c := gen.Coverage
	if c.Parsed > rowCount || c.Fallback != rowCount-c.Parsed {
		return ErrNotFound
	}
	if err := mergeQueryCoverage(&snap.Coverage, c); err != nil {
		return err
	}
	snap.Generations = append(snap.Generations, analysis.QueryGeneration{
		EvidenceID: evidenceID, ID: gen.ID, Status: gen.Status, Coverage: c,
	})
	snap.Segments = append(snap.Segments, gen.Segments...)
	return nil
}

func validQuerySnapshotSeal(snap analysis.Snapshot) bool {
	if len(snap.ID) != 64 || len(snap.ScopeRevision) != 64 || !ValidID(snap.ActorID) || !ValidID(snap.CaseID) ||
		len(snap.Generations) > analysis.MaxQuerySegments || len(snap.Segments) > analysis.MaxQuerySegments ||
		len(snap.Coverage.ReasonCodes) > 32 || len(snap.Coverage.VerifiedRanges) > 1024 {
		return false
	}
	var ranges int
	for _, ref := range snap.Generations {
		if !ValidID(ref.EvidenceID) || len(ref.ID) == 0 || len(ref.ID) > 64 ||
			(ref.Status != "complete" && ref.Status != "partial") ||
			len(ref.Coverage.ReasonCodes) > 32 || len(ref.Coverage.VerifiedRanges) > 1024-ranges {
			return false
		}
		ranges += len(ref.Coverage.VerifiedRanges)
		for _, reason := range ref.Coverage.ReasonCodes {
			if !lakeReason.MatchString(string(reason)) {
				return false
			}
		}
	}
	for _, seg := range snap.Segments {
		if seg.Validate() != nil {
			return false
		}
	}
	for _, reason := range snap.Coverage.ReasonCodes {
		if !lakeReason.MatchString(string(reason)) {
			return false
		}
	}
	return hmac.Equal([]byte(snap.ID), []byte(snapshotSeal(snap)))
}

// RecheckQuerySnapshot allows an append to an already admitted source while
// requiring every pinned generation, descriptor and coverage value to agree.
func (db *DB) RecheckQuerySnapshot(ctx context.Context, snap analysis.Snapshot) error {
	if !validQuerySnapshotSeal(snap) {
		return ErrNotFound
	}
	return db.lakeQueryTx(ctx, pgx.ReadOnly, func(ctx context.Context, tx pgx.Tx) error {
		return recheckQuerySnapshot(ctx, tx, snap)
	})
}

func recheckQuerySnapshot(ctx context.Context, tx pgx.Tx, snap analysis.Snapshot) error {
	progress, err := lakeQueryScope(ctx, tx, snap.CaseID, snap.ActorID)
	if err != nil {
		return err
	}
	if progress.ScopeToken != snap.ScopeRevision {
		return ErrNotFound
	}
	active := analysis.Snapshot{ActorID: snap.ActorID, CaseID: snap.CaseID, ScopeRevision: progress.ScopeToken, Incomplete: snap.Incomplete}
	sources := make([]string, 0, len(snap.Generations))
	for _, ref := range snap.Generations {
		sources = append(sources, ref.EvidenceID)
	}
	if len(sources) != 0 {
		rows, err := tx.Query(ctx, `
			SELECT CASE WHEN jsonb_array_length(g.value->'Segments') <= $4 THEN g.value END
			FROM unnest($3::text[]) WITH ORDINALITY AS s(id,ord)
			CROSS JOIN LATERAL (SELECT lake_read_generation($1,s.id::uuid,$2,'') AS value OFFSET 0) g
			ORDER BY s.ord`, snap.CaseID, snap.ActorID, sources, analysis.MaxQuerySegments)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var gen *LakeGeneration
			if err := rows.Scan(&gen); err != nil {
				return err
			}
			ref := snap.Generations[len(active.Generations)]
			if gen == nil || gen.ID != ref.ID || addQueryGeneration(&active, ref.EvidenceID, gen) != nil {
				return ErrNotFound
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	active.Coverage.Unknown = active.Coverage.Unknown || active.Incomplete
	if !hmac.Equal([]byte(snapshotSeal(active)), []byte(snap.ID)) {
		return ErrNotFound
	}
	return nil
}

// RecordQueryRefusal derives the audit object from the sealed snapshot.
// Capacity refusals have no segment and disclose no queue or cursor state.
func (db *DB) RecordQueryRefusal(ctx context.Context, snap analysis.Snapshot, segmentID string, reason analysis.CoverageReason) error {
	if !validQuerySnapshotSeal(snap) {
		return ErrNotFound
	}
	var objectType, objectID string
	switch {
	case reason == analysis.CoverageQueryCapacity && segmentID == "":
		objectType, objectID = "case", snap.CaseID
	case reason == analysis.CoverageSegmentRefused && slices.ContainsFunc(snap.Segments, func(s analysis.Segment) bool { return s.ID == segmentID }):
		objectType, objectID = "lake_segment", segmentID
	default:
		return ErrNotFound
	}
	return db.lakeQueryTx(ctx, pgx.ReadWrite, func(ctx context.Context, tx pgx.Tx) error {
		if err := recheckQuerySnapshot(ctx, tx, snap); err != nil {
			return err
		}
		return writeAudit(ctx, tx, now(), snap.ActorID, "lake.query_refused", objectType, objectID,
			map[string]analysis.CoverageReason{"reason": reason})
	})
}

func mergeQueryCoverage(total *analysis.Coverage, c analysis.Coverage) error {
	if c.Parsed > math.MaxInt64-total.Parsed || c.Fallback > math.MaxInt64-total.Fallback ||
		c.Skipped > math.MaxInt64-total.Skipped || len(c.VerifiedRanges) > 1024-len(total.VerifiedRanges) {
		return analysis.ErrQueryLimit
	}
	total.Parsed += c.Parsed
	total.Fallback += c.Fallback
	total.Skipped += c.Skipped
	total.Unknown = total.Unknown || c.Unknown
	total.ReasonCodes = append(total.ReasonCodes, c.ReasonCodes...)
	slices.Sort(total.ReasonCodes)
	total.ReasonCodes = slices.Compact(total.ReasonCodes)
	total.VerifiedRanges = append(total.VerifiedRanges, c.VerifiedRanges...)
	if _, err := marshalLakeCoverage(*total); err != nil {
		return analysis.ErrQueryLimit
	}
	return nil
}
