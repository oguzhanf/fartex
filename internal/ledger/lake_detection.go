package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/oguzhanf/fartex/internal/analysis"
)

const maxLakeMatches = 128
const maxLakeDiscoveryPage = 200

// LakeOccurrenceLink points to one occurrence and its existing finding. It
// carries no source text or custody locator.
type LakeOccurrenceLink struct {
	OccurrenceID int64
	FindingID    string
}

type CaseLakeOccurrence struct {
	LakeOccurrenceLink
	EvidenceID string
}

// FindCaseLakeOccurrences merges authorized per-source keysets. File detections
// need no active Parquet generation, so a query snapshot cannot enumerate them.
// Cap contributing sources before expanding their bounded discovery pages.
func (db *DB) FindCaseLakeOccurrences(ctx context.Context, caseID, actorID string, after int64, limit int) ([]CaseLakeOccurrence, int64, error) {
	if !ValidID(caseID) || !ValidID(actorID) {
		return nil, 0, ErrNotFound
	}
	if after < 0 || limit < 1 || limit > maxLakeDiscoveryPage {
		return nil, 0, errors.New("invalid lake occurrence page")
	}
	var payload []byte
	err := db.QueryRow(ctx, `
		WITH sources AS MATERIALIZED (
			SELECT e.id, scoped.links
			FROM analysis_visible_sources($1,$2) e
			CROSS JOIN LATERAL (SELECT lake_find_occurrences(e.case_id,e.id,$2,$3,$4) AS links OFFSET 0) scoped
			WHERE e.case_id=$1 AND jsonb_array_length(scoped.links)>0
			LIMIT $5
		), page AS (
			SELECT s.id, link, (link->>'OccurrenceID')::bigint AS occurrence
			FROM sources s CROSS JOIN LATERAL jsonb_array_elements(s.links) AS link
			ORDER BY occurrence LIMIT $6
		)
		SELECT CASE WHEN (SELECT count(*) FROM sources)<$5 THEN
			COALESCE(jsonb_agg(link || jsonb_build_object('EvidenceID',id) ORDER BY occurrence),'[]'::jsonb)
		END FROM page`, caseID, actorID, after, limit, analysis.MaxQuerySegments+1, limit+1).Scan(&payload)
	if err != nil {
		return nil, 0, err
	}
	if len(payload) == 0 {
		return nil, 0, analysis.ErrQueryLimit
	}
	var links []CaseLakeOccurrence
	if err := json.Unmarshal(payload, &links); err != nil {
		return nil, 0, err
	}
	if len(links) > limit {
		return links[:limit], links[limit-1].OccurrenceID, nil
	}
	return links, 0, nil
}

// LakeMatchReceipt records one engine's observation of an exact custody location.
// A shared occurrence means reviewed equivalence. It does not count as independent corroboration.
type LakeMatchReceipt struct {
	analysis.FindingMatch
	OccurrenceID    int64
	JobID, RunID    string
	LeaseGeneration int64
}

// AddLakeMatches atomically publishes a bounded batch from a live scan lease.
// PostgreSQL owns the evidence, rule registry, generation and expiry checks.
func (db *DB) AddLakeMatches(ctx context.Context, lease analysis.Lease, matches []analysis.FindingMatch) error {
	if lease.Kind != analysis.KindScan || !ValidID(lease.JobID) || !ValidID(lease.CaseID) || !ValidID(lease.EvidenceID) {
		return ErrLeaseLost
	}
	if len(matches) > maxLakeMatches {
		return errors.New("lake detection batch exceeds its limit")
	}
	if matches == nil {
		matches = []analysis.FindingMatch{}
	}
	for _, match := range matches {
		if match.Ref.CaseID != lease.CaseID || match.Ref.EvidenceID != lease.EvidenceID || match.EventID != analysis.EventID(match.Ref) {
			return errors.New("lake detection match is outside the lease or has an invalid identity")
		}
		if err := match.Validate(); err != nil {
			return fmt.Errorf("invalid lake detection match: %w", err)
		}
	}
	payload, err := json.Marshal(matches)
	if err != nil {
		return err
	}
	var accepted bool
	if err := db.QueryRow(ctx, `SELECT lake_add_matches($1,$2,$3,$4,$5,$6,$7,$8)`, lease.JobID, lease.CaseID,
		lease.EvidenceID, lease.Kind, lease.Worker, lease.Revision, lease.Generation, string(payload)).Scan(&accepted); err != nil {
		return err
	}
	if !accepted {
		return ErrLeaseLost
	}
	return nil
}

// ReadLakeMatchReceipts rechecks the caller's case membership and source read
// grant. A denied or unknown occurrence returns ErrNotFound.
func (db *DB) ReadLakeMatchReceipts(ctx context.Context, caseID, evidenceID, actorID string, occurrenceID int64) ([]LakeMatchReceipt, error) {
	if !ValidID(caseID) || !ValidID(evidenceID) || !ValidID(actorID) || occurrenceID <= 0 {
		return nil, ErrNotFound
	}
	var payload []byte
	if err := db.QueryRow(ctx, `SELECT lake_read_match_receipts($1,$2,$3,$4)`, caseID, evidenceID, actorID, occurrenceID).Scan(&payload); err != nil {
		return nil, err
	}
	if len(payload) == 0 {
		return nil, ErrNotFound
	}
	var receipts []LakeMatchReceipt
	if err := json.Unmarshal(payload, &receipts); err != nil {
		return nil, err
	}
	return receipts, nil
}

// FindLakeOccurrences discovers the links available to one actor for one
// evidence item. A nonzero next key starts the next page after that occurrence.
func (db *DB) FindLakeOccurrences(ctx context.Context, caseID, evidenceID, actorID string, after int64, limit int) ([]LakeOccurrenceLink, int64, error) {
	if !ValidID(caseID) || !ValidID(evidenceID) || !ValidID(actorID) {
		return nil, 0, ErrNotFound
	}
	if after < 0 || limit < 1 || limit > maxLakeDiscoveryPage {
		return nil, 0, errors.New("invalid lake occurrence page")
	}
	var payload []byte
	if err := db.QueryRow(ctx, `SELECT lake_find_occurrences($1,$2,$3,$4,$5)`, caseID, evidenceID, actorID, after, limit).Scan(&payload); err != nil {
		return nil, 0, err
	}
	if len(payload) == 0 {
		return nil, 0, ErrNotFound
	}
	var links []LakeOccurrenceLink
	if err := json.Unmarshal(payload, &links); err != nil {
		return nil, 0, err
	}
	if len(links) > limit {
		return links[:limit], links[limit-1].OccurrenceID, nil
	}
	return links, 0, nil
}
