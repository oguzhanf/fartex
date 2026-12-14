package lakequery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/analysis/parquet"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

type queryRow struct {
	source, message string
	clock           analysis.EventTime
}

const queryOriginal = "synthetic audited records with independently justified times"
const queryMapping = "mapping1"

var queryBaseTime = time.Date(2026, 1, 3, 10, 11, 12, 0, time.UTC)

func queryTime(instant time.Time) *time.Time { return &instant }

func queryClock(best, earliest, latest time.Time) analysis.EventTime {
	return analysis.EventTime{BestUTC: &best, EarliestUTC: &earliest, LatestUTC: &latest,
		Claimed: best.Format(time.RFC3339Nano), Zone: "UTC", Basis: "synthetic clock", Precision: time.Nanosecond,
		ObservedAt: best.Add(2 * time.Second), IngestedAt: best.Add(3 * time.Second)}
}

func queryDigest(src string) string {
	sum := sha256.Sum256([]byte(src))
	return hex.EncodeToString(sum[:])
}

func openQueryRoot(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func queryHealthy(context.Context) analysis.Pressure {
	return analysis.StoragePressure(8<<30, 16<<30, analysis.DefaultFreeSpacePercent)
}

func sealQueryRows(t *testing.T, root *os.Root, lease analysis.Lease, original, generation string, rows []queryRow) (analysis.Segment, []analysis.Event) {
	t.Helper()
	spec := parquet.BuildSpec{
		Lease: lease, GenerationID: generation, ScopeRevision: lease.Revision, SourceSHA256: queryDigest(original),
		SourceSize: int64(len(original)), SourceFormat: "audit", ParserVersion: "parser1",
		SchemaVersion: "1.10", MappingVersion: queryMapping, MaxRows: int64(len(rows)), MaxBytes: 128 << 10,
		StoragePressure: queryHealthy, RecordDeferral: func(context.Context, analysis.Lease) error {
			return errors.New("unexpected test fixture storage deferral")
		},
	}
	w, err := parquet.OpenWriter(t.Context(), root, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Abort()
	events := make([]analysis.Event, 0, len(rows))
	for i, row := range rows {
		ref := analysis.RawRef{CaseID: lease.CaseID, EvidenceID: lease.EvidenceID, SHA256: spec.SourceSHA256,
			Size: spec.SourceSize, Format: spec.SourceFormat, Locator: fmt.Sprintf("offset:%d", i)}
		events = append(events, analysis.Event{
			Ref: ref, ID: analysis.EventID(ref), SourceID: row.source, Time: row.clock,
			ClassUID: 6003, ParserVersion: spec.ParserVersion, SchemaVersion: spec.SchemaVersion, MappingVersion: spec.MappingVersion,
			Fields: map[string]string{"message": row.message}, OCSF: []byte(`{"activity_id":1}`),
		})
	}
	if err := w.Append(t.Context(), events); err != nil {
		t.Fatal(err)
	}
	seg, err := w.Seal(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return seg, events
}

type queryFixture struct {
	roles      *ledgertest.Roles
	normalizer *ledger.DB
	root       *os.Root
	store      *evidence.Store
}

type queryCase struct{ caseID, actorID string }
type querySource struct {
	queryCase
	evidenceID, original string
}

func newQueryFixture(t *testing.T) queryFixture {
	t.Helper()
	if os.Getenv("FXM3_QUERY_BIN") != "" && os.Getenv("FARTEX_TEST_DB_URL") == "" {
		t.Fatal("native query qualification requires FARTEX_TEST_DB_URL")
	}
	roles := ledgertest.OpenRoles(t)
	if err := ledger.SetRolePasswords(t.Context(), roles.Owner.Pool, map[string]string{
		ledger.RoleNormalizer: ledgertest.TestRolePassword(ledger.RoleNormalizer),
	}); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), roles.RoleConfig(ledger.RoleNormalizer))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store, err := evidence.OpenStore(t.TempDir(), "lake-query-test")
	if err != nil {
		t.Fatal(err)
	}
	return queryFixture{roles: roles, normalizer: &ledger.DB{Pool: pool}, root: openQueryRoot(t), store: store}
}

func (f queryFixture) newCase(t *testing.T, name string) queryCase {
	t.Helper()
	c := queryCase{caseID: ledger.NewID(), actorID: ledger.NewID()}
	f.exec(t, "INSERT INTO operators(id,name) VALUES ($1,$2)", c.actorID, name)
	f.exec(t, "INSERT INTO cases(id,ref,title,created_by) VALUES ($1,$2,'synthetic query fixture',$3)", c.caseID, c.caseID, c.actorID)
	return c
}

func (f queryFixture) addSource(t *testing.T, c queryCase, label string, granted bool) querySource {
	t.Helper()
	src := querySource{queryCase: c, evidenceID: ledger.NewID(), original: queryOriginal + " " + label}
	digest, size, err := f.store.Put(t.Context(), strings.NewReader(src.original), 1024)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO evidence(id,case_id,sha256,size_bytes,kind,original_name,source,stored_at,added_by)
		VALUES ($1,$2,$3,$4,'file','synthetic','{}','fixture','fixture')`, src.evidenceID, src.caseID, digest, size)
	f.exec(t, "INSERT INTO analysis_sources(case_id,evidence_id) VALUES ($1,$2)", src.caseID, src.evidenceID)
	if granted {
		f.grant(t, src, src.actorID)
	}
	return src
}

func (f queryFixture) grant(t *testing.T, src querySource, actor string) {
	t.Helper()
	f.exec(t, "INSERT INTO analysis_readers(case_id,evidence_id,actor_id) VALUES ($1,$2,$3)", src.caseID, src.evidenceID, actor)
}

func (f queryFixture) revoke(t *testing.T, src querySource) {
	t.Helper()
	f.exec(t, "DELETE FROM analysis_readers WHERE case_id=$1 AND evidence_id=$2 AND actor_id=$3", src.caseID, src.evidenceID, src.actorID)
}

func (f queryFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.roles.Owner.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f queryFixture) admit(t *testing.T, src querySource, revision string) analysis.Lease {
	t.Helper()
	a, err := f.roles.API.AdmitAnalysis(t.Context(), analysis.WorkSpec{CaseID: src.caseID, EvidenceID: src.evidenceID,
		Kind: analysis.KindNormalize, Revision: revision, EstimatedBytes: int64(len(src.original))})
	if err != nil || a.State != "admitted" {
		t.Fatalf("admit fixture normalization = %+v, %v", a, err)
	}
	lease, err := f.normalizer.ClaimAnalysis(t.Context(), analysis.KindNormalize, "synthetic-worker", queryHealthy(t.Context()))
	if err != nil || lease == nil || lease.EvidenceID != src.evidenceID || lease.JobID != a.JobID {
		t.Fatalf("claim fixture normalization = %+v, %v", lease, err)
	}
	return *lease
}

func (f queryFixture) publish(t *testing.T, lease analysis.Lease, src querySource, generation string, rows []queryRow, coverage analysis.Coverage) (analysis.Segment, []analysis.Event) {
	t.Helper()
	seg, events := sealQueryRows(t, f.root, lease, src.original, generation, rows)
	ctx := ledger.WithLakeRoot(t.Context(), f.root)
	if err := f.normalizer.PublishSegment(ctx, lease, seg, coverage); err != nil {
		t.Fatalf("publish fixture segment: %v", err)
	}
	if err := f.normalizer.ActivateLakeGeneration(ctx, lease, generation, coverage); err != nil {
		t.Fatalf("activate fixture generation: %v", err)
	}
	return seg, events
}

func (f queryFixture) snapshot(t *testing.T, c queryCase, q analysis.Query) analysis.Snapshot {
	t.Helper()
	snap, err := f.roles.API.QuerySnapshot(t.Context(), c.caseID, c.actorID, q)
	if err != nil {
		t.Fatalf("obtain authorized snapshot: %v", err)
	}
	if snap.ID == "" || snap.ScopeRevision == "" || snap.CaseID != c.caseID || snap.ActorID != c.actorID {
		t.Fatal("ledger returned an unbound snapshot")
	}
	return snap
}

func (f queryFixture) client(engine Engine) *Client {
	return &Client{Broker: &Broker{Authority: f.roles.API, Root: f.root, Engine: engine, CursorKey: testCursorKey(),
		RecordRefusal: f.roles.API.RecordQueryRefusal}}
}

func configuredQueryWorker(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("FXM3_QUERY_BIN")
	if bin == "" {
		if os.Getenv("FXM3_QUERY_URL") != "" {
			t.Fatal("FXM3_QUERY_BIN is required when the worker endpoint is configured")
		}
		t.Skip("FXM3_QUERY_BIN is unset. Run with a pinned separate DuckDB worker to qualify native IPC.")
	}
	return bin
}

func configuredQueryIPC(t *testing.T) *IPCClient {
	t.Helper()
	configuredQueryWorker(t)
	endpoint := os.Getenv("FXM3_QUERY_URL")
	if !strings.HasPrefix(endpoint, "unix:///") {
		t.Fatal("native query qualification requires a private Unix socket in FXM3_QUERY_URL")
	}
	key, err := hex.DecodeString(os.Getenv("FXM3_QUERY_KEY"))
	if err != nil || len(key) != 32 {
		t.Fatal("native query qualification requires a 32-byte hexadecimal FXM3_QUERY_KEY")
	}
	return &IPCClient{URL: endpoint, Key: key}
}

func checkQueryWorkerSelfTest(t *testing.T) {
	bin := configuredQueryWorker(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--self-test")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"LC_ALL=C", "TZ=UTC", "TMPDIR=" + cmd.Dir}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("pinned worker self-test failed: %v", err)
	}
	var report struct {
		Version     string
		ParquetRows int `json:"parquet_rows"`
		Extensions  map[string]map[string]bool
		Settings    map[string]bool
		Denied      map[string]bool
	}
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatalf("decode worker self-test report: %v", err)
	}
	if report.Version != "v2.0.1" || report.ParquetRows != 1 {
		t.Errorf("self-test reports DuckDB %q and %d staged Parquet rows", report.Version, report.ParquetRows)
	}
	for _, name := range []string{"tpch", "tpcds"} {
		for field, want := range map[string]bool{"loaded": false, "installed": false, "built_in": false, "load_denied": true} {
			got, present := report.Extensions[name][field]
			if !present || got != want {
				t.Errorf("extension %s field %s = %t (reported %t), want %t", name, field, got, present, want)
			}
		}
	}
	for name, want := range map[string]bool{
		"autoload_known_extensions": false, "autoinstall_known_extensions": false,
		"allow_unsigned_extensions": false, "allow_community_extensions": false, "allow_persistent_secrets": false,
		"enable_external_access": false, "lock_configuration": true,
	} {
		got, present := report.Settings[name]
		if !present || got != want {
			t.Errorf("worker setting %s = %t (reported %t), want %t", name, got, present, want)
		}
	}
	for _, operation := range []string{"dbgen", "dsdgen", "unlisted_file", "outside_file", "attach", "export", "network",
		"reenable_external_access", "load_httpfs"} {
		if !report.Denied[operation] {
			t.Errorf("worker did not demonstrate denial of %s", operation)
		}
	}
}

func checkQueryWorkerIsolation(t *testing.T) {
	ipc := configuredQueryIPC(t)
	f := newQueryFixture(t)
	c := f.newCase(t, "synthetic reader A")
	otherCase := f.newCase(t, "synthetic reader B")
	visible := f.addSource(t, c, "readable source", true)
	hidden := f.addSource(t, c, "restricted source", false)
	other := f.addSource(t, otherCase, "other case source", true)
	// An evidence grant alone cannot confer case membership.
	f.grant(t, other, c.actorID)
	marker := "sample '[%_]?,=tuple"
	row := []queryRow{{source: marker, message: marker}, {source: marker, message: "second authorized row"}}
	seg, visibleEvents := f.publish(t, f.admit(t, visible, "revision1"), visible, "generation1", row,
		analysis.Coverage{Parsed: 2})
	hiddenSeg, hiddenEvents := f.publish(t, f.admit(t, hidden, "revision1"), hidden, "generation1",
		[]queryRow{{source: marker, message: "restricted source record"}},
		analysis.Coverage{Fallback: 1, Skipped: 1, Unknown: true, ReasonCodes: []analysis.CoverageReason{analysis.CoverageSourceGap}})
	otherSeg, otherEvents := f.publish(t, f.admit(t, other, "revision1"), other, "generation1",
		[]queryRow{{source: marker, message: "other case record"}}, analysis.Coverage{Parsed: 1})
	client := f.client(ipc)
	q := analysis.Query{IncludeUnknown: true, EqualField: "source_id", EqualValue: marker}
	snap := f.snapshot(t, c, q)
	if len(snap.Segments) != 1 || snap.Segments[0].ID != seg.ID {
		t.Fatal("snapshot did not enumerate only the authorized manifest")
	}
	page := searchQuery(t, client, snap, q)
	requireQueryEvents(t, page.Events, orderedQueryIDs(visibleEvents...)...)
	if page.SnapshotID != snap.ID || page.Coverage.Parsed != 2 || page.Coverage.Fallback != 0 ||
		page.Coverage.Skipped != 0 || len(page.Coverage.ReasonCodes) != 0 {
		t.Fatal("ordered page did not retain authorized coverage")
	}
	one := q
	one.Limit = 1
	first := searchQuery(t, client, snap, one)
	if len(first.Events) != 1 || first.NextCursor == "" {
		t.Fatal("expected a cursor for the second authorized event")
	}
	one.Cursor = first.NextCursor

	t.Run("authenticated_ipc", func(t *testing.T) {
		wrong := *ipc
		wrong.Key = bytes.Clone(ipc.Key)
		wrong.Key[0] ^= 1
		page, err := f.client(&wrong).Search(t.Context(), snap, q)
		assertRejectedPage(t, page, err)
		page = searchQuery(t, client, snap, q)
		requireQueryEvents(t, page.Events, orderedQueryIDs(visibleEvents...)...)
	})
	t.Run("case_membership_and_hidden_evidence", func(t *testing.T) {
		cross, err := f.roles.API.QuerySnapshot(t.Context(), other.caseID, c.actorID, q)
		if !errors.Is(err, ledger.ErrNotFound) || !reflect.DeepEqual(cross, analysis.Snapshot{}) {
			t.Error("a matching grant exposed a nonmember case snapshot")
		}
		detail, err := client.GetEvent(t.Context(), snap, visibleEvents[0].ID)
		if err != nil {
			t.Fatalf("authorized event detail: %v", err)
		}
		requireQueryDetail(t, detail, visibleEvents[0])
		for _, target := range []struct {
			id      string
			segment analysis.Segment
		}{
			{hiddenEvents[0].ID, hiddenSeg},
			{otherEvents[0].ID, otherSeg},
		} {
			detail, err := client.GetEvent(t.Context(), snap, target.id)
			assertEmptyEvent(t, detail, err)
			forged := snap
			forged.Segments = append(slices.Clone(snap.Segments), target.segment)
			forged.Coverage = analysis.Coverage{Parsed: 700}
			page, err := client.Search(t.Context(), forged, q)
			assertRejectedPage(t, page, err)
		}
		forged := snap
		forged.ActorID = other.actorID
		page, err := client.Search(t.Context(), forged, q)
		assertRejectedPage(t, page, err)
		otherSnapshot := f.snapshot(t, otherCase, q)
		page, err = client.Search(t.Context(), otherSnapshot, one)
		assertClosedPage(t, page, err, ErrStaleCursor)

		zero := searchQuery(t, client, snap, analysis.Query{IncludeUnknown: true, Contains: "restricted source record"})
		if len(zero.Events) != 0 || zero.NextCursor != "" || zero.SnapshotID != snap.ID ||
			zero.Coverage.Parsed != 2 || zero.Coverage.Fallback != 0 || zero.Coverage.Skipped != 0 {
			t.Error("a hidden-source search exposed records or distorted authorized coverage")
		}
	})
	t.Run("tamper_is_audited_and_prior_page_cannot_be_reused", func(t *testing.T) {
		original, err := f.root.ReadFile(seg.StorageKey)
		if err != nil {
			t.Fatal(err)
		}
		info, err := f.root.Stat(seg.StorageKey)
		if err != nil {
			t.Fatal(err)
		}
		mode := info.Mode().Perm()
		overwrite := func(content []byte) error {
			if err := f.root.Chmod(seg.StorageKey, mode|0200); err != nil {
				return err
			}
			writeErr := f.root.WriteFile(seg.StorageKey, content, mode)
			return errors.Join(writeErr, f.root.Chmod(seg.StorageKey, mode))
		}
		t.Cleanup(func() {
			if err := overwrite(original); err != nil {
				t.Error(err)
			}
		})
		changed := bytes.Clone(original)
		changed[len(changed)/2] ^= 1
		if err := overwrite(changed); err != nil {
			t.Fatal(err)
		}
		page, err := client.Search(t.Context(), snap, q)
		assertClosedPage(t, page, err, ErrSegment)
		var count int
		err = f.roles.Owner.QueryRow(t.Context(), `SELECT count(*) FROM audit_log
			WHERE action='lake.query_refused' AND object_type='lake_segment' AND object_id=$1 AND detail->>'reason'='segment_refused'`,
			seg.ID).Scan(&count)
		if err != nil || count != 1 {
			t.Errorf("recorded segment refusals = %d, error = %v", count, err)
		}
	})
	t.Run("revocation_cancels_running_read", func(t *testing.T) {
		checkQueryRunningRevocation(t, f, ipc, visible, snap, q)
	})
	t.Run("revoked_before_response", func(t *testing.T) {
		revoked := make(chan error, 1)
		restrict := f.client(testEngine(func(ctx context.Context, req EngineRequest, in []SegmentInput) ([]analysis.Event, error) {
			rows, err := ipc.Search(ctx, req, in)
			if err != nil {
				return nil, err
			}
			if len(rows) != 2 {
				return nil, fmt.Errorf("prepublication worker returned %d rows, want 2", len(rows))
			}
			tag, err := f.roles.Owner.Exec(t.Context(), "DELETE FROM analysis_readers WHERE case_id=$1 AND evidence_id=$2 AND actor_id=$3",
				visible.caseID, visible.evidenceID, visible.actorID)
			if err == nil && tag.RowsAffected() != 1 {
				err = errors.New("prepublication test did not remove the grant")
			}
			revoked <- err
			return rows, err
		}))
		page, err := restrict.Search(t.Context(), snap, q)
		select {
		case revokeErr := <-revoked:
			if revokeErr != nil {
				t.Fatalf("revoke scope before publication: %v", revokeErr)
			}
		default:
			t.Fatalf("worker did not complete its authorized scan and revoke before publication: %v", err)
		}
		assertRejectedPage(t, page, err)
		superseded, err := f.roles.API.QuerySnapshot(t.Context(), c.caseID, c.actorID, q)
		if !errors.Is(err, ledger.ErrNotFound) || !reflect.DeepEqual(superseded, analysis.Snapshot{}) {
			t.Error("a fresh snapshot exposed a case with no processing grant")
		}
		page, err = client.Search(t.Context(), snap, q)
		assertRejectedPage(t, page, err)
		page, err = client.Search(t.Context(), snap, one)
		assertRejectedPage(t, page, err)
		event, err := client.GetEvent(t.Context(), snap, visibleEvents[0].ID)
		assertEmptyEvent(t, event, err)
	})
}

type queryReadFunc func([]byte) (int, error)

func (r queryReadFunc) Read(p []byte) (int, error) { return r(p) }

func checkQueryRunningRevocation(t *testing.T, f queryFixture, ipc *IPCClient, src querySource, snap analysis.Snapshot, q analysis.Query) {
	t.Helper()
	started := make(chan struct{})
	stopped := make(chan error, 1)
	type result struct {
		page analysis.QueryPage
		err  error
	}
	done := make(chan result, 1)
	client := f.client(testEngine(func(ctx context.Context, req EngineRequest, in []SegmentInput) ([]analysis.Event, error) {
		if len(in) != 1 {
			return nil, fmt.Errorf("running read received %d input streams, want 1", len(in))
		}
		stream := slices.Clone(in)
		stream[0].Reader = queryReadFunc(func([]byte) (int, error) {
			close(started)
			<-ctx.Done()
			stopped <- ctx.Err()
			return 0, ctx.Err()
		})
		return ipc.Search(ctx, req, stream)
	}))
	client.Broker.Limits.Timeout = 6 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() {
		page, err := client.Search(ctx, snap, q)
		done <- result{page, err}
	}()
	select {
	case <-started:
	case r := <-done:
		t.Fatalf("search did not reach the engine: %v", r.err)
	case <-ctx.Done():
		t.Fatal("search did not reach the engine before the caller expired")
	}
	f.revoke(t, src)
	defer f.grant(t, src, src.actorID)
	deadline := time.NewTimer(4 * time.Second)
	defer deadline.Stop()
	select {
	case err := <-stopped:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("revoked engine returned %v, want authorization cancellation", err)
		}
	case <-deadline.C:
		t.Fatal("the broker did not cancel the running read after revocation")
	}
	select {
	case r := <-done:
		assertRejectedPage(t, r.page, r.err)
	case <-ctx.Done():
		t.Fatal("cancelled search did not return")
	}
}

func assertRejectedPage(t *testing.T, page analysis.QueryPage, err error) {
	t.Helper()
	if err == nil {
		t.Error("the query unexpectedly succeeded")
	}
	assertClosedPage(t, page, err, err)
}

func assertEmptyEvent(t *testing.T, event analysis.Event, err error) {
	t.Helper()
	if err == nil || !reflect.DeepEqual(event, analysis.Event{}) {
		t.Error("unauthorized event detail returned an event or omitted the error")
	}
}

func searchQuery(t *testing.T, client *Client, snap analysis.Snapshot, q analysis.Query) analysis.QueryPage {
	t.Helper()
	page, err := client.Search(t.Context(), snap, q)
	if err != nil {
		t.Fatalf("authorized search failed: %v", err)
	}
	return page
}

func sameQueryTime(got, want *time.Time) bool {
	if want == nil {
		return got == nil
	}
	return got != nil && got.Equal(*want)
}

func requireQueryEvents(t *testing.T, got []analysis.Event, want ...analysis.Event) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("event count = %d, want %d", len(got), len(want))
	}
	for i, event := range got {
		if event.ID != want[i].ID || event.Ref != want[i].Ref || event.SourceID != want[i].SourceID ||
			event.Time.Claimed != want[i].Time.Claimed || !sameQueryTime(event.Time.BestUTC, want[i].Time.BestUTC) ||
			!sameQueryTime(event.Time.EarliestUTC, want[i].Time.EarliestUTC) || !sameQueryTime(event.Time.LatestUTC, want[i].Time.LatestUTC) ||
			event.Fields["message"] != want[i].Fields["message"] {
			t.Errorf("event %d differed from the authorized fixture", i)
		}
	}
}

func requireQueryDetail(t *testing.T, got, want analysis.Event) {
	t.Helper()
	requireQueryEvents(t, []analysis.Event{got}, want)
	if got.ClassUID != want.ClassUID || got.ParserVersion != want.ParserVersion || got.SchemaVersion != want.SchemaVersion ||
		got.MappingVersion != want.MappingVersion || got.Time.Zone != want.Time.Zone || got.Time.Basis != want.Time.Basis ||
		got.Time.Precision != want.Time.Precision || !got.Time.ObservedAt.Equal(want.Time.ObservedAt) ||
		!got.Time.IngestedAt.Equal(want.Time.IngestedAt) || !reflect.DeepEqual(got.Fields, want.Fields) {
		t.Error("event detail did not preserve the versioned event envelope")
	}
	var gotOCSF, wantOCSF map[string]any
	if json.Unmarshal(got.OCSF, &gotOCSF) != nil || json.Unmarshal(want.OCSF, &wantOCSF) != nil || !reflect.DeepEqual(gotOCSF, wantOCSF) {
		t.Error("event detail did not preserve OCSF projection")
	}
}

func orderedQueryIDs(events ...analysis.Event) []analysis.Event {
	out := slices.Clone(events)
	slices.SortFunc(out, func(a, b analysis.Event) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func checkQueryCoverageAcrossEvidence(t *testing.T) {
	ipc := configuredQueryIPC(t)
	f := newQueryFixture(t)
	c := f.newCase(t, "synthetic coverage reader")
	a := f.addSource(t, c, "fully covered evidence", true)
	b := f.addSource(t, c, "partially covered evidence", true)
	start := queryBaseTime
	middle := start.Add(10 * time.Minute)
	end := start.Add(20 * time.Minute)
	full := analysis.CoverageRange{FromUTC: start, ToUTC: end}
	partial := analysis.CoverageRange{FromUTC: start, ToUTC: middle}
	f.publish(t, f.admit(t, a, "revision1"), a, "generation1", []queryRow{
		{source: "source-a", message: "first verified record", clock: queryClock(start, start, start)},
		{source: "source-a", message: "last verified record", clock: queryClock(end, end, end)},
	}, analysis.Coverage{Parsed: 2, VerifiedRanges: []analysis.CoverageRange{full}})
	f.publish(t, f.admit(t, b, "revision1"), b, "generation1", []queryRow{
		{source: "source-b", message: "partially covered record", clock: queryClock(middle, middle, middle)},
	}, analysis.Coverage{Parsed: 1, VerifiedRanges: []analysis.CoverageRange{partial}})

	q := analysis.Query{From: queryTime(start), To: queryTime(end), Contains: "absent synthetic marker"}
	snap := f.snapshot(t, c, q)
	client := f.client(ipc)
	for _, tc := range []struct {
		name, evidenceID string
		wantRange        analysis.CoverageRange
		wantParsed       uint64
		wantUnknown      bool
	}{
		{name: "all", wantRange: partial, wantParsed: 3, wantUnknown: true},
		{name: "full", evidenceID: a.evidenceID, wantRange: full, wantParsed: 2},
		{name: "partial", evidenceID: b.evidenceID, wantRange: partial, wantParsed: 1, wantUnknown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filter := q
			if tc.evidenceID != "" {
				filter.EqualField, filter.EqualValue = "evidence_id", tc.evidenceID
			}
			page := searchQuery(t, client, snap, filter)
			requireQueryEvents(t, page.Events)
			if page.NextCursor != "" || page.SnapshotID != snap.ID {
				t.Fatal("empty result lost its authorized snapshot")
			}
			coverage := page.Coverage
			if coverage.Parsed != tc.wantParsed || coverage.Unknown != tc.wantUnknown ||
				len(coverage.VerifiedRanges) != 1 ||
				!coverage.VerifiedRanges[0].FromUTC.Equal(tc.wantRange.FromUTC) ||
				!coverage.VerifiedRanges[0].ToUTC.Equal(tc.wantRange.ToUTC) {
				t.Errorf("empty result reports coverage outside the applicable evidence: %+v", coverage)
			}
			if tc.wantUnknown {
				filter.From = queryTime(middle.Add(time.Nanosecond))
				page := searchQuery(t, client, snap, filter)
				requireQueryEvents(t, page.Events)
				if !page.Coverage.Unknown || len(page.Coverage.VerifiedRanges) != 0 {
					t.Errorf("evidence gap inherited a verified interval: %+v", page.Coverage)
				}
			}
		})
	}
	t.Run("missing", func(t *testing.T) {
		filter := q
		filter.EqualField, filter.EqualValue = "evidence_id", ledger.NewID()
		page := searchQuery(t, client, snap, filter)
		requireMissingEvidenceCoverage(t, page, snap.ID)
	})
}

func requireMissingEvidenceCoverage(t *testing.T, page analysis.QueryPage, snapshotID string) {
	t.Helper()
	requireQueryEvents(t, page.Events)
	if page.NextCursor != "" || page.SnapshotID != snapshotID {
		t.Error("missing evidence result lost its authorized snapshot")
	}
	c := page.Coverage
	if !c.Unknown || c.Parsed != 0 || c.Fallback != 0 || c.Skipped != 0 ||
		len(c.VerifiedRanges) != 0 || len(c.ReasonCodes) != 0 {
		t.Errorf("missing evidence inherited unrelated coverage: %+v", c)
	}
}

func checkQuerySegmentPrefix(t *testing.T) {
	ipc := configuredQueryIPC(t)
	for _, tc := range []struct {
		name        string
		left, right [2]time.Duration
		tied        bool
	}{
		{name: "disjoint_out_of_manifest_order", left: [2]time.Duration{3 * time.Second, 4 * time.Second},
			right: [2]time.Duration{time.Second, 2 * time.Second}},
		{name: "equal_timestamps_across_manifests", tied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := openQueryRoot(t)
			seal := func(evidence string, offsets [2]time.Duration) (analysis.Segment, []analysis.Event) {
				lease := analysis.Lease{CaseID: "case1", EvidenceID: evidence, JobID: "job1", Worker: "worker1",
					Kind: analysis.KindNormalize, Revision: "revision1", Generation: 1}
				rows := make([]queryRow, 0, len(offsets))
				for _, offset := range offsets {
					stamp := queryBaseTime.Add(offset)
					rows = append(rows, queryRow{source: evidence, clock: queryClock(stamp, stamp, stamp)})
				}
				return sealQueryRows(t, root, lease, queryOriginal, "generation1", rows)
			}
			left, leftEvents := seal("evidence1", tc.left)
			right, rightEvents := seal("evidence2", tc.right)
			want := append(slices.Clone(rightEvents), leftEvents...)
			if tc.tied {
				want = orderedQueryIDs(want...)
				if want[0].Ref.EvidenceID == left.EvidenceID {
					left, right = right, left
				}
			}
			snap := localSnapshot(left)
			snap.Segments = []analysis.Segment{left, right}
			snap.Coverage.Parsed = uint64(len(want))
			client := &Client{Broker: &Broker{Authority: testAuthority{}, Root: root, Engine: ipc, CursorKey: testCursorKey()}}
			q := analysis.Query{Limit: 1}
			for i, event := range want {
				page := searchQuery(t, client, snap, q)
				requireQueryEvents(t, page.Events, event)
				if page.TotalMatches != uint64(len(want)) {
					t.Fatalf("page %d got %d matches across segments, want %d", i, page.TotalMatches, len(want))
				}
				if (page.NextCursor != "") != (i < len(want)-1) {
					t.Fatalf("unexpected pagination boundary at row %d of %d", i+1, len(want))
				}
				q.Cursor = page.NextCursor
			}
		})
	}
}

func checkQueryCommonWorkload(t *testing.T) {
	ipc := configuredQueryIPC(t)
	f := newQueryFixture(t)
	c := f.newCase(t, "synthetic common workload reader")
	src := f.addSource(t, c, "first source", true)
	appending := f.addSource(t, c, "appending source", true)

	base := queryBaseTime
	tie := base.Add(100 * time.Nanosecond)
	near := base.Add(900 * time.Nanosecond)
	boundary := base.Add(950 * time.Nanosecond)
	outside := base.Add(time.Second)
	const special = `sample '%_\quoted" value`
	rows := []queryRow{
		{source: "source1", message: special, clock: queryClock(tie, tie, tie)},
		{source: "source1", message: "sample PZ quoted value", clock: queryClock(tie, tie, tie)},
		{source: "source1", message: "under_score", clock: queryClock(near, near, near)},
		{source: "source1", message: "rate 9%", clock: queryClock(base.Add(2*time.Second), boundary, base.Add(3*time.Second))},
		{source: "source1", message: "out of range", clock: queryClock(outside, outside, outside)},
		{source: "source1", message: "missing timestamp"},
		{source: "source1", message: "unjustified bounds", clock: analysis.EventTime{BestUTC: queryTime(base.Add(-time.Second))}},
		{source: "source1", message: "ended before range", clock: queryClock(tie.Add(-time.Nanosecond), tie.Add(-time.Nanosecond), tie.Add(-time.Nanosecond))},
	}
	coverage := analysis.Coverage{
		Parsed: uint64(len(rows)),
		VerifiedRanges: []analysis.CoverageRange{{
			FromUTC: base.Add(-time.Second), ToUTC: base.Add(4 * time.Second),
		}},
	}
	_, events := f.publish(t, f.admit(t, src, "revision1"), src, "generation1", rows, coverage)
	appendLease := f.admit(t, appending, "revision1")
	client := f.client(ipc)
	q := analysis.Query{From: queryTime(tie), To: queryTime(boundary)}
	snap := f.snapshot(t, c, q)

	known := append(orderedQueryIDs(events[0], events[1]), events[2], events[3])
	unknown := orderedQueryIDs(events[5], events[6])
	page := searchQuery(t, client, snap, q)
	requireQueryEvents(t, page.Events, known...)
	q.IncludeUnknown = true
	want := append(slices.Clone(known), unknown...)
	page = searchQuery(t, client, snap, q)
	requireQueryEvents(t, page.Events, want...)

	t.Run("coverage_window", func(t *testing.T) {
		clipped := searchQuery(t, client, snap, q).Coverage.VerifiedRanges
		if len(clipped) != 1 || !clipped[0].FromUTC.Equal(tie) || !clipped[0].ToUTC.Equal(boundary) {
			t.Errorf("verified coverage was not clipped to the requested interval: %+v", clipped)
		}

		disjoint := analysis.Query{
			From: queryTime(base.Add(5 * time.Second)), To: queryTime(base.Add(6 * time.Second)),
		}
		page := searchQuery(t, client, f.snapshot(t, c, disjoint), disjoint)
		requireQueryEvents(t, page.Events)
		if len(page.Coverage.VerifiedRanges) != 0 {
			t.Error("search outside verified coverage returned a verified interval")
		}
	})
	t.Run("production_row_limit", func(t *testing.T) {
		filter := q
		filter.Limit = 201
		page, err := client.Search(t.Context(), snap, filter)
		assertClosedPage(t, page, err, ErrLimit)
	})
	t.Run("equality", func(t *testing.T) {
		fixture := events[2]
		for _, tc := range []struct {
			field, value string
			want         []analysis.Event
		}{
			{"source_id", fixture.SourceID, known},
			{"event_id", fixture.ID, []analysis.Event{fixture}},
			{"evidence_id", fixture.Ref.EvidenceID, known},
			{"source_format", fixture.Ref.Format, known},
			{"mapping_version", fixture.MappingVersion, known},
			{"parser_version", fixture.ParserVersion, known},
			{"schema_version", fixture.SchemaVersion, known},
		} {
			t.Run(tc.field, func(t *testing.T) {
				filter := analysis.Query{From: q.From, To: q.To, EqualField: tc.field, EqualValue: tc.value}
				requireQueryEvents(t, searchQuery(t, client, snap, filter).Events, tc.want...)

				filter.EqualValue = special
				page := searchQuery(t, client, snap, filter)
				if tc.field == "evidence_id" {
					requireMissingEvidenceCoverage(t, page, snap.ID)
					return
				}
				requireQueryEvents(t, page.Events)
				if page.Coverage.Parsed != uint64(len(rows)) || page.SnapshotID != snap.ID {
					t.Error("literal equality filter changed authorized coverage")
				}
			})
		}
		t.Run("invalid_field", func(t *testing.T) {
			filter := analysis.Query{From: q.From, To: q.To, EqualField: "message", EqualValue: special}
			page, err := client.Search(t.Context(), snap, filter)
			assertClosedPage(t, page, err, ErrQuery)
		})
	})

	for _, tc := range []struct {
		name  string
		query analysis.Query
		want  []analysis.Event
	}{
		{name: "literal_percent", query: analysis.Query{Contains: "%"}, want: []analysis.Event{events[0], events[3]}},
		{name: "literal_underscore", query: analysis.Query{Contains: "_"}, want: []analysis.Event{events[0], events[2]}},
		{name: "literal_punctuation", query: analysis.Query{Contains: special}, want: []analysis.Event{events[0]}},
		{name: "empty_with_coverage", query: analysis.Query{EqualField: "source_id", EqualValue: "source10"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filter := tc.query
			filter.From, filter.To = q.From, q.To
			page := searchQuery(t, client, snap, filter)
			requireQueryEvents(t, page.Events, tc.want...)
			if page.Coverage.Parsed != uint64(len(rows)) || page.SnapshotID != snap.ID {
				t.Error("filtered search lost the snapshot's authorized coverage")
			}
		})
	}
	detail, err := client.GetEvent(t.Context(), snap, events[2].ID)
	if err != nil {
		t.Fatalf("event detail: %v", err)
	}
	requireQueryDetail(t, detail, events[2])
	detail, err = client.GetEvent(t.Context(), snap, strings.Repeat("0", 64))
	assertEmptyEvent(t, detail, err)

	q.Limit = 1
	first := searchQuery(t, client, snap, q)
	requireQueryEvents(t, first.Events, want[0])
	if first.TotalMatches != uint64(len(want)) || first.SnapshotToken == "" {
		t.Fatalf("got %d time-filtered matches, want %d and an export token", first.TotalMatches, len(want))
	}
	if first.NextCursor == "" {
		t.Fatal("first page has no cursor")
	}
	resume := q
	resume.Cursor = first.NextCursor

	next := base.Add(500 * time.Nanosecond)
	_, newEvents := f.publish(t, appendLease, appending, "generation1",
		[]queryRow{{source: "source2", message: "newly indexed record", clock: queryClock(next, next, next)}},
		analysis.Coverage{Parsed: 1})
	fresh := f.snapshot(t, c, q)
	if snap.ID == fresh.ID || len(fresh.Segments) != 2 {
		t.Fatal("fresh snapshot did not pick up the concurrent append")
	}
	export := q
	export.Limit, export.SnapshotToken = 20, first.SnapshotToken
	requireQueryEvents(t, searchQuery(t, client, fresh, export).Events, want...)

	page = first
	for i := 1; i < len(want); i++ {
		if page.NextCursor == "" {
			t.Fatalf("pagination stopped before row %d", i)
		}
		q.Cursor = page.NextCursor
		page = searchQuery(t, client, fresh, q)
		requireQueryEvents(t, page.Events, want[i])
		if page.TotalMatches != first.TotalMatches || page.SnapshotToken != first.SnapshotToken {
			t.Fatalf("page %d changed total or export token", i)
		}
		if page.SnapshotID != first.SnapshotID || !reflect.DeepEqual(page.Coverage, first.Coverage) {
			t.Errorf("page %d changed snapshot or coverage after append", i)
		}
	}
	if page.NextCursor != "" {
		t.Error("resume included rows published after the original snapshot")
	}
	q.Cursor, q.Limit = "", 20
	freshRows := append(slices.Clone(want[:2]), newEvents[0])
	freshRows = append(freshRows, want[2:]...)
	requireQueryEvents(t, searchQuery(t, client, fresh, q).Events, freshRows...)

	t.Run("cursor_is_bound_to_filter_and_authentication", func(t *testing.T) {
		altered := resume
		altered.Contains = "rate"
		page, err := client.Search(t.Context(), fresh, altered)
		assertClosedPage(t, page, err, ErrStaleCursor)
		altered = resume
		firstChar := "A"
		if strings.HasPrefix(altered.Cursor, firstChar) {
			firstChar = "B"
		}
		altered.Cursor = firstChar + altered.Cursor[1:]
		page, err = client.Search(t.Context(), fresh, altered)
		assertClosedPage(t, page, err, ErrStaleCursor)
	})

	t.Run("only_active_generations_can_resume", func(t *testing.T) {
		f.publish(t, f.admit(t, src, "revision2"), src, "generation2", rows, coverage)
		replaced := f.snapshot(t, c, q)
		page, err := client.Search(t.Context(), replaced, resume)
		assertClosedPage(t, page, err, ErrStaleCursor)
	})

	t.Run("scope_change_invalidates_cursor", func(t *testing.T) {
		current := f.snapshot(t, c, q)
		q.Limit = 1
		first := searchQuery(t, client, current, q)
		if first.NextCursor == "" {
			t.Fatal("expected a cursor before changing scope")
		}
		f.revoke(t, appending)
		changed := f.snapshot(t, c, q)
		q.Cursor = first.NextCursor
		page, err := client.Search(t.Context(), changed, q)
		assertClosedPage(t, page, err, ErrStaleCursor)
	})
}

// The opt-in workload measures the broker, IPC and a pinned DuckDB process over
// real Task 4 Parquet files. It controls scope in the fixture so that the full
// setup does not need to fit inside a live normalization lease.
func checkQuerySeededWorkload(t *testing.T) {
	size := os.Getenv("FXM3_QUERY_BENCH_ROWS")
	if size == "" {
		t.Skip("set FXM3_QUERY_BENCH_ROWS to 1000000, 10000000 or both to measure the seeded workload")
	}
	sizes := map[string][]int{"1000000": {1_000_000}, "10000000": {10_000_000}, "both": {1_000_000, 10_000_000}}[size]
	if len(sizes) == 0 {
		t.Fatal("FXM3_QUERY_BENCH_ROWS must be 1000000, 10000000 or both")
	}
	if os.Getenv("FXM3_QUERY_BIN") == "" {
		t.Fatal("the seeded workload requires the pinned worker in FXM3_QUERY_BIN")
	}
	ipc := configuredQueryIPC(t)
	for _, total := range sizes {
		t.Run(strconv.Itoa(total), func(t *testing.T) {
			root := openQueryRoot(t)
			snap := seedQueryWorkload(t, root, total)
			client := &Client{Broker: &Broker{Authority: testAuthority{}, Root: root, Engine: ipc, CursorKey: testCursorKey()}}
			defer logQueryCgroup(t)
			for _, probe := range []struct {
				name        string
				query       analysis.Query
				first, step int
				matches     int
			}{
				{name: "time_range", query: analysis.Query{
					From: queryTime(querySeededTime(10_000)), To: queryTime(querySeededTime(10_999)),
				}, first: 10_000, step: 1, matches: 1000},
				{name: "source_equality", query: analysis.Query{EqualField: "source_id", EqualValue: "seed-source-0"},
					step: 1, matches: 100_000},
				{name: "literal_substring", query: analysis.Query{Contains: "seed%_marker"}, step: 113,
					matches: (total-1)/113 + 1},
			} {
				t.Run(probe.name, func(t *testing.T) {
					const pageSize = 100
					probe.query.Limit = pageSize
					var samples []time.Duration
					const repeats = 7
					for run := 0; run < repeats; run++ {
						start := time.Now()
						page, err := client.Search(t.Context(), snap, probe.query)
						elapsed := time.Since(start)
						if err != nil {
							assertRejectedPage(t, page, err)
							t.Fatalf("DG-13 query refused after %s on sample %d of %d (%d source rows, %d expected matches): %v",
								elapsed, run+1, repeats, total, probe.matches, err)
						}
						samples = append(samples, elapsed)
						if len(page.Events) != pageSize || page.NextCursor == "" || page.SnapshotID != snap.ID || page.TotalMatches != uint64(probe.matches) {
							t.Fatalf("DG-13 page returned %d rows, cursor present %t, expected %d total matches",
								len(page.Events), page.NextCursor != "", probe.matches)
						}
						for i, event := range page.Events {
							index := probe.first + i*probe.step
							if event.Ref.Locator != querySeededLocator(index) ||
								!sameQueryTime(event.Time.BestUTC, queryTime(querySeededTime(index))) {
								t.Fatalf("DG-13 row %d did not match seeded index %d", i, index)
							}
						}
						if elapsed > time.Second {
							t.Errorf("DG-13 sample %d took %s and exceeded one second", run+1, elapsed)
						}
					}
					warm := slices.Clone(samples[1:])
					slices.Sort(warm)
					t.Logf("source rows=%d expected matches=%d rows/page=%d first=%s repeat samples=%v repeat median=%s repeat max=%s",
						total, probe.matches, pageSize, samples[0], samples[1:], warm[len(warm)/2], warm[len(warm)-1])
				})
			}
		})
	}
}

func seedQueryWorkload(t *testing.T, root *os.Root, count int) analysis.Snapshot {
	t.Helper()
	const segmentRows = 100_000
	const batchRows = 4096
	spec := parquet.BuildSpec{
		Lease: analysis.Lease{CaseID: "seed-case", EvidenceID: "seed-evidence", JobID: "seed-job", Worker: "seed-worker",
			Kind: analysis.KindNormalize, Revision: "seed-revision", Generation: 1},
		GenerationID: "seed-generation", ScopeRevision: "seed-revision", SourceSHA256: queryDigest("seeded qualification fixture"),
		SourceFormat: "audit", SourceSize: int64(count * 80), ParserVersion: "parser1", SchemaVersion: "1.10",
		MappingVersion: queryMapping, MaxRows: segmentRows, MaxBytes: 24 << 20,
		StoragePressure: queryHealthy, RecordDeferral: func(context.Context, analysis.Lease) error {
			return errors.New("seeded fixture exceeded its writer storage budget")
		},
	}
	snap := analysis.Snapshot{ID: "seed-snapshot", ActorID: "seed-actor", CaseID: spec.Lease.CaseID, ScopeRevision: "seed-scope",
		Coverage: analysis.Coverage{Parsed: uint64(count)}}
	started := time.Now()
	var size int64
	batch := make([]analysis.Event, 0, batchRows)
	for first := 0; first < count; first += segmentRows {
		spec.Ordinal = int64(first / segmentRows)
		seg := func() analysis.Segment {
			w, err := parquet.OpenWriter(t.Context(), root, spec)
			if err != nil {
				t.Fatal(err)
			}
			defer w.Abort()
			source := "seed-source-" + strconv.FormatInt(spec.Ordinal, 10)
			limit := min(first+segmentRows, count)
			for start := first; start < limit; start += batchRows {
				batch = batch[:0]
				for i := start; i < min(start+batchRows, limit); i++ {
					batch = append(batch, querySeededEvent(spec, source, i))
				}
				if err := w.Append(t.Context(), batch); err != nil {
					t.Fatal(err)
				}
			}
			seg, err := w.Seal(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			return seg
		}()
		snap.Segments = append(snap.Segments, seg)
		size += seg.Bytes
	}
	t.Logf("fixture rows=%d segments=%d parquet_bytes=%d write=%s; first query retains filesystem cache from fixture construction",
		count, len(snap.Segments), size, time.Since(started))
	return snap
}

func querySeededTime(i int) time.Time { return queryBaseTime.Add(time.Duration(i) * time.Second) }

func querySeededLocator(i int) string { return "record:synthetic#" + strconv.Itoa(i) }

func querySeededEvent(spec parquet.BuildSpec, source string, i int) analysis.Event {
	ref := analysis.RawRef{CaseID: spec.Lease.CaseID, EvidenceID: spec.Lease.EvidenceID, SHA256: spec.SourceSHA256,
		Size: spec.SourceSize, Format: spec.SourceFormat, Locator: querySeededLocator(i)}
	when := querySeededTime(i)
	message := "synthetic record " + strconv.Itoa(i)
	if i%113 == 0 {
		message += " seed%_marker"
	}
	return analysis.Event{
		Ref: ref, ID: analysis.EventID(ref), SourceID: source, Time: analysis.EventTime{BestUTC: &when, EarliestUTC: &when, LatestUTC: &when},
		ClassUID: 6003, ParserVersion: spec.ParserVersion, SchemaVersion: spec.SchemaVersion, MappingVersion: spec.MappingVersion,
		Fields: map[string]string{"message": message, "device": strconv.Itoa(i % 1024), "user": strconv.Itoa(i % 2500)},
	}
}

func logQueryCgroup(t *testing.T) {
	t.Helper()
	for _, name := range []string{"memory.max", "memory.peak", "memory.events"} {
		metrics, err := os.ReadFile(filepath.Join("/sys/fs/cgroup", name))
		if err != nil {
			t.Logf("test cgroup %s unavailable: %v", name, err)
			continue
		}
		t.Logf("test cgroup %s = %q", name, strings.TrimSpace(string(metrics)))
	}
}
