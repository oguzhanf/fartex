package importexport

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/flate"
	"compress/gzip"
	"context"
	"hash/crc32"
	"io"
	"os"
	"strings"

	"github.com/oguzhanf/fartex/internal/reach"
)

// ValidateStagedFormat validates the declared format using the spooled bytes.
// It examines archive metadata and members without extracting any files.
func ValidateStagedFormat(ctx context.Context, format Format, file io.ReaderAt, size int64) error {
	if size < 1 || size > MaxStagedBytes {
		return reach.ErrBounds
	}
	section := io.NewSectionReader(file, 0, size)
	switch format {
	case FormatJSON:
		return validateStream(ctx, section, size, true, false)
	case FormatZIP:
		return validateStagedZIP(ctx, section, size)
	case FormatTAR:
		return validateStagedTAR(ctx, section, size)
	case FormatGZIP:
		source := bufio.NewReader(section)
		reader, err := gzip.NewReader(source)
		if err != nil {
			return reach.ErrDenied
		}
		defer reader.Close()
		reader.Multistream(false)
		if reader.Name != "" && (!portablePart(reader.Name) || archiveSuffix(reader.Name)) {
			return reach.ErrDenied
		}
		if err := validateStream(ctx, reader, expansionLimit(size), true, true); err != nil {
			return err
		}
		if _, err := source.ReadByte(); err != io.EOF {
			return reach.ErrDenied
		}
		return nil
	default:
		return reach.ErrUnsupported
	}
}

func validateStagedZIP(ctx context.Context, file io.ReaderAt, size int64) error {
	count, ok := zipLayoutAt(file, int(size))
	if !ok {
		return reach.ErrDenied
	}
	z, err := zip.NewReader(file, size)
	if err != nil || len(z.File) != count {
		return reach.ErrDenied
	}
	layout := newLayout()
	remaining := expansionLimit(size)
	for _, entry := range z.File {
		mode := entry.Mode()
		if ctx.Err() != nil || (mode.Type() != 0 && mode.Type() != os.ModeDir) ||
			mode.IsDir() != strings.HasSuffix(entry.Name, "/") || !layout.handleName(entry.Name, mode.IsDir()) {
			return reach.ErrDenied
		}
		if mode.IsDir() {
			if entry.CompressedSize64 != 0 || entry.UncompressedSize64 != 0 || entry.CRC32 != 0 {
				return reach.ErrDenied
			}
			continue
		}
		cap := min(remaining, expansionLimit(int64(entry.CompressedSize64)))
		if entry.UncompressedSize64 > uint64(cap) {
			return reach.ErrBounds
		}
		if err := validateStagedZIPMember(ctx, file, entry, size); err != nil {
			return err
		}
		remaining -= int64(entry.UncompressedSize64)
	}
	if layout.files == 0 {
		return reach.ErrDenied
	}
	return nil
}

func validateStagedZIPMember(ctx context.Context, file io.ReaderAt, entry *zip.File, size int64) error {
	offset, err := entry.DataOffset()
	if err != nil || offset < 0 || offset > size || entry.CompressedSize64 > uint64(size-offset) {
		return reach.ErrDenied
	}
	section := io.NewSectionReader(file, offset, int64(entry.CompressedSize64))
	compressed := bufio.NewReader(section)
	var reader io.Reader = compressed
	if entry.Method == zip.Deflate {
		inflater := flate.NewReader(compressed)
		defer inflater.Close()
		reader = inflater
	}
	checksum := crc32.NewIEEE()
	wantSize := int64(entry.UncompressedSize64)
	written := &countedBytes{Writer: checksum}
	if err := validateStream(ctx, io.TeeReader(reader, written), wantSize, isArchiveJSON(entry.Name), true); err != nil {
		return err
	}
	at, err := section.Seek(0, io.SeekCurrent)
	if err != nil || at-int64(compressed.Buffered()) != section.Size() ||
		written.count != wantSize || checksum.Sum32() != entry.CRC32 {
		return reach.ErrDenied
	}
	return nil
}

type countedBytes struct {
	io.Writer
	count int64
}

func (c *countedBytes) Write(data []byte) (int, error) {
	n, err := c.Writer.Write(data)
	c.count += int64(n)
	return n, err
}

func validateStagedTAR(ctx context.Context, file *io.SectionReader, size int64) error {
	count, ok := tarLayoutAt(file, int(size))
	if !ok {
		return reach.ErrDenied
	}
	reader := tar.NewReader(file)
	layout := newLayout()
	var remaining int64 = maxExpandedBytes
	for range count {
		header, err := reader.Next()
		if ctx.Err() != nil || err != nil || header.Format != tar.FormatUSTAR ||
			!layout.handleName(header.Name, header.Typeflag == tar.TypeDir) {
			return reach.ErrDenied
		}
		if header.Typeflag == tar.TypeDir {
			continue
		}
		if header.Size < 0 || header.Size > remaining {
			return reach.ErrBounds
		}
		if err := validateStream(ctx, reader, header.Size, isArchiveJSON(header.Name), true); err != nil {
			return err
		}
		remaining -= header.Size
	}
	if _, err := reader.Next(); err != io.EOF || layout.files == 0 {
		return reach.ErrDenied
	}
	return nil
}

func isArchiveJSON(name string) bool { return strings.HasSuffix(strings.ToLower(name), ".json") }

type formatReader struct {
	ctx       context.Context
	reader    io.Reader
	remaining int64
	err       error
}

func (r *formatReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	if r.ctx.Err() != nil {
		r.err = reach.ErrDenied
		return 0, r.err
	}
	n, err := r.reader.Read(p[:min(int64(len(p)), r.remaining+1)])
	if int64(n) > r.remaining {
		r.err = reach.ErrBounds
		return 0, r.err
	}
	r.remaining -= int64(n)
	if err != nil && err != io.EOF {
		r.err = reach.ErrDenied
	}
	return n, err
}

func validateStream(ctx context.Context, src io.Reader, limit int64, jsonBody, rejectArchive bool) error {
	bounded := &formatReader{ctx: ctx, reader: src, remaining: limit}
	data := bufio.NewReader(bounded)
	if rejectArchive {
		prefix, _ := data.Peek(262)
		if archiveMagic(prefix) {
			return reach.ErrDenied
		}
	}
	if jsonBody {
		parser := streamJSON{data}
		if parser.value(0) {
			parser.space()
			if _, err := data.ReadByte(); err == io.EOF && bounded.err == nil {
				return nil
			}
		}
	} else if _, err := io.Copy(io.Discard, data); err == nil && bounded.err == nil {
		return nil
	}
	if bounded.err != nil {
		return bounded.err
	}
	return reach.ErrDenied
}
