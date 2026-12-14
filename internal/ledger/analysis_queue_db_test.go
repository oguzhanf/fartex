package ledger_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

const normalizeKind = "analysis.normalize"

type queueAdmission struct {
	State   string
	JobID   string
	Reason  string
	RetryAt *time.Time
}

type queueLease struct {
	JobID, CaseID, EvidenceID, Kind, Worker, Revision string
	Generation                                        int64
	ExpiresAt                                         time.Time
}

type queueProgress struct {
	Pending, Deferred, Active, Failed, Covered    int64
	OldestPendingAt, LastCoveredAt, InvalidatedAt *time.Time
	Reasons                                       []string
}

func queueCase(t *testing.T, db *ledger.DB, name string) (string, string) {
	t.Helper()
	actor, id := ledger.NewID(), ledger.NewID()
	mustExec(t, db, `INSERT INTO operators(id,name) VALUES ($1,$2)`, actor, name)
	mustExec(t, db, `INSERT INTO cases(id,ref,title,created_by) VALUES ($1,$2,'fixture',$3)`, id, id, actor)
	return id, actor
}

func queueEvidence(t *testing.T, db *ledger.DB, caseID string, actor string) string {
	t.Helper()
	id := ledger.NewID()
	mustExec(t, db, `INSERT INTO evidence(id,case_id,sha256,size_bytes,kind,original_name,source,stored_at,added_by)
		VALUES ($1,$2,$3,12,'file','fixture','{}','fixture','fixture')`, id, caseID, hashOf(id))
	mustExec(t, db, `INSERT INTO analysis_sources(case_id,evidence_id) VALUES ($1,$2)`, caseID, id)
	mustExec(t, db, `INSERT INTO analysis_readers(case_id,evidence_id,actor_id) VALUES ($1,$2,$3)`, caseID, id, actor)
	return id
}

func queueAdmit(ctx context.Context, db *ledger.DB, caseID, evidenceID, version string, bytes int64) (queueAdmission, error) {
	var out queueAdmission
	err := db.QueryRow(ctx, `SELECT analysis_admit($1,$2,$3,$4,$5)`,
		caseID, evidenceID, normalizeKind, version, bytes).Scan(&out)
	return out, err
}

func queueClaim(t *testing.T, db *ledger.DB, healthy bool, free int64) *queueLease {
	t.Helper()
	var out *queueLease
	if err := db.QueryRow(t.Context(), `SELECT analysis_claim($1,'fixture-worker',$2,0,$3)`,
		normalizeKind, free, healthy).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func queueFinish(t *testing.T, db *ledger.DB, lease queueLease, state, reason string, retry *time.Time) bool {
	t.Helper()
	var ok bool
	err := db.QueryRow(t.Context(), `SELECT analysis_finish($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		lease.JobID, lease.CaseID, lease.EvidenceID, lease.Kind, lease.Worker, lease.Revision, lease.Generation,
		state, reason, retry).Scan(&ok)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func queueRenew(t *testing.T, db *ledger.DB, lease queueLease) *time.Time {
	t.Helper()
	var until *time.Time
	err := db.QueryRow(t.Context(), `SELECT analysis_renew($1,$2,$3,$4,$5,$6,$7)`,
		lease.JobID, lease.CaseID, lease.EvidenceID, lease.Kind, lease.Worker, lease.Revision, lease.Generation).Scan(&until)
	if err != nil {
		t.Fatal(err)
	}
	return until
}

func queueProgressFor(t *testing.T, db *ledger.DB, caseID, actor string) *queueProgress {
	t.Helper()
	var out *queueProgress
	if err := db.QueryRow(t.Context(), `SELECT analysis_progress($1,$2)`, caseID, actor).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestM3AdmissionAtomic(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	owner, api := roles.Owner, roles.API
	mustExec(t, owner, `UPDATE analysis_queue_limits SET case_jobs=2, global_jobs=3,
		max_revisions=2, case_evidence=4, global_evidence=9`)
	a, actorA := queueCase(t, owner, "fixture-a")
	b, actorB := queueCase(t, owner, "fixture-b")
	for _, stage := range []struct {
		caseID, actor          string
		wantJobs, wantDeferred int
	}{
		{a, actorA, 2, 2},
		{b, actorB, 1, 3},
	} {
		ids := make([]string, 4)
		for i := range ids {
			ids[i] = queueEvidence(t, owner, stage.caseID, stage.actor)
		}
		begin := make(chan struct{})
		var writers sync.WaitGroup
		for _, id := range ids {
			for range 3 {
				writers.Go(func() {
					<-begin
					if out, err := queueAdmit(t.Context(), api, stage.caseID, id, "v1", 12); err != nil || (out.State != "admitted" && out.State != "deferred") {
						t.Errorf("admission = %+v, %v", out, err)
					}
				})
			}
		}
		close(begin)
		writers.Wait()
		if got := count(t, owner, `SELECT count(*) FROM analysis_intents WHERE case_id=$1 AND job_id IS NOT NULL`, stage.caseID); got != stage.wantJobs {
			t.Errorf("case admitted %d jobs, want %d", got, stage.wantJobs)
		}
		if got := count(t, owner, `SELECT count(*) FROM analysis_intents WHERE case_id=$1 AND job_id IS NULL`, stage.caseID); got != stage.wantDeferred {
			t.Errorf("case deferred %d intents, want %d", got, stage.wantDeferred)
		}
	}

	var before queueAdmission
	if err := api.QueryRow(t.Context(), `SELECT analysis_check_intake($1,12,8589934592,0,true)`, a).Scan(&before); err != nil || before.State != "rejected" || before.Reason != "evidence_capacity" {
		t.Errorf("pre-upload quota = %+v, %v", before, err)
	}
	if err := api.QueryRow(t.Context(), `SELECT analysis_check_intake($1,12,512,0,true)`, a).Scan(&before); err != nil || before.State != "rejected" || before.Reason != "storage_pressure" {
		t.Errorf("pre-upload disk reserve = %+v, %v", before, err)
	}
	if got := count(t, owner, `SELECT count(*) FROM analysis_intents`); got != 8 {
		t.Errorf("%d durable intents, want eight after duplicated admission and rejection", got)
	}
	first := queueClaim(t, owner, true, 8<<30)
	second := queueClaim(t, owner, true, 8<<30)
	if first == nil || second == nil || first.CaseID == second.CaseID {
		t.Fatalf("claim fairness = %+v, %+v", first, second)
	}
	if !queueFinish(t, owner, *first, "covered", "", nil) || !queueFinish(t, owner, *second, "covered", "", nil) {
		t.Fatal("current attempts could not finish")
	}
	if got := count(t, owner, `SELECT count(*) FROM analysis_intents WHERE job_id IS NULL`); got != 3 {
		t.Errorf("finish left %d deferred intents, want three after redispatch", got)
	}
	if _, err := queueAdmit(t.Context(), api, first.CaseID, first.EvidenceID, "v2", 12); err != nil {
		t.Fatal(err)
	}
	if _, err := queueAdmit(t.Context(), api, first.CaseID, first.EvidenceID, "v3", 12); err == nil {
		t.Fatal("third case revision was accepted")
	}
	t.Run("byte_and_original_capacity", func(t *testing.T) {
		roles := ledgertest.OpenRoles(t)
		owner, api := roles.Owner, roles.API
		mustExec(t, owner, `UPDATE analysis_queue_limits SET case_evidence=8,global_evidence=8,
			case_job_bytes=20,global_job_bytes=30`)
		a, actorA := queueCase(t, owner, "fixture-a")
		b, actorB := queueCase(t, owner, "fixture-b")
		c, actorC := queueCase(t, owner, "fixture-c")
		for _, stage := range []struct{ caseID, actor, state string }{
			{a, actorA, "admitted"}, {a, actorA, "deferred"},
			{b, actorB, "admitted"}, {c, actorC, "deferred"},
		} {
			id := queueEvidence(t, owner, stage.caseID, stage.actor)
			// Even a low estimate must reserve at least the 12-byte original.
			work := analysis.WorkSpec{CaseID: stage.caseID, EvidenceID: id, Kind: analysis.KindNormalize, Revision: "v1", EstimatedBytes: 1}
			if out, err := api.AdmitAnalysis(t.Context(), work); err != nil || out.State != stage.state {
				t.Fatalf("byte-capped admission = %+v, %v, want %s", out, err, stage.state)
			}
		}
		mustExec(t, owner, `UPDATE analysis_queue_limits SET case_evidence=4,global_evidence=4`)
		pressure := analysis.StoragePressure(8<<30, 16<<30, analysis.DefaultFreeSpacePercent)
		if out, err := api.CheckAnalysisIntake(t.Context(), c, 12, pressure); err != nil || out.Reason != "evidence_capacity" {
			t.Fatalf("pre-upload global original quota = %+v, %v", out, err)
		}
		id := queueEvidence(t, owner, c, actorC)
		if out, err := queueAdmit(t.Context(), api, c, id, "v1", 12); err != nil || out.Reason != "evidence_capacity" {
			t.Fatalf("global original quota = %+v, %v", out, err)
		}
	})
}

func TestM3LeaseFence(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	owner := roles.Owner
	mustExec(t, owner, `UPDATE analysis_queue_limits SET max_attempts=2`)
	caseID, actor := queueCase(t, owner, "fixture-a")
	evidence := queueEvidence(t, owner, caseID, actor)
	if _, err := queueAdmit(t.Context(), roles.API, caseID, evidence, "v1", 12); err != nil {
		t.Fatal(err)
	}
	first := queueClaim(t, owner, true, 8<<30)
	if first == nil {
		t.Fatal("no first lease")
	}
	expire := func() {
		mustExec(t, owner, `UPDATE jobs SET analysis_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, first.JobID)
	}
	expire()
	if queueRenew(t, owner, *first) != nil {
		t.Error("expired attempt could renew before replacement")
	}
	if queueFinish(t, owner, *first, "covered", "", nil) {
		t.Error("expired attempt could finish before replacement")
	}
	second := queueClaim(t, owner, true, 8<<30)
	if second == nil || second.JobID != first.JobID || second.Worker != first.Worker || second.Generation <= first.Generation {
		t.Fatalf("same-name reclaim = %+v, want a fresh generation for %+v", second, first)
	}
	if queueRenew(t, owner, *first) != nil {
		t.Error("stale generation could renew")
	}
	if queueFinish(t, owner, *first, "covered", "", nil) {
		t.Error("stale generation could finish")
	}
	for _, change := range []struct {
		name  string
		apply func(*queueLease)
	}{
		{"worker", func(l *queueLease) { l.Worker = "different-worker" }},
		{"case", func(l *queueLease) { l.CaseID = ledger.NewID() }},
		{"evidence", func(l *queueLease) { l.EvidenceID = ledger.NewID() }},
		{"kind", func(l *queueLease) { l.Kind = "analysis.scan" }},
		{"revision", func(l *queueLease) { l.Revision = "v2" }},
	} {
		t.Run(change.name, func(t *testing.T) {
			forged := *second
			change.apply(&forged)
			if queueRenew(t, owner, forged) != nil || queueFinish(t, owner, forged, "covered", "", nil) {
				t.Error("a mismatched lease could modify the job")
			}
		})
	}
	if until := queueRenew(t, owner, *second); until == nil || !until.After(second.ExpiresAt) {
		t.Fatalf("current attempt renewal = %v", until)
	}
	expire()
	if third := queueClaim(t, owner, false, 8<<30); third != nil {
		t.Fatalf("attempt ceiling allowed a third lease: %+v", third)
	}
	if p := queueProgressFor(t, roles.API, caseID, actor); p == nil || p.Failed != 1 || p.Active != 0 || !slices.Contains(p.Reasons, "attempts_exhausted") {
		t.Fatalf("exhausted running attempt progress = %+v", p)
	}
	t.Run("revoked_and_restored_scope", func(t *testing.T) {
		if _, err := queueAdmit(t.Context(), roles.API, caseID, evidence, "v2", 12); err != nil {
			t.Fatal(err)
		}
		lease, err := owner.ClaimAnalysis(t.Context(), normalizeKind, "fixture-worker", analysis.Pressure{FreeBytes: 8 << 30, Healthy: true})
		if err != nil || lease == nil {
			t.Fatalf("lease for the new revision = %+v, %v", lease, err)
		}
		mustExec(t, owner, `UPDATE analysis_sources SET enabled=false WHERE evidence_id=$1`, evidence)
		if err := owner.FinishAnalysis(t.Context(), *lease, analysis.Outcome{State: "covered"}); !errors.Is(err, ledger.ErrLeaseLost) {
			t.Errorf("revoked scope could publish: %v", err)
		}
		mustExec(t, owner, `UPDATE analysis_sources SET enabled=true WHERE evidence_id=$1`, evidence)
		if _, err := owner.RenewAnalysis(t.Context(), *lease); !errors.Is(err, ledger.ErrLeaseLost) {
			t.Errorf("restored permission resurrected a previous scope generation: %v", err)
		}
	})
}

func TestM3QueueRoleAndLag(t *testing.T) {
	t.Run("fresh_and_upgraded_roles", checkAnalysisUpgrade)
	roles := ledgertest.OpenRoles(t)
	owner, api := roles.Owner, roles.API
	caseID, actor := queueCase(t, owner, "fixture-a")
	otherCase, otherActor := queueCase(t, owner, "fixture-b")
	visible := queueEvidence(t, owner, caseID, actor)
	hidden := queueEvidence(t, owner, caseID, otherActor)
	for _, id := range []string{visible, hidden} {
		if a, err := queueAdmit(t.Context(), api, caseID, id, "v1", 12); err != nil || a.State != "admitted" {
			t.Fatalf("admission = %+v, %v", a, err)
		}
	}
	for _, role := range []*ledger.DB{api, roles.Collector, roles.Detect, roles.Agents} {
		refused(t, role, "claim analysis from legacy role", `SELECT analysis_claim('analysis.normalize','fixture-worker',8589934592,0,true)`)
	}
	refused(t, api, "forge fenced job", `INSERT INTO jobs (id,case_id,kind,payload) VALUES (gen_random_uuid(),$1,'analysis.scan','{}')`, caseID)
	refused(t, api, "edit source clearance", `UPDATE analysis_sources SET enabled=true`)
	refused(t, api, "change queue ceilings", `UPDATE analysis_queue_limits SET case_jobs=1000`)
	if _, err := owner.ClaimJob(t.Context(), []string{normalizeKind}, "fixture-worker"); !errors.Is(err, ledger.ErrAnalysisQueueRequired) {
		t.Errorf("ordinary claim bypassed the fenced queue: %v", err)
	}
	if got := queueClaim(t, owner, false, 8<<30); got != nil {
		t.Errorf("unhealthy claim = %+v", got)
	}
	if got := queueClaim(t, owner, true, 512); got != nil {
		t.Errorf("claim below free space floor = %+v", got)
	}
	if p := queueProgressFor(t, api, caseID, actor); p == nil || p.Pending != 1 || p.OldestPendingAt == nil || p.InvalidatedAt == nil {
		t.Fatalf("actor with one of two sources sees %+v", p)
	}
	mustExec(t, owner, `UPDATE analysis_sources SET changed_at='2026-01-01 00:00:00Z' WHERE case_id=$1`, caseID)
	before, err := api.AnalysisProgress(t.Context(), caseID, actor)
	if err != nil || before.ScopeToken == "" || before.InvalidatedAt == nil {
		t.Fatalf("initial invalidation snapshot = %+v, %v", before, err)
	}
	mustExec(t, owner, `INSERT INTO analysis_readers(case_id,evidence_id,actor_id) VALUES ($1,$2,$3)`, caseID, hidden, actor)
	after, err := api.AnalysisProgress(t.Context(), caseID, actor)
	if err != nil || after.Pending != 2 || after.ScopeToken == before.ScopeToken ||
		after.InvalidatedAt == nil || !after.InvalidatedAt.Equal(*before.InvalidatedAt) {
		t.Fatalf("same-bucket scope change, before %+v, after %+v, err %v", before, after, err)
	}
	mustExec(t, owner, `DELETE FROM analysis_readers WHERE case_id=$1 AND evidence_id=$2 AND actor_id=$3`, caseID, hidden, actor)
	if p := queueProgressFor(t, api, otherCase, actor); p != nil {
		t.Fatalf("actor without case visibility sees %+v", p)
	}
	mustExec(t, owner, `DELETE FROM analysis_readers WHERE case_id=$1 AND evidence_id=$2`, caseID, visible)
	if p := queueProgressFor(t, api, caseID, actor); p == nil || p.Pending != 0 || p.OldestPendingAt != nil || p.InvalidatedAt != nil {
		t.Fatalf("actor with no visible sources sees %+v", p)
	}
	mustExec(t, owner, `UPDATE analysis_sources SET enabled=false WHERE evidence_id=$1`, hidden)
	job := queueClaim(t, owner, true, 8<<30)
	if job == nil || job.EvidenceID != visible {
		t.Fatalf("claim included ineligible evidence: %+v", job)
	}
	if err := owner.CompleteJob(t.Context(), job.JobID, job.Worker); !errors.Is(err, ledger.ErrLeaseLost) {
		t.Errorf("ordinary completion bypassed the generation fence: %v", err)
	}
	if a, err := queueAdmit(t.Context(), api, caseID, visible, "v1", 12); err != nil || a.JobID != job.JobID {
		t.Fatalf("retry of admitted intent = %+v, %v", a, err)
	}
	far := time.Now().UTC().Add(time.Hour)
	if !queueFinish(t, owner, *job, "retry", "resource_limit", &far) {
		t.Fatal("current attempt could not retry")
	}
	if got := count(t, owner, `SELECT count(*) FROM jobs WHERE id=$1 AND status='queued'
		AND run_after > clock_timestamp() AND run_after <= clock_timestamp()+interval '5 minutes'`, job.JobID); got != 1 {
		t.Errorf("retry was not bounded")
	}
	mustExec(t, owner, `UPDATE jobs SET attempts=20 WHERE id=$1`, job.JobID)
	if got := queueClaim(t, owner, true, 8<<30); got != nil {
		t.Errorf("queued job at attempt ceiling was claimed: %+v", got)
	}
	if got := count(t, owner, `SELECT count(*) FROM jobs WHERE id=$1 AND status='failed' AND error='attempts_exhausted'`, job.JobID); got != 1 {
		t.Errorf("queued exhausted attempt was not terminal")
	}
	mustExec(t, owner, `UPDATE operators SET disabled_at=clock_timestamp() WHERE id=$1`, actor)
	if p := queueProgressFor(t, api, caseID, actor); p != nil {
		t.Errorf("disabled reader sees %+v", p)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := queueAdmit(ctx, api, caseID, visible, "v1", 12); err == nil {
		t.Error("unavailable admission reported success")
	}
	if lease, err := owner.ClaimAnalysis(ctx, normalizeKind, "fixture-worker", analysis.Pressure{FreeBytes: 8 << 30, Healthy: true}); err == nil || lease != nil {
		t.Errorf("unavailable claim reported (%+v, %v)", lease, err)
	}
	if progress, err := api.AnalysisProgress(ctx, caseID, actor); err == nil || !progress.Stale {
		t.Errorf("unavailable progress = %+v, %v", progress, err)
	}
}
