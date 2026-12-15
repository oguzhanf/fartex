package ledger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/evidence"
)

// CustodyScope names an explicit provisional grant, separate from read access.
// The caller is responsible for verifying the signed policy before requesting it.
type CustodyScope struct {
	Deployment, CaseID, OperatorID, PolicyDigest string
}

type CustodyOriginal struct {
	ID, SHA256, CustodyHash string
	SourceDigest, Version   string
	SizeBytes               int64
}

type CustodyBrief struct {
	ID, BindingDigest, ByteDigest string
	Version                       int64
}

type CustodySnapshot struct {
	CustodyScope
	Checkpoint             string
	Watermark              int64
	GraphRevision          int64
	SchemaVersion          int
	Cutoff                 time.Time
	Holds, PendingRecovery bool
	Gaps                   []string
	Originals              []CustodyOriginal
	Segments               []analysis.Segment
	Briefs                 []CustodyBrief
}

// CustodyCheckpoint is a trusted fixture adapter. Take M3's reservation
// lock before the M2 case lock, as analysis_policy_set does. This drains
// earlier admissions, serializes enrollment and custody, and prevents a
// stale publisher from passing analysis_live while the cutoff is taken.
// Admission resumes at commit. Nothing here grants deletion authority.
func (db *DB) CustodyCheckpoint(ctx context.Context, scope CustodyScope) (CustodySnapshot, error) {
	s := CustodySnapshot{CustodyScope: scope}
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var expires time.Time
		if err := tx.QueryRow(ctx, `SELECT holds,pending_recovery,expires_at FROM custody_grants
			WHERE deployment=$1 AND case_id=$2 AND operator_id=$3 AND policy_digest=$4
			AND expires_at>clock_timestamp() FOR SHARE`, scope.Deployment, scope.CaseID, scope.OperatorID,
			scope.PolicyDigest).Scan(&s.Holds, &s.PendingRecovery, &expires); err != nil {
			return ErrNotFound
		}
		var locked bool
		if err := tx.QueryRow(ctx, "SELECT singleton FROM analysis_queue_limits FOR UPDATE").Scan(&locked); err != nil {
			return err
		}
		if err := lockCase(ctx, tx, scope.CaseID); err != nil {
			return err
		}
		// Recheck after lock waits and require other collectors to drain first.
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp() FROM operators o
			WHERE o.id=$2 AND o.investigator AND o.disabled_at IS NULL
			AND (NOT EXISTS (SELECT FROM reach_cases WHERE case_id=$1)
				OR EXISTS (SELECT FROM reach_read_memberships($1,$2)))
			AND NOT EXISTS (SELECT FROM collections WHERE case_id=$1 AND status IN ('queued','waiting_endpoint','running','transferring'))
			AND NOT EXISTS (SELECT FROM jobs WHERE case_id=$1 AND status='running' AND kind NOT LIKE 'analysis.%')
			FOR SHARE OF o`, scope.CaseID, scope.OperatorID).Scan(&s.Cutoff); err != nil || !s.Cutoff.Before(expires) {
			return ErrNotFound
		}
		s.Cutoff = s.Cutoff.UTC()
		// Keep unfinished work queued for a fresh attempt. Never mark a
		// partially published generation covered or lose its reservation.
		if _, err := tx.Exec(ctx, `UPDATE jobs SET analysis_generation=analysis_generation+1,
			status='queued',locked_by=NULL,locked_at=NULL,analysis_expires_at=NULL
			WHERE case_id=$1 AND status='running' AND kind IN ('analysis.normalize','analysis.scan')`, scope.CaseID); err != nil {
			return err
		}
		if err := s.readCustody(ctx, tx); err != nil {
			return err
		}
		sum := sha256.Sum256(mustJSON(s))
		s.Checkpoint = hex.EncodeToString(sum[:])
		return writeAudit(ctx, tx, s.Cutoff, scope.OperatorID, "custody.checkpoint", "case", scope.CaseID,
			map[string]any{"checkpoint": s.Checkpoint, "policy_digest": scope.PolicyDigest, "watermark": s.Watermark})
	})
	if err != nil {
		return CustodySnapshot{}, err
	}
	return s, nil
}

// One READ COMMITTED statement after the lock waits sees the whole last
// batch. Cross-check against the underlying records: failed joins (missing
// provenance, malformed release bindings) cannot shrink the inventory.
func (s *CustodySnapshot) readCustody(ctx context.Context, tx pgx.Tx) error {
	var originalCount, briefCount int
	err := tx.QueryRow(ctx, `
		WITH protected AS (
			SELECT sha256 FROM brokered_artifacts WHERE case_id=$1 AND restricted
		), eligible AS (
			SELECT id,sha256,size_bytes,manifest_sha256,brokered FROM analysis_originals e WHERE e.case_id=$1
		)
		SELECT coalesce((SELECT max(id) FROM case_events WHERE case_id=$1),0),
			coalesce((SELECT max(revision) FROM graph_revisions WHERE case_id=$1),0),
			(SELECT max(version) FROM schema_migrations),
			(SELECT count(*) FROM analysis_custody a
			 LEFT JOIN evidence e ON e.id=a.ordinary_id AND e.case_id=a.case_id
			 LEFT JOIN brokered_objects o ON o.id=a.object_id
			 LEFT JOIN brokered_artifacts b ON b.id=o.artifact_id AND b.case_id=a.case_id
			 WHERE a.case_id=$1 AND NOT EXISTS (SELECT FROM protected p WHERE p.sha256=coalesce(e.sha256,b.sha256))),
			(SELECT jsonb_agg(jsonb_build_object('ID',e.id,'SHA256',e.sha256,'SizeBytes',e.size_bytes,
				'SourceDigest',e.manifest_sha256,'Version',coalesce(b.object_version,e.sha256),
				'CustodyHash',CASE WHEN e.brokered THEN e.manifest_sha256 ELSE tail.entry_hash END) ORDER BY e.id)
			 FROM eligible e LEFT JOIN brokered_objects b ON b.id=e.id AND e.brokered
			 LEFT JOIN LATERAL (SELECT entry_hash FROM custody_events WHERE evidence_id=e.id ORDER BY id DESC LIMIT 1) tail ON true),
			(SELECT jsonb_agg(l.segment ORDER BY l.id) FROM lake_segments l JOIN lake_generations g
			 ON (g.case_id,g.evidence_id,g.id)=(l.case_id,l.evidence_id,l.generation_id)
			 JOIN eligible e ON e.id=g.evidence_id WHERE g.case_id=$1 AND g.active AND g.retired_at IS NULL),
			(SELECT count(*) FROM brief_releases WHERE case_id=$1),
			(SELECT jsonb_agg(jsonb_build_object('ID',r.id,'Version',r.version,'BindingDigest',r.issued->>'binding_digest',
				'ByteDigest',r.issued#>>'{artifacts,0,byte_digest}') ORDER BY r.id)
			 FROM brief_releases r JOIN brief_previews p ON p.id=r.preview_id AND p.case_id=r.case_id AND p.audience=r.audience
			 WHERE r.case_id=$1 AND r.issued->>'id'=r.id::text AND r.issued->>'version'=r.version::text
			 AND r.issued#>>'{view,record,case_id}'=r.case_id::text AND r.issued#>>'{view,audience,id}'=r.audience
			 AND r.issued->'view'=p.preview->'view' AND r.issued->'artifacts'=p.preview->'artifacts'
			 AND jsonb_array_length(r.issued->'artifacts')=1 AND r.issued->>'binding_digest'=p.preview->>'binding_digest'),
			ARRAY(SELECT 'analysis-'||i.id FROM analysis_intents i JOIN eligible e ON e.id=i.evidence_id LEFT JOIN jobs j ON j.id=i.job_id
			 WHERE i.case_id=$1 AND (i.finished_at IS NULL OR j.status='failed')
			 UNION ALL SELECT 'partial-'||g.evidence_id FROM lake_generations g JOIN eligible e ON e.id=g.evidence_id
			 WHERE g.case_id=$1 AND g.active AND g.status='partial'
			 UNION ALL SELECT 'collection-incomplete' WHERE EXISTS (SELECT FROM collections WHERE case_id=$1 AND status<>'done')
			 UNION ALL SELECT 'restricted-excluded' WHERE EXISTS (SELECT FROM protected) ORDER BY 1)
	`, s.CaseID).Scan(&s.Watermark, &s.GraphRevision, &s.SchemaVersion, &originalCount, &s.Originals,
		&s.Segments, &briefCount, &s.Briefs, &s.Gaps)
	if err != nil {
		return err
	}
	incomplete := errors.New("incomplete custody checkpoint")
	if originalCount != len(s.Originals) || briefCount != len(s.Briefs) {
		return incomplete
	}
	byID := make(map[string]CustodyOriginal, originalCount)
	for _, o := range s.Originals {
		if !evidence.ValidHash(o.SHA256) || !evidence.ValidHash(o.CustodyHash) ||
			!evidence.ValidHash(o.SourceDigest) || o.SizeBytes < 0 || o.Version == "" {
			return incomplete
		}
		byID[o.ID] = o
	}
	for _, seg := range s.Segments {
		o, ok := byID[seg.EvidenceID]
		if !ok || seg.CaseID != s.CaseID || seg.SourceSHA256 != o.SHA256 || seg.SourceSize != o.SizeBytes || seg.Validate() != nil {
			return incomplete
		}
	}
	for _, b := range s.Briefs {
		if !evidence.ValidHash(b.BindingDigest) || !evidence.ValidHash(b.ByteDigest) {
			return incomplete
		}
	}
	return nil
}
