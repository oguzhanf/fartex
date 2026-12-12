// Package evtxtest builds large, valid Windows event logs for tests and
// experiments. It does not import package evtx, so the tests of that package may
// use it.
//
// A log is made from real chunks of sample logs, cycled in a fixed order, behind
// one correct file header (chunk count, last chunk number, next record
// identifier, checksum). The chunks are copied byte for byte, so their own
// checksums stay valid.
//
// Record identifiers repeat. A chunk that is used twice holds the same records
// twice, with the same identifiers (the identifier is also written inside the
// record's XML, so it cannot be changed without rebuilding the record). So the
// engine finds the same events again and again. Fartex counts a matched event
// by channel and record id, so the number of distinct matched events of a large
// built log is that of its distinct source chunks, not that of its size. What
// the built log tests is size: time, memory, copy and the structure check.
package evtxtest

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
)

const (
	headerSize = 4096
	chunkSize  = 65536
	// MaxChunks is the most chunks of a log that the service accepts: with the
	// 4096 byte header it is just under the limit of 1 GiB. 16384 chunks would be
	// 1 GiB and 4096 bytes, and be refused as too large.
	MaxChunks = 16383
)

// Build writes a log of exactly `chunks` chunks to outPath, using the chunks of
// the sample logs in turn. The output is the same for the same input.
func Build(samples []string, chunks int, outPath string) error {
	if chunks < 1 || chunks > MaxChunks {
		return fmt.Errorf("the number of chunks must be from 1 to %d", MaxChunks)
	}
	if len(samples) == 0 {
		return errors.New("no sample log was given")
	}
	var pool [][]byte
	var header []byte
	for _, path := range samples {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if len(data) < headerSize || string(data[:8]) != "ElfFile\x00" {
			return fmt.Errorf("%s is not an event log", path)
		}
		n := int(binary.LittleEndian.Uint16(data[42:]))
		if len(data) < headerSize+n*chunkSize {
			return fmt.Errorf("%s is cut off", path)
		}
		if header == nil {
			header = append([]byte(nil), data[:headerSize]...)
		}
		for i := 0; i < n; i++ {
			c := data[headerSize+i*chunkSize : headerSize+(i+1)*chunkSize]
			if string(c[:8]) != "ElfChnk\x00" {
				return fmt.Errorf("%s: chunk %d is not valid", path, i)
			}
			pool = append(pool, c)
		}
	}
	if len(pool) == 0 {
		return errors.New("the samples hold no chunk")
	}
	var last uint64
	for k := 0; k < chunks; k++ {
		last = max(last, binary.LittleEndian.Uint64(pool[k%len(pool)][32:]))
	}
	binary.LittleEndian.PutUint16(header[42:], uint16(chunks))
	binary.LittleEndian.PutUint64(header[8:], 0)
	binary.LittleEndian.PutUint64(header[16:], uint64(chunks-1))
	binary.LittleEndian.PutUint64(header[24:], last+1)
	binary.LittleEndian.PutUint32(header[120:], 0) // not dirty
	binary.LittleEndian.PutUint32(header[124:], crc32.ChecksumIEEE(header[:120]))

	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(out, 1<<20)
	if _, err := w.Write(header); err != nil {
		out.Close()
		return err
	}
	for k := 0; k < chunks; k++ {
		if _, err := w.Write(pool[k%len(pool)]); err != nil {
			out.Close()
			return err
		}
	}
	if err := w.Flush(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
