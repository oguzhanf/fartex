package ledger

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oguzhanf/fartex/internal/briefs"
)

// The original candidate and clock fixtures can run before provisioning an
// audience. For HTTP calls brief_access preflights the assignment, locks
// the case, then rechecks it. Do not take the case lock before preflight.
type briefRequest struct{}

func WithBriefAuthorization(ctx context.Context) context.Context {
	return context.WithValue(ctx, briefRequest{}, true)
}

func checkBriefRequest(ctx context.Context, tx pgx.Tx, c, actor string) error {
	if ctx.Value(briefRequest{}) != true {
		return lockCase(ctx, tx, c)
	}
	var allowed bool
	if err := tx.QueryRow(ctx, "SELECT brief_access($1,$2,'review')", c, actor).Scan(&allowed); err != nil || !allowed {
		return ErrNotFound
	}
	return nil
}

func (db *DB) AuthorizeBrief(ctx context.Context, c, actor, action string) error {
	var allowed bool
	if err := db.QueryRow(ctx, "SELECT brief_access($1,$2,$3)", c, actor, action).Scan(&allowed); err != nil || !allowed {
		return ErrNotFound
	}
	return nil
}

// Internal snapshot only. The API maps it into display-safe fields and
// removes private locators, key identifiers and the installation binding.
type BriefSnapshot struct {
	WorkRevision int64
	Record       *briefs.RecordKey
	CanReview    bool
	Claims       []BriefClaim
	Products     []briefs.ProductView
	Audiences    []briefs.Audience
	Previews     []briefs.Preview
	Releases     []briefs.Release
	Delivery     map[string]map[string]string
	Schedules    []BriefSchedule
}
type BriefClaim struct {
	Claim briefs.Claim
	State string
}
type BriefSchedule struct {
	Schedule    briefs.Schedule
	NextDue     *time.Time
	MissedSlots int64
}
type briefStream struct {
	ID, Proposer, Approver string
	Revision               int64
	Recipients             []string
}

func (db *DB) BriefSnapshot(ctx context.Context, c, actor string) (BriefSnapshot, error) {
	var out BriefSnapshot
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var err error
		out, err = readBriefSnapshot(ctx, tx, c, actor)
		return err
	})
	if err != nil {
		return BriefSnapshot{}, ErrNotFound
	}
	return out, nil
}

func readBriefSnapshot(ctx context.Context, tx pgx.Tx, c, actor string) (BriefSnapshot, error) {
	var data struct {
		BriefSnapshot
		Streams []briefStream
	}
	if err := tx.QueryRow(ctx, "SELECT brief_snapshot($1,$2)", c, actor).Scan(&data); err != nil {
		return BriefSnapshot{}, err
	}
	out := data.BriefSnapshot
	out.Delivery = make(map[string]map[string]string)
	for _, s := range data.Streams {
		if actor == s.Proposer || actor == s.Approver {
			slices.Sort(s.Recipients)
			out.Audiences = append(out.Audiences, briefs.Audience{ID: s.ID, Revision: s.Revision, Channel: "portal", Handling: "internal", RecipientIDs: s.Recipients})
			if actor == s.Proposer {
				var row BriefSchedule
				config := tx.QueryRow(ctx, `SELECT s.config,s.next_due,last_slot.missed_from,last_slot.due_at
 FROM brief_schedules s LEFT JOIN LATERAL (
 SELECT missed_from,due_at FROM brief_slots j WHERE j.schedule_id=s.id AND j.revision=s.revision ORDER BY due_at DESC LIMIT 1
 ) last_slot ON true WHERE case_id=$1 AND audience=$2 AND operator_id=$3`, c, s.ID, actor)
				var missed, due *time.Time
				if e := config.Scan(&row.Schedule, &row.NextDue, &missed, &due); e == nil {
					if missed != nil && due != nil && row.Schedule.Every > 0 {
						row.MissedSlots = int64(due.Sub(*missed) / row.Schedule.Every)
					}
					out.Schedules = append(out.Schedules, row)
				} else if e != pgx.ErrNoRows {
					return BriefSnapshot{}, e
				}
			}
			// A withdrawn source or pending revision invalidates current previews.
			// Keep the rest of the snapshot usable even if the authority rejects it.
			var a briefAuthority
			err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
				var err error
				a, err = loadBriefAuthority(ctx, sp, c, s.ID, nil)
				return err
			})
			if err == nil {
				if actor == a.Proposer {
					for _, kind := range []briefs.Product{"executive_briefing", "executive_outbrief", "medium_outbrief", "extreme_outbrief", "scheduled_update"} {
						in, e := caseBriefInput(ctx, tx, a, kind, s.ID)
						if e == nil {
							out.Products = append(out.Products, in.View)
						}
					}
				}
				rows, e := tx.Query(ctx, `SELECT preview FROM brief_previews p WHERE case_id=$1 AND audience=$2 AND (preview->>'expires_at')::timestamptz>$3
 AND NOT EXISTS (SELECT FROM brief_releases WHERE preview_id=p.id) ORDER BY (preview->>'expires_at')::timestamptz DESC,id LIMIT 128`, c, s.ID, a.At)
				if e != nil {
					return BriefSnapshot{}, e
				}
				previews, e := pgx.CollectRows(rows, pgx.RowTo[briefs.Preview])
				if e != nil {
					return BriefSnapshot{}, e
				}
				for _, p := range previews {
					if p.WorkRevision != a.Work || p.View.Record != a.Record.Key || p.Incarnation != a.Incarnation || p.KeyID != a.Key {
						continue
					}
					expected, _, e := prepareBrief(ctx, tx, a, briefs.StagePreviewCommand{View: p.View, SupersedesID: p.SupersedesID, Slot: p.Slot})
					expected.ID, expected.ExpiresAt = p.ID, p.ExpiresAt
					if e == nil && p.Digest() == p.BindingDigest && expected.Digest() == p.BindingDigest {
						out.Previews = append(out.Previews, p)
					}
				}
			}
		}
		manages := actor == s.Proposer || actor == s.Approver
		if !manages && !slices.Contains(s.Recipients, actor) {
			continue
		}
		rows, e := tx.Query(ctx, `SELECT id::text FROM brief_releases WHERE case_id=$1 AND audience=$2
 ORDER BY (issued->>'issued_at')::timestamptz DESC,brief_releases.id LIMIT 128`, c, s.ID)
		if e != nil {
			return BriefSnapshot{}, e
		}
		ids, e := pgx.CollectRows(rows, pgx.RowTo[string])
		if e != nil {
			return BriefSnapshot{}, e
		}
		for _, id := range ids {
			recipient := actor
			if manages {
				recipient = s.Recipients[0]
			}
			var r briefs.Release
			e := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
				var err error
				r, _, _, err = issuedBrief(ctx, sp, id, recipient)
				return err
			})
			if e != nil {
				continue
			}
			if !manages {
				// This is a display copy. The issued bytes and signed audience
				// stay immutable. Recipients cannot enumerate one another.
				r.View.Audience.RecipientIDs = []string{actor}
			}
			out.Releases = append(out.Releases, r)
			var states map[string]string
			e = tx.QueryRow(ctx, `SELECT jsonb_object_agg(recipient,status) FROM (SELECT DISTINCT ON (recipient) recipient,status
 FROM brief_delivery WHERE release_id=$1 AND ($2 OR recipient=$3) ORDER BY recipient,at DESC,token DESC) d`, id, manages, actor).Scan(&states)
			if e != nil {
				return BriefSnapshot{}, e
			}
			out.Delivery[id] = states
		}
	}
	return out, nil
}

func caseBriefInput(ctx context.Context, tx pgx.Tx, a briefAuthority, kind briefs.Product, stream string) (briefs.StagePreviewCommand, error) {
	var in briefs.StagePreviewCommand
	c := a.Record.Key.CaseID
	prior, err := latestBrief(ctx, tx, c, stream, kind)
	if err != nil {
		return in, err
	}
	if kind == "scheduled_update" {
		var slot briefs.Slot
		err = tx.QueryRow(ctx, `SELECT j.slot FROM brief_schedules s JOIN brief_slots j ON s.id=j.schedule_id AND j.revision=s.revision
 WHERE s.case_id=$1 AND s.audience=$2 AND j.draft IS NOT NULL ORDER BY j.due_at DESC LIMIT 1`, c, stream).Scan(&slot)
		if err != nil {
			return in, err
		}
		in.Slot = slot.Issue()
		in.View = slot.View
		in.View, err = scheduledPreview(ctx, tx, a, in, prior)
	} else {
		in.SupersedesID = prior.ID
		in.View, err = briefs.Project(a.Record, kind, a.audience(stream), a.keys(), nil)
	}
	return in, err
}

func (db *DB) StageCaseBrief(ctx context.Context, actor string, key briefs.RecordKey, kind briefs.Product, audience string) (briefs.Preview, error) {
	var in briefs.StagePreviewCommand
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		a, err := loadBriefAuthority(ctx, tx, key.CaseID, audience, nil)
		if err != nil || actor != a.Proposer || a.Record.Key != key {
			return ErrNotFound
		}
		in, err = caseBriefInput(ctx, tx, a, kind, audience)
		return err
	})
	if err != nil {
		return briefs.Preview{}, ErrNotFound
	}
	// StageBriefPreview repeats the projection under lock before freezing it.
	return db.StageBriefPreview(ctx, actor, in)
}

type briefSupport struct {
	Ref  briefs.EvidenceRef
	Body string
}

func getBriefSupport(ctx context.Context, tx pgx.Tx, c, actor string, ref briefs.EvidenceRef) (briefSupport, error) {
	var s briefSupport
	err := tx.QueryRow(ctx, "SELECT brief_support($1,$2,$3)", c, actor, ref).Scan(&s)
	if err != nil || ref.Locator != "" && ref.Locator != s.Ref.Locator {
		return briefSupport{}, ErrNotFound
	}
	return s, nil
}

func (db *DB) ResolveBriefRef(ctx context.Context, c, actor string, ref briefs.EvidenceRef) (briefs.EvidenceRef, error) {
	var s briefSupport
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		if err := checkBriefRequest(WithBriefAuthorization(ctx), tx, c, actor); err != nil {
			return err
		}
		var err error
		s, err = getBriefSupport(ctx, tx, c, actor, ref)
		return err
	})
	if err != nil {
		return briefs.EvidenceRef{}, ErrNotFound
	}
	return s.Ref, nil
}

func (db *DB) BriefCitation(ctx context.Context, c, actor string, ref briefs.EvidenceRef) (string, error) {
	var body string
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		snapshot, err := readBriefSnapshot(ctx, tx, c, actor)
		if err != nil {
			return err
		}
		matches := func(claim briefs.Claim) bool {
			for _, refs := range [][]briefs.EvidenceRef{claim.Support, claim.Contrary} {
				for _, r := range refs {
					r.Locator = ""
					if r == ref {
						return true
					}
				}
			}
			return false
		}
		visible := false
		for _, item := range snapshot.Claims {
			visible = visible || matches(item.Claim)
		}
		check := func(view briefs.ProductView) {
			for _, section := range view.Sections {
				for _, claim := range section.Claims {
					visible = visible || matches(claim)
				}
			}
		}
		for _, p := range snapshot.Previews {
			check(p.View)
		}
		for _, r := range snapshot.Releases {
			check(r.View)
		}
		if !visible {
			return ErrNotFound
		}
		s, err := getBriefSupport(ctx, tx, c, actor, ref)
		body = s.Body
		return err
	})
	if err != nil {
		return "", ErrNotFound
	}
	return body, nil
}
