package evtx

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"testing"
	"time"
)

func samples(t *testing.T) []string {
	t.Helper()
	dir := os.Getenv("FARTEX_SAMPLES_DIR")
	if dir == "" {
		t.Skip("FARTEX_SAMPLES_DIR is not set, so the real sample logs are not used")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.evtx"))
	if len(files) == 0 {
		t.Skip("no sample logs in " + dir)
	}
	return files
}

// Every chunk of every real log passes both checksums: this settles the offsets
// and the CRC variant against logs that Windows wrote.
func TestEveryChunkOfEveryRealSamplePasses(t *testing.T) {
	for _, file := range samples(t) {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		report, err := check(t, data)
		if err != nil || report.BadChunks != 0 || report.GoodChunks != report.DeclaredChunks || report.DeclaredChunks == 0 || report.RecordsSeen == 0 {
			t.Errorf("%s: report = %+v err = %v", filepath.Base(file), report, err)
		}
	}
}

func TestAFlippedByteIsDetected(t *testing.T) {
	logs := map[string][]byte{"synthetic": synthLog(5, 10, 0)}
	for _, file := range samplesOrNone(t) {
		data, _ := os.ReadFile(file)
		logs[filepath.Base(file)] = data
	}
	for name, good := range logs {
		report, err := check(t, good)
		if err != nil || report.BadChunks != 0 {
			t.Fatalf("%s: the original is not clean: %+v %v", name, report, err)
		}
		mid := report.DeclaredChunks / 2
		chunk := headerSize + mid*chunkSize
		free := int(binary.LittleEndian.Uint32(good[chunk+48:]))
		for label, off := range map[string]int{
			"a record byte":           chunk + chunkHeaderSize + 20,
			"the last record byte":    chunk + free - 1,
			"a chunk header byte":     chunk + 60,
			"the chunk checksum":      chunk + 124,
			"the records checksum":    chunk + 52,
			"the free space offset":   chunk + 48,
			"a common string offset":  chunk + 200,
			"the first record number": chunk + 8,
		} {
			data := bytes.Clone(good)
			data[off] ^= 0x01
			r, err := check(t, data)
			if report.DeclaredChunks == 1 {
				// A log of one chunk has no readable chunk left: damage, not partial.
				if !errors.Is(err, ErrDamaged) || r.BadChunks != 1 {
					t.Errorf("%s: a flipped byte in %s gave %+v, %v; want ErrDamaged", name, label, r, err)
				}
				continue
			}
			if err != nil || r.BadChunks != 1 || len(r.BadChunkIndexes) != 1 || r.BadChunkIndexes[0] != mid {
				t.Errorf("%s: a flipped byte in %s gave %+v, %v; want exactly chunk %d bad", name, label, r, err, mid)
			}
		}
		// A flipped byte in the file header breaks its checksum.
		for _, off := range []int{8, 20, 46, 100, 119} {
			data := bytes.Clone(good)
			data[off] ^= 0x40
			if _, err := check(t, data); !errors.Is(err, ErrDamaged) {
				t.Errorf("%s: a flipped byte at file offset %d gave %v, want ErrDamaged", name, off, err)
			}
		}
	}
}

func samplesOrNone(t *testing.T) []string {
	dir := os.Getenv("FARTEX_SAMPLES_DIR")
	if dir == "" {
		return nil
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.evtx"))
	return files
}

func TestRecordsAreCounted(t *testing.T) {
	report, err := check(t, synthLog(4, 7, 2))
	if err != nil || report.RecordsSeen != 28 || report.GoodChunks != 4 || report.Slots != 6 {
		t.Fatalf("report = %+v err = %v", report, err)
	}
	// A record whose size is wrong makes its chunk bad even when both checksums are right.
	data := synthLog(2, 7, 0)
	chunk := headerSize + chunkSize
	binary.LittleEndian.PutUint32(data[chunk+chunkHeaderSize+4:], 1<<20) // size beyond the chunk
	sealChunk(data[chunk : chunk+chunkSize])
	report, err = check(t, data)
	if err != nil || report.BadChunks != 1 || report.BadChunkIndexes[0] != 1 || report.RecordsSeen != 7 {
		t.Errorf("a record with an impossible size gave %+v, %v", report, err)
	}
	// So does a record whose copy of the size does not match.
	data = synthLog(2, 7, 0)
	binary.LittleEndian.PutUint32(data[chunk+chunkHeaderSize+44:], 99)
	sealChunk(data[chunk : chunk+chunkSize])
	if report, err = check(t, data); err != nil || report.BadChunks != 1 {
		t.Errorf("a record with a wrong size copy gave %+v, %v", report, err)
	}
}

// A live log (the dirty flag is set) can have a stale file header and a last
// chunk whose records were appended after its checksums were written. That is
// reported, and it is not damage by itself.
func TestALiveLogIsNotCalledDamaged(t *testing.T) {
	data := synthLog(4, 5, 0)
	binary.LittleEndian.PutUint32(data[120:], 1) // dirty; the header checksum is now stale
	report, err := check(t, data)
	if err != nil || !report.Dirty || !report.LiveLikely || report.BadChunks != 0 {
		t.Errorf("a dirty log with a stale header checksum gave %+v, %v", report, err)
	}
	// The last chunk gained a record after its checksum was written.
	last := headerSize + 3*chunkSize
	data[last+chunkHeaderSize+10] ^= 0xff
	report, err = check(t, data)
	if err != nil || report.BadChunks != 1 || !report.LiveLikely {
		t.Errorf("a stale last chunk of a dirty log gave %+v, %v", report, err)
	}
	// Without the dirty flag a stale last chunk is still only a bad chunk, and it is
	// likely a live log; a bad chunk in the middle is not.
	data = synthLog(4, 5, 0)
	data[headerSize+3*chunkSize+chunkHeaderSize+10] ^= 0xff
	if report, err = check(t, data); err != nil || report.BadChunks != 1 || report.Dirty || !report.LiveLikely {
		t.Errorf("a stale last chunk gave %+v, %v", report, err)
	}
	data = synthLog(4, 5, 0)
	data[headerSize+1*chunkSize+chunkHeaderSize+10] ^= 0xff
	if report, err = check(t, data); err != nil || report.BadChunks != 1 || report.LiveLikely {
		t.Errorf("a bad middle chunk gave %+v, %v; it must not look like a live log", report, err)
	}
	// A header checksum that is wrong while the log is not dirty is damage.
	data = synthLog(4, 5, 0)
	data[124] ^= 1
	if _, err := check(t, data); !errors.Is(err, ErrDamaged) {
		t.Errorf("a wrong header checksum of a clean log gave %v, want ErrDamaged", err)
	}
}

// In a dirty log the chunk count of the header can be behind the chunks that
// were written. Chunks beyond it that are valid are read.
func TestADirtyLogCountsChunksBeyondItsHeader(t *testing.T) {
	data := synthLog(4, 5, 0)
	binary.LittleEndian.PutUint16(data[42:], 2)
	binary.LittleEndian.PutUint32(data[120:], 1)
	sealFileHeader(data)
	report, err := check(t, data)
	if err != nil || report.GoodChunks != 4 || report.BadChunks != 0 || report.RecordsSeen != 20 {
		t.Errorf("report = %+v err = %v", report, err)
	}
	// The same header in a clean log counts only two chunks.
	binary.LittleEndian.PutUint32(data[120:], 0)
	sealFileHeader(data)
	report, err = check(t, data)
	if err != nil || report.GoodChunks != 2 || report.RecordsSeen != 10 {
		t.Errorf("clean report = %+v err = %v", report, err)
	}
}

func writeTemp(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "input.evtx")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRepackKeepsOnlyTheGoodChunks(t *testing.T) {
	data := synthLog(7, 4, 2)
	for _, i := range []int{1, 4, 6} {
		data[headerSize+i*chunkSize+chunkHeaderSize+8] ^= 0x10
	}
	report, err := check(t, data)
	if err != nil || report.BadChunks != 3 || report.GoodChunks != 4 {
		t.Fatalf("report = %+v err = %v", report, err)
	}
	path := writeTemp(t, data)
	if err := Repack(path, report); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(path)
	if len(out) != headerSize+4*chunkSize {
		t.Fatalf("size = %d, want %d", len(out), headerSize+4*chunkSize)
	}
	again, err := check(t, out)
	if err != nil || again.BadChunks != 0 || again.GoodChunks != 4 || again.DeclaredChunks != 4 || again.RecordsSeen != 16 {
		t.Errorf("the repacked log gave %+v, %v", again, err)
	}
	for j, i := range []int{0, 2, 3, 5} {
		if !bytes.Equal(out[headerSize+j*chunkSize:headerSize+(j+1)*chunkSize], data[headerSize+i*chunkSize:headerSize+(i+1)*chunkSize]) {
			t.Errorf("chunk %d of the output is not chunk %d of the input", j, i)
		}
	}
}

func TestRepackRefusesAReportThatDoesNotMatchTheFile(t *testing.T) {
	data := synthLog(4, 4, 0)
	data[headerSize+chunkSize+chunkHeaderSize+8] ^= 1
	report, _ := check(t, data)
	other := synthLog(6, 4, 0)
	other[headerSize+chunkSize+chunkHeaderSize+8] ^= 1
	path := writeTemp(t, other)
	if err := Repack(path, report); err == nil {
		t.Error("a report of another file was accepted")
	}
	// A file with nothing to remove is left alone.
	clean := synthLog(3, 2, 1)
	rep, _ := check(t, clean)
	path = writeTemp(t, clean)
	if err := Repack(path, rep); err != nil {
		t.Errorf("repack of a clean log: %v", err)
	}
	if out, _ := os.ReadFile(path); !bytes.Equal(out, clean) {
		t.Error("repack changed a clean log")
	}
	// Nothing readable: refused.
	if err := Repack(path, Report{DeclaredChunks: 3, BadChunks: 3}); err == nil {
		t.Error("repack with no good chunk was accepted")
	}
}

// sparse is a log of n chunks that is made on the fly from one valid chunk, so a
// test can check a very large input without holding it.
type sparse struct {
	header, chunk []byte
	n             int
}

func newSparse(n int) *sparse {
	log := synthLog(1, 3, 0)
	s := &sparse{header: log[:headerSize], chunk: log[headerSize:], n: n}
	s.header = bytes.Clone(s.header)
	binary.LittleEndian.PutUint16(s.header[42:], uint16(n))
	sealFileHeader(s.header)
	return s
}

func (s *sparse) size() int64 { return int64(headerSize + s.n*chunkSize) }

func (s *sparse) ReadAt(p []byte, off int64) (int, error) {
	if off >= s.size() {
		return 0, io.EOF
	}
	n := 0
	for n < len(p) && off+int64(n) < s.size() {
		pos := off + int64(n)
		if pos < headerSize {
			n += copy(p[n:], s.header[pos:])
		} else {
			n += copy(p[n:], s.chunk[(pos-headerSize)%chunkSize:])
		}
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func TestCheckAllocatesLittleOnALargeInput(t *testing.T) {
	s := newSparse(1600) // 100 MiB
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	report, err := Check(s, s.size())
	runtime.ReadMemStats(&after)
	if err != nil || report.GoodChunks != 1600 || report.RecordsSeen != 4800 {
		t.Fatalf("report = %+v err = %v", report, err)
	}
	if delta := after.TotalAlloc - before.TotalAlloc; delta > 1<<20 {
		t.Errorf("Check of 100 MiB allocated %d bytes, want at most 1 MiB", delta)
	}
	// Many bad chunks: the list of indexes stays bounded.
	bad := newSparse(1600)
	bad.chunk = bytes.Clone(bad.chunk)
	bad.chunk[chunkHeaderSize+8] ^= 1
	report, err = Check(bad, bad.size())
	if !errors.Is(err, ErrDamaged) || report.BadChunks != 1600 || len(report.BadChunkIndexes) > maxBadIndexes {
		t.Errorf("all chunks bad gave %+v, %v", report, err)
	}
}

// corrupt makes a random damage to a copy of data. It never grows the data
// beyond the original size.
func corrupt(rng *rand.Rand, data []byte) []byte {
	out := bytes.Clone(data)
	switch rng.Intn(6) {
	case 0: // cut
		out = out[:rng.Intn(len(out)+1)]
	case 1, 2: // flips
		for i := rng.Intn(20) + 1; i > 0 && len(out) > 0; i-- {
			out[rng.Intn(len(out))] ^= byte(1 << rng.Intn(8))
		}
	case 3: // header fields
		if len(out) >= 128 {
			binary.LittleEndian.PutUint16(out[42:], uint16(rng.Intn(70000)))
			if rng.Intn(2) == 0 {
				binary.LittleEndian.PutUint32(out[120:], uint32(rng.Intn(4)))
			}
			if rng.Intn(2) == 0 {
				sealFileHeader(out)
			}
		}
	case 4: // zero a chunk and reseal the file header sometimes
		if len(out) > headerSize+chunkSize {
			slot := rng.Intn((len(out) - headerSize) / chunkSize)
			clear(out[headerSize+slot*chunkSize : headerSize+(slot+1)*chunkSize])
		}
	case 5: // chunk header fields, resealed so only the structure is wrong
		if len(out) > headerSize+chunkSize {
			slot := rng.Intn((len(out) - headerSize) / chunkSize)
			c := out[headerSize+slot*chunkSize : headerSize+(slot+1)*chunkSize]
			binary.LittleEndian.PutUint32(c[48:], rng.Uint32())
			binary.LittleEndian.PutUint32(c[44:], rng.Uint32())
			if rng.Intn(2) == 0 {
				binary.LittleEndian.PutUint32(c[chunkHeaderSize+4:], rng.Uint32())
			}
			if f := binary.LittleEndian.Uint32(c[48:]); f >= chunkHeaderSize && f <= chunkSize {
				sealChunk(c)
			}
		}
	}
	return out
}

func fuzzOnce(t testing.TB, data []byte) {
	t.Helper()
	report, err := Check(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return
	}
	if report.GoodChunks+report.BadChunks > report.Slots && !report.Dirty {
		t.Fatalf("more chunks counted than slots: %+v", report)
	}
	if len(report.BadChunkIndexes) > maxBadIndexes {
		t.Fatalf("unbounded index list: %d", len(report.BadChunkIndexes))
	}
	if report.BadChunks == 0 {
		return
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "x.evtx")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Repack(path, report); err != nil {
		return
	}
	out, _ := os.ReadFile(path)
	again, err := Check(bytes.NewReader(out), int64(len(out)))
	if err != nil || again.BadChunks != 0 {
		t.Fatalf("the output of Repack is not clean: %+v %v (input report %+v)", again, err, report)
	}
}

// A deterministic loop of random damage to real and synthetic logs: no panic, it
// ends, and what Repack makes is clean. The allocation bound holds for each file.
func TestRandomDamageNeverBreaksTheCheck(t *testing.T) {
	var bases [][]byte
	bases = append(bases, synthLog(6, 5, 1), synthLog(1, 1, 0), synthLog(0, 0, 0), synthLog(3, 0, 0))
	for _, f := range samplesOrNone(t) {
		if info, err := os.Stat(f); err == nil && info.Size() < 3<<20 {
			data, _ := os.ReadFile(f)
			bases = append(bases, data)
		}
	}
	rng := rand.New(rand.NewSource(20261213))
	done := make(chan struct{})
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	var inputBytes uint64
	go func() {
		defer close(done)
		for i := 0; i < 3000; i++ {
			base := bases[rng.Intn(len(bases))]
			data := corrupt(rng, base)
			inputBytes += uint64(len(data))
			fuzzOnce(t, data)
		}
	}()
	select {
	case <-done:
	case <-time.After(120 * time.Second):
		t.Fatal("the loop did not end in time")
	}
	runtime.ReadMemStats(&after)
	// The checks read each input through a fixed buffer. The allocation of the whole
	// loop (which also clones and writes files) stays a small multiple of the input.
	if delta := after.TotalAlloc - before.TotalAlloc; delta > inputBytes*8+64<<20 {
		t.Errorf("the loop allocated %d bytes for %d bytes of input", delta, inputBytes)
	}
}

func FuzzCheck(f *testing.F) {
	f.Add(synthLog(2, 3, 0))
	f.Add(synthLog(0, 0, 0))
	f.Add([]byte("ElfFile\x00"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			t.Skip()
		}
		fuzzOnce(t, data)
	})
}

// The record count is at least the number of documents that the engine reports.
func TestRecordsSeenCoversWhatTheEngineReports(t *testing.T) {
	bin := os.Getenv("FARTEX_CHAINSAW_BIN")
	if bin == "" {
		t.Skip("FARTEX_CHAINSAW_BIN is not set")
	}
	pattern := regexp.MustCompile(`(\d+) Detections found on (\d+) documents`)
	for _, file := range samples(t) {
		data, _ := os.ReadFile(file)
		report, err := check(t, data)
		if err != nil {
			t.Fatal(err)
		}
		out, err := runEngine(t, bin, file)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		m := pattern.FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("%s: no summary line in %q", file, out)
		}
		docs, _ := strconv.Atoi(m[2])
		if uint64(docs) > report.RecordsSeen {
			t.Errorf("%s: the engine reports %d documents, only %d records were counted", filepath.Base(file), docs, report.RecordsSeen)
		}
	}
}
