package ledger

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oguzhanf/fartex/internal/briefs"
)

func (db *DB) ConfigureBriefSchedule(ctx context.Context, actor string, s briefs.Schedule) (briefs.Schedule, error) {
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		a, err := loadBriefAuthority(ctx, tx, s.CaseID, s.AudienceID, nil)
		if err != nil || actor != a.Proposer {
			return ErrNotFound
		}
		var due *time.Time
		if s.Enabled {
			s.RecipientIDs = slices.Clone(s.RecipientIDs)
			slices.Sort(s.RecipientIDs)
			if s.AudienceRevision != a.Revision || !slices.Equal(s.RecipientIDs, a.Recipients) || s.StartsAt.IsZero() || s.Every < time.Second || s.FirstAfter <= 0 || s.FirstAfter%time.Microsecond != 0 || s.Every%time.Microsecond != 0 {
				return ErrNotFound
			}
			s.StartsAt = s.StartsAt.UTC().Truncate(time.Microsecond)
			first := s.StartsAt.Add(s.FirstAfter)
			if first.Year() > 9999 {
				return ErrNotFound
			}
			due = &first
		}
		s.ReasonBaseline = ""
		if len(s.Reasons) > 0 {
			prior, err := latestBrief(ctx, tx, s.CaseID, s.AudienceID, "scheduled_update")
			if err != nil || prior.ID == "" {
				return ErrNotFound
			}
			s.ReasonBaseline = prior.ID
		}
		previous := s.Revision
		s.Revision++
		if previous == 0 {
			if s.ID == "" {
				s.ID = NewID()
			}
			_, err = tx.Exec(ctx, `INSERT INTO brief_schedules VALUES ($1,$2,$3,$4,$5,$6,$7)`, s.ID, s.CaseID, s.AudienceID, s.Revision, actor, s, due)
		} else {
			err = tx.QueryRow(ctx, `UPDATE brief_schedules SET revision=$4,operator_id=$5,config=$6,next_due=$7,retry_after=clock_timestamp()
 WHERE id=$1 AND case_id=$2 AND audience=$3 AND revision=$8 RETURNING id`, s.ID, s.CaseID, s.AudienceID, s.Revision, actor, s, due, previous).Scan(&s.ID)
		}
		if err != nil {
			return err
		}
		return writeAudit(ctx, tx, a.At, actor, "brief.schedule", "schedule", s.ID, map[string]any{
			"case_id": s.CaseID, "revision": s.Revision, "enabled": s.Enabled,
			"audience_id": s.AudienceID, "audience_revision": s.AudienceRevision,
			"channel": "portal", "config_digest": briefHash(mustJSON(s)),
		})
	})
	if err != nil {
		return briefs.Schedule{}, ErrNotFound
	}
	return s, nil
}

func scheduledView(ctx context.Context, tx pgx.Tx, a briefAuthority, s briefs.Schedule, next time.Time) (briefs.ProductView, error) {
	if !s.Enabled || s.AudienceRevision != a.Revision || !slices.Equal(s.RecipientIDs, a.Recipients) {
		return briefs.ProductView{}, ErrNotFound
	}
	baseline := a.Previous
	if baseline == nil && !a.queue {
		previous, err := latestBrief(ctx, tx, s.CaseID, s.AudienceID, "scheduled_update")
		if err != nil {
			return briefs.ProductView{}, err
		}
		if previous.ID != "" {
			baseline = &briefs.IssuedBaseline{ID: previous.ID, View: previous.View}
		}
	}
	var previousID string
	if baseline != nil {
		if !sameBrief(baseline.View.Audience, a.audience(s.AudienceID)) {
			return briefs.ProductView{}, ErrNotFound
		}
		previousID = baseline.ID
	}
	// Only standing status and blocker sections persist across no-change
	// issues. A reason must itself be a reviewed, visible scheduled claim.
	var keys []briefs.ClaimKey
	for _, c := range a.Record.Claims {
		if slices.Contains(a.Topics, c.TopicKey) && slices.Contains(c.Products, "scheduled_update") && (c.TopicKey == "status" || c.TopicKey == "blockers") {
			keys = append(keys, briefs.ClaimKey{ID: c.ID, Revision: c.Revision})
		}
	}
	var reasons map[string]briefs.ClaimKey
	if previousID == s.ReasonBaseline {
		reasons = s.Reasons
	}
	delta, err := briefs.DiffUpdate(baseline, a.Record, keys, reasons, next)
	if err != nil {
		return briefs.ProductView{}, err
	}
	return briefs.Project(a.Record, "scheduled_update", a.audience(s.AudienceID), keys, &delta)
}

func loadBriefQueue(ctx context.Context, tx pgx.Tx, c, stream string) (briefAuthority, error) {
	var a briefAuthority
	err := tx.QueryRow(ctx, "SELECT brief_queue($1,$2)", c, stream).Scan(&a)
	if err == nil {
		a.Record.BindLedgerConfirmations()
	}
	a.queue = true
	a.At = a.At.UTC()
	slices.Sort(a.Recipients)
	return a, err
}

func (db *DB) ClaimBriefUpdate(ctx context.Context, worker string) (*briefs.Slot, error) {
	if worker == "" || len(worker) > 128 {
		return nil, ErrNotFound
	}
	var out *briefs.Slot
	var id string
	var blocked bool
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var c, stream string
		// Pick without holding a schedule lock. All transitions then acquire
		// case before schedule and recheck eligibility after waiting.
		err := tx.QueryRow(ctx, `SELECT case_id,audience,id FROM brief_schedules s WHERE next_due<=clock_timestamp() AND retry_after<=clock_timestamp()
 AND NOT EXISTS(SELECT FROM brief_slots j WHERE j.schedule_id=s.id AND j.revision=s.revision AND draft IS NULL AND lease_until>clock_timestamp())
 ORDER BY next_due,id LIMIT 1`).Scan(&c, &stream, &id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		blocked = true
		a, err := loadBriefQueue(ctx, tx, c, stream)
		if err != nil {
			return err
		}
		var s briefs.Schedule
		var due time.Time
		err = tx.QueryRow(ctx, `SELECT config,next_due FROM brief_schedules WHERE id=$1 AND operator_id=$2 AND next_due<=$3 FOR UPDATE`, id, a.Proposer, a.At).Scan(&s, &due)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		due = due.UTC()
		slot := briefs.Slot{ScheduleID: id, CaseID: c, AudienceID: stream, ScheduleRevision: s.Revision, Generation: 1, DueAt: due}
		var until time.Time
		err = tx.QueryRow(ctx, `SELECT slot,lease_until FROM brief_slots WHERE schedule_id=$1 AND revision=$2 AND draft IS NULL FOR UPDATE`, id, s.Revision).Scan(&slot, &until)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if elapsed := a.At.Sub(due); elapsed >= s.Every {
				slot.MissedFrom = due
				slot.DueAt = due.Add(elapsed / s.Every * s.Every)
			}
			slot.NextDueAt = slot.DueAt.Add(s.Every)
		case err != nil:
			return err
		case until.After(a.At):
			return nil
		default:
			slot.Generation++
		}
		slot.Record = a.Record.Key
		slot.View, err = scheduledView(ctx, tx, a, s, slot.NextDueAt)
		if err != nil {
			return err
		}
		slot.PreviousReleaseID = slot.View.Update.PreviousReleaseID
		var missed *time.Time
		if !slot.MissedFrom.IsZero() {
			missed = &slot.MissedFrom
		}
		_, err = tx.Exec(ctx, `INSERT INTO brief_slots VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULL)
 ON CONFLICT(schedule_id,revision,due_at) DO UPDATE SET generation=excluded.generation,worker=excluded.worker,
 lease_until=excluded.lease_until,slot=excluded.slot WHERE brief_slots.draft IS NULL`, id, s.Revision, slot.DueAt, slot.NextDueAt, missed, slot.Generation, worker, a.At.Add(time.Minute), slot)
		out = &slot
		return err
	})
	if err != nil {
		// A revoked or incomplete stream cannot monopolize the head of the queue.
		if blocked {
			_, _ = db.Exec(ctx, "UPDATE brief_schedules SET retry_after=clock_timestamp()+interval '1 minute' WHERE id=$1", id)
		}
		return nil, ErrNotFound
	}
	return out, nil
}

func (db *DB) CompleteBriefUpdate(ctx context.Context, worker string, slot briefs.Slot, view briefs.ProductView) error {
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		// An exact retry may arrive after advancing next_due. It needs no
		// renewed access to the record and performs no second transition.
		var done bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM brief_slots j JOIN brief_schedules s ON s.id=j.schedule_id AND s.revision=j.revision
 WHERE j.schedule_id=$1 AND j.revision=$2 AND j.due_at=$3 AND j.worker=$4 AND j.slot=$5 AND j.draft=$6)`,
			slot.ScheduleID, slot.ScheduleRevision, slot.DueAt, worker, slot, view).Scan(&done); err != nil || done {
			return err
		}
		a, err := loadBriefQueue(ctx, tx, slot.CaseID, slot.AudienceID)
		if err != nil {
			return err
		}
		var s briefs.Schedule
		var stored briefs.Slot
		var until time.Time
		var complete bool
		err = tx.QueryRow(ctx, `SELECT s.config,j.slot,j.lease_until,j.draft IS NOT NULL FROM brief_schedules s JOIN brief_slots j ON s.id=j.schedule_id AND s.revision=j.revision
 WHERE s.id=$1 AND s.revision=$2 AND j.due_at=$3 AND j.worker=$4 AND s.operator_id=$5 FOR UPDATE`, slot.ScheduleID, slot.ScheduleRevision, slot.DueAt, worker, a.Proposer).Scan(&s, &stored, &until, &complete)
		if err != nil || !sameBrief(stored, slot) || !sameBrief(view, slot.View) {
			return ErrNotFound
		}
		if complete {
			return nil
		}
		if !a.At.Before(until) || a.Record.Key != slot.Record {
			return ErrNotFound
		}
		expected, err := scheduledView(ctx, tx, a, s, slot.NextDueAt)
		if err != nil || !sameBrief(view, expected) {
			return ErrNotFound
		}
		if _, err = tx.Exec(ctx, `UPDATE brief_slots SET draft=$4 WHERE schedule_id=$1 AND revision=$2 AND due_at=$3`, s.ID, s.Revision, slot.DueAt, view); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE brief_schedules SET next_due=$2 WHERE id=$1", s.ID, slot.NextDueAt)
		return err
	})
	if err != nil {
		return ErrNotFound
	}
	return nil
}

func scheduledPreview(ctx context.Context, tx pgx.Tx, a briefAuthority, in briefs.StagePreviewCommand, prior briefs.Release) (briefs.ProductView, error) {
	slot := in.Slot
	if slot == nil || slot.PreviousReleaseID != prior.ID || prior.Slot != nil && !slot.DueAt.After(prior.Slot.DueAt) {
		return briefs.ProductView{}, ErrNotFound
	}
	var s briefs.Schedule
	var next time.Time
	err := tx.QueryRow(ctx, `SELECT s.config,j.next_due FROM brief_schedules s JOIN brief_slots j ON s.id=j.schedule_id AND s.revision=j.revision
 WHERE s.id=$1 AND s.revision=$2 AND j.due_at=$3 AND s.case_id=$4 AND s.audience=$5 AND j.draft=$6 AND s.operator_id=$7 FOR SHARE`, slot.ScheduleID, slot.ScheduleRevision, slot.DueAt, a.Record.Key.CaseID, in.View.Audience.ID, in.View, a.Proposer).Scan(&s, &next)
	if err != nil {
		return briefs.ProductView{}, err
	}
	return scheduledView(ctx, tx, a, s, next)
}
