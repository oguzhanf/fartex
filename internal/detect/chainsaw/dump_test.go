package chainsaw

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestM3EVTXDumpCoverage(t *testing.T) {
	t.Run("generated native log", func(t *testing.T) {
		binaryPath := os.Getenv("FARTEX_M3_CHAINSAW_BIN")
		if binaryPath == "" {
			t.Skip("set FARTEX_M3_CHAINSAW_BIN to run the pinned native decoder")
		}
		dumper := &Dumper{Binary: binaryPath}
		input, offsets := syntheticDumpEVTX([][]uint16{{4624, 4625}, {1100}, {7036, 4624}})
		path := filepath.Join(t.TempDir(), "synthetic.data")
		if err := os.WriteFile(path, input, 0o600); err != nil {
			t.Fatal(err)
		}
		var gotOffsets []int64
		positive, nonmatching := 0, 0
		coverage, err := dumper.DumpWithOffsets(t.Context(), path, func(offset int64, row json.RawMessage) error {
			gotOffsets = append(gotOffsets, offset)
			var document struct {
				Event struct {
					System struct{ EventID uint16 }
				}
			}
			if err := json.Unmarshal(row, &document); err != nil {
				return err
			}
			if document.Event.System.EventID == 4624 {
				positive++
			} else {
				nonmatching++
			}
			return nil
		})
		if err != nil || coverage.Expected != 5 || coverage.Emitted != 5 || coverage.Skipped != 0 || len(coverage.Gaps) != 0 {
			t.Fatalf("native dump coverage = %+v, err = %v", coverage, err)
		}
		if positive != 2 || nonmatching != 3 || !slices.Equal(gotOffsets, offsets) {
			t.Fatalf("positive=%d nonmatching=%d offsets=%v, want 2/3 and %v", positive, nonmatching, gotOffsets, offsets)
		}
		coverage, err = dumper.Dump(t.Context(), path, func(_ json.RawMessage) error {
			return context.DeadlineExceeded
		})
		if !errors.Is(err, context.DeadlineExceeded) || coverage.Expected != 5 || coverage.Emitted != 0 || coverage.Skipped != 5 {
			t.Fatalf("emitter deadline coverage = %+v, err = %v", coverage, err)
		}

		// Two independent structurally damaged chunks. The middle chunk remains
		// readable and its absolute position in the original still resolves.
		input[4096+512] ^= 0xff
		input[4096+2*65536+512] ^= 0xff
		if err := os.WriteFile(path, input, 0o600); err != nil {
			t.Fatal(err)
		}
		gotOffsets = nil
		coverage, err = dumper.DumpWithOffsets(t.Context(), path, func(offset int64, _ json.RawMessage) error {
			gotOffsets = append(gotOffsets, offset)
			return nil
		})
		if err != nil || coverage.Expected != 1 || coverage.Emitted != 1 || !slices.Equal(gotOffsets, offsets[2:3]) ||
			!slices.Equal(coverage.Gaps, []DumpGap{{Chunk: 0, Reason: "unreadable_chunk"}, {Chunk: 2, Reason: "unreadable_chunk"}}) {
			t.Fatalf("damaged dump coverage = %+v, offsets = %v, err = %v", coverage, gotOffsets, err)
		}
		unchanged, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(unchanged, input) {
			t.Fatalf("dump modified the staged original, err = %v", err)
		}

		// The two retained chunks are framed independently of the missing slot.
		input, _ = syntheticDumpEVTX([][]uint16{{4624, 4625}, {1100}, {7036, 4624}})
		if err := os.WriteFile(path, input[:len(input)-65536], 0o600); err != nil {
			t.Fatal(err)
		}
		count := 0
		coverage, err = dumper.Dump(t.Context(), path, func(_ json.RawMessage) error {
			count++
			return nil
		})
		if err != nil || count != 3 || coverage.Expected != 3 || coverage.Emitted != 3 ||
			!slices.Equal(coverage.Gaps, []DumpGap{{Chunk: 2, Reason: "unreadable_chunk"}}) {
			t.Fatalf("truncated dump coverage = %+v, count = %d, err = %v", coverage, count, err)
		}

		input, _ = syntheticDumpEVTX([][]uint16{{4624}, {1100}})
		first := bytes.Clone(input[4096 : 4096+65536])
		copy(input[4096:], input[4096+65536:])
		copy(input[4096+65536:], first)
		if err := os.WriteFile(path, input, 0o600); err != nil {
			t.Fatal(err)
		}
		gotOffsets = nil
		coverage, err = dumper.DumpWithOffsets(t.Context(), path, func(offset int64, _ json.RawMessage) error {
			gotOffsets = append(gotOffsets, offset)
			return nil
		})
		if err != nil || coverage.Expected != 2 || coverage.Emitted != 2 || len(coverage.Gaps) != 0 ||
			!slices.Equal(gotOffsets, []int64{4096 + 65536 + 512, 4096 + 512}) {
			t.Fatalf("wrapped dump coverage = %+v, offsets = %v, err = %v", coverage, gotOffsets, err)
		}
	})

	t.Run("output reconciliation", func(t *testing.T) {
		const largeID = ^uint64(0)
		records := []dumpRecord{{ID: 8, Offset: 4608, Chunk: 0}, {ID: largeID, Offset: 70144, Chunk: 1}}
		first, second := dumpJSONRow(8), dumpJSONRow(largeID)
		tests := []struct {
			name, output string
			want         uint64
			gaps         []DumpGap
		}{
			{name: "all", output: first + "\n" + second + "\n", want: 2},
			{name: "missing ordinal", output: first + "\n", want: 1, gaps: []DumpGap{{Chunk: 1, Reason: "missing_record"}}},
			{name: "repeated ordinal", output: first + "\n" + first + "\n" + second + "\n", want: 1, gaps: []DumpGap{{Chunk: -1, Reason: "unreconciled_record"}, {Chunk: 1, Reason: "missing_record"}}},
			{name: "wrong ordinal", output: dumpJSONRow(9) + "\n" + second + "\n", gaps: []DumpGap{{Chunk: -1, Reason: "unreconciled_record"}, {Chunk: 0, Reason: "missing_record"}, {Chunk: 1, Reason: "missing_record"}}},
			{name: "malformed JSONL", output: first + "\n{\"Event\":\n" + second + "\n", want: 1, gaps: []DumpGap{{Chunk: -1, Reason: "malformed"}, {Chunk: 1, Reason: "missing_record"}}},
			{name: "ambiguous JSON", output: `{"Event":{"System":{"EventRecordID":9,"EventRecordID":8}}}` + "\n", gaps: []DumpGap{{Chunk: -1, Reason: "malformed"}, {Chunk: 0, Reason: "missing_record"}, {Chunk: 1, Reason: "missing_record"}}},
			{name: "line size", output: strings.Repeat("x", (256<<10)+1) + "\n", gaps: []DumpGap{{Chunk: -1, Reason: "limit"}, {Chunk: 0, Reason: "missing_record"}, {Chunk: 1, Reason: "missing_record"}}},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				var got uint64
				coverage, err := readDumpJSONL(t.Context(), strings.NewReader(tc.output), records, func(_ int64, _ json.RawMessage) error {
					got++
					return nil
				})
				if err != nil || got != tc.want || coverage.Expected != 2 || coverage.Emitted != tc.want ||
					coverage.Skipped != 2-tc.want || !slices.Equal(coverage.Gaps, tc.gaps) {
					t.Fatalf("dump coverage = %+v, emitted = %d, err = %v, want %d and %v", coverage, got, err, tc.want, tc.gaps)
				}
			})
		}
	})

	t.Run("hostile output bounds", func(t *testing.T) {
		prefix := `{"Event":{"System":{"EventRecordID":8}},"hostile":`
		for _, tc := range []struct{ name, input string }{
			{"depth", prefix + strings.Repeat("[", 25) + "0" + strings.Repeat("]", 25) + "}"},
			{"field count", prefix + "[" + strings.Repeat("0,", 256) + "0]}"},
			{"string length", prefix + `"` + strings.Repeat("x", (16<<10)+1) + `"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := dumpRowRecordID([]byte(tc.input))
				if !errors.Is(err, errDumpLimit) {
					t.Fatalf("dump row error = %v, want limit", err)
				}
			})
		}
	})

	t.Run("cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := readDumpJSONL(ctx, noDumpRead{t}, nil, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("dump error = %v, want cancellation", err)
		}
	})
}

type noDumpRead struct{ t *testing.T }

func (r noDumpRead) Read([]byte) (int, error) {
	r.t.Fatal("read canceled dump")
	return 0, io.EOF
}

func dumpJSONRow(id uint64) string {
	return fmt.Sprintf(`{"Event":{"System":{"EventRecordID":%d}}}`, id)
}

func FuzzM3EVTXDumpJSONL(f *testing.F) {
	f.Add([]byte(dumpJSONRow(8) + "\n"))
	f.Add([]byte(`{"Event":{"System":{"EventRecordID":8,"EventRecordID":9}}}`))
	f.Add([]byte{0xff, '\n', '{'})
	f.Fuzz(func(t *testing.T, data []byte) {
		var got uint64
		coverage, err := readDumpJSONL(t.Context(), bytes.NewReader(data), []dumpRecord{{ID: 8, Offset: 4608}}, func(offset int64, row json.RawMessage) error {
			id, err := dumpRowRecordID(row)
			if offset != 4608 || id != 8 || err != nil {
				t.Fatalf("unreconciled row emitted at offset %d, ID %d, err = %v", offset, id, err)
			}
			got++
			return nil
		})
		if err != nil || got > 1 || coverage.Emitted != got || coverage.Emitted+coverage.Skipped != 1 {
			t.Fatalf("dump coverage = %+v, emitted = %d, err = %v", coverage, got, err)
		}
	})
}

func FuzzM3EVTXPhysicalRecords(f *testing.F) {
	fixture, _ := syntheticDumpEVTX([][]uint16{{4624, 4625}})
	f.Add(fixture[4096:])
	f.Add([]byte("ElfChnk\x00"))
	f.Fuzz(func(t *testing.T, chunk []byte) {
		records, _ := appendDumpRecords(nil, make(map[uint64]struct{}), chunk, 0, 4096)
		last := int64(4096 + 512 - 1)
		for _, record := range records {
			if record.Chunk != 0 || record.Offset <= last || record.Offset > int64(4096+len(chunk)-28) {
				t.Fatalf("invalid framed record %+v after offset %d in %d bytes", record, last, len(chunk))
			}
			raw := chunk[record.Offset-4096:]
			if binary.LittleEndian.Uint32(raw) != 0x2a2a || record.ID != binary.LittleEndian.Uint64(raw[8:]) {
				t.Fatalf("framed record does not resolve to its source: %+v", record)
			}
			last = record.Offset
		}
	})
}

// syntheticDumpEVTX writes native EVTX framing and inline BinXML with no
// captured sample bytes. See libyal's EVTX format notes for the token layout.
func syntheticDumpEVTX(codes [][]uint16) ([]byte, []int64) {
	const headerSize, chunkSize, chunkHeaderSize = 4096, 65536, 512
	data := make([]byte, headerSize+len(codes)*chunkSize)
	put := binary.LittleEndian
	copy(data, "ElfFile\x00")
	put.PutUint64(data[16:], uint64(len(codes)-1))
	put.PutUint32(data[32:], 128)
	put.PutUint16(data[36:], 1)
	put.PutUint16(data[38:], 3)
	put.PutUint16(data[40:], headerSize)
	put.PutUint16(data[42:], uint16(len(codes)))
	var fileOffsets []int64
	recordID := uint64(1)
	for index, chunkCodes := range codes {
		base := headerSize + index*chunkSize
		chunk := data[base : base+chunkSize]
		copy(chunk, "ElfChnk\x00")
		put.PutUint64(chunk[8:], recordID)
		put.PutUint64(chunk[16:], recordID+uint64(len(chunkCodes))-1)
		put.PutUint64(chunk[24:], recordID)
		put.PutUint64(chunk[32:], recordID+uint64(len(chunkCodes))-1)
		put.PutUint32(chunk[40:], 128)
		offset := chunkHeaderSize
		for _, code := range chunkCodes {
			fileOffsets = append(fileOffsets, int64(base+offset))
			put.PutUint32(chunk[44:], uint32(offset))
			put.PutUint32(chunk[offset:], 0x2a2a)
			put.PutUint64(chunk[offset+8:], recordID)
			put.PutUint64(chunk[offset+16:], 134117424000000000)
			xml := []byte{0x0f, 1, 1, 0}
			xmlBase := offset + 24
			xml = syntheticDumpElement(xml, xmlBase, "Event", func(xml []byte) []byte {
				return syntheticDumpElement(xml, xmlBase, "System", func(xml []byte) []byte {
					xml = syntheticDumpElement(xml, xmlBase, "EventRecordID", func(xml []byte) []byte {
						return put.AppendUint64(append(xml, 0x05, 0x0a), recordID)
					})
					xml = syntheticDumpElement(xml, xmlBase, "EventID", func(xml []byte) []byte {
						return put.AppendUint16(append(xml, 0x05, 0x06), code)
					})
					return syntheticDumpElement(xml, xmlBase, "Channel", func(xml []byte) []byte {
						return syntheticDumpUTF16(append(xml, 0x05, 0x01), "Security")
					})
				})
			})
			xml = append(xml, 0)
			size := (24 + len(xml) + 4 + 7) &^ 7
			copy(chunk[xmlBase:], xml)
			put.PutUint32(chunk[offset+4:], uint32(size))
			put.PutUint32(chunk[offset+size-4:], uint32(size))
			offset += size
			recordID++
		}
		put.PutUint32(chunk[48:], uint32(offset))
		put.PutUint32(chunk[52:], crc32.ChecksumIEEE(chunk[512:offset]))
		put.PutUint32(chunk[124:], crc32.Update(crc32.ChecksumIEEE(chunk[:120]), crc32.IEEETable, chunk[128:512]))
	}
	put.PutUint64(data[24:], recordID)
	put.PutUint32(data[124:], crc32.ChecksumIEEE(data[:120]))
	return data, fileOffsets
}

func syntheticDumpElement(xml []byte, base int, name string, content func([]byte) []byte) []byte {
	put := binary.LittleEndian
	start := len(xml)
	xml = append(xml, 0x01)
	xml = put.AppendUint32(xml, 0)
	xml = put.AppendUint32(xml, uint32(base+len(xml)+4))
	xml = append(xml, 0, 0, 0, 0, 0, 0)
	xml = syntheticDumpUTF16(xml, name)
	xml = append(xml, 0, 0, 0x02)
	xml = append(content(xml), 0x04)
	put.PutUint32(xml[start+1:], uint32(len(xml)-start-5))
	return xml
}

func syntheticDumpUTF16(data []byte, value string) []byte {
	utf := utf16.Encode([]rune(value))
	data = binary.LittleEndian.AppendUint16(data, uint16(len(utf)))
	for _, unit := range utf {
		data = binary.LittleEndian.AppendUint16(data, unit)
	}
	return data
}
