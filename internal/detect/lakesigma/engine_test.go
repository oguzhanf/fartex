package lakesigma

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/analysis/parquet"
	"github.com/oguzhanf/fartex/internal/lakequery"
)

func checkNativeSigma(t *testing.T) {
	url := os.Getenv("FXM3_QUERY_URL")
	if url == "" {
		if os.Getenv("FXM3_QUERY_BIN") != "" || os.Getenv("FXM3_SIGMA_BENCH_ROWS") != "" {
			t.Fatal("FXM3_QUERY_URL is required when a native worker is configured")
		}
		t.Skip("FXM3_QUERY_URL is unset. Qualify Sigma against the pinned DuckDB worker.")
	}
	key, err := hex.DecodeString(os.Getenv("FXM3_QUERY_KEY"))
	if err != nil || len(key) != 32 || !strings.HasPrefix(url, "unix:///") {
		t.Fatal("Sigma qualification requires the Task 5 authenticated Unix socket")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })

	control := fixtureOracle()
	main, events := sealSigmaFixture(t, root, "synthetic-main", "audit", control)
	excluded, _ := sealSigmaFixture(t, root, "synthetic-excluded", "other", control[:1])
	snap := analysis.Snapshot{ID: "sigma-fixture-snapshot", ActorID: "synthetic-actor", CaseID: main.CaseID,
		ScopeRevision: "synthetic-scope", Segments: []analysis.Segment{main, excluded}, Coverage: analysis.Coverage{Parsed: uint64(len(events) + 1)}}
	authority := new(fixtureAuthority)
	engine := Engine{Client: &lakequery.Client{Broker: &lakequery.Broker{Authority: authority, Root: root,
		Engine: &lakequery.IPCClient{URL: url, Key: key}, CursorKey: make([]byte, 32)}}}

	pack := fixturePack()
	program, _, err := Compile(pack, fixtureFields())
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string][]string)
	coverage, err := engine.Evaluate(t.Context(), snap, program, func(match analysis.FindingMatch) error {
		if err := match.Validate(); err != nil {
			t.Error(err)
		}
		if match.Ref.EvidenceID != main.EvidenceID || match.MappingVersion != main.MappingVersion ||
			match.ParserVersion != main.ParserVersion || match.SchemaVersion != main.SchemaVersion ||
			match.GenerationID != main.GenerationID || match.SegmentID != main.ID ||
			match.Engine != analysis.EngineSigma || match.EngineVersion != "duckdb/v2.0.1" ||
			match.RuleVersion != pack.Version || match.CanonicalDetectorID != pack.CanonicalDetectors[match.RuleID] ||
			!slices.Equal(match.Authors, []string{"fartex contributors"}) {
			t.Errorf("unexpected match provenance: %+v", match)
		}
		got[match.EventID] = append(got[match.EventID], match.RuleID)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, event := range events {
		ids := got[event.ID]
		slices.Sort(ids)
		if !slices.Equal(ids, control[i].want) {
			t.Errorf("native fixture row %d rule IDs = %q, want %q", i, ids, control[i].want)
		}
		delete(got, event.ID)
	}
	if len(got) != 0 {
		t.Fatalf("native worker returned unexpected events: %v", got)
	}
	for _, rule := range []string{"regex", "correlation"} {
		for _, evidence := range []string{main.EvidenceID, excluded.EvidenceID} {
			checkCoverageEntry(t, coverage, rule, evidence, "unsupported", 0, 0, 0)
		}
	}
	checkCoverageEntry(t, coverage, "equality", main.EvidenceID, "complete", 2, 2, 0)
	checkCoverageEntry(t, coverage, "equality", excluded.EvidenceID, "excluded", 0, 0, 0)

	pack.MatchLimit = 1
	program, _, err = Compile(pack, fixtureFields())
	if err != nil {
		t.Fatal(err)
	}
	var emitted int
	coverage, err = engine.Evaluate(t.Context(), snap, program, func(analysis.FindingMatch) error {
		emitted++
		return nil
	})
	if err != nil || emitted != 8 || !coverage.Unknown || !slices.Contains(coverage.ReasonCodes, analysis.CoverageLimit) {
		t.Fatalf("match limit yielded %d matches, coverage %+v, error %v", emitted, coverage, err)
	}
	var exists uint64
	for _, row := range control {
		if slices.Contains(row.want, "exists") {
			exists++
		}
	}
	checkCoverageEntry(t, coverage, "exists", main.EvidenceID, "partial", exists, 1, exists-1)
	checkCoverageEntry(t, coverage, "equality", main.EvidenceID, "partial", 2, 1, 1)
	checkSigmaParity(t, url, key, program.Rules[0])

	pack.MatchLimit = 200
	program, _, err = Compile(pack, fixtureFields())
	if err != nil {
		t.Fatal(err)
	}
	t.Run("emitter failure receipt", func(t *testing.T) {
		failed := errors.New("fixture receiver failed")
		seen := 0
		coverage, err := engine.Client.Evaluate(t.Context(), snap, program.Rules[0], func(analysis.FindingMatch) error {
			seen++
			if seen > 1 {
				return failed
			}
			return nil
		})
		if !errors.Is(err, failed) || seen != 2 || !coverage.Unknown || slices.Contains(coverage.ReasonCodes, analysis.CoverageLimit) {
			t.Fatalf("emitter failure yielded %d attempts, coverage %+v, error %v", seen, coverage, err)
		}
		checkCoverageEntry(t, coverage, "equality", main.EvidenceID, "partial", 2, 1, 0)
		if !slices.ContainsFunc(coverage.Detection, func(entry analysis.RuleSourceCoverage) bool {
			return entry.RuleID == "equality" && entry.EvidenceID == main.EvidenceID && entry.Reason == "emit_failed"
		}) {
			t.Fatalf("missing emitter failure reason: %+v", coverage)
		}
	})
	t.Run("scope revocation between emits", func(t *testing.T) {
		seen := 0
		coverage, err := engine.Client.Evaluate(t.Context(), snap, program.Rules[0], func(analysis.FindingMatch) error {
			seen++
			authority.revoked.Store(true)
			return nil
		})
		if !errors.Is(err, lakequery.ErrForbidden) || seen != 1 || len(coverage.Detection) != 0 {
			t.Fatalf("revoked scope yielded %d match disclosures, coverage %+v, error %v", seen, coverage, err)
		}
	})
}

func checkSigmaParity(t *testing.T, url string, key []byte, rule analysis.RulePlan) {
	switch size := os.Getenv("FXM3_SIGMA_BENCH_ROWS"); size {
	case "":
		return
	case "1000000":
		runSigmaParity(t, url, key, rule, 1_000_000)
	case "10000000":
		runSigmaParity(t, url, key, rule, 10_000_000)
	case "both":
		runSigmaParity(t, url, key, rule, 1_000_000)
		runSigmaParity(t, url, key, rule, 10_000_000)
	default:
		t.Fatal("FXM3_SIGMA_BENCH_ROWS must be 1000000, 10000000 or both")
	}
}

const sigmaParityStride = 113
const sigmaParitySegmentRows = 100_000

func runSigmaParity(t *testing.T, url string, key []byte, rule analysis.RulePlan, rows int) {
	t.Run("parity_"+strconv.Itoa(rows), func(t *testing.T) {
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { root.Close() })
		snap, evidence := seedSigmaParity(t, root, rows)
		engine := Engine{Client: &lakequery.Client{Broker: &lakequery.Broker{Authority: new(fixtureAuthority), Root: root,
			Engine: &lakequery.IPCClient{URL: url, Key: key}, Limits: lakequery.Limits{Timeout: 15 * time.Second}}}}
		const segmentsPerRequest = 1_000_000 / sigmaParitySegmentRows
		matchesThrough := func(end int) uint64 { return uint64((end + sigmaParityStride - 1) / sigmaParityStride) }
		var matched, emitted, truncated uint64
		var durations []time.Duration
		started := time.Now()
		for first := 0; first < len(snap.Segments); first += segmentsPerRequest {
			last := min(first+segmentsPerRequest, len(snap.Segments))
			firstRow, lastRow := first*sigmaParitySegmentRows, min(last*sigmaParitySegmentRows, rows)
			batch := snap
			batch.ID += "-" + strconv.Itoa(first)
			batch.Segments = snap.Segments[first:last]
			batch.Coverage.Parsed = uint64(lastRow - firstRow)
			seen := 0
			start := time.Now()
			coverage, err := engine.Evaluate(t.Context(), batch, Program{Rules: []analysis.RulePlan{rule}}, func(analysis.FindingMatch) error {
				seen++
				return nil
			})
			elapsed := time.Since(start)
			if err != nil || seen != 1 || len(coverage.Detection) != 1 {
				t.Fatalf("Sigma parity batch starting at row %d failed after %s, %d emitted, %v", firstRow, elapsed, seen, err)
			}
			want := matchesThrough(lastRow) - matchesThrough(firstRow)
			checkCoverageEntry(t, coverage, rule.RuleID, evidence, "partial", want, 1, want-1)
			entry := coverage.Detection[0]
			matched += entry.Matched
			emitted += entry.Emitted
			truncated += entry.Truncated
			durations = append(durations, elapsed)
		}
		want, requests := matchesThrough(rows), uint64(len(durations))
		if matched != want || emitted != requests || truncated != want-requests {
			t.Fatalf("Sigma total parity across %d requests: got %d matched, %d emitted and %d truncated, want %d, %d and %d",
				requests, matched, emitted, truncated, want, requests, want-requests)
		}
		t.Logf("Sigma Parquet parity: %d rows, %d matched, %d emitted, %d truncated, one rule in %s across %d requests (retained build cache), request times %v",
			rows, matched, emitted, truncated, time.Since(started), requests, durations)

		if len(snap.Segments) > segmentsPerRequest {
			t.Run("single_request", func(t *testing.T) {
				seen := 0
				start := time.Now()
				coverage, err := engine.Evaluate(t.Context(), snap, Program{Rules: []analysis.RulePlan{rule}}, func(analysis.FindingMatch) error {
					seen++
					return nil
				})
				elapsed := time.Since(start)
				if err != nil || seen != 1 || len(coverage.Detection) != 1 || elapsed >= 15*time.Second {
					t.Fatalf("Sigma single request failed after %s, %d emitted, %v", elapsed, seen, err)
				}
				want := matchesThrough(rows)
				checkCoverageEntry(t, coverage, rule.RuleID, evidence, "partial", want, 1, want-1)
				t.Logf("Sigma single request: %d rows, %d matched, 1 emitted, %d truncated in %s", rows, want, want-1, elapsed)
			})
		}
	})
}

func seedSigmaParity(t *testing.T, root *os.Root, rows int) (analysis.Snapshot, string) {
	t.Helper()
	const batchRows = 4096
	const evidence = "sigma-parity-evidence"
	lease := analysis.Lease{CaseID: "sigma-parity-case", EvidenceID: evidence, JobID: "fixture-job", Worker: "fixture-worker",
		Kind: analysis.KindNormalize, Generation: 1, Revision: "fixture-rev"}
	seed := sha256.Sum256([]byte("fartex synthetic Sigma parity fixture"))
	spec := parquet.BuildSpec{Lease: lease, GenerationID: "fixture-gen", ScopeRevision: lease.Revision,
		SourceSHA256: hex.EncodeToString(seed[:]), SourceSize: int64(rows), SourceFormat: "audit",
		ParserVersion: "fixture-parser", SchemaVersion: "1.10", MappingVersion: "fixture-mapping",
		MaxRows: sigmaParitySegmentRows, MaxBytes: 16 << 20,
		StoragePressure: func(context.Context) analysis.Pressure { return analysis.StoragePressure(8<<30, 16<<30, 10) },
		RecordDeferral:  func(context.Context, analysis.Lease) error { return errors.New("unexpected fixture storage deferral") }}
	snap := analysis.Snapshot{ID: "sigma-parity-snapshot", ActorID: "fixture-actor", CaseID: lease.CaseID,
		ScopeRevision: "fixture-scope", Coverage: analysis.Coverage{Parsed: uint64(rows)}}
	batches := make([]analysis.Event, 0, batchRows)
	var bytes int64
	started := time.Now()
	control := map[string]string{"message": "ordinary synthetic"}
	positive := map[string]string{"message": "marker"}
	for first := 0; first < rows; first += sigmaParitySegmentRows {
		spec.Ordinal = int64(first / sigmaParitySegmentRows)
		segment := func() analysis.Segment {
			writer, err := parquet.OpenWriter(t.Context(), root, spec)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Abort()
			limit := min(first+sigmaParitySegmentRows, rows)
			for start := first; start < limit; start += batchRows {
				batches = batches[:0]
				for row := start; row < min(start+batchRows, limit); row++ {
					ref := analysis.RawRef{CaseID: lease.CaseID, EvidenceID: evidence, Format: spec.SourceFormat,
						SHA256: spec.SourceSHA256, Size: spec.SourceSize, Locator: "offset:" + strconv.Itoa(row)}
					fields := control
					if row%sigmaParityStride == 0 {
						fields = positive
					}
					batches = append(batches, analysis.Event{Ref: ref, ID: analysis.EventID(ref), SourceID: "sigma-parity-source",
						ParserVersion: spec.ParserVersion, SchemaVersion: spec.SchemaVersion, MappingVersion: spec.MappingVersion,
						ClassUID: 6003, Fields: fields})
				}
				if err := writer.Append(t.Context(), batches); err != nil {
					t.Fatal(err)
				}
			}
			written, err := writer.Seal(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			return written
		}()
		snap.Segments = append(snap.Segments, segment)
		bytes += segment.Bytes
	}
	t.Logf("Sigma fixture: %d rows in %d segments, %d Parquet bytes, built in %s", rows, len(snap.Segments), bytes, time.Since(started))
	return snap, evidence
}

func checkCoverageEntry(t *testing.T, coverage analysis.Coverage, rule, evidence, state string, matched, emitted, truncated uint64) {
	t.Helper()
	for _, entry := range coverage.Detection {
		if entry.RuleID == rule && entry.EvidenceID == evidence {
			if entry.State != state || entry.Matched != matched || entry.Emitted != emitted || entry.Truncated != truncated {
				t.Errorf("unexpected coverage entry: %+v", entry)
			}
			return
		}
	}
	t.Errorf("missing coverage for rule %q evidence %q", rule, evidence)
}

type fixtureAuthority struct{ revoked atomic.Bool }

func (a *fixtureAuthority) RecheckQuerySnapshot(ctx context.Context, _ analysis.Snapshot) error {
	if a.revoked.Load() {
		return lakequery.ErrForbidden
	}
	return ctx.Err()
}

func sealSigmaFixture(t *testing.T, root *os.Root, evidenceID, format string, rows []oracleRow) (analysis.Segment, []analysis.Event) {
	t.Helper()
	original := sha256.Sum256([]byte(evidenceID))
	lease := analysis.Lease{CaseID: "synthetic-case", EvidenceID: evidenceID, JobID: "fixture-job", Worker: "fixture-worker",
		Kind: analysis.KindNormalize, Generation: 1, Revision: "fixture-rev"}
	spec := parquet.BuildSpec{Lease: lease, GenerationID: "fixture-gen", ScopeRevision: lease.Revision,
		SourceSHA256: hex.EncodeToString(original[:]), SourceSize: 4096, SourceFormat: format,
		ParserVersion: "fixture-parser", SchemaVersion: "1.10", MappingVersion: "fixture-mapping",
		MaxRows: int64(len(rows)), MaxBytes: 1 << 20,
		StoragePressure: func(context.Context) analysis.Pressure { return analysis.StoragePressure(8<<30, 16<<30, 10) },
		RecordDeferral:  func(context.Context, analysis.Lease) error { return errors.New("unexpected fixture storage deferral") }}
	w, err := parquet.OpenWriter(t.Context(), root, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Abort()
	events := make([]analysis.Event, 0, len(rows))
	for i, row := range rows {
		ref := analysis.RawRef{CaseID: lease.CaseID, EvidenceID: evidenceID, Format: format, SHA256: spec.SourceSHA256,
			Size: spec.SourceSize, Locator: fmt.Sprintf("offset:%d", i)}
		events = append(events, analysis.Event{Ref: ref, ID: analysis.EventID(ref), SourceID: "fixture-source",
			ParserVersion: spec.ParserVersion, SchemaVersion: spec.SchemaVersion, MappingVersion: spec.MappingVersion,
			ClassUID: 6003, Fields: row.fields})
	}
	if err := w.Append(t.Context(), events); err != nil {
		t.Fatal(err)
	}
	segment, err := w.Seal(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return segment, events
}
