package chainsaw

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/detect"
	"github.com/oguzhanf/fartex/internal/detect/evtx"
)

const (
	dumpHeaderSize      = 4096
	dumpChunkSize       = 65536
	dumpChunkHeaderSize = 512
	maxDumpInputSize    = 256 << 20
	maxDumpRecords      = 250_000
	maxDumpLineBytes    = 256 << 10
	maxDumpDepth        = 24
	maxDumpValues       = 256
	maxDumpStringBytes  = 16 << 10
)

var (
	errDumpLimit     = errors.New("EVTX dump limit exceeded")
	errDumpMalformed = errors.New("malformed EVTX dump record")
	errDumpFraming   = errors.New("the staged EVTX framing could not be verified")
	errDumpEngine    = errors.New("the EVTX dump decoder could not finish")
)

// Dumper runs the pinned Chainsaw binary without detection rules.
type Dumper struct {
	Binary string
}

// DumpGap records an original zero-based chunk index, or -1 for a stream-wide
// gap. Reason is a fixed code and carries no evidence or subprocess text.
type DumpGap struct {
	Chunk  int
	Reason string
}

// DumpCoverage counts framed records from readable chunks. An unreadable
// chunk contributes a gap because its record count could not be established.
type DumpCoverage struct {
	Expected, Emitted, Skipped uint64
	Gaps                       []DumpGap
}

type dumpRecord struct {
	ID     uint64
	Offset int64
	Chunk  int
}

// Dump emits each reconciled record as a Chainsaw JSON object. The path must
// name a verified private staging file produced by the authorized caller.
func (d *Dumper) Dump(ctx context.Context, path string, emit func(json.RawMessage) error) (DumpCoverage, error) {
	if emit == nil {
		return DumpCoverage{}, errors.New("missing EVTX dump emitter")
	}
	return d.DumpWithOffsets(ctx, path, func(_ int64, raw json.RawMessage) error { return emit(raw) })
}

// DumpWithOffsets also supplies the exact record-header byte offset within the
// original staging file, even when unreadable chunks were removed in a copy.
func (d *Dumper) DumpWithOffsets(ctx context.Context, path string, emit func(int64, json.RawMessage) error) (DumpCoverage, error) {
	if err := ctx.Err(); err != nil {
		return DumpCoverage{}, err
	}
	if emit == nil {
		return DumpCoverage{}, errors.New("missing EVTX dump emitter")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return DumpCoverage{}, errDumpFraming
	}
	frame, err := frameDump(ctx, path)
	if frame.temporary {
		defer os.Remove(frame.path)
	}
	if err != nil || len(frame.records) == 0 {
		return frame.coverage, err
	}
	if d == nil || d.Binary == "" {
		frame.coverage.Gaps = append(frame.coverage.Gaps, DumpGap{-1, "engine"})
		return frame.coverage, errDumpEngine
	}
	parsed, err := d.runDump(ctx, frame.path, frame.records, emit)
	parsed.Gaps = append(frame.coverage.Gaps, parsed.Gaps...)
	return parsed, err
}

func (d *Dumper) runDump(ctx context.Context, path string, records []dumpRecord, emit func(int64, json.RawMessage) error) (DumpCoverage, error) {
	runCtx, cancel := context.WithTimeout(ctx, detect.EngineTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, d.Binary, "--no-banner", "dump", "--jsonl", "--", path)
	cmd.Dir = filepath.Dir(path)
	cmd.Env = minimalEnv(cmd.Dir)
	cmd.WaitDelay = 5 * time.Second
	configureProcess(cmd)
	stdoutR, stdoutW := io.Pipe()
	defer stdoutR.Close()
	defer stdoutW.Close()
	cmd.Stdout = stdoutW
	if err := cmd.Start(); err != nil {
		report := DumpCoverage{Expected: uint64(len(records))}
		report.Gaps = append(report.Gaps, DumpGap{-1, "engine"})
		report.finish(records)
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
		return report, errDumpEngine
	}
	waited := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		stdoutW.Close()
		waited <- err
	}()
	var memoryKilled atomic.Bool
	stopWatch := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		(&Engine{}).watchMemory(cmd, detect.EngineMemoryBytes, &memoryKilled, stopWatch)
	}()
	coverage, parseErr := readDumpJSONL(runCtx, stdoutR, records, emit)
	badOutput := len(coverage.Gaps) > 0 && coverage.Gaps[0].Chunk == -1
	if parseErr != nil || badOutput {
		cancel()
	}
	stdoutR.Close()
	waitErr := <-waited
	close(stopWatch)
	<-watched
	if err := ctx.Err(); err != nil {
		return coverage, err
	}
	if memoryKilled.Load() || (waitErr != nil && !badOutput && parseErr == nil) ||
		errors.Is(runCtx.Err(), context.DeadlineExceeded) || errors.Is(parseErr, errDumpEngine) {
		coverage.Gaps = append(coverage.Gaps, DumpGap{-1, "engine"})
		return coverage, errDumpEngine
	}
	return coverage, parseErr
}

type dumpFrame struct {
	path      string
	temporary bool
	records   []dumpRecord
	coverage  DumpCoverage
}

type dumpReaderAt struct {
	ctx context.Context
	io.ReaderAt
}

func (r dumpReaderAt) ReadAt(data []byte, offset int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.ReaderAt.ReadAt(data, offset)
}

// frameDump verifies the original before starting the decoder. A private copy
// is necessary when the decoder would otherwise inspect unreadable or inactive
// chunks, or choose a parser from a suffix other than the pinned EVTX suffix.
func frameDump(ctx context.Context, path string) (frame dumpFrame, err error) {
	frame.path = path
	defer func() {
		frame.coverage.Expected = max(frame.coverage.Expected, uint64(len(frame.records)))
		frame.coverage.Skipped = frame.coverage.Expected
		switch {
		case errors.Is(err, errDumpLimit):
			frame.coverage.Gaps = append(frame.coverage.Gaps, DumpGap{-1, "limit"})
		case errors.Is(err, errDumpFraming):
			frame.coverage.Gaps = append(frame.coverage.Gaps, DumpGap{-1, "framing"})
		}
	}()
	file, err := os.Open(path)
	if err != nil {
		return frame, errDumpFraming
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return frame, errDumpFraming
	}
	if info.Size() > maxDumpInputSize {
		return frame, errDumpLimit
	}
	source := dumpReaderAt{ctx: ctx, ReaderAt: file}
	report, checkErr := evtx.Check(source, info.Size())
	if err := ctx.Err(); err != nil {
		return frame, err
	}
	truncated := errors.Is(checkErr, evtx.ErrTruncated) && report.DeclaredChunks > report.Slots
	allDamaged := errors.Is(checkErr, evtx.ErrDamaged) && report.BadChunks > 0
	if checkErr != nil && !truncated && !allDamaged {
		return frame, errDumpFraming
	}
	frame.coverage.Expected = report.RecordsSeen
	if report.DeclaredChunks > (maxDumpInputSize-dumpHeaderSize)/dumpChunkSize || report.RecordsSeen > maxDumpRecords {
		return frame, errDumpLimit
	}
	if report.Dirty {
		frame.coverage.Gaps = append(frame.coverage.Gaps, DumpGap{-1, "dirty_log"})
	}
	if !truncated && (info.Size()-dumpHeaderSize)%dumpChunkSize != 0 {
		frame.coverage.Gaps = append(frame.coverage.Gaps, DumpGap{report.Slots, "unreadable_chunk"})
	}
	count := report.DeclaredChunks
	if report.Dirty {
		count = max(count, report.Slots)
	}
	copyNeeded := report.Dirty || truncated || report.BadChunks > 0 || filepath.Ext(path) != ".evtx" ||
		info.Size() != int64(dumpHeaderSize)+int64(count)*dumpChunkSize
	var copyFile *os.File
	header := make([]byte, dumpHeaderSize)
	if copyNeeded {
		if _, err := source.ReadAt(header, 0); err != nil {
			return frame, errDumpFraming
		}
		copyFile, err = os.CreateTemp(filepath.Dir(path), "dump-*.evtx")
		if err != nil {
			return frame, errDumpFraming
		}
		frame.path, frame.temporary = copyFile.Name(), true
		defer copyFile.Close()
		if _, err := copyFile.Write(header); err != nil {
			return frame, errDumpFraming
		}
	}
	checkChunk := truncated || report.BadChunks > len(report.BadChunkIndexes)
	slot := make([]byte, dumpHeaderSize+dumpChunkSize)
	if checkChunk {
		copy(slot, header)
		fixDumpHeader(slot[:dumpHeaderSize], 1)
	}
	chunk := slot[dumpHeaderSize:]
	written, oldestIndex, oldestID := 0, 0, ^uint64(0)
	seen := make(map[uint64]struct{}, int(report.RecordsSeen))
	for index := 0; index < count; index++ {
		if err := ctx.Err(); err != nil {
			return frame, err
		}
		if index >= report.Slots || slices.Contains(report.BadChunkIndexes, index) {
			frame.coverage.Gaps = append(frame.coverage.Gaps, DumpGap{index, "unreadable_chunk"})
			continue
		}
		base := int64(dumpHeaderSize) + int64(index)*dumpChunkSize
		if _, err := source.ReadAt(chunk, base); err != nil {
			return frame, errDumpFraming
		}
		if index >= report.DeclaredChunks && string(chunk[:8]) != "ElfChnk\x00" {
			continue // Unused slot in a dirty log.
		}
		if checkChunk {
			if _, err := evtx.Check(bytes.NewReader(slot), int64(len(slot))); err != nil {
				frame.coverage.Gaps = append(frame.coverage.Gaps, DumpGap{index, "unreadable_chunk"})
				continue
			}
		}
		// The decoder starts at the chunk with the lowest valid starting ID,
		// then follows physical chunk order and wraps around for a full log.
		first := binary.LittleEndian.Uint64(chunk[24:])
		last := binary.LittleEndian.Uint64(chunk[32:])
		if first <= last && first < oldestID {
			oldestIndex, oldestID = len(frame.records), first
		}
		frame.records, err = appendDumpRecords(frame.records, seen, chunk, index, base)
		if err != nil {
			return frame, err
		}
		if copyFile != nil {
			if _, err := copyFile.Write(chunk); err != nil {
				return frame, errDumpFraming
			}
			written++
		}
	}
	if !truncated && uint64(len(frame.records)) != report.RecordsSeen {
		return frame, errDumpFraming
	}
	if copyFile != nil && written > 0 {
		fixDumpHeader(header, uint16(written))
		if _, err := copyFile.WriteAt(header, 0); err != nil {
			return frame, errDumpFraming
		}
		if err := copyFile.Close(); err != nil {
			return frame, errDumpFraming
		}
	}
	if oldestIndex > 0 {
		slices.Reverse(frame.records[:oldestIndex])
		slices.Reverse(frame.records[oldestIndex:])
		slices.Reverse(frame.records)
	}
	return frame, nil
}

func fixDumpHeader(header []byte, chunks uint16) {
	put := binary.LittleEndian
	put.PutUint64(header[8:], 0)
	put.PutUint64(header[16:], uint64(chunks-1))
	put.PutUint16(header[42:], chunks)
	put.PutUint32(header[120:], 0)
	put.PutUint32(header[124:], crc32.ChecksumIEEE(header[:120]))
}

func appendDumpRecords(records []dumpRecord, seen map[uint64]struct{}, chunk []byte, index int, base int64) ([]dumpRecord, error) {
	if len(chunk) != dumpChunkSize {
		return records, errDumpFraming
	}
	read := binary.LittleEndian
	free := int(read.Uint32(chunk[48:]))
	if free < dumpChunkHeaderSize || free > len(chunk) {
		return records, errDumpFraming
	}
	for offset := dumpChunkHeaderSize; offset+8 <= free; {
		if read.Uint32(chunk[offset:]) != 0x2a2a {
			break // The structural check verified the zero fill.
		}
		size := int(read.Uint32(chunk[offset+4:]))
		if size < 28 || size > free-offset {
			return records, errDumpFraming
		}
		if len(records) == maxDumpRecords {
			return records, errDumpLimit
		}
		id := read.Uint64(chunk[offset+8:])
		if _, duplicate := seen[id]; duplicate {
			return records, errDumpFraming
		}
		seen[id] = struct{}{}
		records = append(records, dumpRecord{ID: id, Offset: base + int64(offset), Chunk: index})
		offset += size
	}
	return records, nil
}

func (coverage *DumpCoverage) finish(records []dumpRecord) {
	coverage.Skipped = coverage.Expected - coverage.Emitted
	lastChunk := -1
	for _, missing := range records[coverage.Emitted:] {
		if missing.Chunk != lastChunk {
			coverage.Gaps = append(coverage.Gaps, DumpGap{missing.Chunk, "missing_record"})
			lastChunk = missing.Chunk
		}
	}
}

func readDumpJSONL(ctx context.Context, source io.Reader, records []dumpRecord, emit func(int64, json.RawMessage) error) (coverage DumpCoverage, err error) {
	coverage.Expected = uint64(len(records))
	defer func() { coverage.finish(records) }()
	reader := bufio.NewReader(source)
	for {
		if err := ctx.Err(); err != nil {
			return coverage, err
		}
		line, readErr := readDumpLine(reader)
		if errors.Is(readErr, errDumpLimit) {
			coverage.Gaps = append(coverage.Gaps, DumpGap{-1, "limit"})
			return coverage, nil
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return coverage, errDumpEngine
		}
		if len(line) == 0 && errors.Is(readErr, io.EOF) {
			return coverage, nil
		}
		id, err := dumpRowRecordID(line)
		switch {
		case errors.Is(err, errDumpLimit):
			coverage.Gaps = append(coverage.Gaps, DumpGap{-1, "limit"})
		case err != nil:
			coverage.Gaps = append(coverage.Gaps, DumpGap{-1, "malformed"})
		case coverage.Emitted >= coverage.Expected || records[coverage.Emitted].ID != id:
			coverage.Gaps = append(coverage.Gaps, DumpGap{-1, "unreconciled_record"})
		default:
			if err := emit(records[coverage.Emitted].Offset, line); err != nil {
				return coverage, err
			}
			coverage.Emitted++
			continue
		}
		// Once the output no longer tracks physical records in order, later
		// rows could claim another record's ID. Leave the tail as a gap.
		return coverage, nil
	}
}

func readDumpLine(reader *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := reader.ReadSlice('\n')
		if err == nil {
			part = part[:len(part)-1]
		}
		if len(line)+len(part) > maxDumpLineBytes {
			return nil, errDumpLimit
		}
		line = append(line, part...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

type dumpJSONPath uint8

const (
	dumpOther dumpJSONPath = iota
	dumpRoot
	dumpEvent
	dumpSystem
	dumpOrdinal
)

type dumpJSON struct {
	decoder   *json.Decoder
	remaining int
	id        uint64
	found     bool
}

func dumpRowRecordID(line []byte) (uint64, error) {
	if len(line) > maxDumpLineBytes {
		return 0, errDumpLimit
	}
	if !utf8.Valid(line) {
		return 0, errDumpMalformed
	}
	reader := dumpJSON{decoder: json.NewDecoder(bytes.NewReader(line)), remaining: maxDumpValues}
	reader.decoder.UseNumber()
	if err := reader.value(0, dumpRoot); err != nil {
		return 0, err
	}
	if _, err := reader.decoder.Token(); !reader.found || !errors.Is(err, io.EOF) {
		return 0, errDumpMalformed
	}
	return reader.id, nil
}

func (r *dumpJSON) value(depth int, path dumpJSONPath) error {
	if depth > maxDumpDepth || r.remaining == 0 {
		return errDumpLimit
	}
	r.remaining--
	token, err := r.decoder.Token()
	if err != nil {
		return errDumpMalformed
	}
	if s, ok := token.(string); ok && len(s) > maxDumpStringBytes {
		return errDumpLimit
	}
	if path == dumpOrdinal {
		s, _ := token.(string)
		if n, ok := token.(json.Number); ok {
			s = string(n)
		}
		r.id, err = strconv.ParseUint(s, 10, 64)
		if err != nil || strconv.FormatUint(r.id, 10) != s {
			return errDumpMalformed
		}
		r.found = true
		return nil
	}
	if path != dumpOther && token != json.Delim('{') {
		return errDumpMalformed
	}
	switch token {
	case json.Delim('{'):
		if err := r.object(depth, path); err != nil {
			return err
		}
	case json.Delim('['):
		for r.decoder.More() {
			if err := r.value(depth+1, dumpOther); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	if _, err := r.decoder.Token(); err != nil {
		return errDumpMalformed
	}
	return nil
}

func (r *dumpJSON) object(depth int, path dumpJSONPath) error {
	keys := make(map[string]struct{})
	for r.decoder.More() {
		token, err := r.decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return errDumpMalformed
		}
		if len(key) > maxDumpStringBytes {
			return errDumpLimit
		}
		if _, duplicate := keys[key]; duplicate {
			return errDumpMalformed
		}
		keys[key] = struct{}{}
		child := dumpOther
		switch {
		case path == dumpRoot && key == "Event":
			child = dumpEvent
		case path == dumpEvent && key == "System":
			child = dumpSystem
		case path == dumpSystem && key == "EventRecordID":
			child = dumpOrdinal
		}
		if err := r.value(depth+1, child); err != nil {
			return err
		}
	}
	return nil
}
