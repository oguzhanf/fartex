package importexport

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/reach"
)

const (
	MaxArchiveEntries = 64
	maxExpandedBytes  = 16 << 20
	maxExpansionRatio = 64
	maxArchiveName    = 192
	maxArchiveDepth   = 8
)

// Inspect preserves the originals and never extracts files to disk. Only a
// small explicitly known JSON schema can become ordinary evidence. Other
// syntactically valid content stays restricted, even without a known marker.
func inspect(ctx context.Context, format Format, body []byte) (string, error) {
	var class string
	var err error
	switch format {
	case FormatJSON:
		return inspectJSON(ctx, body)
	case FormatZIP:
		class, err = inspectZIP(ctx, body)
	case FormatTAR:
		class, err = inspectTAR(ctx, body)
	case FormatGZIP:
		class, err = inspectGZIP(ctx, body)
	default:
		return "", reach.ErrUnsupported
	}
	// Native container metadata and compressed encodings also remain in the
	// retained original. Recognized members cannot qualify the whole archive.
	if class == ordinaryName {
		class = uncertainName
	}
	return class, err
}

func inspectJSON(ctx context.Context, body []byte) (string, error) {
	if ctx.Err() != nil || !utf8.Valid(body) || !json.Valid(body) {
		return "", reach.ErrDenied
	}
	if marker(string(body)) {
		return secretName, nil
	}
	// Avoid decoding arbitrary payloads into unbounded object trees. The
	// known-positive schema is nonempty, small, and has no free-text fields.
	if len(body) > 512 {
		return uncertainName, nil
	}
	c := json.NewDecoder(bytes.NewReader(body))
	if token, err := c.Token(); err != nil || token != json.Delim('{') {
		return uncertainName, nil
	}
	var event, outcome string
	qualified := true
	for c.More() {
		key, err := c.Token()
		if err != nil {
			return "", reach.ErrDenied
		}
		name, ok := key.(string)
		if !ok {
			return "", reach.ErrDenied
		}
		var raw json.RawMessage
		if err := c.Decode(&raw); err != nil {
			return "", reach.ErrDenied
		}
		var value string
		_ = json.Unmarshal(raw, &value)
		if marker(name) || marker(value) {
			return secretName, nil
		}
		switch {
		case name == "event" && event == "" && value != "":
			event = value
		case name == "outcome" && outcome == "" && value != "":
			outcome = value
		default:
			qualified = false
		}
	}
	if qualified && event == "login" && (outcome == "allowed" || outcome == "denied") {
		return ordinaryName, nil
	}
	return uncertainName, nil
}

// SuspectedFilename is a staging helper. Retain only its boolean result in a
// protected receipt. Classification does not use this name to select a path.
func SuspectedFilename(name string) bool {
	if len(name) > maxArchiveName {
		return true
	}
	lower := strings.ToLower(name)
	leaf := lower[strings.LastIndexAny(lower, "/\\")+1:]
	return marker(lower) || leaf == ".env" || strings.HasPrefix(leaf, ".env.") ||
		leaf == "kubeconfig" || strings.HasSuffix(strings.ReplaceAll(lower, "\\", "/"), ".kube/config") ||
		strings.HasSuffix(leaf, ".pem") || strings.HasSuffix(leaf, ".key") ||
		strings.HasPrefix(leaf, "id_rsa") || strings.HasPrefix(leaf, "id_ed25519")
}

func marker(s string) bool {
	lower := strings.ToLower(s)
	for _, term := range []string{"private key", "private_key", "password", "passwd", "secret", "credentials", "api_key",
		"apikey", "access_key", "authorization", "bearer ", "token", "session_cookie", "set-cookie", "recovery_code"} {
		if strings.Contains(lower, term) {
			return true
		}
	}
	return false
}

type archiveNode struct {
	name     string
	dir      bool
	explicit bool
}

type layout struct {
	paths map[string]archiveNode
	files int
	class string
}

func newLayout() *layout {
	return &layout{paths: make(map[string]archiveNode), class: ordinaryName}
}

func (l *layout) handleName(raw string, dir bool) bool {
	if len(raw) == 0 || len(raw) > maxArchiveName || strings.HasSuffix(raw, "/") && !dir {
		return false
	}
	name := strings.TrimSuffix(raw, "/")
	parts := strings.Split(name, "/")
	if len(parts) > maxArchiveDepth {
		return false
	}
	var prefix string
	for i, part := range parts {
		if !portablePart(part) {
			return false
		}
		if i != 0 {
			prefix += "/"
		}
		prefix += part
		last := i == len(parts)-1
		node := archiveNode{name: prefix, dir: dir || !last, explicit: last}
		key := strings.ToLower(prefix)
		if old, found := l.paths[key]; found {
			if old.name != node.name || !old.dir || !node.dir || (old.explicit && last) {
				return false
			}
			node.explicit = node.explicit || old.explicit
		}
		l.paths[key] = node
	}
	if SuspectedFilename(raw) {
		l.class = secretName
	}
	if !dir {
		l.files++
	}
	return dir || !archiveSuffix(name)
}

func portablePart(part string) bool {
	if len(part) == 0 || len(part) > 96 || part == "." || part == ".." || strings.HasSuffix(part, ".") {
		return false
	}
	for i := range len(part) {
		if b := part[i]; !alphanumeric(b) && b != '-' && b != '_' && b != '.' {
			return false
		}
	}
	base, _, _ := strings.Cut(strings.ToLower(part), ".")
	switch base {
	case "con", "prn", "aux", "nul", "com0", "com1", "com2", "com3", "com4", "com5", "com6", "com7", "com8", "com9",
		"lpt0", "lpt1", "lpt2", "lpt3", "lpt4", "lpt5", "lpt6", "lpt7", "lpt8", "lpt9":
		return false
	}
	return true
}

func archiveSuffix(name string) bool {
	lower := strings.ToLower(name)
	for _, suffix := range []string{".zip", ".tar", ".gz", ".tgz", ".7z", ".rar", ".bz2", ".xz", ".zst", ".cab", ".jar", ".war", ".ar", ".cpio", ".lz4", ".iso"} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

func archiveMagic(body []byte) bool {
	for _, prefix := range []string{"PK\x03\x04", "PK\x05\x06", "PK\x07\x08", "\x1f\x8b", "Rar!\x1a\x07", "7z\xbc\xaf\x27\x1c",
		"BZh", "\xfd7zXZ\x00", "\x28\xb5\x2f\xfd", "\x04\x22\x4d\x18", "MSCF", "!<arch>\n", "070701", "070702", "070707"} {
		if bytes.HasPrefix(body, []byte(prefix)) {
			return true
		}
	}
	return len(body) >= 262 && bytes.Equal(body[257:262], []byte("ustar"))
}

func (l *layout) member(ctx context.Context, name string, body []byte) error {
	if ctx.Err() != nil || archiveMagic(body) {
		return reach.ErrDenied
	}
	var class string
	if strings.HasSuffix(strings.ToLower(name), ".json") {
		var err error
		class, err = inspectJSON(ctx, body)
		if err != nil {
			return err
		}
	} else if marker(string(body)) {
		class = secretName
	} else {
		class = uncertainName
	}
	if class == secretName || (class == uncertainName && l.class == ordinaryName) {
		l.class = class
	}
	return nil
}

// expanded checks bytes actually emitted by archive decoders, including final
// checksum/EOF. The exact expected size is checked separately where declared.
func expanded(ctx context.Context, reader io.Reader, limit int64) ([]byte, error) {
	var out bytes.Buffer
	var scratch [32 << 10]byte
	for {
		if ctx.Err() != nil {
			return nil, reach.ErrDenied
		}
		n, err := reader.Read(scratch[:min(int64(len(scratch)), limit-int64(out.Len())+1)])
		if int64(out.Len())+int64(n) > limit {
			return nil, reach.ErrBounds
		}
		if n > 0 {
			out.Write(scratch[:n])
		}
		if err == io.EOF {
			return out.Bytes(), nil
		}
		if err != nil || n == 0 {
			return nil, reach.ErrDenied
		}
	}
}

func expansionLimit(compressed int64) int64 {
	return min(maxExpandedBytes, compressed*maxExpansionRatio)
}

func inspectGZIP(ctx context.Context, body []byte) (string, error) {
	stream := bytes.NewReader(body)
	r, err := gzip.NewReader(stream)
	if err != nil {
		return "", reach.ErrDenied
	}
	defer r.Close()
	r.Multistream(false)
	data, err := expanded(ctx, r, expansionLimit(int64(len(body))))
	if err != nil {
		return "", err
	}
	if stream.Len() != 0 || archiveMagic(data) || r.Name != "" && (!portablePart(r.Name) || archiveSuffix(r.Name)) {
		return "", reach.ErrDenied
	}
	class, err := inspectJSON(ctx, data)
	if err != nil {
		return "", err
	}
	if SuspectedFilename(r.Name) || marker(r.Comment) {
		return secretName, nil
	}
	if len(r.Extra) != 0 || r.Comment != "" {
		return uncertainName, nil
	}
	return class, nil
}

// ZIP revision 1 accepts single-disk, non-ZIP64 input with no comments or
// extension records. Verify the complete central and local layout first so the
// stdlib parser is never given a large or ambiguous member table.
func zipLayout(body []byte) (int, bool) {
	return zipLayoutAt(bytes.NewReader(body), len(body))
}

func zipLayoutAt(body io.ReaderAt, size int) (int, bool) {
	const endSize = 22
	if size < endSize {
		return 0, false
	}
	var end [endSize]byte
	if !readAt(body, end[:], size-endSize) || !bytes.Equal(end[:8], []byte("PK\x05\x06\x00\x00\x00\x00")) || le16(end[20:]) != 0 {
		return 0, false
	}
	count := le16(end[10:])
	if !zipOffsetFits(end[16:], size-endSize) || !zipOffsetFits(end[12:], size-endSize) {
		return 0, false
	}
	centralStart := le32(end[16:])
	if count == 0 || count > MaxArchiveEntries || le16(end[8:]) != count ||
		le32(end[12:]) != size-endSize-centralStart {
		return 0, false
	}
	central, local := centralStart, 0
	for range count {
		var cd [46]byte
		if central > size-endSize-len(cd) || !readAt(body, cd[:], central) || !bytes.Equal(cd[:4], []byte("PK\x01\x02")) {
			return 0, false
		}
		nameLen := le16(cd[28:])
		next := central + 46 + nameLen
		var lh [30]byte
		if nameLen == 0 || nameLen > maxArchiveName || next > size-endSize ||
			le16(cd[30:]) != 0 || le16(cd[32:]) != 0 || le16(cd[34:]) != 0 || le32(cd[42:]) != local ||
			local > centralStart-len(lh) || !readAt(body, lh[:], local) || !bytes.Equal(lh[:4], []byte("PK\x03\x04")) {
			return 0, false
		}
		flags, method := le16(cd[8:]), le16(cd[10:])
		start := local + 30 + nameLen
		var localName, centralName [maxArchiveName]byte
		if flags&^((1<<3)|(1<<11)) != 0 || (method != int(zip.Store) && method != int(zip.Deflate)) ||
			le16(lh[6:]) != flags || le16(lh[8:]) != method || le16(lh[26:]) != nameLen || le16(lh[28:]) != 0 ||
			start > centralStart || !readAt(body, localName[:nameLen], local+30) ||
			!readAt(body, centralName[:nameLen], central+46) ||
			!bytes.Equal(localName[:nameLen], centralName[:nameLen]) ||
			!zipTypeAllowed(cd[5], binary.LittleEndian.Uint32(cd[38:42]), centralName[nameLen-1] == '/') {
			return 0, false
		}
		if !zipOffsetFits(cd[20:], centralStart-start) {
			return 0, false
		}
		local = start + le32(cd[20:])
		if flags&(1<<3) != 0 {
			var descriptor [16]byte
			if local > centralStart-len(descriptor) || !zero(lh[14:26]) || !readAt(body, descriptor[:], local) ||
				!bytes.Equal(descriptor[:4], []byte("PK\x07\x08")) || !bytes.Equal(descriptor[4:], cd[16:28]) {
				return 0, false
			}
			local += 16
		} else if !bytes.Equal(lh[14:26], cd[16:28]) {
			return 0, false
		}
		central = next
	}
	return count, central == size-endSize && local == centralStart
}

func readAt(r io.ReaderAt, p []byte, at int) bool {
	n, _ := r.ReadAt(p, int64(at))
	return n == len(p)
}

// The suffix and the central creator's file type must describe the same kind.
// Go's ZIP Mode also derives a directory bit from the suffix, which alone
// cannot distinguish a real directory from compound or contradictory modes.
func zipTypeAllowed(creator byte, attrs uint32, dir bool) bool {
	switch creator {
	case 0, 10, 14: // MS-DOS, NTFS, VFAT
		const dosAttrs = 0x37 // read-only, hidden, system, directory, archive
		return attrs&^dosAttrs == 0 && (attrs&0x10 != 0) == dir
	case 3, 19: // Unix and macOS
		fileType := attrs >> 16 & 0170000
		return dir && fileType == 0040000 || !dir && fileType == 0100000
	default:
		return false
	}
}

func le16(data []byte) int                    { return int(binary.LittleEndian.Uint16(data)) }
func le32(data []byte) int                    { return int(binary.LittleEndian.Uint32(data)) }
func zipOffsetFits(data []byte, max int) bool { return binary.LittleEndian.Uint32(data) <= uint32(max) }

func inspectZIP(ctx context.Context, body []byte) (string, error) {
	count, ok := zipLayout(body)
	if !ok {
		return "", reach.ErrDenied
	}
	r, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil || len(r.File) != count {
		return "", reach.ErrDenied
	}
	l := newLayout()
	remaining := expansionLimit(int64(len(body)))
	for _, f := range r.File {
		mode := f.Mode()
		if ctx.Err() != nil || (mode.Type() != 0 && mode.Type() != os.ModeDir) ||
			mode.IsDir() != strings.HasSuffix(f.Name, "/") || !l.handleName(f.Name, mode.IsDir()) {
			return "", reach.ErrDenied
		}
		if mode.IsDir() {
			if f.UncompressedSize64 != 0 || f.CompressedSize64 != 0 || f.CRC32 != 0 {
				return "", reach.ErrDenied
			}
			continue
		}
		cap := min(remaining, expansionLimit(int64(f.CompressedSize64)))
		if f.UncompressedSize64 > uint64(cap) {
			return "", reach.ErrBounds
		}
		offset, err := f.DataOffset()
		if err != nil || offset < 0 || offset > int64(len(body)) || f.CompressedSize64 > uint64(int64(len(body))-offset) {
			return "", reach.ErrDenied
		}
		compressed := bytes.NewReader(body[offset : offset+int64(f.CompressedSize64)])
		stream := io.NopCloser(compressed)
		if f.Method == zip.Deflate {
			stream = flate.NewReader(compressed)
		}
		data, err := expanded(ctx, stream, cap)
		closeErr := stream.Close()
		if err != nil {
			return "", err
		}
		if closeErr != nil || compressed.Len() != 0 || uint64(len(data)) != f.UncompressedSize64 || crc32.ChecksumIEEE(data) != f.CRC32 {
			return "", reach.ErrDenied
		}
		if err := l.member(ctx, f.Name, data); err != nil {
			return "", err
		}
		remaining -= int64(len(data))
	}
	if l.files == 0 {
		return "", reach.ErrDenied
	}
	return l.class, nil
}

func zero(data []byte) bool {
	for _, b := range data {
		if b != 0 {
			return false
		}
	}
	return true
}

// The reader abstracts PAX and GNU extension headers. Preflight raw USTAR
// records first to deny hidden entries, sparse files, padding content, and
// truncated end markers before invoking the standard parser.
func tarLayout(body []byte) (int, bool) {
	return tarLayoutAt(bytes.NewReader(body), len(body))
}

func tarLayoutAt(body io.ReaderAt, size int) (int, bool) {
	const block = 512
	if size%block != 0 {
		return 0, false
	}
	for offset, count := 0, 0; offset <= size-2*block; count++ {
		var h [block]byte
		if !readAt(body, h[:], offset) {
			return 0, false
		}
		if zero(h[:]) {
			return count, count > 0 && zeroArchiveRange(body, offset+block, size)
		}
		if count >= MaxArchiveEntries || !bytes.Equal(h[257:265], []byte("ustar\x0000")) ||
			(h[156] != tar.TypeReg && h[156] != tar.TypeDir) ||
			!zero(h[157:257]) || !zero(h[500:512]) || !tarString(h[:100]) || !tarString(h[345:500]) {
			return 0, false
		}
		memberSize, err := strconv.ParseUint(strings.Trim(string(h[124:136]), " \x00"), 8, 32)
		if err != nil || memberSize > uint64(size-offset-block) || h[156] == tar.TypeDir && memberSize != 0 {
			return 0, false
		}
		dataEnd := offset + block + int(memberSize)
		offset = (dataEnd + block - 1) / block * block
		if offset > size || !zeroArchiveRange(body, dataEnd, offset) {
			return 0, false
		}
	}
	return 0, false
}

func zeroArchiveRange(body io.ReaderAt, offset, end int) bool {
	var scratch [32 << 10]byte
	for offset < end {
		chunk := scratch[:min(len(scratch), end-offset)]
		if !readAt(body, chunk, offset) || !zero(chunk) {
			return false
		}
		offset += len(chunk)
	}
	return true
}

func tarString(data []byte) bool {
	terminator := bytes.IndexByte(data, 0)
	return terminator < 0 || zero(data[terminator:])
}

func inspectTAR(ctx context.Context, body []byte) (string, error) {
	count, ok := tarLayout(body)
	if !ok {
		return "", reach.ErrDenied
	}
	r := tar.NewReader(bytes.NewReader(body))
	l := newLayout()
	remaining := int64(maxExpandedBytes)
	for range count {
		h, err := r.Next()
		if ctx.Err() != nil || err != nil || h.Format != tar.FormatUSTAR || !l.handleName(h.Name, h.Typeflag == tar.TypeDir) {
			return "", reach.ErrDenied
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Size < 0 || h.Size > remaining {
			return "", reach.ErrBounds
		}
		data, err := expanded(ctx, r, h.Size)
		if err != nil {
			return "", err
		}
		if h.Size != int64(len(data)) {
			return "", reach.ErrDenied
		}
		if err := l.member(ctx, h.Name, data); err != nil {
			return "", err
		}
		remaining -= h.Size
	}
	if _, err := r.Next(); err != io.EOF || l.files == 0 {
		return "", reach.ErrDenied
	}
	return l.class, nil
}
