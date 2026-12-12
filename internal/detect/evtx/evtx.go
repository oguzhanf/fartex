// Package evtx recognises a Windows event log file and checks its structure.
//
// Chainsaw v2.18.1 gives no error for a log that was cut off: it reads the
// chunks that are there and exits with 0 (see docs/decisions/M1c-chainsaw-contract.md).
// An analysis that looks complete but is not would be a false statement, so
// fartex checks the file itself before it hands the file to the engine.
//
// Layout (Windows XML Event Log, EVTX): a 4096 byte file header, then chunks of
// 65536 bytes. The header holds the magic "ElfFile\0" at 0, the header size
// (128) at 32, the size of the header block (4096) at 40 and the number of
// chunks that are in use at 42. Each chunk starts with "ElfChnk\0". A file has
// at least as many chunk slots as the header counts; a live log can have more
// slots than chunks in use.
package evtx

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"

	"github.com/oguzhanf/fartex/internal/evidence"
)

const (
	// Magic is the first eight bytes of an event log.
	Magic = "ElfFile\x00"

	headerSize = 4096
	chunkSize  = 65536
	chunkMagic = "ElfChnk\x00"
)

var (
	// ErrNotEventLog means the file does not begin with the event log magic.
	ErrNotEventLog = errors.New("the file is not a Windows event log")
	// ErrTruncated means the file is shorter than its header says.
	ErrTruncated = errors.New("the event log is shorter than its header says")
	// ErrDamaged means the header or a chunk is not valid.
	ErrDamaged = errors.New("the event log is damaged")
)

// HasMagic reports whether head (the first bytes of a file) is the event log magic.
func HasMagic(head []byte) bool {
	return len(head) >= len(Magic) && string(head[:len(Magic)]) == Magic
}

// Report says what Check saw.
type Report struct {
	// DeclaredChunks is the number of chunks in use, from the header.
	DeclaredChunks int
	// Slots is the number of whole chunk slots that the file holds.
	Slots int
	// BadChunks is the number of chunks that failed a check: the chunk magic, the
	// sizes, the header checksum, the event records checksum, or the walk over
	// the records. GoodChunks passed all of them.
	BadChunks  int
	GoodChunks int
	// BadChunkIndexes are the indexes of the first bad chunks (at most 100).
	BadChunkIndexes []int
	// RecordsSeen is the number of event records in the good chunks, counted by
	// walking the record headers.
	RecordsSeen uint64
	// Dirty is the dirty flag of the file header: Windows has the log open (or did
	// not close it). In such a log the chunk count and the checksum of the header
	// can be behind, and the records of the last chunk can be newer than its
	// checksums. That is reported and is not damage by itself.
	Dirty bool
	// LiveLikely is true when the log looks like one that was copied while Windows
	// wrote to it: the dirty flag is set, or the only bad chunk is the last one.
	// The message for the analyst says so and does not call it tampering.
	LiveLikely bool
}

// Format, from the public libyal description (Windows XML Event Log (EVTX).asciidoc):
//
//	"File header": 4096 bytes. 0: "ElfFile\0"; 24: next record identifier;
//	32: header size 128; 40: header block size 4096; 42: number of chunks (2
//	bytes are used; the table gives 4); 120: file flags (0x1 dirty, 0x2 full); 124:
//	CRC-32 of the first 120 bytes of the file header.
//	"Chunk header": 512 bytes. 0: "ElfChnk\0"; 40: header size 128; 44: offset of
//	the last event record; 48: free space offset; 52: CRC-32 of the event records
//	data (bytes from 512 to the free space offset); 124: CRC-32 of the first 120
//	bytes and the bytes 128 to 512 of the chunk.
//	"Event record": 0: 0x2a2a0000; 4: size (the whole record); 8: record
//	identifier; 16: FILETIME; the last 4 bytes repeat the size.
//
// The CRC-32 is the one of RFC 1952 (the IEEE polynomial; Go's crc32.ChecksumIEEE).
// Every real sample log of the tests passes all of these checks.
const (
	chunkHeaderSize = 512
	recordMagic     = 0x00002a2a // the bytes 2a 2a 00 00, read as a little-endian number
	minRecordSize   = 28         // signature, size, identifier, time, and the size copy
	maxBadIndexes   = 100
	flagDirty       = 0x1
	// maxChunks is the largest count the header can hold (2 bytes).
	maxChunks = 65535
)

// Check reads the header and each chunk of the log and checks them. It returns
// ErrNotEventLog, ErrTruncated or ErrDamaged (possibly wrapped, with a detail for
// the log) when the file cannot be analysed at all: not an event log, shorter
// than its header says, a file header that is not valid (also when its checksum is
// wrong and the log is not dirty), or no readable chunk. A log with some bad chunks
// returns a nil error and Report.BadChunks > 0: the caller ends the run as partial
// and gives the engine a copy without those chunks (Repack).
//
// Every read is of at most 64 KiB, into one buffer that is made once, and every
// loop is bounded by the 65,535 chunks that the header can count.
func Check(r io.ReaderAt, size int64) (Report, error) {
	return scan(r, size, nil)
}

// visitFunc sees each chunk that was examined, with its bytes (valid only during
// the call).
type visitFunc func(index int, chunk []byte, good bool) error

func scan(r io.ReaderAt, size int64, visit visitFunc) (Report, error) {
	var report Report
	head := make([]byte, 128)
	n, err := r.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return report, err
	}
	head = head[:n]
	if n == 0 || (n < len(Magic) && string(head) != Magic[:n]) || (n >= len(Magic) && !HasMagic(head)) {
		return report, ErrNotEventLog
	}
	if size < headerSize || n < 128 {
		return report, fmt.Errorf("%w: the file header is cut off", ErrTruncated)
	}
	if binary.LittleEndian.Uint32(head[32:]) != 128 || binary.LittleEndian.Uint16(head[40:]) != headerSize {
		return report, fmt.Errorf("%w: the file header has unexpected sizes", ErrDamaged)
	}
	report.Dirty = binary.LittleEndian.Uint32(head[120:])&flagDirty != 0
	if crc32.ChecksumIEEE(head[:120]) != binary.LittleEndian.Uint32(head[124:]) && !report.Dirty {
		return report, fmt.Errorf("%w: the checksum of the file header is wrong", ErrDamaged)
	}
	report.DeclaredChunks = int(binary.LittleEndian.Uint16(head[42:]))
	report.Slots = int((size - headerSize) / chunkSize)
	if report.DeclaredChunks > report.Slots {
		return report, fmt.Errorf("%w: the header counts %d parts, the file holds %d", ErrTruncated, report.DeclaredChunks, report.Slots)
	}
	examine := report.DeclaredChunks
	if report.Dirty {
		// The count of a dirty log can be behind: look at every slot that starts
		// like a chunk.
		examine = min(report.Slots, maxChunks)
	}
	buf := make([]byte, chunkSize)
	for i := 0; i < examine; i++ {
		if _, err := r.ReadAt(buf, int64(headerSize)+int64(i)*chunkSize); err != nil {
			return report, fmt.Errorf("%w: part %d could not be read", ErrTruncated, i)
		}
		if i >= report.DeclaredChunks && string(buf[:len(chunkMagic)]) != chunkMagic {
			continue // an unused slot of a dirty log
		}
		records, good := checkChunk(buf)
		if good {
			report.GoodChunks++
			report.RecordsSeen += records
		} else {
			report.BadChunks++
			if len(report.BadChunkIndexes) < maxBadIndexes {
				report.BadChunkIndexes = append(report.BadChunkIndexes, i)
			}
		}
		if visit != nil {
			if err := visit(i, buf, good); err != nil {
				return report, err
			}
		}
	}
	if report.BadChunks == 1 && report.BadChunkIndexes[0] == examine-1 {
		report.LiveLikely = true
	}
	if report.Dirty {
		report.LiveLikely = true
	}
	if report.GoodChunks == 0 && report.BadChunks > 0 {
		return report, fmt.Errorf("%w: none of the %d parts can be read", ErrDamaged, report.BadChunks)
	}
	return report, nil
}

// checkChunk says whether one chunk (65536 bytes) is sound, and how many event
// records it holds. It does not allocate.
func checkChunk(c []byte) (records uint64, good bool) {
	if string(c[:len(chunkMagic)]) != chunkMagic || binary.LittleEndian.Uint32(c[40:]) != 128 {
		return 0, false
	}
	free := int(binary.LittleEndian.Uint32(c[48:]))
	if free < chunkHeaderSize || free > chunkSize {
		return 0, false
	}
	h := crc32.Update(crc32.Update(0, crc32.IEEETable, c[:120]), crc32.IEEETable, c[128:chunkHeaderSize])
	if h != binary.LittleEndian.Uint32(c[124:]) {
		return 0, false
	}
	if crc32.ChecksumIEEE(c[chunkHeaderSize:free]) != binary.LittleEndian.Uint32(c[52:]) {
		return 0, false
	}
	// Walk the records. Each step moves forward by at least minRecordSize.
	off := chunkHeaderSize
	for off+8 <= free {
		if binary.LittleEndian.Uint32(c[off:]) != recordMagic {
			break // the zero fill behind the last record, which is checked below
		}
		size := int(binary.LittleEndian.Uint32(c[off+4:]))
		if size < minRecordSize || size > free-off || binary.LittleEndian.Uint32(c[off+size-4:]) != uint32(size) {
			return 0, false
		}
		records++
		off += size
	}
	for _, b := range c[off:free] {
		if b != 0 {
			return 0, false
		}
	}
	return records, true
}

// Repack rewrites the file at path in place so that it holds only the chunks
// that passed the checks, in order, with a corrected header (chunk count, last
// chunk number, the dirty flag cleared and the header checksum). It is for a
// private scratch copy, never for the stored evidence. report is the result of
// Check on the same bytes; Repack checks again and refuses a file that no longer
// matches it. A log with no bad chunk is left as it is; a log with no good chunk
// is refused. The write position never passes the read position, so the file is
// never longer than it was and no second copy is made.
func Repack(path string, report Report) error {
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	now, err := Check(file, info.Size())
	if err != nil {
		return fmt.Errorf("the file cannot be repacked: %w", err)
	}
	if now.DeclaredChunks != report.DeclaredChunks || now.Slots != report.Slots || now.GoodChunks != report.GoodChunks ||
		now.BadChunks != report.BadChunks || now.RecordsSeen != report.RecordsSeen {
		return errors.New("the file is not the one that was checked")
	}
	if report.BadChunks == 0 {
		return nil
	}
	if report.GoodChunks == 0 {
		return errors.New("there is no readable chunk to keep")
	}
	kept := 0
	_, err = scan(file, info.Size(), func(index int, chunk []byte, good bool) error {
		if !good {
			return nil
		}
		if kept != index {
			if _, err := file.WriteAt(chunk, int64(headerSize)+int64(kept)*chunkSize); err != nil {
				return err
			}
		}
		kept++
		return nil
	})
	if err != nil {
		return err
	}
	if kept != report.GoodChunks {
		return errors.New("the file changed while it was repacked")
	}
	head := make([]byte, 128)
	if _, err := file.ReadAt(head, 0); err != nil {
		return err
	}
	binary.LittleEndian.PutUint16(head[42:], uint16(kept))
	binary.LittleEndian.PutUint64(head[16:], uint64(kept-1))
	binary.LittleEndian.PutUint32(head[120:], binary.LittleEndian.Uint32(head[120:])&^flagDirty)
	binary.LittleEndian.PutUint32(head[124:], crc32.ChecksumIEEE(head[:120]))
	if _, err := file.WriteAt(head, 0); err != nil {
		return err
	}
	return file.Truncate(int64(headerSize) + int64(kept)*chunkSize)
}

// StoreCheck returns the check that the ledger runs when evidence is added: it
// reads the first bytes of the stored file and says whether they are the event
// log magic. An error means the file could not be read; it is not an answer.
func StoreCheck(store *evidence.Store) func(ctx context.Context, hash string) (bool, error) {
	return func(_ context.Context, hash string) (bool, error) {
		head, err := store.Head(hash, len(Magic))
		if err != nil {
			return false, err
		}
		return HasMagic(head), nil
	}
}
