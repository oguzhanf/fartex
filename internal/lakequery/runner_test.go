package lakequery

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
)

func TestM3QueryIsolation(t *testing.T) {
	t.Run("verified_manifest_paths", checkQueryManifestPaths)
	t.Run("limits_and_deadline", checkQueryLimits)
	t.Run("worker_self_test", checkQueryWorkerSelfTest)
	t.Run("authorized_worker", checkQueryWorkerIsolation)
}

func TestM3QueryCommonWorkload(t *testing.T) {
	t.Run("export_snapshot", checkQueryExportSnapshot)
	t.Run("valid_empty_page_keeps_coverage", checkQueryEmptyPage)
	t.Run("coverage_across_evidence", checkQueryCoverageAcrossEvidence)
	t.Run("segment_prefix_ordering", checkQuerySegmentPrefix)
	t.Run("snapshot_pagination_and_filters", checkQueryCommonWorkload)
	if os.Getenv("FXM3_QUERY_BENCH_ROWS") != "" {
		t.Run("seeded_DG13_workload", checkQuerySeededWorkload)
	}
}

type exportAuthority struct{ denied string }

func (a *exportAuthority) RecheckQuerySnapshot(_ context.Context, s analysis.Snapshot) error {
	if s.ID == a.denied {
		return ErrForbidden
	}
	return nil
}

func checkQueryExportSnapshot(t *testing.T) {
	root := openQueryRoot(t)
	lease := analysis.Lease{CaseID: "case1", EvidenceID: "evidence1", JobID: "job1", Worker: "worker1",
		Kind: analysis.KindNormalize, Revision: "revision1", Generation: 1}
	seg, events := sealQueryRows(t, root, lease, queryOriginal, "generation1", []queryRow{
		{source: "one", message: "hit"}, {source: "one", message: "hit"},
		{source: "one", message: "hit"}, {source: "one", message: "miss"},
	})
	want := orderedQueryIDs(events[:3]...)
	auth := &exportAuthority{}
	client := &Client{Broker: &Broker{
		Authority: auth, Root: root, CursorKey: testCursorKey(),
		Engine: testEngine(func(_ context.Context, req EngineRequest, _ []SegmentInput) ([]analysis.Event, error) {
			if req.Query.SnapshotToken != "" || req.Query.Cursor != "" {
				t.Error("broker token reached worker")
			}
			if req.TotalMatches != nil {
				*req.TotalMatches = uint64(len(want))
			}
			rows := want
			for len(rows) > 0 && req.After.ID != "" && rows[0].ID <= req.After.ID {
				rows = rows[1:]
			}
			return rows[:min(len(rows), req.Query.Limit+1)], nil
		}),
	}}
	snap := localSnapshot(seg)
	q := analysis.Query{EqualField: "source_id", EqualValue: "one", Contains: "hit", IncludeUnknown: true, Limit: 1}
	first := searchQuery(t, client, snap, q)
	if first.TotalMatches != 3 || first.SnapshotToken == "" || first.NextCursor == "" || first.SnapshotToken == first.NextCursor {
		t.Fatal("missing exact filtered count or separate export and paging tokens")
	}
	fresh := snap
	fresh.ID, fresh.Segments = "new", nil
	q.Cursor = first.NextCursor
	second := searchQuery(t, client, fresh, q)
	requireQueryEvents(t, second.Events, want[1])
	if second.TotalMatches != 3 || second.SnapshotToken != first.SnapshotToken {
		t.Fatal("continuation lost original filtered total or token")
	}
	q.Cursor, q.SnapshotToken, q.Limit = "", first.SnapshotToken, 100
	for range 2 {
		export := searchQuery(t, client, fresh, q)
		requireQueryEvents(t, export.Events, want...)
		if export.SnapshotID != snap.ID || export.TotalMatches != 3 || export.NextCursor != "" {
			t.Fatal("export used a different snapshot")
		}
	}
	for _, change := range []func(*analysis.Snapshot, *analysis.Query){
		func(s *analysis.Snapshot, _ *analysis.Query) { s.ActorID = "other" },
		func(s *analysis.Snapshot, _ *analysis.Query) { s.CaseID = "other" },
		func(s *analysis.Snapshot, _ *analysis.Query) { s.ScopeRevision = "other" },
		func(_ *analysis.Snapshot, q *analysis.Query) { q.Contains = "other" },
		func(_ *analysis.Snapshot, q *analysis.Query) { q.SnapshotToken = first.NextCursor },
		func(_ *analysis.Snapshot, q *analysis.Query) { q.Cursor, q.SnapshotToken = q.SnapshotToken, "" },
	} {
		s, altered := fresh, q
		change(&s, &altered)
		page, err := client.Search(t.Context(), s, altered)
		assertClosedPage(t, page, err, ErrStaleCursor)
	}
	auth.denied = snap.ID
	page, err := client.Search(t.Context(), fresh, q)
	assertClosedPage(t, page, err, ErrStaleCursor)
	auth.denied = ""
	q.SnapshotToken = ""
	single := searchQuery(t, client, snap, q)
	if single.SnapshotToken == "" || single.NextCursor != "" {
		t.Fatal("single page requires an export token")
	}
	q.SnapshotToken = single.SnapshotToken
	requireQueryEvents(t, searchQuery(t, client, fresh, q).Events, want...)
	client.Broker.Engine = testEngine(func(_ context.Context, req EngineRequest, _ []SegmentInput) ([]analysis.Event, error) {
		if req.TotalMatches != nil {
			*req.TotalMatches = uint64(seg.Rows) + 1
		}
		return want[:2], nil
	})
	q.SnapshotToken, q.Limit = "", 1
	page, err = client.Search(t.Context(), snap, q)
	assertClosedPage(t, page, err, ErrUnavailable)
}

func TestM3QueryDetailDoesNotPin(t *testing.T) {
	root := openQueryRoot(t)
	seg, events := sealLocalQueryRows(t, root)
	snap := localSnapshot(seg)
	client := &Client{Broker: &Broker{
		Authority: testAuthority{}, Root: root, CursorKey: testCursorKey(),
		Engine: testEngine(func(context.Context, EngineRequest, []SegmentInput) ([]analysis.Event, error) {
			return events, nil
		}),
	}}
	if _, err := client.GetEvent(t.Context(), snap, events[0].ID); err != nil {
		t.Fatal(err)
	}
	if len(client.Broker.cursors) != 0 {
		t.Fatal("detail lookup consumed a cursor slot")
	}
	q := analysis.Query{IncludeUnknown: true, EqualField: "event_id", EqualValue: events[0].ID, Limit: 1}
	if page := searchQuery(t, client, snap, q); page.SnapshotToken == "" || page.TotalMatches != 1 {
		t.Fatal("public event ID search lost its snapshot or count")
	}
}

type testEngine func(context.Context, EngineRequest, []SegmentInput) ([]analysis.Event, error)

func (f testEngine) Search(ctx context.Context, req EngineRequest, in []SegmentInput) ([]analysis.Event, error) {
	return f(ctx, req, in)
}

type testAuthority struct{}

func (testAuthority) RecheckQuerySnapshot(ctx context.Context, _ analysis.Snapshot) error {
	return ctx.Err()
}

func checkQueryManifestPaths(t *testing.T) {
	for _, name := range []string{"unlisted", "traversal", "absolute", "symlink", "checksum"} {
		t.Run(name, func(t *testing.T) {
			root := openQueryRoot(t)
			seg, _ := sealLocalQueryRows(t, root)
			content, err := root.ReadFile(seg.StorageKey)
			if err != nil {
				t.Fatal(err)
			}
			if err := root.Remove(seg.StorageKey); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(t.TempDir(), "outside.parquet")
			if err := os.WriteFile(outside, content, 0600); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "unlisted":
				seg.StorageKey = "unlisted.parquet"
				if err := root.WriteFile(seg.StorageKey, content, 0600); err != nil {
					t.Fatal(err)
				}
			case "traversal":
				// Resolve to an existing file outside the root.
				seg.StorageKey, err = filepath.Rel(root.Name(), outside)
				if err != nil {
					t.Fatal(err)
				}
			case "absolute":
				seg.StorageKey = outside
			case "symlink":
				// A rooted open may follow links within the root.
				if err := root.WriteFile("unlisted.parquet", content, 0600); err != nil {
					t.Fatal(err)
				}
				if err := root.Symlink("unlisted.parquet", seg.StorageKey); err != nil {
					t.Fatal(err)
				}
			case "checksum":
				changed := bytes.Clone(content)
				changed[len(changed)/2] ^= 1
				if err := root.WriteFile(seg.StorageKey, changed, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var refused []analysis.CoverageReason
			client := Client{Broker: &Broker{
				Authority: testAuthority{}, Root: root, CursorKey: testCursorKey(),
				Engine: testEngine(func(context.Context, EngineRequest, []SegmentInput) ([]analysis.Event, error) {
					t.Error("broker dispatched an unverified file")
					return nil, ErrUnavailable
				}),
				RecordRefusal: func(_ context.Context, snap analysis.Snapshot, id string, reason analysis.CoverageReason) error {
					if snap.CaseID != seg.CaseID || snap.ActorID != "actor1" || id != seg.ID {
						t.Error("refusal was recorded for a different segment or scope")
					}
					refused = append(refused, reason)
					return nil
				},
			}}
			page, err := client.Search(t.Context(), localSnapshot(seg), analysis.Query{IncludeUnknown: true})
			assertClosedPage(t, page, err, ErrSegment)
			if name == "checksum" && !reflect.DeepEqual(refused, []analysis.CoverageReason{"segment_refused"}) {
				t.Errorf("checksum failure produced refusal codes %q, want [segment_refused]", refused)
			}
		})
	}
}

// delayedDeadline separates notification of the parent deadline from its
// propagation to children. A child must not be explicitly canceled in that gap.
type delayedDeadline struct {
	context.Context
	release chan struct{}
}

func (d delayedDeadline) Value(any) any { return nil }
func (d delayedDeadline) Err() error    { return context.Cause(d.Context) }
func (d delayedDeadline) AfterFunc(f func()) func() bool {
	return context.AfterFunc(d.Context, func() {
		<-d.release
		f()
	})
}

func checkQueryLimits(t *testing.T) {
	root := openQueryRoot(t)
	seg, events := sealLocalQueryRows(t, root)
	snap := localSnapshot(seg)
	q := analysis.Query{IncludeUnknown: true}
	for _, tc := range []struct {
		name   string
		limits Limits
		query  analysis.Query
		want   error
	}{
		{name: "scan_bytes", limits: Limits{MaxScanBytes: seg.Bytes - 1}, query: q, want: ErrLimit},
		{name: "unknown_column", query: analysis.Query{EqualField: "source-id", EqualValue: "source1"}, want: ErrQuery},
		{name: "rows", limits: Limits{MaxRows: 1}, query: analysis.Query{Limit: 2}, want: ErrLimit},
		{name: "window", limits: Limits{MaxWindow: time.Hour}, query: analysis.Query{
			From: queryTime(queryBaseTime), To: queryTime(queryBaseTime.Add(time.Hour + time.Nanosecond)),
		}, want: ErrLimit},
		{name: "reversed_window", query: analysis.Query{
			From: queryTime(queryBaseTime.Add(time.Hour)), To: queryTime(queryBaseTime),
		}, want: ErrQuery},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := Client{Broker: &Broker{
				Authority: testAuthority{}, Root: root, CursorKey: testCursorKey(), Limits: tc.limits,
				Engine: testEngine(func(context.Context, EngineRequest, []SegmentInput) ([]analysis.Event, error) {
					t.Error("engine ran for a rejected query")
					return nil, ErrUnavailable
				}),
			}}
			page, err := client.Search(t.Context(), snap, tc.query)
			assertClosedPage(t, page, err, tc.want)
		})
	}
	t.Run("open_bound_window", checkQueryOpenBoundWindow)
	t.Run("response_bytes", func(t *testing.T) {
		client := Client{Broker: &Broker{
			Authority: testAuthority{}, Root: root, CursorKey: testCursorKey(), Limits: Limits{MaxResponseBytes: 64},
			Engine: testEngine(func(context.Context, EngineRequest, []SegmentInput) ([]analysis.Event, error) {
				return events, nil
			}),
		}}
		page, err := client.Search(t.Context(), snap, q)
		assertClosedPage(t, page, err, ErrLimit)
	})
	t.Run("deadline_before_child_notification", func(t *testing.T) {
		parent, expire := context.WithCancelCause(t.Context())
		defer expire(nil)
		ctx := delayedDeadline{parent, make(chan struct{})}
		observed := make(chan error, 1)
		b := Broker{Authority: testAuthority{}, Root: root,
			Engine: testEngine(func(child context.Context, _ EngineRequest, _ []SegmentInput) ([]analysis.Event, error) {
				expire(context.DeadlineExceeded)
				<-child.Done()
				observed <- child.Err()
				return nil, child.Err()
			}),
		}
		result := b.runScan(ctx, snap, EngineRequest{CaseID: snap.CaseID, Query: q}, Limits{}.bounded(), false)
		close(ctx.release)
		if !errors.Is(result.err, ErrUnavailable) {
			t.Fatalf("scan error = %v", result.err)
		}
		select {
		case err := <-observed:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("engine cancellation = %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("engine never observed the deadline")
		}
	})
	t.Run("deadline_cancels_engine", func(t *testing.T) {
		cancelled := make(chan error, 1)
		client := Client{Broker: &Broker{
			Authority: testAuthority{}, Root: root, CursorKey: testCursorKey(), Limits: Limits{Timeout: 300 * time.Millisecond},
			Engine: testEngine(func(ctx context.Context, _ EngineRequest, _ []SegmentInput) ([]analysis.Event, error) {
				<-ctx.Done()
				cancelled <- ctx.Err()
				return events, ctx.Err()
			}),
		}}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		start := time.Now()
		page, err := client.Search(ctx, snap, q)
		assertClosedPage(t, page, err, ErrUnavailable)
		if time.Since(start) >= 2*time.Second {
			t.Error("broker waited until its caller expired")
		}
		select {
		case err := <-cancelled:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("engine cancellation = %v", err)
			}
		case <-ctx.Done():
			t.Error("engine never observed the deadline")
		}
	})
}

func checkQueryOpenBoundWindow(t *testing.T) {
	root := openQueryRoot(t)
	lease := analysis.Lease{CaseID: "case1", EvidenceID: "evidence1", JobID: "job1", Worker: "worker1",
		Kind: analysis.KindNormalize, Revision: "revision1", Generation: 1}
	first := queryBaseTime
	middle := first.Add(time.Hour)
	last := first.Add(2 * time.Hour)
	seg, events := sealQueryRows(t, root, lease, queryOriginal, "generation1", []queryRow{
		{source: "source1", clock: queryClock(first, first, first)},
		{source: "source1", clock: queryClock(last, last, last)},
	})
	snap := localSnapshot(seg)
	for _, tc := range []struct {
		name  string
		query analysis.Query
		want  *analysis.Event
	}{
		{name: "open_from_exceeds_limit", query: analysis.Query{To: queryTime(middle.Add(time.Nanosecond))}},
		{name: "open_to_exceeds_limit", query: analysis.Query{From: queryTime(middle.Add(-time.Nanosecond))}},
		{name: "both_open_exceed_limit"},
		{name: "open_from_at_limit", query: analysis.Query{To: queryTime(middle)}, want: &events[0]},
		{name: "open_to_at_limit", query: analysis.Query{From: queryTime(middle)}, want: &events[1]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := Client{Broker: &Broker{
				Authority: testAuthority{}, Root: root, CursorKey: testCursorKey(), Limits: Limits{MaxWindow: time.Hour},
				Engine: testEngine(func(context.Context, EngineRequest, []SegmentInput) ([]analysis.Event, error) {
					if tc.want == nil {
						t.Error("engine ran for a scan outside the open-bound window limit")
						return nil, ErrUnavailable
					}
					return []analysis.Event{*tc.want}, nil
				}),
			}}
			if tc.want == nil {
				page, err := client.Search(t.Context(), snap, tc.query)
				assertClosedPage(t, page, err, ErrLimit)
				return
			}
			page := searchQuery(t, &client, snap, tc.query)
			requireQueryEvents(t, page.Events, *tc.want)
		})
	}
}

func checkQueryEmptyPage(t *testing.T) {
	root := openQueryRoot(t)
	seg, _ := sealLocalQueryRows(t, root)
	snap := localSnapshot(seg)
	snap.Coverage.Unknown = true
	snap.Coverage.ReasonCodes = []analysis.CoverageReason{analysis.CoverageSourceGap}
	client := Client{Broker: &Broker{
		Authority: testAuthority{}, Root: root, CursorKey: testCursorKey(),
		Engine: testEngine(func(context.Context, EngineRequest, []SegmentInput) ([]analysis.Event, error) {
			return nil, nil
		}),
	}}
	page, err := client.Search(t.Context(), snap, analysis.Query{EqualField: "source_id", EqualValue: "missing"})
	if err != nil {
		t.Fatalf("authorized empty query failed: %v", err)
	}
	if len(page.Events) != 0 || page.NextCursor != "" || page.SnapshotID != snap.ID || page.TotalMatches != 0 || page.SnapshotToken == "" ||
		page.Coverage.Parsed != 1 || !page.Coverage.Unknown ||
		!reflect.DeepEqual(page.Coverage.ReasonCodes, []analysis.CoverageReason{analysis.CoverageSourceGap}) {
		t.Errorf("authorized empty result lost snapshot or coverage: %+v", page)
	}
}

func sealLocalQueryRows(t *testing.T, root *os.Root) (analysis.Segment, []analysis.Event) {
	t.Helper()
	lease := analysis.Lease{CaseID: "case1", EvidenceID: "evidence1", JobID: "job1", Worker: "worker1",
		Kind: analysis.KindNormalize, Revision: "revision1", Generation: 1}
	return sealQueryRows(t, root, lease, queryOriginal, "generation1", []queryRow{{source: "source1"}})
}

func localSnapshot(seg analysis.Segment) analysis.Snapshot {
	return analysis.Snapshot{ID: "snapshot1", ActorID: "actor1", CaseID: seg.CaseID, ScopeRevision: "scope1",
		Segments: []analysis.Segment{seg}, Coverage: analysis.Coverage{Parsed: uint64(seg.Rows)}}
}

func testCursorKey() []byte { return bytes.Repeat([]byte{0x42}, 32) }

func assertClosedPage(t *testing.T, page analysis.QueryPage, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("query error = %v, want %v", err, want)
	}
	if len(page.Events) != 0 || page.NextCursor != "" || page.SnapshotID != "" || page.Coverage.Unknown || page.SnapshotToken != "" || page.TotalMatches != 0 ||
		page.Coverage.Parsed != 0 || page.Coverage.Fallback != 0 || page.Coverage.Skipped != 0 ||
		len(page.Coverage.ReasonCodes) != 0 || len(page.Coverage.VerifiedRanges) != 0 {
		t.Error("failed request exposed page data")
	}
}
