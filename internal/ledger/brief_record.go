package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oguzhanf/fartex/internal/briefs"
)

var ErrBriefCertainty = errors.New("unsupported brief certainty")

// The database resolves the source state under lock. Independently check
// its returned limits against the original claims before Go permits commit.
func checkBriefLimits(claims []briefs.Claim, limits []string) error {
	if len(claims) == 0 || len(limits) != len(claims) {
		return ErrNotFound
	}
	for i, claim := range claims {
		limit := limits[i]
		if limit != "confirmed" && limit != "reported" && limit != "uncertain" {
			return ErrNotFound
		}
		switch claim.Certainty {
		case "uncertain":
		case "reported":
			if limit == "uncertain" {
				return ErrBriefCertainty
			}
		case "confirmed":
			if limit != "confirmed" {
				return ErrBriefCertainty
			}
		default:
			// Judgements must go through the separate recorded-rationale path.
			return ErrBriefCertainty
		}
	}
	return nil
}

// The function owns the state transitions, including calls made directly by
// the API role. A lookup failure must not reveal even the existence of a ref.
func (db *DB) briefCommand(ctx context.Context, actor, caseID, action string, in, out any) error {
	data, err := json.Marshal(in)
	if err != nil || len(data) > 1<<20 {
		return ErrNotFound
	}
	err = db.inTx(ctx, func(tx pgx.Tx) error {
		if err := checkBriefRequest(ctx, tx, caseID, actor); err != nil {
			return err
		}
		var claims []briefs.Claim
		switch v := in.(type) {
		case briefs.CandidateSet:
			claims = v.Claims
		case briefs.ReviewCommand:
			if v.Action == "edit" && v.Replacement != nil {
				claims = []briefs.Claim{*v.Replacement}
			}
		}
		if len(claims) > 0 {
			var result struct {
				Revision json.RawMessage
				Limits   []string
			}
			const query = `SELECT brief_command($1,$2,$3,$4::jsonb || '{"return_limits":true}'::jsonb)`
			if err := tx.QueryRow(ctx, query, caseID, actor, action, data).Scan(&result); err != nil {
				var p *pgconn.PgError
				if errors.As(err, &p) && p.Code == "P0001" && p.Message == ErrBriefCertainty.Error() {
					return ErrBriefCertainty
				}
				return err
			}
			if err := checkBriefLimits(claims, result.Limits); err != nil {
				return err
			}
			return json.Unmarshal(result.Revision, out)
		}
		var body []byte
		if err := tx.QueryRow(ctx, "SELECT brief_command($1,$2,$3,$4)", caseID, actor, action, data).Scan(&body); err != nil {
			return err
		}
		return json.Unmarshal(body, out)
	})
	if errors.Is(err, ErrBriefCertainty) {
		return ErrBriefCertainty
	}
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
	if err == nil {
		r.BindLedgerConfirmations()
	}
	r.Cutoff = r.Cutoff.UTC()
	return r, err
}

func (db *DB) GetBriefRecord(ctx context.Context, actorID string, key briefs.RecordKey) (briefs.Record, error) {
	var r briefs.Record
	err := db.briefCommand(ctx, actorID, key.CaseID, "get", key, &r)
	if err == nil {
		r.BindLedgerConfirmations()
	}
	r.Cutoff = r.Cutoff.UTC()
	return r, err
}
