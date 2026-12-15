package ledger

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oguzhanf/fartex/internal/briefs"
)

// The function owns the state transitions, including calls made directly by
// the API role. A lookup failure must not reveal even the existence of a ref.
func (db *DB) briefCommand(ctx context.Context, actor, caseID, action string, in, out any) error {
	data, err := json.Marshal(in)
	if err != nil || len(data) > 1<<20 {
		return ErrNotFound
	}
	err = db.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockCase(ctx, tx, caseID); err != nil {
			return err
		}
		if err := checkBriefRequest(ctx, tx, caseID, actor); err != nil {
			return err
		}
		var body []byte
		if err := tx.QueryRow(ctx, "SELECT brief_command($1,$2,$3,$4)", caseID, actor, action, data).Scan(&body); err != nil {
			return err
		}
		return json.Unmarshal(body, out)
	})
	if err != nil {
		return ErrNotFound
	}
	return nil
}

// For use inside a case-locked, authorized adapter transaction.
func checkBriefRef(ctx context.Context, tx pgx.Tx, caseID string, ref briefs.EvidenceRef, cutoff time.Time) error {
	var ok bool
	if err := tx.QueryRow(ctx, "SELECT brief_ref($1,$2,$3)", caseID, mustJSON(ref), cutoff).Scan(&ok); err != nil || !ok {
		return ErrNotFound
	}
	return nil
}

func (db *DB) StageBriefCandidates(ctx context.Context, actorID string, in briefs.CandidateSet) (int64, error) {
	var rev int64
	err := db.briefCommand(ctx, actorID, in.CaseID, "stage", in, &rev)
	return rev, err
}

func (db *DB) ProjectBriefCandidates(ctx context.Context, actorID string, in briefs.SourceWindow) (briefs.CandidateSet, error) {
	var set briefs.CandidateSet
	err := db.briefCommand(ctx, actorID, in.CaseID, "project", in, &set)
	set.Cutoff = set.Cutoff.UTC()
	return set, err
}

func (db *DB) RecordBriefJudgement(ctx context.Context, actorID string, in briefs.JudgementInput) (briefs.EvidenceRef, error) {
	var ref briefs.EvidenceRef
	err := db.briefCommand(ctx, actorID, in.CaseID, "judge", in, &ref)
	return ref, err
}

func (db *DB) ReviewBriefClaim(ctx context.Context, actorID string, in briefs.ReviewCommand) (int64, error) {
	var rev int64
	err := db.briefCommand(ctx, actorID, in.CaseID, "review", in, &rev)
	return rev, err
}

func (db *DB) PromoteBriefRecord(ctx context.Context, actorID string, in briefs.PromoteCommand) (briefs.Record, error) {
	var r briefs.Record
	err := db.briefCommand(ctx, actorID, in.CaseID, "promote", in, &r)
	r.Cutoff = r.Cutoff.UTC()
	return r, err
}

func (db *DB) GetBriefRecord(ctx context.Context, actorID string, key briefs.RecordKey) (briefs.Record, error) {
	var r briefs.Record
	err := db.briefCommand(ctx, actorID, key.CaseID, "get", key, &r)
	r.Cutoff = r.Cutoff.UTC()
	return r, err
}
