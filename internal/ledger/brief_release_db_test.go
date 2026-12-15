package ledger_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oguzhanf/fartex/internal/briefs"
	"github.com/oguzhanf/fartex/internal/ledger"
)

type releaseFixture struct {
	briefFixture
	lane     *ledger.DB
	signer   string
	key      []byte
	audience briefs.Audience
	record   briefs.Record
	view     briefs.ProductView
}

func releaseSetup(t *testing.T) releaseFixture {
	t.Helper()
	f := newBriefFixture(t)
	ctx := t.Context()
	c := f.set.CaseID
	signer, reader := ledger.NewID(), ledger.NewID()
	mustExec(t, f.Owner, "INSERT INTO operators(id,name) VALUES ($1,'signer'),($2,'reader')", signer, reader)
	a := briefs.Audience{ID: "team", Handling: "internal", Channel: "portal", Revision: 1, RecipientIDs: []string{signer, reader}}
	slices.Sort(a.RecipientIDs)
	key := bytes.Repeat([]byte{7}, 32)
	sum := sha256.Sum256(key)
	mustExec(t, f.Owner, `INSERT INTO brief_audiences(case_id,id,proposer,approver,recipients,topics,key_digest)
 VALUES ($1,'team',$2,$3,$4,'{impact,status}',$5)`, c, f.actor, signer, a.RecipientIDs, hex.EncodeToString(sum[:]))
	mustExec(t, f.Owner, `UPDATE brief_sources SET topic_key=CASE source_id WHEN 'alpha' THEN 'impact' ELSE 'status' END WHERE case_id=$1`, c)
	var keys []briefs.ClaimKey
	for i, topic := range []string{"impact", "status"} {
		f.set.Claims[i].TopicKey = topic
		keys = append(keys, briefs.ClaimKey{ID: f.set.Claims[i].ID, Revision: 1})
	}
	w, err := f.API.StageBriefCandidates(ctx, f.actor, f.set)
	if err != nil {
		t.Fatal(err)
	}
	for _, claim := range f.set.Claims {
		w, err = f.API.ReviewBriefClaim(ctx, f.actor, f.review(claim, w, "accept"))
		if err != nil {
			t.Fatal(err)
		}
	}
	rec, err := f.API.PromoteBriefRecord(ctx, f.actor, briefs.PromoteCommand{CaseID: c, ExpectedWorkRevision: w})
	if err != nil {
		t.Fatal(err)
	}
	v, err := briefs.Project(rec, "executive_briefing", a, keys, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := f.Owner.Config().Copy()
	cfg.ConnConfig.RuntimeParams["role"] = ledger.RoleBriefs
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	lane := &ledger.DB{Pool: pool}
	if count(t, lane, "SELECT count(*) FROM pg_roles WHERE rolname=current_user AND rolname='fartex_briefs' AND NOT rolcanlogin AND NOT rolsuper") != 1 {
		t.Fatal("wrong authority")
	}
	return releaseFixture{f, lane, signer, key, a, rec, v}
}

func (f releaseFixture) stage(t *testing.T) briefs.ApproveCommand {
	t.Helper()
	p, err := f.lane.StageBriefPreview(t.Context(), f.actor, briefs.StagePreviewCommand{View: f.view})
	if err != nil || p.BindingDigest == "" || len(p.Artifacts) != 1 {
		t.Fatal("stage", err)
	}
	return briefs.ApproveCommand{CaseID: f.set.CaseID, PreviewID: p.ID, ExpectedBindingDigest: p.BindingDigest, ExpectedVersion: p.Version}
}

func TestM7ReleaseLedgerFence(t *testing.T) {
	f := releaseSetup(t)
	ctx := t.Context()
	if count(t, f.Owner, `SELECT count(*) FROM pg_proc WHERE pronamespace=current_schema()::regnamespace AND proname='brief_authority'
 AND EXISTS(SELECT FROM unnest(proconfig) setting WHERE setting LIKE 'search_path=pg_catalog, %, pg_temp')
 AND NOT EXISTS(SELECT FROM aclexplode(coalesce(proacl,acldefault('f',proowner))) acl WHERE acl.grantee=0 AND acl.privilege_type='EXECUTE')
 AND has_function_privilege('fartex_briefs',oid,'execute') AND NOT has_function_privilege('fartex_api',oid,'execute')`) != 1 {
		t.Fatal("authority grants")
	}
	for _, db := range []*ledger.DB{f.API, f.Collector, f.Agents, f.Detect} {
		for _, table := range []string{"brief_audiences", "brief_previews", "brief_releases", "brief_visibility", "brief_delivery"} {
			if _, err := db.Exec(ctx, "INSERT INTO "+table+" DEFAULT VALUES"); !isBriefPermission(err) {
				t.Fatal("raw insert", table, err)
			}
			if _, err := db.Exec(ctx, "SELECT * FROM "+table); !isBriefPermission(err) {
				t.Fatal("raw read", table, err)
			}
		}
	}
	if _, err := f.lane.StageBriefPreview(ctx, f.actor, briefs.StagePreviewCommand{View: f.view, Artifacts: []briefs.Artifact{{Bytes: []byte("injected")}}}); err == nil {
		t.Fatal("forged bytes")
	}
	cmd := f.stage(t)
	f.view.Sections[0].Claims[0].ID = "fabricated"
	if _, err := f.lane.StageBriefPreview(ctx, f.actor, briefs.StagePreviewCommand{View: f.view}); err == nil {
		t.Fatal("forged claim")
	}
	deny := func(reason, actor string, key []byte) {
		t.Helper()
		if _, err := f.lane.ApproveBriefRelease(ctx, actor, cmd, key); err == nil {
			t.Fatal(reason)
		}
	}
	deny("self", f.actor, f.key)
	original := cmd
	var expired briefs.Preview
	if err := f.Owner.QueryRow(ctx, "SELECT preview FROM brief_previews WHERE id=$1", cmd.PreviewID).Scan(&expired); err != nil {
		t.Fatal(err)
	}
	expired.ID = ledger.NewID()
	expired.ExpiresAt = time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
	expired.BindingDigest = expired.Digest()
	mustExec(t, f.Owner, "INSERT INTO brief_previews SELECT $1,case_id,audience,$2,artifact FROM brief_previews WHERE id=$3", expired.ID, expired, cmd.PreviewID)
	cmd.PreviewID, cmd.ExpectedBindingDigest = expired.ID, expired.BindingDigest
	deny("expired preview", f.signer, f.key)
	cmd = original
	deny("unknown key", f.signer, bytes.Repeat([]byte{1}, 32))
	for _, pair := range [][2]string{
		{"UPDATE brief_sources SET withdrawn=true WHERE source_id='alpha'", "UPDATE brief_sources SET withdrawn=false"},
		{"UPDATE brief_sources SET readable=false", "UPDATE brief_sources SET readable=true"},
		{"UPDATE operators SET disabled_at=now() WHERE name='reader'", "UPDATE operators SET disabled_at=NULL"},
		{"UPDATE brief_audiences SET revision=2", "UPDATE brief_audiences SET revision=1"},
		{"UPDATE brief_audiences SET expires_at=now()", "UPDATE brief_audiences SET expires_at='infinity'"},
	} {
		mustExec(t, f.Owner, pair[0])
		deny(pair[0], f.signer, f.key)
		mustExec(t, f.Owner, pair[1])
	}
	mustExec(t, f.Owner, "CREATE TEMP TABLE omitted AS SELECT * FROM brief_sources WHERE source_id='alpha'")
	mustExec(t, f.Owner, "DELETE FROM brief_sources WHERE source_id='alpha'")
	deny("missing source", f.signer, f.key)
	mustExec(t, f.Owner, "INSERT INTO brief_sources SELECT * FROM omitted")
	tx, err := f.Owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT brief_command($1,$2,'review',$3)", cmd.CaseID, f.actor, f.review(f.set.Claims[0], 4, "reject")); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := f.lane.ApproveBriefRelease(ctx, f.signer, cmd, f.key); done <- err }()
	select {
	case <-done:
		t.Fatal("passed held case lock")
	case <-time.After(30 * time.Millisecond):
	}
	if tx.Commit(ctx) != nil || <-done == nil || count(t, f.Owner, "SELECT count(*) FROM brief_releases") != 0 {
		t.Fatal("stale review")
	}
}

func TestM7ReleaseAuditIdempotency(t *testing.T) {
	f := releaseSetup(t)
	ctx := t.Context()
	cmd := f.stage(t)
	result := make(chan briefs.Release, 2)
	for range 2 {
		go func() {
			r, err := f.lane.ApproveBriefRelease(ctx, f.signer, cmd, f.key)
			if err != nil {
				t.Error(err)
			}
			result <- r
		}()
	}
	r := <-result
	if r.ID == "" || r.ID != (<-result).ID || r.ApproverID != f.signer || r.Version != 1 || len(r.Artifacts) != 1 {
		t.Fatal("retry")
	}
	cmd.ExpectedBindingDigest = hashOf("different")
	if _, err := f.lane.ApproveBriefRelease(ctx, f.signer, cmd, f.key); err == nil {
		t.Fatal("changed retry")
	}
	for q, n := range map[string]int{"brief_releases": 1, "brief_visibility": 2, "audit_log WHERE action='brief.issue'": 1, "case_events WHERE type='brief.issued'": 1} {
		if count(t, f.Owner, "SELECT count(*) FROM "+q) != n {
			t.Fatal(q)
		}
	}
	if count(t, f.Owner, `SELECT count(*) FROM audit_log WHERE action='brief.issue'
 AND detail->>'release_id'=$1 AND detail->>'channel'='portal' AND length(detail->>'audience_digest')=64
 AND NOT detail ? 'audience' AND NOT detail ? 'recipient_ids'`, r.ID) != 1 {
		t.Fatal("unscoped issue audit")
	}
	reader := f.audience.RecipientIDs[0]
	receipt := briefs.DeliveryReceipt{ReleaseID: r.ID, RecipientID: reader, Channel: "portal", Status: "unknown", IdempotencyKey: "one"}
	for range 2 {
		if err := f.lane.RecordBriefDelivery(ctx, f.signer, receipt); err != nil {
			t.Fatal(err)
		}
	}
	receipt.Status = "unavailable"
	if f.lane.RecordBriefDelivery(ctx, f.signer, receipt) == nil || count(t, f.Owner, "SELECT count(*) FROM brief_delivery WHERE status='unknown'") != 1 {
		t.Fatal("ambiguous delivery")
	}
	if _, err := f.lane.ReadIssuedBriefFile(ctx, cmd.CaseID, r.ID, f.actor, "txt"); err == nil {
		t.Fatal("not a recipient")
	}
	file, err := f.lane.ReadIssuedBriefFile(ctx, cmd.CaseID, r.ID, reader, "txt")
	if err != nil || file.Ref != r.Artifacts[0] || len(file.Bytes) == 0 {
		t.Fatal("download", err)
	}
	var staged briefs.Artifact
	if err = f.Owner.QueryRow(ctx, "SELECT artifact FROM brief_previews WHERE id=$1", cmd.PreviewID).Scan(&staged); err != nil || !bytes.Equal(staged.Bytes, file.Bytes) || !file.Intact() || !bytes.Contains(file.Bytes, []byte("Version 1")) {
		t.Fatal("issued bytes", err)
	}
	file.Bytes[0] ^= 1
	again, err := f.lane.ReadIssuedBriefFile(ctx, cmd.CaseID, r.ID, reader, "txt")
	if err != nil || !bytes.Equal(again.Bytes, staged.Bytes) || file.Intact() {
		t.Fatal("artifact reuse")
	}
	mustExec(t, f.Owner, "UPDATE brief_audiences SET recipients=array_remove(recipients,$1)", reader)
	if _, err = f.lane.ReadIssuedBriefFile(ctx, cmd.CaseID, r.ID, reader, "txt"); err == nil {
		t.Fatal("removed recipient")
	}
	mustExec(t, f.Owner, "UPDATE brief_audiences SET recipients=$1", f.audience.RecipientIDs)
	mustExec(t, f.Owner, "UPDATE brief_sources SET restricted=true")
	if _, err = f.lane.ReadIssuedBriefFile(ctx, cmd.CaseID, r.ID, reader, "txt"); err == nil {
		t.Fatal("revoked")
	}
}
