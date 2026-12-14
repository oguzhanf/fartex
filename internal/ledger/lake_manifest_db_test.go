package ledger_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/analysis/parquet"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestM3ManifestCrashAndDiskFull(t *testing.T) {
	t.Run("fresh_and_upgraded", checkLakeUpgrade)
	t.Run("lease_visibility_and_recovery", checkLakeRecovery)
	t.Run("commit_response_lost", checkLakeLostCommit)
	t.Run("orphan_sweep_publication_fence", checkLakeSweepFence)
	t.Run("storage_pressure_records_deferral", checkLakeDeferred)
}

type lakeFixture struct {
	roles                            *ledgertest.Roles
	normalizer                       *ledger.DB
	root                             *os.Root
	store                            *evidence.Store
	caseID, evidenceID, actorID, sha string
	size                             int64
}

const lakeOriginal = "synthetic original audit bytes"

func newLakeFixture(t *testing.T) lakeFixture {
	t.Helper()
	roles := ledgertest.OpenRoles(t)
	caseID, actorID := queueCase(t, roles.Owner, "fixture-reader")
	store, err := evidence.OpenStore(t.TempDir(), "lake-test")
	if err != nil {
		t.Fatal(err)
	}
	sha, size, err := store.Put(t.Context(), strings.NewReader(lakeOriginal), 1024)
	if err != nil {
		t.Fatal(err)
	}
	evidenceID := ledger.NewID()
	mustExec(t, roles.Owner, "INSERT INTO evidence(id,case_id,sha256,size_bytes,kind,original_name,source,stored_at,added_by) VALUES ($1,$2,$3,$4,'file','fixture','{}','fixture','fixture')", evidenceID, caseID, sha, size)
	mustExec(t, roles.Owner, "INSERT INTO analysis_sources(case_id,evidence_id) VALUES ($1,$2)", caseID, evidenceID)
	mustExec(t, roles.Owner, "INSERT INTO analysis_readers(case_id,evidence_id,actor_id) VALUES ($1,$2,$3)", caseID, evidenceID, actorID)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return lakeFixture{roles, lakeRole(t, roles, ledger.RoleNormalizer), root, store, caseID, evidenceID, actorID, sha, size}
}

func lakeRole(t *testing.T, roles *ledgertest.Roles, role string) *ledger.DB {
	t.Helper()
	if err := ledger.SetRolePasswords(t.Context(), roles.Owner.Pool, map[string]string{role: ledgertest.TestRolePassword(role)}); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), roles.RoleConfig(role))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &ledger.DB{Pool: pool}
}

func (f lakeFixture) start(t *testing.T, revision string) analysis.Lease {
	t.Helper()
	a, err := f.roles.API.AdmitAnalysis(t.Context(), analysis.WorkSpec{CaseID: f.caseID, EvidenceID: f.evidenceID,
		Kind: analysis.KindNormalize, Revision: revision, EstimatedBytes: f.size})
	if err != nil || a.State != "admitted" {
		t.Fatalf("admit normalization = %+v, %v", a, err)
	}
	return f.claim(t)
}

func (f lakeFixture) claim(t *testing.T) analysis.Lease {
	t.Helper()
	lease, err := f.normalizer.ClaimAnalysis(t.Context(), analysis.KindNormalize, "fixture-worker", lakeHealthy(t.Context()))
	if err != nil || lease == nil {
		t.Fatalf("claim normalization = %+v, %v", lease, err)
	}
	return *lease
}

func lakeHealthy(context.Context) analysis.Pressure {
	return analysis.StoragePressure(8<<30, 16<<30, analysis.DefaultFreeSpacePercent)
}

func (f lakeFixture) ctx(t *testing.T) context.Context {
	return ledger.WithLakeRoot(t.Context(), f.root)
}

func (f lakeFixture) spec(lease analysis.Lease, generation string, ordinal int64) parquet.BuildSpec {
	return parquet.BuildSpec{Lease: lease, GenerationID: generation, ScopeRevision: lease.Revision,
		SourceSHA256: f.sha, SourceSize: f.size, SourceFormat: "audit", ParserVersion: "parser1",
		SchemaVersion: "1.10", MappingVersion: generation, Ordinal: ordinal, MaxRows: 5,
		MaxBytes: 128 << 10, StoragePressure: lakeHealthy, RecordDeferral: f.normalizer.DeferLakeStorage}
}

func (f lakeFixture) seal(t *testing.T, spec parquet.BuildSpec, locator string) analysis.Segment {
	t.Helper()
	w, err := parquet.OpenWriter(f.ctx(t), f.root, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Abort()
	ref := analysis.RawRef{CaseID: spec.Lease.CaseID, EvidenceID: spec.Lease.EvidenceID, SHA256: spec.SourceSHA256,
		Size: spec.SourceSize, Format: spec.SourceFormat, Locator: locator}
	event := analysis.Event{Ref: ref, ID: analysis.EventID(ref), SourceID: "fixture", ClassUID: 6003,
		ParserVersion: spec.ParserVersion, SchemaVersion: spec.SchemaVersion, MappingVersion: spec.MappingVersion}
	if err := w.Append(t.Context(), []analysis.Event{event}); err != nil {
		t.Fatal(err)
	}
	segment, err := w.Seal(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return segment
}

func (f lakeFixture) visible(t *testing.T, generation string, wantRows int64, wantStatus string) {
	t.Helper()
	got, err := f.roles.API.ReadLakeGeneration(t.Context(), f.caseID, f.evidenceID, f.actorID, generation)
	if err != nil {
		t.Fatalf("read generation %q: %v", generation, err)
	}
	if got.Status != wantStatus || (generation != "" && got.ID != generation) {
		t.Errorf("visible generation = %s %s, want %s %s", got.ID, got.Status, generation, wantStatus)
	}
	var rows int64
	for i, segment := range got.Segments {
		if segment.Ordinal != int64(i) {
			t.Errorf("segment %d has ordinal %d", i, segment.Ordinal)
		}
		if err := parquet.VerifySegment(t.Context(), f.root, segment); err != nil {
			t.Errorf("visible segment did not verify: %v", err)
		}
		rows += segment.Rows
	}
	if rows != wantRows {
		t.Errorf("visible rows = %d, want %d", rows, wantRows)
	}
}

func (f lakeFixture) hidden(t *testing.T, actor, generation string) {
	t.Helper()
	_, err := f.roles.API.ReadLakeGeneration(t.Context(), f.caseID, f.evidenceID, actor, generation)
	if !errors.Is(err, ledger.ErrNotFound) {
		t.Fatalf("generation %q lookup should be denied: %v", generation, err)
	}
}

func checkLakeRecovery(t *testing.T) {
	f := newLakeFixture(t)
	one := analysis.Coverage{Parsed: 1}
	first := f.start(t, "revision1")
	if err := f.normalizer.FinishAnalysis(t.Context(), first, analysis.Outcome{State: "covered"}); err == nil {
		t.Fatal("normalizer completed a job without activation")
	}
	old := f.seal(t, f.spec(first, "generation1", 0), "offset:0")
	f.hidden(t, f.actorID, "")
	if err := f.normalizer.PublishSegment(f.ctx(t), first, old, one); err != nil {
		t.Fatal(err)
	}
	f.hidden(t, f.actorID, "generation1")
	if err := f.normalizer.ActivateLakeGeneration(f.ctx(t), first, "generation1", one); err != nil {
		t.Fatal(err)
	}
	f.visible(t, "generation1", 1, "complete")

	stale := f.start(t, "revision2")
	spec := f.spec(stale, "generation2", 0)
	orphan := f.seal(t, spec, "offset:0")
	mustExec(t, f.roles.Owner, "UPDATE jobs SET analysis_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", stale.JobID)
	if err := f.normalizer.PublishSegment(f.ctx(t), stale, orphan, one); !errors.Is(err, ledger.ErrLeaseLost) {
		t.Fatalf("expired lease published a sealed file: %v", err)
	}
	f.hidden(t, f.actorID, "generation2")
	f.visible(t, "", 1, "complete")
	live := f.claim(t)
	if live.JobID != stale.JobID || live.Generation <= stale.Generation {
		t.Fatalf("retry did not fence previous worker: %+v then %+v", stale, live)
	}
	spec.Lease = live
	again := f.seal(t, spec, "offset:0")
	if again.ID != orphan.ID || again.StorageKey != orphan.StorageKey || again.SHA256 != orphan.SHA256 {
		t.Fatal("retry did not recover deterministic segment")
	}
	t.Run("manifest_authentication", func(t *testing.T) {
		checkLakeManifestAuth(t, f, live, stale, again)
	})
	if err := f.normalizer.PublishSegment(f.ctx(t), live, again, one); err != nil {
		t.Fatal(err)
	}
	if err := f.normalizer.PublishSegment(f.ctx(t), live, again, one); err != nil {
		t.Fatalf("publish exact retry: %v", err)
	}
	conflict := f.seal(t, spec, "offset:1")
	if err := f.normalizer.PublishSegment(f.ctx(t), live, conflict, one); err == nil {
		t.Error("retry replaced a manifest with different bytes")
	}
	checkLakeCompleteness(t, f, live, spec)
	f.visible(t, "", 2, "partial")
	f.visible(t, "generation1", 1, "complete")
	f.visible(t, "generation2", 2, "partial")
	f.hidden(t, ledger.NewID(), "generation2")
	if got := count(t, f.roles.Owner, "SELECT count(*) FROM jobs WHERE id=$1 AND status='done'", live.JobID); got != 1 {
		t.Fatal("active generation did not complete its job")
	}
	if p, err := f.roles.API.AnalysisProgress(t.Context(), f.caseID, f.actorID); err != nil || p.Covered != 2 || p.InvalidatedAt == nil {
		t.Errorf("activation did not update authorized progress: %+v, %v", p, err)
	}

	mustExec(t, f.roles.Owner, "UPDATE analysis_sources SET enabled=false WHERE evidence_id=$1", f.evidenceID)
	for _, id := range []string{"", "generation1", "generation2"} {
		f.hidden(t, f.actorID, id)
	}
	if got := count(t, f.roles.Owner, "SELECT count(*) FROM lake_generations WHERE evidence_id=$1 AND retired_at IS NOT NULL", f.evidenceID); got != 2 {
		t.Errorf("retired grant invalidated %d generations, want 2", got)
	}
	mustExec(t, f.roles.Owner, "UPDATE analysis_sources SET enabled=true WHERE evidence_id=$1", f.evidenceID)
	f.hidden(t, f.actorID, "generation1")
	f.hidden(t, f.actorID, "generation2")
	r, err := f.store.OpenRecorded(t.Context(), f.sha, f.size)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	original, err := io.ReadAll(r)
	if err != nil || string(original) != lakeOriginal {
		t.Errorf("original changed during generation lifecycle: %q, %v", original, err)
	}
}

func checkLakeManifestAuth(t *testing.T, f lakeFixture, live, stale analysis.Lease, valid analysis.Segment) {
	one := analysis.Coverage{Parsed: 1}
	for _, change := range []struct {
		name   string
		mutate func(*analysis.Lease, *analysis.Segment)
	}{
		{"stale_generation", func(l *analysis.Lease, _ *analysis.Segment) { l.Generation = stale.Generation }},
		{"other_worker", func(l *analysis.Lease, _ *analysis.Segment) { l.Worker = "other-worker" }},
		{"scanner_kind", func(l *analysis.Lease, _ *analysis.Segment) { l.Kind = analysis.KindScan }},
		{"other_case", func(_ *analysis.Lease, s *analysis.Segment) { s.CaseID = ledger.NewID() }},
		{"other_evidence", func(_ *analysis.Lease, s *analysis.Segment) { s.EvidenceID = ledger.NewID() }},
		{"other_scope", func(_ *analysis.Lease, s *analysis.Segment) { s.ScopeRevision = "other" }},
		{"checksum", func(_ *analysis.Lease, s *analysis.Segment) { s.SHA256 = strings.Repeat("a", 64) }},
		{"bytes", func(_ *analysis.Lease, s *analysis.Segment) { s.Bytes++ }},
		{"rows", func(_ *analysis.Lease, s *analysis.Segment) { s.Rows++ }},
	} {
		t.Run(change.name, func(t *testing.T) {
			l, s := live, valid
			change.mutate(&l, &s)
			if err := f.normalizer.PublishSegment(f.ctx(t), l, s, one); err == nil {
				t.Error("invalid manifest was accepted")
			}
		})
	}
	counterfeit := f.spec(live, "generation2", 0)
	counterfeit.SourceSHA256 = strings.Repeat("b", 64)
	otherSource := f.seal(t, counterfeit, "offset:0")
	if err := f.normalizer.PublishSegment(f.ctx(t), live, otherSource, one); err == nil {
		t.Error("manifest with a counterfeit original was accepted")
	}
	if err := f.normalizer.PublishSegment(f.ctx(t), live, valid, analysis.Coverage{Parsed: 2}); err == nil {
		t.Error("manifest count did not match file")
	}
	scanner := lakeRole(t, f.roles, ledger.RoleScanner)
	if err := scanner.PublishSegment(f.ctx(t), live, valid, one); err == nil {
		t.Error("scanner could publish a normalization manifest")
	}
	refused(t, f.normalizer, "normalizer writes manifest tables directly", "DELETE FROM lake_segments")
}

func checkLakeCompleteness(t *testing.T, f lakeFixture, live analysis.Lease, spec parquet.BuildSpec) {
	two := analysis.Coverage{Parsed: 1, Fallback: 1, Skipped: 1, Unknown: true,
		ReasonCodes: []analysis.CoverageReason{analysis.CoverageSourceGap}}
	spec.Ordinal = 2
	gap := f.seal(t, spec, "offset:2")
	if err := f.normalizer.PublishSegment(f.ctx(t), live, gap, analysis.Coverage{Fallback: 1}); err != nil {
		t.Fatal(err)
	}
	if err := f.normalizer.ActivateLakeGeneration(f.ctx(t), live, "generation2", two); err == nil {
		t.Error("generation with an ordinal gap became active")
	}
	// Remove the staged segment as the owner to simulate recovery.
	mustExec(t, f.roles.Owner, "DELETE FROM lake_segments WHERE id=$1", gap.ID)
	if err := f.normalizer.ActivateLakeGeneration(f.ctx(t), live, "generation2", two); err == nil {
		t.Error("generation with missing rows became active")
	}
	f.hidden(t, f.actorID, "generation2")
	if got := count(t, f.roles.Owner, "SELECT count(*) FROM jobs WHERE id=$1 AND status='running'", live.JobID); got != 1 {
		t.Fatal("failed activation completed the intent")
	}
	spec.Ordinal = 1
	mixedSpec := spec
	mixedSpec.MappingVersion = "other-map"
	mixed := f.seal(t, mixedSpec, "offset:1")
	if err := f.normalizer.PublishSegment(f.ctx(t), live, mixed, analysis.Coverage{Fallback: 1}); err == nil {
		t.Error("one generation accepted two mapping versions")
	}
	second := f.seal(t, spec, "offset:1")
	if err := f.normalizer.PublishSegment(f.ctx(t), live, second, analysis.Coverage{Fallback: 1}); err != nil {
		t.Fatal(err)
	}
	contents, err := f.root.ReadFile(second.StorageKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.root.Remove(second.StorageKey); err != nil {
		t.Fatal(err)
	}
	if err := f.normalizer.ActivateLakeGeneration(f.ctx(t), live, "generation2", two); err == nil {
		t.Error("generation with a missing file became active")
	}
	f.hidden(t, f.actorID, "generation2")
	bad := bytes.Clone(contents)
	bad[len(bad)/2] ^= 1
	if err := f.root.WriteFile(second.StorageKey, bad, 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.normalizer.ActivateLakeGeneration(f.ctx(t), live, "generation2", two); err == nil {
		t.Error("generation with a changed file checksum became active")
	}
	if err := f.root.WriteFile(second.StorageKey, contents, 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.normalizer.ActivateLakeGeneration(f.ctx(t), live, "generation2", two); err != nil {
		t.Fatal(err)
	}
}

// Drop the successful COMMIT reply after the activation statement has run.
type lakeLostReply struct {
	net.Conn
	dropped  *atomic.Bool
	activate bool
	drop     bool
}

func (c *lakeLostReply) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err == nil && n == len(p) && len(p) > 5 && p[0] == 'Q' && !c.dropped.Load() {
		query := bytes.ToLower(bytes.TrimSuffix(p[5:], []byte{0}))
		if bytes.Contains(query, []byte("select lake_activate_generation(")) {
			c.activate = true
		}
		if c.activate && bytes.Equal(query, []byte("commit")) {
			c.drop = true
		}
	}
	return n, err
}

func (c *lakeLostReply) Read(p []byte) (int, error) {
	if !c.drop {
		return c.Conn.Read(p)
	}
	var header [5]byte
	for {
		if _, err := io.ReadFull(c.Conn, header[:]); err != nil {
			return 0, err
		}
		remaining := int64(binary.BigEndian.Uint32(header[1:])) - 4
		if remaining < 0 {
			return 0, io.ErrUnexpectedEOF
		}
		if header[0] == 'Z' && remaining == 1 {
			var status [1]byte
			if _, err := io.ReadFull(c.Conn, status[:]); err != nil {
				return 0, err
			}
			c.dropped.Store(status[0] == 'I')
			c.Conn.Close()
			return 0, io.ErrUnexpectedEOF
		}
		if _, err := io.CopyN(io.Discard, c.Conn, remaining); err != nil {
			return 0, err
		}
	}
}

func checkLakeLostCommit(t *testing.T) {
	f := newLakeFixture(t)
	lease := f.start(t, "revision1")
	segment := f.seal(t, f.spec(lease, "generation1", 0), "offset:0")
	coverage := analysis.Coverage{Parsed: 1}
	if err := f.normalizer.PublishSegment(f.ctx(t), lease, segment, coverage); err != nil {
		t.Fatal(err)
	}
	cfg := f.roles.RoleConfig(ledger.RoleNormalizer)
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	cfg.ConnConfig.TLSConfig = nil
	cfg.ConnConfig.Fallbacks = nil
	dial := cfg.ConnConfig.DialFunc
	var dropped atomic.Bool
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &lakeLostReply{Conn: conn, dropped: &dropped}, nil
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	worker := &ledger.DB{Pool: pool}
	if err := worker.ActivateLakeGeneration(f.ctx(t), lease, "generation1", coverage); err != nil || !dropped.Load() {
		t.Fatalf("ambiguous commit = %v, reply dropped=%t", err, dropped.Load())
	}
	if err := f.normalizer.ActivateLakeGeneration(f.ctx(t), lease, "generation1", coverage); err != nil {
		t.Fatalf("completed generation receipt was lost: %v", err)
	}
	if err := f.normalizer.ActivateLakeGeneration(f.ctx(t), lease, "generation1", analysis.Coverage{Parsed: 2}); err == nil {
		t.Error("bad coverage was treated as an exact activation retry")
	}
	f.visible(t, "", 1, "complete")
}

func checkLakeDeferred(t *testing.T) {
	f := newLakeFixture(t)
	lease := f.start(t, "revision1")
	spec := f.spec(lease, "generation1", 0)
	spec.StoragePressure = func(context.Context) analysis.Pressure {
		return analysis.StoragePressure(512<<20, 16<<30, analysis.DefaultFreeSpacePercent)
	}
	w, err := parquet.OpenWriter(f.ctx(t), f.root, spec)
	if w != nil {
		w.Abort()
	}
	if !errors.Is(err, parquet.ErrStorageDeferred) {
		t.Fatalf("storage floor did not defer writer: %v", err)
	}
	if p, err := f.roles.API.AnalysisProgress(t.Context(), f.caseID, f.actorID); err != nil || p.Pending != 1 || p.Active != 0 ||
		!slices.Contains(p.Reasons, "storage_pressure") {
		t.Errorf("pressure did not preserve documented retry: %+v, %v", p, err)
	}
	f.hidden(t, f.actorID, "")
	mustExec(t, f.roles.Owner, "UPDATE jobs SET run_after=clock_timestamp()-interval '1 second' WHERE id=$1", lease.JobID)
	retry := f.claim(t)
	if retry.JobID != lease.JobID || retry.Generation <= lease.Generation {
		t.Fatal("deferral lost its durable retry")
	}
}

func checkLakeUpgrade(t *testing.T) {
	fresh := ledgertest.OpenUnmigrated(t)
	if n, err := ledger.MigrateTo(t.Context(), fresh.Pool, 22); err != nil || n != 22 {
		t.Fatalf("fresh manifest migrations = %d, %v", n, err)
	}
	upgraded := ledgertest.OpenUnmigrated(t)
	if n, err := ledger.MigrateTo(t.Context(), upgraded.Pool, 21); err != nil || n != 21 {
		t.Fatalf("baseline migrations = %d, %v", n, err)
	}
	caseID, actorID := queueCase(t, upgraded, "fixture-upgrade")
	evidenceID := queueEvidence(t, upgraded, caseID, actorID)
	a, err := queueAdmit(t.Context(), upgraded, caseID, evidenceID, "before-upgrade", 12)
	if err != nil || a.State != "admitted" {
		t.Fatalf("existing analysis intent = %+v, %v", a, err)
	}
	if _, err := ledger.MigrateTo(t.Context(), upgraded.Pool, 22); err != nil {
		t.Fatal(err)
	}
	if p, err := upgraded.AnalysisProgress(t.Context(), caseID, actorID); err != nil || p.Pending != 1 {
		t.Errorf("upgrade changed the pending intent: %+v, %v", p, err)
	}
	want := map[string][]string{
		"lake_publish_segment": {"fartex_normalizer"}, "lake_pending_generation": {"fartex_normalizer"},
		"lake_activate_generation": {"fartex_normalizer"}, "lake_read_generation": {"fartex_api"},
		"lake_invalidate_generation": {}, "lake_valid_coverage": {}, "lake_require_activation": {},
	}
	for label, db := range map[string]*ledger.DB{"fresh": fresh, "from_0021": upgraded} {
		t.Run(label, func(t *testing.T) {
			if version, err := db.SchemaVersion(t.Context()); err != nil || version != 22 {
				t.Errorf("lake schema version = %d, %v", version, err)
			}
			rows, err := db.Query(t.Context(), `SELECT p.proname,p.prosecdef,
				p.proconfig=ARRAY[format('search_path=pg_catalog, %I, pg_temp',current_schema())],
				EXISTS (SELECT FROM aclexplode(COALESCE(p.proacl,acldefault('f',p.proowner))) a
					WHERE a.grantee=0 AND a.privilege_type='EXECUTE'),
				ARRAY(SELECT r.rolname::text FROM pg_roles r
					WHERE r.rolname LIKE 'fartex\_%' AND has_function_privilege(r.oid,p.oid,'EXECUTE') ORDER BY r.rolname)
				FROM pg_proc p WHERE p.pronamespace=current_schema()::regnamespace AND p.proname LIKE 'lake\_%'`)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			seen := make(map[string]bool)
			for rows.Next() {
				var name string
				var definer, pinned, public bool
				var roles []string
				if err := rows.Scan(&name, &definer, &pinned, &public, &roles); err != nil {
					t.Fatal(err)
				}
				allowed, known := want[name]
				if seen[name] || !known || !definer || !pinned || public || !slices.Equal(allowed, roles) {
					t.Errorf("%s has definer=%t pinned=%t public=%t executors=%v", name, definer, pinned, public, roles)
				}
				seen[name] = true
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			for name := range want {
				if !seen[name] {
					t.Errorf("lake function %s missing", name)
				}
			}
		})
	}
}

func checkLakeSweepFence(t *testing.T) {
	f := newLakeFixture(t)
	lease := f.start(t, "revision1")
	spec := f.spec(lease, "generation1", 0)
	segment := f.seal(t, spec, "offset:0")
	one := analysis.Coverage{Parsed: 1}
	entered := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	swept := make(chan error, 1)
	go func() {
		swept <- f.roles.Owner.GuardLakeOrphan(t.Context(), segment.StorageKey, func(ctx context.Context, _ string) (bool, error) {
			close(entered)
			select {
			case <-release:
				return true, nil
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}, func() error { return f.root.Remove(segment.StorageKey) })
	}()
	select {
	case <-entered:
	case err := <-swept:
		t.Fatalf("sweeper did not acquire the guard: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("sweeper did not start")
	}

	published := make(chan error, 1)
	go func() { published <- f.normalizer.PublishSegment(f.ctx(t), lease, segment, one) }()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(5 * time.Second)
wait:
	for {
		select {
		case err := <-published:
			t.Fatalf("publication bypassed the sweep lock: %v", err)
		case <-deadline:
			t.Fatal("publication never waited on the sweep lock")
		case <-tick.C:
			if count(t, f.roles.Owner, "SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND NOT granted AND database=(SELECT oid FROM pg_database WHERE datname=current_database())") > 0 {
				break wait
			}
		}
	}
	close(release)
	if err := <-swept; err != nil {
		t.Fatal(err)
	}
	if err := <-published; !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("publication did not detect removal before verification: %v", err)
	}
	f.hidden(t, f.actorID, "")
	segment = f.seal(t, spec, "offset:0")
	if err := f.normalizer.PublishSegment(f.ctx(t), lease, segment, one); err != nil {
		t.Fatal(err)
	}
	if err := f.roles.Owner.GuardLakeOrphan(t.Context(), segment.StorageKey,
		func(context.Context, string) (bool, error) { return true, nil },
		func() error { return errors.New("guard attempted to delete a staged manifest") }); err != nil {
		t.Fatal(err)
	}
	if err := f.normalizer.ActivateLakeGeneration(f.ctx(t), lease, "generation1", one); err != nil {
		t.Fatal(err)
	}
	f.visible(t, "generation1", 1, "complete")
}
