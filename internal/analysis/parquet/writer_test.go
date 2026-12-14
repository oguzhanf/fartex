package parquet

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
	pq "github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/format"
)

func TestM3ParquetReadback(t *testing.T) {
	ctx := context.Background()
	root := lakeTestRoot(t)
	spec := lakeTestSpec()
	priorEvents := lakeTestEvents(spec)
	prior := sealLakeTestSegment(t, root, spec, priorEvents)
	lakeTestReadback(t, root, prior, priorEvents)

	spec.GenerationID = "generation-2"
	spec.MappingVersion = "crosswalk-2"
	currentEvents := lakeTestEvents(spec)
	current := sealLakeTestSegment(t, root, spec, currentEvents)
	lakeTestReadback(t, root, current, currentEvents)
	lakeTestReadback(t, root, prior, priorEvents)
	if current.StorageKey == prior.StorageKey || current.SHA256 == prior.SHA256 ||
		currentEvents[0].ID != priorEvents[0].ID {
		t.Fatalf("mapping replay replaced the old segment or changed event identity")
	}

	t.Run("deterministic_retry", func(t *testing.T) {
		retry := spec
		retry.Lease.Generation++
		retry.Lease.Worker = "worker-retry"
		before, err := root.Stat(current.StorageKey)
		if err != nil {
			t.Fatal(err)
		}
		if again := sealLakeTestSegment(t, root, retry, currentEvents); !reflect.DeepEqual(again, current) {
			t.Fatalf("retry changed the receipt: %+v vs %+v", again, current)
		}
		after, err := root.Stat(current.StorageKey)
		if err != nil || !os.SameFile(before, after) {
			t.Fatalf("retry replaced the final file: %v", err)
		}
	})

	t.Run("manifest_integrity", func(t *testing.T) {
		for _, test := range []struct {
			name string
			edit func(*analysis.Segment)
		}{
			{"digest", func(s *analysis.Segment) { s.SHA256 = strings.Repeat("1", 64) }},
			{"row_count", func(s *analysis.Segment) { s.Rows++ }},
			{"byte_count", func(s *analysis.Segment) { s.Bytes++ }},
			{"locator", func(s *analysis.Segment) { s.FirstLocator = "offset:100" }},
			{"clock_bounds", func(s *analysis.Segment) { s.UnknownBounds++ }},
			{"path_escape", func(s *analysis.Segment) { s.StorageKey = "../outside.parquet" }},
		} {
			t.Run(test.name, func(t *testing.T) {
				altered := current
				test.edit(&altered)
				if err := VerifySegment(ctx, root, altered); err == nil {
					t.Fatalf("verification accepted modified %s", test.name)
				}
			})
		}
		t.Run("file_payload_digest", func(t *testing.T) {
			isolated := lakeTestRoot(t)
			data, err := root.ReadFile(current.StorageKey)
			if err != nil {
				t.Fatal(err)
			}
			data[20] ^= 1 // Alter payload bytes without changing the file length or footer.
			if err := isolated.WriteFile(current.StorageKey, data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := VerifySegment(ctx, isolated, current); err == nil || !strings.Contains(err.Error(), "digest") {
				t.Fatalf("payload corruption did not fail the digest check: %v", err)
			}
		})
	})

	for _, test := range []struct {
		name string
		edit func(*analysis.Event)
	}{
		{"case", func(e *analysis.Event) { e.Ref.CaseID = "other-case" }},
		{"evidence", func(e *analysis.Event) { e.Ref.EvidenceID = "other-evidence" }},
		{"source_digest", func(e *analysis.Event) { e.Ref.SHA256 = strings.Repeat("1", 64) }},
		{"source_size", func(e *analysis.Event) { e.Ref.Size++ }},
		{"source_format", func(e *analysis.Event) { e.Ref.Format = "different-format" }},
		{"source_id", func(e *analysis.Event) { e.SourceID = "different-source" }},
		{"duplicate_locator", func(e *analysis.Event) { e.Ref.Locator = currentEvents[0].Ref.Locator }},
		{"mapping_generation", func(e *analysis.Event) { e.MappingVersion = "different-map" }},
		{"parser_version", func(e *analysis.Event) { e.ParserVersion = "different-parser" }},
		{"schema_version", func(e *analysis.Event) { e.SchemaVersion = "different-schema" }},
	} {
		t.Run("reject_mixed_"+test.name, func(t *testing.T) {
			isolated := lakeTestRoot(t)
			writer, err := OpenWriter(ctx, isolated, spec)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Abort()
			event := currentEvents[1]
			test.edit(&event)
			event.ID = analysis.EventID(event.Ref)
			if err := writer.Append(ctx, []analysis.Event{currentEvents[0], event}); err == nil {
				t.Fatal("accepted mixed segment")
			}
			if _, err := writer.Seal(ctx); err == nil {
				t.Fatal("sealed a segment after rejecting a row")
			}
			lakeTestNoPublishedFile(t, isolated)
		})
	}

	t.Run("reject_wrong_lease_scope", func(t *testing.T) {
		mismatch := spec
		mismatch.ScopeRevision = "another-grant"
		if writer, err := OpenWriter(ctx, root, mismatch); err == nil {
			writer.Abort()
			t.Fatal("opened a writer outside its lease scope")
		}
	})

	t.Run("row_and_byte_bounds", func(t *testing.T) {
		for _, test := range []struct {
			name string
			edit func(*BuildSpec)
		}{
			{"rows", func(s *BuildSpec) { s.MaxRows = 2 }},
			{"bytes", func(s *BuildSpec) { s.MaxBytes = 8 }},
		} {
			t.Run(test.name, func(t *testing.T) {
				isolated := lakeTestRoot(t)
				limited := spec
				test.edit(&limited)
				recorded := false
				limited.RecordDeferral = func(context.Context, analysis.Lease) error { recorded = true; return nil }
				writer, err := OpenWriter(ctx, isolated, limited)
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Abort()
				if err = writer.Append(ctx, currentEvents); err == nil {
					_, err = writer.Seal(ctx)
				}
				if !errors.Is(err, ErrSegmentLimit) || errors.Is(err, ErrStorageDeferred) || recorded {
					t.Fatalf("wrong result for segment cap: error=%v recorded=%v", err, recorded)
				}
				lakeTestNoPublishedFile(t, isolated)
			})
		}
	})

	t.Run("buffered_row_group_bytes", func(t *testing.T) {
		isolated := lakeTestRoot(t)
		wide := spec
		wide.RowGroupRows, wide.MaxRows, wide.MaxBytes = 0, 32, 32<<20
		events := make([]analysis.Event, 24)
		value := strings.Repeat("synthetic", 90_000)
		for i := range events {
			events[i] = currentEvents[0]
			events[i].Fields = map[string]string{"wide": value}
			events[i].Ref.Locator = fmt.Sprintf("offset:%d", i)
			events[i].ID = analysis.EventID(events[i].Ref)
		}
		segment := sealLakeTestSegment(t, isolated, wide, events)
		file, err := isolated.Open(segment.StorageKey)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		readback, err := pq.OpenFile(file, segment.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		groups := readback.RowGroups()
		if len(groups) != 2 || groups[0].NumRows() != 20 || groups[1].NumRows() != 4 {
			t.Fatalf("byte-bounded row groups = %v", groups)
		}
		retry, err := OpenWriter(ctx, isolated, wide)
		if err != nil {
			t.Fatal(err)
		}
		defer retry.Abort()
		for i := range events {
			if err := retry.Append(ctx, events[i:i+1]); err != nil {
				t.Fatal(err)
			}
		}
		replayed, err := retry.Seal(ctx)
		if err != nil || !reflect.DeepEqual(replayed, segment) {
			t.Fatalf("changed Append boundaries changed the receipt: %+v vs %+v, error=%v", replayed, segment, err)
		}
	})
}

func TestM3ManifestCrashAndDiskFull(t *testing.T) {
	ctx := context.Background()
	for _, stage := range []string{"write", "sync", "rename", "sync-dir"} {
		t.Run(stage, func(t *testing.T) {
			root := lakeTestRoot(t)
			spec := lakeTestSpec()
			var recorded []analysis.Lease
			spec.RecordDeferral = func(_ context.Context, lease analysis.Lease) error {
				recorded = append(recorded, lease)
				return nil
			}
			events := lakeTestEvents(spec)
			writer, err := OpenWriter(ctx, root, spec)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = writer.Abort() })
			injected := false
			writer.beforeFilesystem = func(at string) error {
				if at == stage {
					injected = true
					return syscall.ENOSPC
				}
				return nil
			}
			if err = writer.Append(ctx, events); err == nil {
				_, err = writer.Seal(ctx)
			}
			if !injected || !errors.Is(err, ErrStorageDeferred) || !errors.Is(err, syscall.ENOSPC) {
				t.Fatalf("%s pressure wasn't deferred: injected=%v error=%v", stage, injected, err)
			}
			if !slices.Equal(recorded, []analysis.Lease{spec.Lease}) {
				t.Fatalf("%s recorded deferrals = %+v", stage, recorded)
			}
			if stage != "sync-dir" {
				lakeTestNoPublishedFile(t, root)
			}
			if err := writer.Abort(); err != nil {
				t.Fatal(err)
			}
			retried := sealLakeTestSegment(t, root, spec, events)
			lakeTestReadback(t, root, retried, events)
			files, err := os.ReadDir(root.Name())
			if err != nil || len(files) != 1 || files[0].Name() != retried.StorageKey {
				t.Fatalf("restart left unexpected files: %v, %v", files, err)
			}
		})
	}

	t.Run("floor_open_and_publish", func(t *testing.T) {
		root := lakeTestRoot(t)
		spec := lakeTestSpec()
		pressure := analysis.Pressure{Healthy: true, FreeBytes: (1 << 30) - 1}
		spec.StoragePressure = func(context.Context) analysis.Pressure { return pressure }
		var recorded []analysis.Lease
		spec.RecordDeferral = func(_ context.Context, lease analysis.Lease) error {
			recorded = append(recorded, lease)
			return nil
		}
		if writer, err := OpenWriter(ctx, root, spec); !errors.Is(err, ErrStorageDeferred) {
			if writer != nil {
				writer.Abort()
			}
			t.Fatalf("writer ignored exceeded floor: %v", err)
		}
		pressure.FreeBytes = 3 << 30
		writer, err := OpenWriter(ctx, root, spec)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Abort()
		if err := writer.Append(ctx, lakeTestEvents(spec)); err != nil {
			t.Fatal(err)
		}
		pressure.ReservedBytes = 4 << 30
		if _, err := writer.Seal(ctx); !errors.Is(err, ErrStorageDeferred) {
			t.Fatalf("publish ignored changed floor: %v", err)
		}
		if !slices.Equal(recorded, []analysis.Lease{spec.Lease, spec.Lease}) {
			t.Fatalf("floor recorded deferrals = %+v", recorded)
		}
		lakeTestNoPublishedFile(t, root)
	})

	t.Run("deferral_record_failure", func(t *testing.T) {
		root := lakeTestRoot(t)
		spec := lakeTestSpec()
		cause := errors.New("synthetic recorder failure")
		spec.StoragePressure = func(context.Context) analysis.Pressure { return analysis.Pressure{} }
		spec.RecordDeferral = func(context.Context, analysis.Lease) error { return cause }
		if _, err := OpenWriter(ctx, root, spec); !errors.Is(err, ErrStorageDeferralRecord) ||
			!errors.Is(err, cause) || errors.Is(err, ErrStorageDeferred) {
			t.Fatalf("unrecorded pressure reported as recorded: %v", err)
		}
	})

	t.Run("orphan_grace_and_reader_guard", func(t *testing.T) {
		root := lakeTestRoot(t)
		spec := lakeTestSpec()
		protected := sealLakeTestSegment(t, root, spec, lakeTestEvents(spec))
		prefix := strings.Repeat("b", 64) + "-"
		orphan := prefix + strings.Repeat("a", 26) + ".pending"
		fresh := prefix + strings.Repeat("b", 26) + ".pending"
		unmanaged := "unmanaged.parquet"
		for _, name := range []string{orphan, fresh, unmanaged} {
			if err := root.WriteFile(name, []byte("synthetic"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		cutoff := time.Now().Add(-time.Minute)
		old := cutoff.Add(-time.Hour)
		for _, name := range []string{protected.StorageKey, orphan, unmanaged} {
			if err := root.Chtimes(name, old, old); err != nil {
				t.Fatal(err)
			}
		}
		sweep, err := OpenOrphanSweep(root)
		if err != nil {
			t.Fatal(err)
		}
		defer sweep.Close()
		guarded := map[string]bool{}
		var total int
		for range 5 { // Four directory entries and one EOF, one entry per page.
			removed, done, err := sweep.Sweep(ctx, 1, cutoff, func(_ context.Context, key string, remove func() error) error {
				guarded[key] = true
				if key == protected.StorageKey {
					return nil // The reader guard still holds a pin.
				}
				return remove()
			})
			if err != nil {
				t.Fatal(err)
			}
			total += removed
			if done {
				break
			}
		}
		if total != 1 || !reflect.DeepEqual(guarded, map[string]bool{orphan: true, protected.StorageKey: true}) {
			t.Fatalf("swept %d files; guarded %v", total, guarded)
		}
		if _, err := root.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale orphan remains: %v", err)
		}
		for _, name := range []string{fresh, unmanaged, protected.StorageKey} {
			if _, err := root.Stat(name); err != nil {
				t.Fatalf("sweep removed protected object: %v", err)
			}
		}
	})
}

func lakeTestRoot(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func lakeTestSpec() BuildSpec {
	return BuildSpec{
		Lease: analysis.Lease{JobID: "job-1", CaseID: "case-1", EvidenceID: "evidence-1", Kind: analysis.KindNormalize,
			Worker: "worker-1", Revision: "grant-1", Generation: 1, ExpiresAt: time.Now().Add(time.Minute)},
		ScopeRevision: "grant-1", GenerationID: "generation-1", SourceSHA256: strings.Repeat("a", 64),
		SourceSize: 1000, SourceFormat: "fartex/kubernetes-evidence/v1", ParserVersion: "m3.ocsf.1/fartex/kubernetes-evidence/v1",
		SchemaVersion: "1.10.0", MappingVersion: "crosswalk-1",
		Ordinal: 2, MaxRows: 10, MaxBytes: 1 << 20, RowGroupRows: 2,
		StoragePressure: func(context.Context) analysis.Pressure { return analysis.Pressure{Healthy: true, FreeBytes: 3 << 30} },
		RecordDeferral:  func(context.Context, analysis.Lease) error { return nil },
	}
}

func lakeTestEvents(spec BuildSpec) []analysis.Event {
	rows := make([]analysis.Event, 5)
	for index := range rows {
		ref := analysis.RawRef{CaseID: spec.Lease.CaseID, EvidenceID: spec.Lease.EvidenceID,
			SHA256: spec.SourceSHA256, Size: spec.SourceSize, Format: spec.SourceFormat, Locator: fmt.Sprintf("offset:%d", 2+10*index)}
		year := 2030
		if index == 0 {
			year = 1
		}
		if index == len(rows)-1 {
			year = 9999
		}
		best := time.Date(year, 4, 2, 13, 0, index, 987654321, time.UTC)
		earliest, latest := best.Add(-3*time.Millisecond), best.Add(2*time.Millisecond)
		clock := analysis.EventTime{Claimed: best.Format(time.RFC3339Nano), Zone: "UTC", Basis: "synthetic-monotonic",
			BestUTC: &best, EarliestUTC: &earliest, LatestUTC: &latest,
			ObservedAt: best.Add(time.Hour), IngestedAt: best.Add(2 * time.Hour), Precision: time.Nanosecond}
		if index == 2 {
			clock.Claimed = "unknown"
			clock.BestUTC, clock.EarliestUTC, clock.LatestUTC = nil, nil, nil
		}
		rows[index] = analysis.Event{Ref: ref, ID: analysis.EventID(ref), SourceID: "source-1", ClassUID: 1001,
			ParserVersion: spec.ParserVersion, SchemaVersion: spec.SchemaVersion, MappingVersion: spec.MappingVersion,
			Time: clock, Fields: map[string]string{"unicode": "雪", "label": "literal\x1b"}, OCSF: json.RawMessage(`{"activity_id": 1}`)}
	}
	return rows
}

func sealLakeTestSegment(t *testing.T, root *os.Root, spec BuildSpec, events []analysis.Event) analysis.Segment {
	t.Helper()
	ctx := context.Background()
	writer, err := OpenWriter(ctx, root, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Abort()
	for _, batch := range [][]analysis.Event{events[:1], events[1:]} {
		if err := writer.Append(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	segment, err := writer.Seal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return segment
}

func lakeTestReadback(t *testing.T, root *os.Root, manifest analysis.Segment, events []analysis.Event) {
	t.Helper()
	if err := VerifySegment(context.Background(), root, manifest); err != nil {
		t.Fatal(err)
	}
	file, err := root.Open(manifest.StorageKey)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	contents, err := root.ReadFile(manifest.StorageKey)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(contents)
	if manifest.SHA256 != hex.EncodeToString(hash[:]) || manifest.Bytes != int64(len(contents)) ||
		manifest.Rows != int64(len(events)) || manifest.FirstLocator != events[0].Ref.Locator ||
		manifest.LastLocator != events[len(events)-1].Ref.Locator || manifest.UnknownBounds != 1 ||
		manifest.EarliestUTC == nil || !manifest.EarliestUTC.Equal(*events[0].Time.EarliestUTC) ||
		manifest.LatestUTC == nil || !manifest.LatestUTC.Equal(*events[len(events)-1].Time.LatestUTC) {
		t.Fatalf("manifest differs from source and bytes: %+v", manifest)
	}
	readback, err := pq.OpenFile(file, manifest.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	var widths []int64
	for _, group := range readback.RowGroups() {
		widths = append(widths, group.NumRows())
	}
	if readback.NumRows() != int64(len(events)) || !slices.Equal(widths, []int64{2, 2, 1}) {
		t.Fatalf("read %d rows across groups %v", readback.NumRows(), widths)
	}
	wantColumns := strings.Fields("event_id case_id evidence_id source_id source_sha256 source_size source_format source_locator parser_version schema_version mapping_version class_uid claimed_time time_zone clock_basis best_utc best_utc_submicro_ns earliest_utc earliest_utc_submicro_ns latest_utc latest_utc_submicro_ns observed_at observed_at_submicro_ns ingested_at ingested_at_submicro_ns precision_ns fields_json ocsf_json")
	var columns []string
	for _, path := range readback.Schema().Columns() {
		columns = append(columns, strings.Join(path, "."))
	}
	if !slices.Equal(columns, wantColumns) {
		t.Fatalf("schema columns = %v, want %v", columns, wantColumns)
	}
	for _, group := range readback.Metadata().RowGroups {
		for _, column := range group.Columns {
			if column.MetaData.Codec != format.Zstd {
				t.Fatalf("column codec = %v, want Zstd", column.MetaData.Codec)
			}
		}
	}
	rows, err := pq.Read[lakeReadbackRow](file, manifest.Bytes)
	if err != nil || len(rows) != len(events) {
		t.Fatalf("row readback has %d rows: %v", len(rows), err)
	}
	for index, event := range events {
		row := rows[index]
		if row.EventID != event.ID || row.CaseID != event.Ref.CaseID || row.EvidenceID != event.Ref.EvidenceID ||
			row.SourceID != event.SourceID || row.SourceSHA256 != event.Ref.SHA256 || row.SourceSize != event.Ref.Size ||
			row.SourceFormat != event.Ref.Format || row.Locator != event.Ref.Locator || row.ClassUID != event.ClassUID ||
			row.ParserVersion != event.ParserVersion || row.SchemaVersion != event.SchemaVersion || row.MappingVersion != event.MappingVersion ||
			row.Claimed != event.Time.Claimed || row.Zone != event.Time.Zone || row.Basis != event.Time.Basis ||
			row.PrecisionNS != int64(event.Time.Precision) || !reflect.DeepEqual(row.OCSF, lakeString(string(event.OCSF))) {
			t.Fatalf("row %d projection differs from source: %+v", index, row)
		}
		var fields map[string]string
		if err := json.Unmarshal([]byte(row.Fields), &fields); err != nil || !reflect.DeepEqual(fields, event.Fields) {
			t.Fatalf("row %d fields = %q, error=%v", index, row.Fields, err)
		}
		for _, stamp := range []struct {
			actual *int64
			subNS  *int32
			want   *time.Time
		}{
			{row.Best, row.BestNS, event.Time.BestUTC},
			{row.Earliest, row.EarliestNS, event.Time.EarliestUTC},
			{row.Latest, row.LatestNS, event.Time.LatestUTC},
			{row.Observed, row.ObservedNS, &event.Time.ObservedAt},
			{row.Ingested, row.IngestedNS, &event.Time.IngestedAt},
		} {
			if stamp.want == nil {
				if stamp.actual != nil || stamp.subNS != nil {
					t.Fatalf("row %d filled an unknown timestamp", index)
				}
			} else if stamp.actual == nil || stamp.subNS == nil ||
				!time.UnixMicro(*stamp.actual).Add(time.Duration(*stamp.subNS)).Equal(*stamp.want) {
				t.Fatalf("row %d timestamp differs from %v", index, *stamp.want)
			}
		}
	}
}

type lakeReadbackRow struct {
	EventID        string  `parquet:"event_id"`
	CaseID         string  `parquet:"case_id"`
	EvidenceID     string  `parquet:"evidence_id"`
	SourceID       string  `parquet:"source_id"`
	SourceSHA256   string  `parquet:"source_sha256"`
	SourceSize     int64   `parquet:"source_size"`
	SourceFormat   string  `parquet:"source_format"`
	Locator        string  `parquet:"source_locator"`
	ParserVersion  string  `parquet:"parser_version"`
	SchemaVersion  string  `parquet:"schema_version"`
	MappingVersion string  `parquet:"mapping_version"`
	ClassUID       int32   `parquet:"class_uid"`
	Claimed        string  `parquet:"claimed_time"`
	Zone           string  `parquet:"time_zone"`
	Basis          string  `parquet:"clock_basis"`
	Best           *int64  `parquet:"best_utc,optional,timestamp(microsecond:utc)"`
	BestNS         *int32  `parquet:"best_utc_submicro_ns,optional"`
	Earliest       *int64  `parquet:"earliest_utc,optional,timestamp(microsecond:utc)"`
	EarliestNS     *int32  `parquet:"earliest_utc_submicro_ns,optional"`
	Latest         *int64  `parquet:"latest_utc,optional,timestamp(microsecond:utc)"`
	LatestNS       *int32  `parquet:"latest_utc_submicro_ns,optional"`
	Observed       *int64  `parquet:"observed_at,optional,timestamp(microsecond:utc)"`
	ObservedNS     *int32  `parquet:"observed_at_submicro_ns,optional"`
	Ingested       *int64  `parquet:"ingested_at,optional,timestamp(microsecond:utc)"`
	IngestedNS     *int32  `parquet:"ingested_at_submicro_ns,optional"`
	PrecisionNS    int64   `parquet:"precision_ns"`
	Fields         string  `parquet:"fields_json"`
	OCSF           *string `parquet:"ocsf_json,optional"`
}

func lakeString(value string) *string { return &value }

func lakeTestNoPublishedFile(t *testing.T, root *os.Root) {
	t.Helper()
	files, err := os.ReadDir(root.Name())
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range files {
		if strings.HasSuffix(entry.Name(), ".parquet") {
			t.Fatalf("unexpected published file %s", entry.Name())
		}
	}
}
