package ledger_test

import (
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/briefs"
)

func TestM7ScheduleRetriesAndGaps(t *testing.T) {
	f := releaseSetup(t)
	ctx := t.Context()
	db := f.lane
	if slot, err := db.ClaimBriefUpdate(ctx, "worker"); err != nil || slot != nil {
		t.Fatal("default", err)
	}
	s := briefs.Schedule{CaseID: f.set.CaseID, AudienceID: f.audience.ID, AudienceRevision: 1, StartsAt: time.Now().UTC().Add(-time.Hour), Enabled: true}
	if _, err := db.ConfigureBriefSchedule(ctx, f.actor, s); err == nil {
		t.Fatal("missing cadence")
	}
	s.FirstAfter = time.Second
	s.Every = time.Second
	if _, err := db.ConfigureBriefSchedule(ctx, f.actor, s); err == nil {
		t.Fatal("missing recipients")
	}
	s.RecipientIDs = f.audience.RecipientIDs
	if _, err := db.ConfigureBriefSchedule(ctx, "", s); err == nil {
		t.Fatal("anonymous")
	}
	configure := func() {
		t.Helper()
		next, err := db.ConfigureBriefSchedule(ctx, f.actor, s)
		if err != nil || next.Revision != s.Revision+1 {
			t.Fatal("configure", err)
		}
		s = next
	}
	claim := func() *briefs.Slot {
		t.Helper()
		slot, err := db.ClaimBriefUpdate(ctx, "worker")
		if err != nil || slot == nil || slot.ScheduleRevision != s.Revision || slot.Record != f.record.Key || slot.NextDueAt.Sub(slot.DueAt) != s.Every {
			t.Fatal("claim", err)
		}
		return slot
	}
	configure()
	old := claim()
	if old.MissedFrom.IsZero() || !old.MissedFrom.Before(old.DueAt) {
		t.Fatal("missed slot")
	}
	if x, err := db.ClaimBriefUpdate(ctx, "another"); err != nil || x != nil {
		t.Fatal("live lease", err)
	}
	mustExec(t, f.Owner, "UPDATE brief_slots SET lease_until=clock_timestamp()")
	retry := claim()
	if retry.Generation != old.Generation+1 || !retry.DueAt.Equal(old.DueAt) || db.CompleteBriefUpdate(ctx, "worker", *old, old.View) == nil {
		t.Fatal("generation")
	}
	configure()
	if db.CompleteBriefUpdate(ctx, "worker", *retry, retry.View) == nil {
		t.Fatal("reconfigured")
	}
	stage := func(slot *briefs.Slot) briefs.ApproveCommand {
		t.Helper()
		if db.CompleteBriefUpdate(ctx, "wrong", *slot, slot.View) == nil {
			t.Fatal("other worker")
		}
		for range 2 {
			if err := db.CompleteBriefUpdate(ctx, "worker", *slot, slot.View); err != nil {
				t.Fatal("complete", err)
			}
		}
		p, err := db.StageBriefPreview(ctx, f.actor, briefs.StagePreviewCommand{View: slot.View, Slot: slot.Issue()})
		if err != nil {
			t.Fatal("preview", err)
		}
		return briefs.ApproveCommand{CaseID: s.CaseID, PreviewID: p.ID, ExpectedVersion: p.Version, ExpectedBindingDigest: p.BindingDigest}
	}
	first := claim()
	cmd := stage(first)
	if count(t, f.Owner, "SELECT count(*) FROM brief_slots WHERE draft IS NOT NULL") != 1 || count(t, f.Owner, "SELECT count(*) FROM brief_visibility") != 0 || count(t, f.Owner, "SELECT count(*) FROM brief_releases") != 0 {
		t.Fatal("duplicate or automatic issue")
	}
	if b, err := db.LastIssuedBrief(ctx, f.actor, s.CaseID, s.AudienceID, "scheduled_update"); err != nil || b != nil {
		t.Fatal("draft as baseline")
	}
	time.Sleep(time.Until(first.NextDueAt) + 50*time.Millisecond)
	second := claim()
	if second.PreviousReleaseID != "" {
		t.Fatal("unissued predecessor")
	}
	stale := stage(second)
	issued, err := db.ApproveBriefRelease(ctx, f.signer, cmd, f.key)
	if err != nil {
		t.Fatal("issue", err)
	}
	if _, err = db.ApproveBriefRelease(ctx, f.signer, stale, f.key); err == nil {
		t.Fatal("stale predecessor")
	}
	b, err := db.LastIssuedBrief(ctx, f.actor, s.CaseID, s.AudienceID, "scheduled_update")
	if err != nil || b == nil || b.ID != issued.ID {
		t.Fatal("issued baseline", err)
	}
	if _, err = db.LastIssuedBrief(ctx, f.signer, s.CaseID, s.AudienceID, "scheduled_update"); err == nil {
		t.Fatal("baseline access")
	}
	time.Sleep(time.Until(second.NextDueAt) + 50*time.Millisecond)
	third := claim()
	if third.PreviousReleaseID != issued.ID || third.View.Update.PreviousReleaseID != issued.ID || len(third.View.Update.Entries) != 0 {
		t.Fatal("wrong baseline")
	}
	pending := stage(third)
	configure()
	if _, err = db.ApproveBriefRelease(ctx, f.signer, pending, f.key); err == nil {
		t.Fatal("old revision preview")
	}
	// Correct a reviewed status, then ensure its one-time reason does not
	// prevent the following no-change slot.
	status := f.set.Claims[1]
	edit := f.review(status, 4, "edit")
	status.Text = "Corrected status after reviewed scope change"
	edit.Replacement = &status
	w, err := f.API.ReviewBriefClaim(ctx, f.actor, edit)
	if err != nil {
		t.Fatal("edit", err)
	}
	status.Revision++
	w, err = f.API.ReviewBriefClaim(ctx, f.actor, f.review(status, w, "accept"))
	if err != nil {
		t.Fatal("review", err)
	}
	f.record, err = f.API.PromoteBriefRecord(ctx, f.actor, briefs.PromoteCommand{CaseID: s.CaseID, ExpectedWorkRevision: w, ExpectedRecordRevision: 1})
	if err != nil {
		t.Fatal("promote", err)
	}
	s.Reasons = map[string]briefs.ClaimKey{status.ID: {ID: status.ID, Revision: status.Revision}}
	configure()
	if count(t, f.Owner, `SELECT count(*) FROM audit_log WHERE action='brief.schedule'
 AND (detail ? 'recipient_ids' OR detail ? 'reasons' OR NOT detail ? 'config_digest')`) != 0 {
		t.Fatal("unscoped schedule audit")
	}
	correction := claim()
	if len(correction.View.Update.Entries) != 1 || correction.View.Update.Entries[0].Kind != "corrected" {
		t.Fatal("correction")
	}
	corrected, err := db.ApproveBriefRelease(ctx, f.signer, stage(correction), f.key)
	if err != nil || corrected.SupersedesID != issued.ID {
		t.Fatal("supersession", err)
	}
	time.Sleep(time.Until(correction.NextDueAt) + 50*time.Millisecond)
	if stable := claim(); len(stable.View.Update.Entries) != 0 || stable.PreviousReleaseID != corrected.ID {
		t.Fatal("correction reused")
	}
	mustExec(t, f.Owner, "UPDATE brief_sources SET restricted=true WHERE source_id='beta'")
	if exposed, err := db.LastIssuedBrief(ctx, f.actor, s.CaseID, s.AudienceID, "scheduled_update"); err == nil || exposed != nil {
		t.Fatal("withdrawn history")
	}
}
