package ledger_test

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oguzhanf/fartex/internal/briefs"
	"github.com/oguzhanf/fartex/internal/ledger"
)

func TestM7AudienceHistoryAfter129ScheduledUpdates(t *testing.T) {
	f := releaseSetup(t)
	ctx, c := t.Context(), f.set.CaseID
	// Put four releases at the same instant across the 128-row cutoff.
	// Fractional seconds within that second must sort ahead of the tie.
	mustExec(t, f.Owner, `CREATE FUNCTION fixture_issue_time() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
    NEW.issued := jsonb_set(NEW.issued, '{issued_at}', to_jsonb(
        CASE WHEN NEW.version <= 4 THEN '2020-01-01T00:00:00Z' ELSE '2020-01-01T00:00:00.5Z' END));
    RETURN NEW;
 END $$`)
	mustExec(t, f.Owner, `CREATE TRIGGER fixture_issue_time BEFORE INSERT ON brief_releases
 FOR EACH ROW WHEN (NEW.product='scheduled_update' AND NEW.version<=5) EXECUTE FUNCTION fixture_issue_time()`)
	s := briefs.Schedule{CaseID: c, AudienceID: f.audience.ID, AudienceRevision: 1, RecipientIDs: f.audience.RecipientIDs,
		StartsAt: time.Now().UTC().Add(-3 * time.Hour), FirstAfter: time.Second, Every: 24 * time.Hour, Enabled: true}
	var tied []string
	var last string
	for version := int64(1); version <= 129; version++ {
		// Advance the due slot without sleeping between issues.
		s.StartsAt = s.StartsAt.Add(time.Minute)
		var err error
		s, err = f.lane.ConfigureBriefSchedule(ctx, f.actor, s)
		if err != nil {
			t.Fatal("configure", version, err)
		}
		slot, err := f.lane.ClaimBriefUpdate(ctx, "worker")
		if err != nil || slot == nil || slot.PreviousReleaseID != last {
			t.Fatal("claim", version, err)
		}
		if err := f.lane.CompleteBriefUpdate(ctx, "worker", *slot, slot.View); err != nil {
			t.Fatal("complete", version, err)
		}
		p, err := f.lane.StageBriefPreview(ctx, f.actor, briefs.StagePreviewCommand{View: slot.View, Slot: slot.Issue()})
		if err != nil {
			t.Fatal("stage", version, err)
		}
		cmd := briefs.ApproveCommand{CaseID: c, PreviewID: p.ID, ExpectedVersion: version, ExpectedBindingDigest: p.BindingDigest}
		r, err := f.lane.ApproveBriefRelease(ctx, f.signer, cmd, f.key)
		if err != nil || r.Version != version || r.View.Kind != "scheduled_update" {
			t.Fatal("issue", version, err)
		}
		last = r.ID
		if version <= 4 {
			tied = append(tied, r.ID)
		}
	}
	first, err := f.lane.ApproveBriefRelease(ctx, f.signer, f.stage(t), f.key)
	if err != nil || first.Version != 1 || first.View.Kind != "executive_briefing" {
		t.Fatal("first executive briefing", err)
	}
	snapshot, err := f.lane.BriefSnapshot(ctx, c, f.actor)
	history := snapshot.Releases
	if err != nil || len(history) != 128 {
		t.Fatalf("want 128 releases, got %d: %v", len(history), err)
	}
	if history[0].ID != first.ID || history[1].ID != last {
		t.Fatalf("expected first executive briefing before scheduled update 129, got %s version %d first", history[0].View.Kind, history[0].Version)
	}
	slices.Sort(tied)
	if history[125].Version != 5 || history[126].ID != tied[0] || history[127].ID != tied[1] {
		t.Fatal("issue timestamp and release ID must order the audience before limiting")
	}
}

func TestM7HTTPSnapshotAndReceiptScope(t *testing.T) {
	f := releaseSetup(t)
	ctx, c := t.Context(), f.set.CaseID
	reader := f.audience.RecipientIDs[0]
	if reader == f.signer {
		reader = f.audience.RecipientIDs[1]
	}
	ref := f.set.Claims[0].Support[0]
	ref.Locator = ""
	cmd := f.stage(t)
	s, err := f.lane.BriefSnapshot(ctx, c, reader)
	if err != nil || s.CanReview || len(s.Previews)+len(s.Claims)+len(s.Products)+len(s.Releases) != 0 {
		t.Fatal("recipient saw unpublished work", err)
	}
	if _, err = f.lane.BriefCitation(ctx, c, reader, ref); err == nil {
		t.Fatal("unpublished citation")
	}
	r, err := f.lane.ApproveBriefRelease(ctx, f.signer, cmd, f.key)
	if err != nil {
		t.Fatal(err)
	}
	s, err = f.lane.BriefSnapshot(ctx, c, reader)
	if err != nil || len(s.Releases) != 1 || len(s.Delivery[r.ID]) != 1 || s.Delivery[r.ID][reader] != "available" {
		t.Fatal("missing or unscoped history", err)
	}
	if ids := s.Releases[0].View.Audience.RecipientIDs; len(ids) != 1 || ids[0] != reader {
		t.Fatal("recipient list exposed")
	}
	if body, err := f.lane.BriefCitation(ctx, c, reader, ref); err != nil || body != "alpha" {
		t.Fatal("missing citation", err)
	}
	receipt := briefs.DeliveryReceipt{Channel: "portal", ReleaseID: r.ID, RecipientID: reader, Status: "unknown", IdempotencyKey: "first", At: r.IssuedAt}
	if f.lane.RecordCaseBriefDelivery(ctx, ledger.NewID(), f.signer, receipt) == nil {
		t.Fatal("foreign receipt")
	}
	if err := f.lane.RecordCaseBriefDelivery(ctx, c, f.signer, receipt); err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.Owner, "UPDATE brief_sources SET restricted=true WHERE source_id='alpha'")
	if _, err := f.lane.BriefCitation(ctx, c, reader, ref); err == nil {
		t.Fatal("revoked citation")
	}
	s, err = f.lane.BriefSnapshot(ctx, c, reader)
	if err != nil || len(s.Releases) != 0 {
		t.Fatal("revoked history", err)
	}
	mustExec(t, f.Owner, "UPDATE brief_audiences SET expires_at=clock_timestamp()")
	if _, err := f.API.ReviewBriefClaim(ledger.WithBriefAuthorization(ctx), f.actor, f.review(f.set.Claims[0], 4, "reject")); err == nil {
		t.Fatal("revoked assignment")
	}
}

func TestM7HTTPQueuePrivileges(t *testing.T) {
	f := releaseSetup(t)
	ctx := t.Context()
	if count(t, f.Owner, `SELECT count(*) FROM pg_proc WHERE pronamespace=current_schema()::regnamespace
 AND proname IN ('brief_access','brief_snapshot','brief_support','brief_queue','brief_invalidate')
 AND EXISTS(SELECT FROM unnest(proconfig) setting WHERE setting LIKE 'search_path=pg_catalog, %, pg_temp')
 AND NOT EXISTS(SELECT FROM aclexplode(coalesce(proacl,acldefault('f',proowner))) acl WHERE acl.grantee=0 AND acl.privilege_type='EXECUTE')
 AND has_function_privilege('fartex_brief_worker',oid,'execute')=(proname='brief_queue')
 AND has_function_privilege('fartex_api',oid,'execute')=(proname='brief_access')
 AND has_function_privilege('fartex_briefs',oid,'execute')=(proname<>'brief_invalidate')`) != 5 {
		t.Fatal("brief role or function grants")
	}
	cfg := f.Owner.Config().Copy()
	cfg.ConnConfig.RuntimeParams["role"] = "fartex_brief_worker"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := &ledger.DB{Pool: pool}
	refused(t, db, "raw authority", "SELECT brief_authority(NULL,NULL,NULL)")
	refused(t, db, "release", "INSERT INTO brief_releases DEFAULT VALUES")
	refused(t, db, "configure", "UPDATE brief_schedules SET config='{}'")
	s := briefs.Schedule{CaseID: f.set.CaseID, AudienceID: f.audience.ID, AudienceRevision: 1, RecipientIDs: f.audience.RecipientIDs,
		StartsAt: time.Now().UTC().Add(-time.Hour), FirstAfter: time.Second, Every: time.Hour, Enabled: true}
	if _, err := f.lane.ConfigureBriefSchedule(ctx, f.actor, s); err != nil {
		t.Fatal(err)
	}
	var redacted bool
	if err := db.QueryRow(ctx, `SELECT NOT (q ? 'key' OR q ? 'incarnation' OR q ? 'approver') AND
 q#>>'{record,claims,0,support,0,locator}'='redacted' AND jsonb_array_length(q#>'{record,claims}')=1
 FROM brief_queue($1,$2) q`, s.CaseID, s.AudienceID).Scan(&redacted); err != nil || !redacted {
		t.Fatal("queue projection", err)
	}
	slot, err := db.ClaimBriefUpdate(ctx, "fixture")
	if err != nil || slot == nil {
		t.Fatal("claim", err)
	}
	if err := db.CompleteBriefUpdate(ctx, "fixture", *slot, slot.View); err != nil {
		t.Fatal("complete", err)
	}
	if count(t, f.Owner, "SELECT count(*) FROM brief_releases") != 0 || count(t, f.Owner, "SELECT count(*) FROM case_events WHERE type='brief.invalidated' AND payload='{}'") == 0 {
		t.Fatal("draft issue or missing invalidation")
	}
}
