package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/analysis/parquet"
	"github.com/oguzhanf/fartex/internal/detect/yara"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/lakequery"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

const fleetAudit = `type=USER_AUTH msg=audit(1767225600.124:18): uid=1000 msg='op=PAM:authentication acct="fixture-user" exe="/usr/sbin/sshd" addr=192.0.2.4 terminal=ssh res=failed' fixture=fartex-m3-yara-fixture` + "\n"

func TestM3FleetRecovery(t *testing.T) {
	if os.Getenv("FXM3_FLEET_CHILD") != "" {
		runFleetChild(t)
		return
	}
	roles := ledgertest.OpenRoles(t)
	ctx := t.Context()
	if err := ledger.SetRolePasswords(ctx, roles.Owner.Pool, map[string]string{
		ledger.RoleNormalizer: ledgertest.TestRolePassword(ledger.RoleNormalizer),
		ledger.RoleScanner:    ledgertest.TestRolePassword(ledger.RoleScanner),
	}); err != nil {
		t.Fatal("could not provision disposable analysis role passwords")
	}
	caseID, actorID, evidenceID := ledger.NewID(), ledger.NewID(), ledger.NewID()
	dirs := fleetDirs{t.TempDir(), t.TempDir(), t.TempDir()}
	store, err := evidence.OpenStore(dirs.original, "fleet")
	if err != nil {
		t.Fatal(err)
	}
	sha, size, err := store.Put(ctx, strings.NewReader(fleetAudit), 1024)
	if err != nil {
		t.Fatal(err)
	}
	execSQL := func(sql string, args ...any) {
		t.Helper()
		if _, err := roles.Owner.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	execSQL(`INSERT INTO operators(id,name) VALUES ($1,'fleet-reader')`, actorID)
	execSQL(`INSERT INTO cases(id,ref,title,created_by) VALUES ($1,$2,'fleet',$3)`, caseID, caseID, actorID)
	execSQL(`INSERT INTO evidence(id,case_id,sha256,size_bytes,kind,original_name,source,stored_at,added_by)
		VALUES ($1,$2,$3,$4,'file','audit.log','{"profile":"brokered:linux-ssh","format":"audit.log"}','fixture','fixture')`,
		evidenceID, caseID, sha, size)
	execSQL(`INSERT INTO analysis_sources(case_id,evidence_id) VALUES ($1,$2)`, caseID, evidenceID)
	execSQL(`INSERT INTO analysis_readers(case_id,evidence_id,actor_id) VALUES ($1,$2,$3)`, caseID, evidenceID, actorID)
	pool, err := pgxpool.NewWithConfig(ctx, roles.RoleConfig(ledger.RoleNormalizer))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	w := fleetWorker(t, dirs, &ledger.DB{Pool: pool})
	admit := func(revision, wanted string) string {
		t.Helper()
		a, err := roles.API.AdmitAnalysis(ctx, analysis.WorkSpec{CaseID: caseID, EvidenceID: evidenceID,
			Kind: analysis.KindNormalize, Revision: revision, EstimatedBytes: size})
		if err != nil || a.State != wanted {
			t.Fatalf("revision %s admission = %+v, %v, want %s", revision, a, err, wanted)
		}
		return a.JobID
	}
	assertVisible := func(t *testing.T, want string) {
		t.Helper()
		g, err := roles.API.ReadLakeGeneration(ctx, caseID, evidenceID, actorID, "")
		if err != nil || g.ID != want || (g.Status != "complete" && g.Status != "partial") || len(g.Segments) != 1 {
			t.Fatalf("visible generation = %+v, %v, want %s with one segment", g, err, want)
		}
		if err := parquet.VerifySegment(ctx, w.Lake, g.Segments[0]); err != nil || g.Segments[0].Rows != 1 {
			t.Fatalf("visible segment verification = %v, rows=%d", err, g.Segments[0].Rows)
		}
	}
	first := admit("fleet-first", "admitted")
	t.Run("pressure_preserves_pending_attempt", func(t *testing.T) {
		measure := w.ScratchPressure
		defer func() { w.ScratchPressure = measure }()
		w.ScratchPressure = func(context.Context) analysis.Pressure {
			return analysis.StoragePressure(1<<10, 32<<20, 10)
		}
		if worked, err := w.RunOne(ctx); err != nil || worked {
			t.Fatalf("filled scratch claimed pending work: %t, %v", worked, err)
		}
		var attempts, generation int
		if err := roles.Owner.QueryRow(ctx, `SELECT attempts,analysis_generation FROM jobs WHERE id=$1`, first).Scan(&attempts, &generation); err != nil {
			t.Fatal(err)
		}
		if attempts != 0 || generation != 0 {
			t.Fatalf("pressure advanced the checkpoint: attempts=%d generation=%d", attempts, generation)
		}
		p, err := roles.API.AnalysisProgress(ctx, caseID, actorID)
		if err != nil || p.Pending != 1 || p.Active != 0 || !slices.Contains(p.Reasons, "storage_pressure") {
			t.Fatalf("pressure did not appear on pending work: %+v, %v", p, err)
		}
	})
	if worked, err := w.RunOne(ctx); err != nil || !worked {
		t.Fatalf("first attempt = %t, %v", worked, err)
	}
	assertVisible(t, first)

	execSQL(`UPDATE analysis_queue_limits SET case_jobs=1`)
	second := admit("fleet-before-publish", "admitted")
	admit("fleet-after-publish", "deferred")
	fleetKill(t, roles, dirs, "sealed")
	assertVisible(t, first)
	var staleGeneration int64
	if err := roles.Owner.QueryRow(ctx, `SELECT analysis_generation FROM jobs WHERE id=$1`, second).Scan(&staleGeneration); err != nil {
		t.Fatal(err)
	}
	execSQL(`UPDATE jobs SET analysis_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, second)
	stale := analysis.Lease{JobID: second, CaseID: caseID, EvidenceID: evidenceID, Kind: analysis.KindNormalize,
		Revision: "fleet-before-publish", Worker: w.ID, Generation: staleGeneration}
	w.checkpoint = func(ctx context.Context, point string) {
		if point == "sealed" {
			if _, err := w.DB.RenewAnalysis(ctx, stale); !errors.Is(err, ledger.ErrLeaseLost) {
				t.Errorf("stale same-ID lease renewed after reclaim: %v", err)
			}
			if err := w.DB.FinishAnalysis(ctx, stale, analysis.Outcome{State: "failed", Reason: "processing_failed"}); !errors.Is(err, ledger.ErrLeaseLost) {
				t.Errorf("stale same-ID lease finished after reclaim: %v", err)
			}
		}
	}
	if worked, err := w.RunOne(ctx); err != nil || !worked {
		t.Fatalf("reclaim = %t, %v", worked, err)
	}
	assertVisible(t, second)
	third := admit("fleet-after-publish", "admitted")
	fleetKill(t, roles, dirs, "activated")
	assertVisible(t, third)
	if worked, err := w.RunOne(ctx); err != nil || worked {
		t.Fatalf("committed attempt was reprocessed: %t, %v", worked, err)
	}
	var active, manifests int
	if err := roles.Owner.QueryRow(ctx, `SELECT (SELECT count(*) FROM lake_generations WHERE evidence_id=$1 AND active),
		(SELECT count(*) FROM lake_segments WHERE evidence_id=$1)`, evidenceID).Scan(&active, &manifests); err != nil {
		t.Fatal(err)
	}
	if active != 1 || manifests != 3 {
		t.Fatalf("active generations=%d, manifests=%d, want 1 and 3", active, manifests)
	}
	p, err := roles.API.AnalysisProgress(ctx, caseID, actorID)
	if err != nil || p.Covered != 3 || p.Pending+p.Deferred+p.Active+p.Failed != 0 {
		t.Fatalf("three accepted revisions did not reconcile after recovery: %+v, %v", p, err)
	}
	reader, err := store.OpenRecorded(ctx, sha, size)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if body, err := io.ReadAll(reader); err != nil || string(body) != fleetAudit {
		t.Fatalf("original did not survive: %v", err)
	}
	t.Run("scan_retry_deduplicates_findings", func(t *testing.T) {
		fixture := analysis.WorkSpec{CaseID: caseID, EvidenceID: evidenceID, Kind: analysis.KindScan,
			Revision: "m3-fleet-v1", EstimatedBytes: size}
		a, err := roles.API.AdmitAnalysis(ctx, fixture)
		if err != nil || a.State != "admitted" {
			t.Fatalf("scanner admission = %+v, %v", a, err)
		}
		scanPool, err := pgxpool.NewWithConfig(ctx, roles.RoleConfig(ledger.RoleScanner))
		if err != nil {
			t.Fatal(err)
		}
		defer scanPool.Close()
		scanner := &ledger.DB{Pool: scanPool}
		claim := func() analysis.Lease {
			t.Helper()
			lease, err := scanner.ClaimAnalysis(ctx, analysis.KindScan, "fixture-scanner", w.LakePressure(ctx))
			if err != nil || lease == nil {
				t.Fatalf("scanner claim = %+v, %v", lease, err)
			}
			return *lease
		}
		ref := analysis.RawRef{CaseID: caseID, EvidenceID: evidenceID, SHA256: sha, Size: size, Format: "audit.log", Locator: "offset:0"}
		const yaraDigest = "593fd7512a2585350da0c4567ed4ae0b424c75dcd7a6105692de942668e9a76e"
		match := analysis.FindingMatch{RuleID: yara.FixtureRuleID, RuleVersion: "1", RuleDigest: yaraDigest, PackDigest: yaraDigest,
			Engine: analysis.EngineYARA, EngineVersion: yara.EngineVersion, Ref: ref, EventID: analysis.EventID(ref),
			Authors: []string{"fartex contributors"}, FileOffsets: []analysis.FileMatchOffset{{
				Offset: int64(strings.Index(fleetAudit, yara.FixtureMarker)), Length: int64(len(yara.FixtureMarker)),
			}}}
		lease := claim()
		if err := scanner.AddLakeMatches(ctx, lease, []analysis.FindingMatch{match}); err != nil {
			t.Fatal(err)
		}
		execSQL(`UPDATE jobs SET analysis_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, lease.JobID)
		reclaimed := claim()
		if reclaimed.Generation <= lease.Generation || reclaimed.JobID != lease.JobID {
			t.Fatalf("scanner did not reclaim one job under a fresh generation: %+v, %+v", lease, reclaimed)
		}
		if err := scanner.AddLakeMatches(ctx, lease, []analysis.FindingMatch{match}); !errors.Is(err, ledger.ErrLeaseLost) {
			t.Fatalf("old scanner could persist a match: %v", err)
		}
		if err := scanner.AddLakeMatches(ctx, reclaimed, []analysis.FindingMatch{match}); err != nil {
			t.Fatal(err)
		}
		if err := scanner.FinishAnalysis(ctx, reclaimed, analysis.Outcome{State: "covered"}); err != nil {
			t.Fatal(err)
		}
		hits, _, err := roles.API.FindLakeOccurrences(ctx, caseID, evidenceID, actorID, 0, 10)
		if err != nil || len(hits) != 1 {
			t.Fatalf("scanner retry produced %d occurrences, %v", len(hits), err)
		}
	})

	t.Run("postgres_restart", func(t *testing.T) {
		fleetController(t, "postgres-restart")
		reconnect, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		for roles.API.Pool.Ping(reconnect) != nil {
			if reconnect.Err() != nil {
				t.Fatal("API database pool did not reconnect after PostgreSQL restart")
			}
			time.Sleep(50 * time.Millisecond)
		}
		assertVisible(t, third)
	})
	t.Run("native_query_cgroup_recovery", func(t *testing.T) {
		endpoint, keyPath := os.Getenv("FXM3_QUERY_URL"), os.Getenv("FXM3_FLEET_QUERY_KEY_FILE")
		if endpoint == "" || keyPath == "" {
			t.Skip("capped native query fixture requires FXM3_QUERY_URL and FXM3_FLEET_QUERY_KEY_FILE")
		}
		key, err := os.ReadFile(keyPath)
		if err != nil || len(key) != 32 {
			t.Fatal("invalid fixture query key")
		}
		query := analysis.Query{IncludeUnknown: true}
		snap, err := roles.API.QuerySnapshot(ctx, caseID, actorID, query)
		if err != nil {
			t.Fatal(err)
		}
		client := lakequery.Client{Broker: &lakequery.Broker{Root: w.Lake, Authority: roles.API,
			Engine: &lakequery.IPCClient{URL: endpoint, Key: key}, CursorKey: key}}
		search := func() {
			t.Helper()
			p, err := client.Search(ctx, snap, query)
			if err != nil || len(p.Events) != 1 {
				t.Fatalf("query returned %d events, %v", len(p.Events), err)
			}
		}
		search()
		fleetController(t, "query-kill-at-cap")
		if _, err := client.Search(ctx, snap, query); !errors.Is(err, lakequery.ErrUnavailable) {
			t.Fatalf("killed query looked available: %v", err)
		}
		assertVisible(t, third)
		fleetController(t, "query-restart")
		search()
	})
	t.Run("restricted_copy_retires_derived_results", func(t *testing.T) {
		execSQL(`INSERT INTO brokered_artifacts(case_id,sha256,size_bytes,restricted) VALUES ($1,$2,$3,false)`, caseID, sha, size)
		assertVisible(t, third)
		execSQL(`INSERT INTO brokered_artifacts(case_id,sha256,size_bytes,restricted) VALUES ($1,$2,$3,true)`, caseID, sha, size)
		if _, err := roles.API.ReadLakeGeneration(ctx, caseID, evidenceID, actorID, ""); !errors.Is(err, ledger.ErrNotFound) {
			t.Fatalf("restricted duplicate left its ordinary derivative visible: %v", err)
		}
		if _, err := roles.API.AdmitAnalysis(ctx, analysis.WorkSpec{CaseID: caseID, EvidenceID: evidenceID,
			Kind: analysis.KindNormalize, Revision: "fleet-restricted", EstimatedBytes: size}); err == nil {
			t.Fatal("restricted evidence admitted a new analysis revision")
		}
	})
}

type fleetDirs struct{ original, lake, scratch string }

func fleetWorker(t *testing.T, dirs fleetDirs, db *ledger.DB) *Worker {
	t.Helper()
	store, err := evidence.OpenStore(dirs.original, "fleet")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dirs.lake)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	pressure := func(context.Context) analysis.Pressure { return analysis.StoragePressure(8<<30, 16<<30, 10) }
	return &Worker{DB: db, Store: store, Lake: root, Scratch: dirs.scratch,
		ID: "fleet-fixture", Kind: analysis.KindNormalize, LakePressure: pressure, ScratchPressure: pressure}
}

func fleetKill(t *testing.T, roles *ledgertest.Roles, dirs fleetDirs, point string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	marker := filepath.Join(t.TempDir(), "checkpoint")
	child := exec.CommandContext(ctx, exe, "-test.run=^TestM3FleetRecovery$")
	child.Env = append(os.Environ(), "FXM3_FLEET_CHILD="+point, "FXM3_FLEET_MARKER="+marker,
		"FXM3_FLEET_SCHEMA="+roles.RoleConfig(ledger.RoleNormalizer).ConnConfig.RuntimeParams["search_path"],
		"FXM3_FLEET_ORIGINAL="+dirs.original, "FXM3_FLEET_LAKE="+dirs.lake, "FXM3_FLEET_SCRATCH="+dirs.scratch)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if data, err := os.ReadFile(marker); err == nil && string(data) == point {
			if err := child.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err == nil {
				t.Fatal("killed writer exited successfully")
			}
			return
		}
		select {
		case err := <-done:
			t.Fatalf("writer exited before %s: %v", point, err)
		case <-ctx.Done():
			<-done
			t.Fatalf("writer did not reach %s: %v", point, ctx.Err())
		case <-ticker.C:
		}
	}
}

func runFleetChild(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(os.Getenv("FARTEX_TEST_DB_URL"))
	if err != nil {
		t.Fatal("invalid fixture database configuration")
	}
	cfg.ConnConfig.User = ledger.RoleNormalizer
	cfg.ConnConfig.Password = ledgertest.TestRolePassword(ledger.RoleNormalizer)
	cfg.ConnConfig.RuntimeParams["search_path"] = os.Getenv("FXM3_FLEET_SCHEMA")
	db, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal("could not open fixture worker pool")
	}
	defer db.Close()
	w := fleetWorker(t, fleetDirs{os.Getenv("FXM3_FLEET_ORIGINAL"), os.Getenv("FXM3_FLEET_LAKE"), os.Getenv("FXM3_FLEET_SCRATCH")}, &ledger.DB{Pool: db})
	w.checkpoint = func(ctx context.Context, name string) {
		if name == os.Getenv("FXM3_FLEET_CHILD") {
			if err := os.WriteFile(os.Getenv("FXM3_FLEET_MARKER"), []byte(name), 0600); err != nil {
				t.Fatal("could not record fixture checkpoint")
			}
			<-ctx.Done()
		}
	}
	if _, err := w.RunOne(t.Context()); err != nil {
		t.Fatalf("writer fixture: %v", err)
	}
}

func fleetController(t *testing.T, action string) {
	t.Helper()
	controller := os.Getenv("FXM3_FLEET_CONTROLLER")
	if !filepath.IsAbs(controller) {
		t.Skip("requires a disposable fleet controller via FXM3_FLEET_CONTROLLER")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, controller, action).Run(); err != nil {
		t.Fatal(fmt.Errorf("fleet controller %s: %w", action, err))
	}
}
