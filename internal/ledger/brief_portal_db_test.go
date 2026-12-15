package ledger_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oguzhanf/fartex/internal/briefs"
	"github.com/oguzhanf/fartex/internal/ledger"
)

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
