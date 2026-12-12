package evtx

import (
	"encoding/binary"
	"hash/crc32"
)

// synthChunk makes one valid chunk of 65536 bytes with n small records. The
// record ids start at firstID. Everything the checks look at is correct:
// the header, the sizes, the size copy of each record, both checksums.
func synthChunk(firstID uint64, n int) []byte {
	c := make([]byte, chunkSize)
	copy(c, chunkMagic)
	off := chunkHeaderSize
	for i := 0; i < n; i++ {
		size := 48
		binary.LittleEndian.PutUint32(c[off:], recordMagic)
		binary.LittleEndian.PutUint32(c[off+4:], uint32(size))
		binary.LittleEndian.PutUint64(c[off+8:], firstID+uint64(i))
		binary.LittleEndian.PutUint64(c[off+16:], 132000000000000000)
		for j := 24; j < size-4; j++ {
			c[off+j] = byte(j + i)
		}
		binary.LittleEndian.PutUint32(c[off+size-4:], uint32(size))
		off += size
	}
	binary.LittleEndian.PutUint64(c[8:], firstID)
	binary.LittleEndian.PutUint64(c[16:], firstID+uint64(max(n, 1))-1)
	binary.LittleEndian.PutUint64(c[24:], firstID)
	binary.LittleEndian.PutUint64(c[32:], firstID+uint64(max(n, 1))-1)
	binary.LittleEndian.PutUint32(c[40:], 128)
	if n > 0 {
		binary.LittleEndian.PutUint32(c[44:], uint32(off-48))
	}
	binary.LittleEndian.PutUint32(c[48:], uint32(off))
	sealChunk(c)
	return c
}

// sealChunk writes the two checksums of a chunk from its current bytes.
func sealChunk(c []byte) {
	free := binary.LittleEndian.Uint32(c[48:])
	binary.LittleEndian.PutUint32(c[52:], crc32.ChecksumIEEE(c[chunkHeaderSize:free]))
	h := crc32.NewIEEE()
	h.Write(c[:120])
	h.Write(c[128:chunkHeaderSize])
	binary.LittleEndian.PutUint32(c[124:], h.Sum32())
}

// sealFileHeader writes the checksum of the file header.
func sealFileHeader(f []byte) {
	binary.LittleEndian.PutUint32(f[124:], crc32.ChecksumIEEE(f[:120]))
}

// synthLog makes a valid log of n chunks (with recordsPerChunk records each) and
// `extraSlots` unused zero slots behind them.
func synthLog(n, recordsPerChunk, extraSlots int) []byte {
	data := make([]byte, headerSize+(n+extraSlots)*chunkSize)
	copy(data, Magic)
	binary.LittleEndian.PutUint64(data[16:], uint64(max(n-1, 0)))
	binary.LittleEndian.PutUint64(data[24:], uint64(n*recordsPerChunk+1))
	binary.LittleEndian.PutUint32(data[32:], 128)
	binary.LittleEndian.PutUint16(data[36:], 1)
	binary.LittleEndian.PutUint16(data[38:], 3)
	binary.LittleEndian.PutUint16(data[40:], headerSize)
	binary.LittleEndian.PutUint16(data[42:], uint16(n))
	sealFileHeader(data)
	for i := 0; i < n; i++ {
		copy(data[headerSize+i*chunkSize:], synthChunk(uint64(i*recordsPerChunk+1), recordsPerChunk))
	}
	return data
}
