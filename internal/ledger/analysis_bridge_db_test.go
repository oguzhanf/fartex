package ledger_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

const putPolicy = `SELECT analysis_policy_set($1,$2,$3::text[],$4::text[]::uuid[])`
const backfillPolicy = `SELECT analysis_policy_backfill($1,$2,$3::text[]::uuid[])`

func TestAnalysisBridgePolicy(t *testing.T) {
	ctx := t.Context()
	db := ledgertest.OpenUnmigrated(t)
	if _, err := ledger.MigrateTo(ctx, db.Pool, 26); err != nil {
		t.Fatal(err)
	}
	c, owner := queueCase(t, db, "owner")
	other, outsider := queueCase(t, db, "outsider")
	upload := func(id string) string {
		t.Helper()
		item, created, err := db.AddEvidence(ctx, id, ledger.EvidenceMeta{
			Kind: "file", OriginalName: "upload.txt", Source: []byte(`{"type":"upload"}`), Actor: "owner",
		}, hashOf(ledger.NewID()), 12)
		if err != nil || !created {
			t.Fatalf("custody commit: %v, %v", created, err)
		}
		return item.ID
	}
	removeWriters := fixtureAppendFunctions(t, db)
	old := upload(c)
	removeWriters()
	mustExec(t, db, "INSERT INTO analysis_sources(case_id,evidence_id) VALUES ($1,$2)", c, old)
	mustExec(t, db, "INSERT INTO analysis_readers VALUES ($1,$2,$3)", c, old, owner)
	mustExec(t, db, "SELECT analysis_reconcile(1,$1,$2)", c, old)
	stale := queueClaim(t, db, true, 8<<30)
	if stale == nil {
		t.Fatal("expected pre-upgrade manual lease")
	}
	latest, versionErr := ledger.LatestSchemaVersion()
	if versionErr != nil {
		t.Fatal(versionErr)
	}
	if n, err := ledger.Migrate(ctx, db.Pool); err != nil || n != latest-26 {
		t.Fatalf("upgrade from 26 = %d, %v; want %d migrations", n, err, latest-26)
	}
	if want, got := bridgeSchemaDump(t, ledgertest.Open(t)), bridgeSchemaDump(t, db); want != got {
		t.Fatalf("fresh and populated upgrade DDL differ:\n%s", firstDifference(want, got))
	}
	if queueRenew(t, db, *stale) != nil || count(t, db, "SELECT count(*) FROM analysis_readers") != 0 {
		t.Fatal("pre-policy permissions survived upgrade")
	}
	api := ledgertest.RolesFor(t, db).API
	otherID := upload(other)
	unapproved := upload(c)
	mustExec(t, db, "INSERT INTO analysis_sources(case_id,evidence_id) VALUES ($1,$2)", c, unapproved)
	refused(t, api, "manual grant without policy", "SELECT analysis_admit($1,$2,'analysis.normalize','unapproved',12)", c, unapproved)
	sources, readers := []string{"upload"}, []string{owner}
	refused(t, api, "wrong owner", putPolicy, c, outsider, sources, readers)
	refused(t, api, "wrong case", backfillPolicy, other, owner, []string{otherID})
	refusedWith(t, api, "unknown source", "22023", putPolicy, c, owner, []string{"*"}, readers)
	refusedWith(t, api, "outsider", "22023", putPolicy, c, owner, sources, []string{outsider})
	mustExec(t, api, putPolicy, c, owner, sources, readers)
	refusedWith(t, api, "cross-case batch", "22023", backfillPolicy, c, owner, []string{old, otherID})
	if count(t, db, "SELECT count(*) FROM analysis_sources WHERE enabled") != 0 {
		t.Fatal("prior custody acquired a grant without explicit approval")
	}
	fresh := upload(c)
	if count(t, db, "SELECT count(*) FROM analysis_readers WHERE case_id=$1 AND actor_id=$2 AND evidence_id=$3", c, owner, fresh) != 1 {
		t.Fatal("custody commit omitted policy grant")
	}
	mustExec(t, api, backfillPolicy, c, owner, []string{old})
	if count(t, db, "SELECT count(*) FROM analysis_readers WHERE case_id=$1 AND actor_id=$2", c, owner) != 2 ||
		count(t, db, "SELECT count(*) FROM audit_log WHERE actor=$1 AND detail->>'case_id'=$2 AND action IN ('analysis.policy.set','analysis.policy.backfill')", owner, c) != 2 {
		t.Fatal("backfill or audit missing")
	}
	mustExec(t, db, "SELECT analysis_reconcile(32,NULL,NULL)")
	lease := queueClaim(t, db, true, 8<<30)
	if lease == nil || queueProgressFor(t, api, c, owner).Active != 1 {
		t.Fatal("expected active processing")
	}
	mustExec(t, api, putPolicy, c, owner, sources, []string{})
	if queueProgressFor(t, api, c, owner).Active != 0 || queueRenew(t, db, *lease) == nil {
		t.Fatal("reader withdrawal should hide progress while preserving processing")
	}
	// Keep revocation uncommitted until the custody transaction actually
	// blocks behind it. This avoids relying on goroutine scheduling or sleeps.
	tx, err := api.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, putPolicy, c, owner, []string{}, []string{}); err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := db.AddEvidence(wait, c, ledger.EvidenceMeta{Kind: "file", OriginalName: "concurrent.txt",
			Source: []byte(`{"type":"upload"}`), Actor: "owner"}, hashOf("concurrent"), 10)
		done <- err
	}()
	for {
		var blocked bool
		if err := tx.QueryRow(wait, `SELECT EXISTS (SELECT FROM pg_locks
			WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("custody bypassed in-flight revocation: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("concurrent custody failed: %v", err)
	}
	upload(c)
	mustExec(t, api, putPolicy, c, owner, sources, readers)
	if queueRenew(t, db, *lease) != nil || queueClaim(t, db, true, 8<<30) != nil ||
		count(t, db, "SELECT count(*) FROM analysis_sources WHERE enabled") != 0 ||
		count(t, db, "SELECT count(*) FROM analysis_readers") != 0 {
		t.Fatal("source withdrawal left live or resurrected work")
	}
	mustExec(t, api, backfillPolicy, c, owner, []string{lease.EvidenceID})
	next := queueClaim(t, db, true, 8<<30)
	if next == nil || next.JobID == lease.JobID || next.EvidenceID != lease.EvidenceID || queueRenew(t, db, *lease) != nil {
		t.Fatal("explicit reapproval must create new work without reviving stale leases")
	}
}

func TestAnalysisBridgeBrokered(t *testing.T) {
	ctx := t.Context()
	f := newBrokeredFixture(t)
	db, api := f.roles.Owner, f.roles.API
	c, owner := f.scope.CaseID, f.requester.ID
	f.scope.Target.ProfileID = "brokered:linux-ssh"
	mustExec(t, db, `INSERT INTO reach_targets(case_id,target_id,profile_id,authority)
		SELECT case_id,target_id,$1,jsonb_set(authority,'{scope,target,profile_id}',to_jsonb($1::text)) FROM reach_targets`, f.scope.Target.ProfileID)
	mustExec(t, db, `INSERT INTO reach_memberships(case_id,target_id,profile_id,actor_id,revision,can_request,can_approve,operation)
		SELECT case_id,target_id,$1,actor_id,revision,can_request,can_approve,operation FROM reach_memberships`, f.scope.Target.ProfileID)
	a, _ := f.start(t)
	o := testBrokeredObject(a, "journal")
	f.reserve(t, a, o.Size)
	mustExec(t, api, putPolicy, c, owner, []string{"ssh"}, []string{owner})
	record := f.sign(t, a, &o, "received")
	f.commit(t, a, record)
	f.commit(t, a, record)
	var id string
	if err := db.QueryRow(ctx, "SELECT id::text FROM brokered_objects").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if count(t, db, "SELECT count(*) FROM evidence") != 0 || count(t, db, "SELECT count(*) FROM custody_events") != 0 ||
		count(t, db, "SELECT count(*) FROM brokered_objects") != 1 || count(t, db, "SELECT count(*) FROM analysis_sources WHERE evidence_id=$1", id) != 1 {
		t.Fatal("expected a single brokered custody identity")
	}
	mustExec(t, f.custodyDB, "SELECT analysis_reconcile_brokered($1,$2,$3)", c, a.Execution.CollectionID, o.SHA256)
	normalizer := lakeRole(t, f.roles, ledger.RoleNormalizer)
	scanner := lakeRole(t, f.roles, ledger.RoleScanner)
	for _, role := range []*ledger.DB{normalizer, scanner, api} {
		refused(t, role, "private original projection", "SELECT * FROM analysis_originals")
		refused(t, role, "write policy table", "DELETE FROM analysis_policies")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	lake := lakeFixture{roles: f.roles, normalizer: normalizer, root: root, caseID: c, evidenceID: id, actorID: owner, sha: o.SHA256, size: o.Size}
	lease := lake.claim(t)
	var source struct {
		Brokered                                    bool
		ObjectID, SHA256, Profile, Format, SourceID string
	}
	const workSource = `SELECT analysis_work_source($1,$2,$3,$4,$5,$6,$7)`
	if err := normalizer.QueryRow(ctx, workSource, lease.JobID, c, id, lease.Kind, lease.Worker, lease.Revision, lease.Generation).Scan(&source); err != nil ||
		!source.Brokered || source.ObjectID != id || source.SHA256 != o.SHA256 || source.Profile != f.scope.Target.ProfileID ||
		source.Format != "journal.export" || source.SourceID != a.Scope.Target.Source {
		t.Fatalf("unexpected worker source: %+v, %v", source, err)
	}
	var denied *string
	if err := normalizer.QueryRow(ctx, workSource, lease.JobID, ledger.NewID(), id, lease.Kind, lease.Worker, lease.Revision, lease.Generation).Scan(&denied); err != nil || denied != nil {
		t.Fatalf("out-of-case source read: %v, %v", denied, err)
	}
	segment := lake.seal(t, lake.spec(lease, "brokered", 0), "offset:0")
	coverage := analysis.Coverage{Parsed: 1}
	if err := normalizer.PublishSegment(lake.ctx(t), lease, segment, coverage); err != nil {
		t.Fatal(err)
	}
	if err := normalizer.ActivateLakeGeneration(lake.ctx(t), lease, "brokered", coverage); err != nil {
		t.Fatal(err)
	}
	snapshot, err := api.QuerySnapshot(ctx, c, owner, analysis.Query{Limit: 10})
	if err != nil || len(snapshot.Generations) != 1 {
		t.Fatalf("brokered generation missing: %+v, %v", snapshot, err)
	}
	scan, err := scanner.ClaimAnalysis(ctx, analysis.KindScan, "scanner", lakeHealthy(ctx))
	if err != nil || scan == nil || scan.EvidenceID != id {
		t.Fatalf("scan claim: %+v, %v", scan, err)
	}
	ref := analysis.RawRef{CaseID: c, EvidenceID: id, SHA256: o.SHA256, Size: o.Size, Format: "journal.export", Locator: "offset:0"}
	const yaraDigest = "593fd7512a2585350da0c4567ed4ae0b424c75dcd7a6105692de942668e9a76e"
	match := analysis.FindingMatch{RuleID: "fartex_m3_fixture", RuleVersion: "1", Engine: analysis.EngineYARA, EngineVersion: "1.25.0",
		RuleDigest: yaraDigest, PackDigest: yaraDigest, Authors: []string{"fartex contributors"},
		Ref: ref, EventID: analysis.EventID(ref), FileOffsets: []analysis.FileMatchOffset{{Offset: 0, Length: 1}}}
	if err := scanner.AddLakeMatches(ctx, *scan, []analysis.FindingMatch{match}); err != nil {
		t.Fatal(err)
	}
	if got, _, err := api.FindCaseLakeOccurrences(ctx, c, owner, 0, 10); err != nil || len(got) != 1 || got[0].EvidenceID != id {
		t.Fatalf("missing detection: %+v, %v", got, err)
	}
	// Revoking read access must cover already published data, independently of
	// the processing grant. A later restriction blocks all old and new work.
	mustExec(t, api, putPolicy, c, owner, []string{"ssh"}, []string{})
	lake.hidden(t, owner, "")
	mustExec(t, api, putPolicy, c, owner, []string{"ssh"}, []string{owner})
	mustExec(t, db, "INSERT INTO brokered_download_permissions VALUES ($1,$2,$3,$4)", c, f.scope.Target.ID, f.scope.Target.ProfileID, owner)
	if _, err := api.BrokeredDownload(ctx, c, owner, id, false); err != nil {
		t.Fatalf("authorized ordinary download: %v", err)
	}
	sealed := testBrokeredObject(a, "state")
	sealed.Restricted = &evidence.RestrictedReceipt{ID: sealed.SHA256, SHA256: sealed.SHA256, Size: sealed.Size}
	f.reserve(t, a, sealed.Size)
	f.commit(t, a, f.sign(t, a, &sealed, "received"))
	var sealedID string
	if err := db.QueryRow(ctx, "SELECT id::text FROM brokered_objects WHERE object_key='state'").Scan(&sealedID); err != nil {
		t.Fatal(err)
	}
	if count(t, db, "SELECT count(*) FROM analysis_custody WHERE object_id=$1", sealedID) != 0 ||
		count(t, db, "SELECT count(*) FROM analysis_sources WHERE evidence_id=$1", sealedID) != 0 {
		t.Fatal("restricted object acquired an analysis identity")
	}
	for _, object := range []string{id, sealedID} {
		if _, err := api.BrokeredDownload(ctx, c, owner, object, true); !errors.Is(err, ledger.ErrNotFound) {
			t.Fatalf("restricted download: %v", err)
		}
		refusedWith(t, api, "restricted backfill", "22023", backfillPolicy, c, owner, []string{object})
	}
	lake.hidden(t, owner, "")
	if err := scanner.QueryRow(ctx, workSource, scan.JobID, c, id, scan.Kind, scan.Worker, scan.Revision, scan.Generation).Scan(&denied); err != nil || denied != nil {
		t.Fatalf("restricted source read: %v, %v", denied, err)
	}
	if err := scanner.AddLakeMatches(ctx, *scan, nil); !errors.Is(err, ledger.ErrLeaseLost) {
		t.Fatalf("restricted scan: %v", err)
	}
	if got, _, err := api.FindCaseLakeOccurrences(ctx, c, owner, 0, 10); err != nil || len(got) != 0 {
		t.Fatalf("restricted detections visible: %+v, %v", got, err)
	}
}
