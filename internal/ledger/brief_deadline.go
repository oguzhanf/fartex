package ledger

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oguzhanf/fartex/internal/briefs"
)

// Clock operations are serialized with review and promotion. The guarded
// function repeats access checks even for a direct service-role call.
func (db *DB) clockTx(ctx context.Context, c, a string, fn func(func(string, any, any) error) error) error {
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockCase(ctx, tx, c); err != nil {
			return err
		}
		if err := checkBriefRequest(ctx, tx, c, a); err != nil {
			return err
		}
		return fn(func(op string, in, out any) error {
			data, err := json.Marshal(in)
			if err != nil || len(data) > 1<<20 {
				return ErrNotFound
			}
			var raw []byte
			if err := tx.QueryRow(ctx, "SELECT brief_clock($1,$2,$3,$4)", c, a, op, data).Scan(&raw); err != nil {
				return err
			}
			return json.Unmarshal(raw, out)
		})
	})
	if err != nil {
		return ErrNotFound
	}
	return nil
}

func (db *DB) RecordBriefTrigger(ctx context.Context, caseID, actorID string, trigger briefs.Trigger) (briefs.Trigger, error) {
	var out briefs.Trigger
	if trigger.ID != "" || !trigger.RecordedAt.IsZero() {
		return out, ErrNotFound
	}
	if trigger.At.Earliest != nil && trigger.At.Latest != nil {
		lo, hi := *trigger.At.Earliest, *trigger.At.Latest
		if trigger.At.OriginalOffset == "" {
			trigger.At.OriginalOffset = lo.Format("-07:00")
		}
		lo, hi = lo.UTC().Truncate(time.Microsecond), hi.UTC().Truncate(time.Microsecond)
		trigger.At.Earliest, trigger.At.Latest = &lo, &hi
	}
	err := db.clockTx(ctx, caseID, actorID, func(call func(string, any, any) error) error { return call("record", trigger, &out) })
	if err != nil {
		return briefs.Trigger{}, err
	}
	return out, nil
}

func (db *DB) SetBriefDeadline(ctx context.Context, actorID string, in briefs.DeadlineInput) (briefs.Deadline, error) {
	var out briefs.Deadline
	err := db.clockTx(ctx, in.CaseID, actorID, func(call func(string, any, any) error) error {
		var cfg struct {
			Profile  briefs.Rule
			Calendar briefs.Calendar
			Trigger  *briefs.Trigger
			AsOf     time.Time `json:"as_of"`
		}
		if err := call("resolve", in, &cfg); err != nil {
			return err
		}
		d, err := briefs.ComputeDeadline(cfg.Profile, cfg.Trigger, cfg.Calendar, in, cfg.AsOf)
		if err != nil {
			return err
		}
		return call("save", map[string]any{"choice": in, "estimate": d}, &out)
	})
	if err != nil {
		return briefs.Deadline{}, err
	}
	return out, nil
}

func (db *DB) ListBriefDeadlines(ctx context.Context, caseID, actorID string) ([]briefs.Deadline, error) {
	var out []briefs.Deadline
	err := db.clockTx(ctx, caseID, actorID, func(call func(string, any, any) error) error { return call("list", nil, &out) })
	if err != nil {
		return nil, err
	}
	return out, nil
}
