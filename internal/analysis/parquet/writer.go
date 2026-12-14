// Package parquet builds and verifies immutable, derived analysis segments.
package parquet

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/analysis"
	pq "github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/compress/zstd"
)

const (
	writeBatchRows = 4096
	maxGroupRows   = 122880
	maxGroupBytes  = 16 << 20
	maxRowBytes    = 1 << 20
	maxSegmentRows = 1000000
	maxFooterBytes = 32 << 20
	minimumReserve = 1 << 30
	footerKey      = "fartex.segment.v1"
)

var (
	ErrStorageDeferred       = errors.New("lake storage pressure recorded for retry")
	ErrStorageDeferralRecord = errors.New("lake storage pressure could not be recorded")
	ErrSegmentLimit          = errors.New("lake segment exceeds its row or byte limit")
	errPressure              = errors.New("lake free space is below its reserve")
	errClosed                = errors.New("lake writer is closed")
	generatedObject          = regexp.MustCompile(`^[0-9a-f]{64}-([0-9a-f]{64}\.parquet|[a-z2-7]{26}\.pending)$`)
)

// BuildSpec binds rows to one normalization lease and ordinal. StoragePressure
// measures the derived volume. RecordDeferral persists pressure with the same
// fenced lease. RowGroupRows can lower the default row-group cap.
type BuildSpec struct {
	Lease                                                   analysis.Lease
	GenerationID, ScopeRevision, SourceSHA256, SourceFormat string
	ParserVersion, SchemaVersion, MappingVersion            string
	SourceSize, Ordinal, MaxRows, MaxBytes, RowGroupRows    int64
	StoragePressure                                         func(context.Context) analysis.Pressure
	RecordDeferral                                          func(context.Context, analysis.Lease) error
}

// Writer handles one segment sequentially. A failed append aborts the build.
// Seal returns a durable file receipt. It honors the worker's cancelled context.
// The ledger uses its clock and the live fenced lease to control visibility.
type Writer struct {
	root             *os.Root
	spec             BuildSpec
	segment          analysis.Segment
	file             *os.File
	pending          string
	parquet          *pq.GenericWriter[lakeRow]
	sink             segmentSink
	buffered         []lakeRow
	seen             map[[32]byte]struct{}
	sourceID         string
	groupRows        int64
	groupBytes       int
	closed           bool
	beforeFilesystem func(string) error
}

func OpenWriter(ctx context.Context, root *os.Root, spec BuildSpec) (*Writer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if root == nil || spec.Lease.Kind != analysis.KindNormalize || spec.Lease.JobID == "" || spec.Lease.Worker == "" ||
		spec.Lease.Generation <= 0 || spec.Lease.Revision != spec.ScopeRevision || spec.MaxRows <= 0 || spec.MaxRows > maxSegmentRows || spec.MaxBytes <= 0 ||
		spec.RowGroupRows < 0 || spec.RowGroupRows > maxGroupRows || spec.StoragePressure == nil || spec.RecordDeferral == nil {
		return nil, errors.New("invalid lake build specification")
	}
	if spec.RowGroupRows == 0 {
		spec.RowGroupRows = maxGroupRows
	}
	segment := analysis.Segment{
		CaseID: spec.Lease.CaseID, EvidenceID: spec.Lease.EvidenceID, ScopeRevision: spec.ScopeRevision,
		GenerationID: spec.GenerationID, Ordinal: spec.Ordinal, SourceSHA256: spec.SourceSHA256,
		SourceSize: spec.SourceSize, SourceFormat: spec.SourceFormat, ParserVersion: spec.ParserVersion,
		SchemaVersion: spec.SchemaVersion, MappingVersion: spec.MappingVersion,
	}
	if err := segment.ValidateIdentity(); err != nil {
		return nil, err
	}
	segment.ID = segment.ExpectedID()
	if err := checkPressure(ctx, spec, 0); err != nil {
		return nil, recordStorageError(ctx, spec, err)
	}
	pending := segment.ID + "-" + strings.ToLower(rand.Text()) + ".pending"
	file, err := root.OpenFile(pending, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, recordStorageError(ctx, spec, err)
	}
	w := &Writer{root: root, spec: spec, segment: segment, file: file, pending: pending, seen: make(map[[32]byte]struct{})}
	w.sink.writer = w
	w.parquet = pq.NewGenericWriter[lakeRow](&w.sink, pq.Compression(&zstd.Codec{Concurrency: 1}), pq.MaxRowsPerRowGroup(spec.RowGroupRows))
	return w, nil
}

func (w *Writer) Append(ctx context.Context, batch []analysis.Event) error {
	if w.closed {
		return errClosed
	}
	if err := ctx.Err(); err != nil {
		return w.fail(ctx, err)
	}
	if int64(len(batch)) > w.spec.MaxRows-w.segment.Rows {
		return w.fail(ctx, ErrSegmentLimit)
	}
	w.sink.ctx = ctx
	defer func() { w.sink.ctx = nil }()
	if len(batch) != 0 && w.buffered == nil {
		w.buffered = make([]lakeRow, 0, min(w.spec.MaxRows, writeBatchRows))
	}
	for _, event := range batch {
		if err := ctx.Err(); err != nil {
			return w.fail(ctx, err)
		}
		row, rowBytes, err := w.project(event)
		if err != nil {
			return w.fail(ctx, err)
		}
		if w.groupRows >= w.spec.RowGroupRows || rowBytes > maxGroupBytes-w.groupBytes {
			if err := w.flushRows(); err != nil {
				return w.fail(ctx, err)
			}
			if err := w.parquet.Flush(); err != nil {
				return w.fail(ctx, err)
			}
			w.groupRows, w.groupBytes = 0, 0
		}
		w.buffered = append(w.buffered, row)
		w.groupRows++
		w.groupBytes += rowBytes
		w.account(event)
		if len(w.buffered) == writeBatchRows {
			if err := w.flushRows(); err != nil {
				return w.fail(ctx, err)
			}
		}
	}
	return nil
}

// Keep library writes independent of Append boundaries. Parquet page cuts can
// otherwise depend on caller batching and change a replay's file digest.
func (w *Writer) flushRows() error {
	if len(w.buffered) == 0 {
		return nil
	}
	n, err := w.parquet.Write(w.buffered)
	if err == nil && n != len(w.buffered) {
		return io.ErrShortWrite
	}
	clear(w.buffered)
	w.buffered = w.buffered[:0]
	return err
}

func (w *Writer) project(event analysis.Event) (lakeRow, int, error) {
	ref, s := event.Ref, w.segment
	if ref.CaseID != s.CaseID || ref.EvidenceID != s.EvidenceID || ref.SHA256 != s.SourceSHA256 ||
		ref.Size != s.SourceSize || ref.Format != s.SourceFormat || event.ParserVersion != s.ParserVersion ||
		event.SchemaVersion != s.SchemaVersion || event.MappingVersion != s.MappingVersion ||
		w.segment.Rows != 0 && event.SourceID != w.sourceID {
		return lakeRow{}, 0, errors.New("event is outside the lake segment scope or version")
	}
	if err := event.Validate(); err != nil {
		return lakeRow{}, 0, err
	}
	var id [32]byte
	_, _ = hex.Decode(id[:], []byte(event.ID)) // Event.Validate verifies canonical identity.
	if _, exists := w.seen[id]; exists {
		return lakeRow{}, 0, errors.New("duplicate source record in lake segment")
	}
	clock := event.Time
	if (clock.EarliestUTC == nil) != (clock.LatestUTC == nil) || clock.EarliestUTC != nil &&
		(clock.BestUTC == nil || clock.EarliestUTC.After(*clock.BestUTC) || clock.LatestUTC.Before(*clock.BestUTC)) {
		return lakeRow{}, 0, errors.New("invalid lake event clock interval")
	}
	for _, instant := range []*time.Time{clock.BestUTC, clock.EarliestUTC, clock.LatestUTC, &clock.ObservedAt, &clock.IngestedAt} {
		if instant != nil && (instant.UTC().Year() < 1 || instant.UTC().Year() > 9999) {
			return lakeRow{}, 0, errors.New("lake event time is outside the supported UTC range")
		}
	}
	// Count wide values before marshaling to bound both JSON allocation and
	// row-group buffering. Task 3 emits at most 256 native fields plus metadata.
	if len(event.Fields) > 512 {
		return lakeRow{}, 0, ErrSegmentLimit
	}
	rowBytes := 256 + len(event.ID) + len(s.CaseID) + len(s.EvidenceID) + len(event.SourceID) + len(s.SourceSHA256) +
		len(s.SourceFormat) + len(ref.Locator) + len(s.ParserVersion) + len(s.SchemaVersion) + len(s.MappingVersion) +
		len(clock.Claimed) + len(clock.Zone) + len(clock.Basis) + len(event.OCSF)
	for _, value := range []string{event.SourceID, clock.Claimed, clock.Zone, clock.Basis} {
		if !utf8.ValidString(value) {
			return lakeRow{}, 0, errors.New("lake event contains invalid UTF-8")
		}
	}
	fieldsBytes := 0
	for field, value := range event.Fields {
		if !utf8.ValidString(field) || !utf8.ValidString(value) {
			return lakeRow{}, 0, errors.New("lake event contains invalid UTF-8")
		}
		fieldsBytes += len(field) + len(value)
		if fieldsBytes > maxRowBytes {
			return lakeRow{}, 0, ErrSegmentLimit
		}
	}
	fields, err := json.Marshal(event.Fields)
	if err != nil {
		return lakeRow{}, 0, err
	}
	rowBytes += len(fields)
	if rowBytes > maxRowBytes {
		return lakeRow{}, 0, ErrSegmentLimit
	}
	row := lakeRow{
		EventID: event.ID, CaseID: s.CaseID, EvidenceID: s.EvidenceID, SourceID: event.SourceID,
		SourceSHA256: s.SourceSHA256, SourceSize: s.SourceSize, SourceFormat: s.SourceFormat, Locator: ref.Locator,
		ParserVersion: s.ParserVersion, SchemaVersion: s.SchemaVersion, MappingVersion: s.MappingVersion,
		ClassUID: event.ClassUID, Claimed: clock.Claimed, Zone: clock.Zone, Basis: clock.Basis,
		PrecisionNS: int64(clock.Precision), Fields: string(fields),
	}
	if event.OCSF != nil {
		object := string(event.OCSF)
		row.OCSF = &object
	}
	row.Best, row.BestNS = lakeTime(clock.BestUTC)
	row.Earliest, row.EarliestNS = lakeTime(clock.EarliestUTC)
	row.Latest, row.LatestNS = lakeTime(clock.LatestUTC)
	if !clock.ObservedAt.IsZero() {
		row.Observed, row.ObservedNS = lakeTime(&clock.ObservedAt)
	}
	if !clock.IngestedAt.IsZero() {
		row.Ingested, row.IngestedNS = lakeTime(&clock.IngestedAt)
	}
	w.seen[id] = struct{}{}
	return row, rowBytes, nil
}

func (w *Writer) account(event analysis.Event) {
	s := &w.segment
	if s.Rows == 0 {
		w.sourceID = event.SourceID
		s.FirstLocator, s.LastLocator = event.Ref.Locator, event.Ref.Locator
	} else {
		if analysis.CompareLocators(event.Ref.Locator, s.FirstLocator) < 0 {
			s.FirstLocator = event.Ref.Locator
		}
		if analysis.CompareLocators(event.Ref.Locator, s.LastLocator) > 0 {
			s.LastLocator = event.Ref.Locator
		}
	}
	s.Rows++
	if event.Time.EarliestUTC == nil {
		s.UnknownBounds++
		return
	}
	if s.EarliestUTC == nil || event.Time.EarliestUTC.Before(*s.EarliestUTC) {
		earliest := event.Time.EarliestUTC.UTC()
		s.EarliestUTC = &earliest
	}
	if s.LatestUTC == nil || event.Time.LatestUTC.After(*s.LatestUTC) {
		latest := event.Time.LatestUTC.UTC()
		s.LatestUTC = &latest
	}
}

func (w *Writer) Seal(ctx context.Context) (analysis.Segment, error) {
	if w.closed {
		return analysis.Segment{}, errClosed
	}
	segment, err := w.seal(ctx)
	if err != nil {
		return analysis.Segment{}, w.fail(ctx, err)
	}
	if err := w.Abort(); err != nil { // Drops a redundant staged file on an identical retry.
		return analysis.Segment{}, err
	}
	return segment, nil
}

func (w *Writer) seal(ctx context.Context) (analysis.Segment, error) {
	if err := ctx.Err(); err != nil {
		return analysis.Segment{}, err
	}
	if w.segment.Rows == 0 {
		return analysis.Segment{}, errors.New("cannot seal an empty lake segment")
	}
	metadata, err := segmentFooter(w.segment)
	if err != nil {
		return analysis.Segment{}, err
	}
	w.parquet.SetKeyValueMetadata(footerKey, metadata)
	w.sink.ctx = ctx
	if err = w.flushRows(); err == nil {
		err = w.parquet.Close()
	}
	w.sink.ctx = nil
	if err != nil {
		return analysis.Segment{}, err
	}
	w.parquet = nil
	if err := w.file.Chmod(0400); err != nil {
		return analysis.Segment{}, err
	}
	if err := w.filesystem("sync", w.file.Sync); err != nil {
		return analysis.Segment{}, err
	}
	stat, err := w.file.Stat()
	if err != nil {
		return analysis.Segment{}, err
	}
	segment := w.segment
	segment.Bytes = stat.Size()
	if segment.Bytes != w.sink.written || segment.Bytes > w.spec.MaxBytes {
		return analysis.Segment{}, ErrSegmentLimit
	}
	segment.SHA256, err = fileDigest(ctx, w.file, segment.Bytes)
	if err != nil {
		return analysis.Segment{}, err
	}
	segment.StorageKey = segment.ID + "-" + segment.SHA256 + ".parquet"
	if err := segment.Validate(); err != nil {
		return analysis.Segment{}, err
	}
	if err := verifyFooter(w.file, segment); err != nil {
		return analysis.Segment{}, err
	}
	if err := w.file.Close(); err != nil {
		return analysis.Segment{}, err
	}
	w.file = nil
	if err := checkPressure(ctx, w.spec, 0); err != nil {
		return analysis.Segment{}, err
	}
	if _, err := w.root.Lstat(segment.StorageKey); errors.Is(err, os.ErrNotExist) {
		// The key binds the verified digest. Concurrent renames to this key can
		// only install identical bytes. The ledger fences competing receipts.
		if err := w.filesystem("rename", func() error { return w.root.Rename(w.pending, segment.StorageKey) }); err != nil {
			return analysis.Segment{}, err
		}
		w.pending = ""
	} else if err != nil {
		return analysis.Segment{}, err
	} else if err := VerifySegment(ctx, w.root, segment); err != nil {
		return analysis.Segment{}, err
	}
	if err := w.filesystem("sync-dir", func() error { return syncRootDirectory(w.root) }); err != nil {
		return analysis.Segment{}, err
	}
	return segment, nil
}

func (w *Writer) fail(ctx context.Context, cause error) error {
	cleanup := w.Abort()
	return errors.Join(recordStorageError(ctx, w.spec, cause), cleanup)
}

func (w *Writer) filesystem(stage string, action func() error) error {
	if w.beforeFilesystem != nil {
		if err := w.beforeFilesystem(stage); err != nil {
			return err
		}
	}
	return action()
}

func (w *Writer) Abort() error {
	w.closed = true
	w.parquet = nil
	w.buffered = nil
	w.seen = nil
	var closeErr, removeErr error
	if w.file != nil {
		closeErr = w.file.Close()
		w.file = nil
	}
	if w.pending != "" {
		removeErr = w.root.Remove(w.pending)
		if removeErr == nil || errors.Is(removeErr, os.ErrNotExist) {
			w.pending = ""
			removeErr = nil
		}
	}
	return errors.Join(closeErr, removeErr)
}

func checkPressure(ctx context.Context, spec BuildSpec, upcoming int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p := spec.StoragePressure(ctx)
	if !p.Healthy || p.FreeBytes < upcoming || p.ReservedBytes < 0 || p.FreeBytes-upcoming < max(p.ReservedBytes, minimumReserve) {
		return errPressure
	}
	return nil
}

func recordStorageError(ctx context.Context, spec BuildSpec, cause error) error {
	if !errors.Is(cause, syscall.ENOSPC) && !errors.Is(cause, errPressure) {
		return cause
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := spec.RecordDeferral(recordCtx, spec.Lease); err != nil {
		return errors.Join(ErrStorageDeferralRecord, cause, err)
	}
	return errors.Join(ErrStorageDeferred, cause)
}

type segmentSink struct {
	writer  *Writer
	ctx     context.Context
	written int64
}

func (s *segmentSink) Write(data []byte) (int, error) {
	w := s.writer
	if int64(len(data)) > w.spec.MaxBytes-s.written {
		return 0, ErrSegmentLimit
	}
	if err := checkPressure(s.ctx, w.spec, int64(len(data))); err != nil {
		return 0, err
	}
	var written int
	err := w.filesystem("write", func() error {
		var err error
		written, err = w.file.Write(data)
		return err
	})
	s.written += int64(written)
	return written, err
}

func syncRootDirectory(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// VerifySegment opens a generated, non-symlink file relative to the lake root
// and checks its digest, length, schema, row count and scope receipt.
func VerifySegment(ctx context.Context, root *os.Root, segment analysis.Segment) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if root == nil {
		return errors.New("lake storage root is required")
	}
	if err := segment.Validate(); err != nil {
		return err
	}
	before, err := root.Lstat(segment.StorageKey)
	if err != nil {
		return err
	}
	if !before.Mode().IsRegular() || before.Size() != segment.Bytes {
		return errors.New("lake file type or size differs from the manifest")
	}
	file, err := root.Open(segment.StorageKey)
	if err != nil {
		return err
	}
	defer file.Close()
	after, err := file.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(before, after) || after.Size() != segment.Bytes {
		return errors.New("lake file changed while opening")
	}
	digest, err := fileDigest(ctx, file, segment.Bytes)
	if err != nil {
		return err
	}
	if digest != segment.SHA256 {
		return errors.New("lake file digest differs from the manifest")
	}
	return verifyFooter(file, segment)
}

func fileDigest(ctx context.Context, file *os.File, size int64) (string, error) {
	hash := sha256.New()
	buffer := make([]byte, 64<<10)
	for offset := int64(0); offset < size; {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := file.ReadAt(buffer[:min(int64(len(buffer)), size-offset)], offset)
		if err != nil {
			return "", err
		}
		_, _ = hash.Write(buffer[:n])
		offset += int64(n)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func verifyFooter(file *os.File, segment analysis.Segment) error {
	var trailer [8]byte
	if segment.Bytes < 12 {
		return errors.New("lake file has no Parquet footer")
	}
	if _, err := file.ReadAt(trailer[:], segment.Bytes-int64(len(trailer))); err != nil {
		return err
	}
	footerBytes := int64(binary.LittleEndian.Uint32(trailer[:4]))
	if string(trailer[4:]) != "PAR1" || footerBytes > min(maxFooterBytes, segment.Bytes-12) {
		return errors.New("lake Parquet footer exceeds its bounds")
	}
	readback, err := pq.OpenFile(file, segment.Bytes, pq.SkipPageIndex(true), pq.SkipBloomFilters(true))
	if err != nil {
		return err
	}
	if readback.NumRows() != segment.Rows || readback.Schema().String() != pq.SchemaOf(lakeRow{}).String() {
		return errors.New("lake Parquet row count or schema differs from its receipt")
	}
	var rows int64
	for _, group := range readback.RowGroups() {
		if group.NumRows() <= 0 || group.NumRows() > min(maxGroupRows, segment.Rows-rows) {
			return errors.New("lake Parquet group exceeds its row bound")
		}
		rows += group.NumRows()
	}
	metadata, err := segmentFooter(segment)
	if err != nil {
		return err
	}
	if actual, ok := readback.Lookup(footerKey); !ok || actual != metadata || rows != segment.Rows {
		return errors.New("lake Parquet groups or scope metadata differ from the manifest")
	}
	return nil
}

func segmentFooter(s analysis.Segment) (string, error) {
	s.SHA256, s.StorageKey, s.Bytes = "", "", 0 // The footer is inside these bytes.
	data, err := json.Marshal(s)
	return string(data), err
}

// UTC stamps use signed microseconds since the Unix epoch and a separate
// submicrosecond nanosecond remainder (0–999). This retains exact clocks
// throughout the full supported Gregorian year range.
func lakeTime(instant *time.Time) (*int64, *int32) {
	if instant == nil {
		return nil, nil
	}
	micros := instant.UnixMicro()
	remainder := int32(instant.Nanosecond() % 1000)
	return &micros, &remainder
}

type lakeRow struct {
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

// OrphanSweep makes a resumable pass over the dedicated derived directory.
// It recognizes generated object names without opening them as segments.
type OrphanSweep struct {
	root *os.Root
	dir  *os.File
}

func OpenOrphanSweep(root *os.Root) (*OrphanSweep, error) {
	if root == nil {
		return nil, errors.New("lake storage root is required")
	}
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	return &OrphanSweep{root: root, dir: dir}, nil
}

func (s *OrphanSweep) Close() error { return s.dir.Close() }

// IsGeneratedObjectKey reports whether a key belongs to the writer's staging or
// sealed object namespace. It conveys no authority to read or remove the file.
func IsGeneratedObjectKey(key string) bool { return generatedObject.MatchString(key) }

// Sweep examines at most limit directory entries. The guard may invoke remove
// only while it excludes competing publication and confirms no active reader,
// retry intent, retention rule or hold protects the file. The remove callback
// is synchronous and must run during the guard invocation.
func (s *OrphanSweep) Sweep(ctx context.Context, limit int, olderThan time.Time,
	guard func(context.Context, string, func() error) error,
) (removed int, done bool, err error) {
	if limit <= 0 || limit > 256 || olderThan.IsZero() || olderThan.After(time.Now().Add(-analysis.DefaultLeaseDuration)) || guard == nil {
		return 0, false, errors.New("invalid lake orphan sweep bounds")
	}
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	entries, err := s.dir.ReadDir(limit)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, false, err
	}
	done = errors.Is(err, io.EOF)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return removed, done, err
		}
		if !IsGeneratedObjectKey(entry.Name()) || !entry.Type().IsRegular() {
			continue
		}
		before, err := s.root.Lstat(entry.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return removed, done, err
		}
		if !before.Mode().IsRegular() || !before.ModTime().Before(olderThan) {
			continue
		}
		key := entry.Name()
		if err := guard(ctx, key, func() error {
			current, err := s.root.Lstat(key)
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if !os.SameFile(before, current) || !current.ModTime().Before(olderThan) {
				return nil
			}
			if err := s.root.Remove(key); err != nil {
				return err
			}
			removed++
			return syncRootDirectory(s.root)
		}); err != nil {
			return removed, done, err
		}
	}
	return removed, done, nil
}
