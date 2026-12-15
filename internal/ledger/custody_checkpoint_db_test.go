package ledger_test

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestM8CustodyCheckpointExcludesRestrictedAliases(t *testing.T) {
	f := ledgertest.OpenRoles(t)
	c, actor := queueCase(t, f.Owner, "mixed")
	ctx := t.Context()
	scope := ledger.CustodyScope{Deployment: "fixture", CaseID: c, OperatorID: actor, PolicyDigest: hashOf("policy")}
	mustExec(t, f.Owner, `INSERT INTO custody_grants(deployment,case_id,operator_id,policy_digest,expires_at)
		VALUES ($1,$2,$3,$4,now()+interval '1 hour')`, scope.Deployment, c, actor, scope.PolicyDigest)
	put := func(name string) ledger.EvidenceItem {
		t.Helper()
		item, _, err := f.Owner.AddEvidence(ctx, c, ledger.EvidenceMeta{Kind: "file", Actor: "fixture",
			OriginalName: name, Source: []byte(`{"type":"upload"}`)}, hashOf(name), 12)
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	ordinary, hidden := put("ordinary"), put("hidden")
	ledgertest.GrantUpload(t, f.Owner, c, hidden.ID)
	job, err := queueAdmit(ctx, f.API, c, hidden.ID, "v1", 12)
	if err != nil || job.JobID == "" {
		t.Fatal("admit", err)
	}
	restricted := ledger.NewID()
	mustExec(t, f.Owner, `INSERT INTO brokered_artifacts(id,case_id,sha256,size_bytes,restricted)
		VALUES ($1,$2,$3,12,true),(gen_random_uuid(),$2,$4,12,true)`, restricted, c, hidden.SHA256, hashOf("brokered-only"))
	snap, err := f.Owner.CustodyCheckpoint(ctx, scope)
	if err != nil || len(snap.Originals) != 1 || snap.Originals[0].ID != ordinary.ID ||
		len(snap.Gaps) != 1 || snap.Gaps[0] != "restricted-excluded" || !snap.Holds || !snap.PendingRecovery {
		t.Fatal("mixed case must retain ordinary evidence and a single opaque exclusion", err)
	}
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{restricted, hidden.ID, hidden.SHA256, job.JobID, hashOf("brokered-only")} {
		if bytes.Contains(data, []byte(forbidden)) {
			t.Fatal("restricted reference escaped checkpoint")
		}
	}
}

func TestM8CustodyCheckpointFencesCutoffAndScope(t *testing.T) {
	f := releaseSetup(t)
	db, c := f.Owner, f.set.CaseID
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	release, err := f.lane.ApproveBriefRelease(ctx, f.signer, f.stage(t), f.key)
	if err != nil {
		t.Fatal(err)
	}
	scope := ledger.CustodyScope{Deployment: "fixture", CaseID: c, OperatorID: f.actor, PolicyDigest: hashOf("policy")}
	mustExec(t, db, `INSERT INTO custody_grants(deployment,case_id,operator_id,policy_digest,expires_at,holds,pending_recovery)
		VALUES ($1,$2,$3,$4,now()+interval '1 hour',true,true)`, scope.Deployment, c, f.actor, scope.PolicyDigest)
	upload := func(caseID, name string) ledger.EvidenceItem {
		t.Helper()
		item, created, err := db.AddEvidence(ctx, caseID, ledger.EvidenceMeta{Kind: "file", Actor: "fixture",
			OriginalName: name, Source: []byte(`{"type":"upload"}`)}, hashOf(name), 12)
		if err != nil || !created {
			t.Fatal("upload", err)
		}
		return item
	}
	original := upload(c, "original")
	ledgertest.GrantUpload(t, db, c, original.ID)
	if _, err := queueAdmit(ctx, f.API, c, original.ID, "v1", 12); err != nil {
		t.Fatal(err)
	}
	lease := queueClaim(t, db, true, 8<<30)
	if lease == nil {
		t.Fatal("expected live lease")
	}
	foreign, _ := queueCase(t, db, "foreign-case")
	upload(foreign, "foreign")
	wrong := scope
	wrong.CaseID = foreign
	if denied, err := db.CustodyCheckpoint(ctx, wrong); err == nil || denied.Watermark != 0 || len(denied.Originals) != 0 {
		t.Fatal("checkpoint exposed an unauthorized case")
	}
	if _, err := f.API.CustodyCheckpoint(ctx, scope); err == nil {
		t.Fatal("ordinary case access granted export")
	}

	// Keep the last authorized batch uncommitted until the checkpoint is
	// waiting on its case lock. Observe the stale worker queued behind it.
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT id FROM cases WHERE id=$1 FOR UPDATE", c); err != nil {
		t.Fatal(err)
	}
	var watermark int64
	if err := tx.QueryRow(ctx, `INSERT INTO case_events(case_id,type,payload) VALUES ($1,'batch.commit','{}') RETURNING id`, c).Scan(&watermark); err != nil {
		t.Fatal(err)
	}
	var snap ledger.CustodySnapshot
	done := make(chan error, 1)
	go func() {
		var err error
		snap, err = db.CustodyCheckpoint(ctx, scope)
		done <- err
	}()
	waitBlocked := func(pid int32) int32 {
		t.Helper()
		for {
			var waiting int32
			if err := tx.QueryRow(ctx, `SELECT coalesce(max(pid),0) FROM pg_locks
				WHERE NOT granted AND $1=ANY(pg_blocking_pids(pid))`, pid).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting != 0 {
				return waiting
			}
			select {
			case err := <-done:
				t.Fatalf("checkpoint did not wait for authorized commit: %v", err)
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	blocked := waitBlocked(int32(tx.Conn().PgConn().PID()))
	stale := make(chan error, 1)
	var accepted bool
	go func() {
		stale <- db.QueryRow(ctx, `SELECT analysis_finish($1,$2,$3,$4,$5,$6,$7,'covered','',NULL)`,
			lease.JobID, c, original.ID, lease.Kind, lease.Worker, lease.Revision, lease.Generation).Scan(&accepted)
	}()
	waitBlocked(blocked)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-stale; err != nil || accepted {
		t.Fatal("stale worker committed across cutoff", err)
	}
	upload(c, "after-cutoff")
	if snap.CustodyScope != scope || snap.Watermark != watermark || snap.Cutoff.IsZero() || len(snap.Checkpoint) != 64 ||
		!snap.Holds || !snap.PendingRecovery || len(snap.Gaps) == 0 {
		t.Fatal("checkpoint lost the committed authorized watermark, gaps or retention state")
	}
	if len(snap.Originals) != 1 || snap.Originals[0].ID != original.ID || snap.Originals[0].SHA256 != original.SHA256 ||
		len(snap.Originals[0].CustodyHash) != 64 || snap.Originals[0].SizeBytes != 12 {
		t.Fatal("checkpoint omitted authorized evidence or included foreign or later evidence")
	}
	if len(snap.Briefs) != 1 || snap.Briefs[0].ID != release.ID || snap.Briefs[0].Version != release.Version ||
		snap.Briefs[0].BindingDigest != release.BindingDigest || snap.Briefs[0].ByteDigest != release.Artifacts[0].ByteDigest {
		t.Fatal("checkpoint lost the released brief binding")
	}
}
