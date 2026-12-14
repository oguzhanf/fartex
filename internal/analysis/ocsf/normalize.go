// Package ocsf projects authorized, preserved source records into OCSF.
package ocsf

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/detect/chainsaw"
	"github.com/oguzhanf/fartex/internal/reach"
)

const (
	FormatEVTX          = "evtx"
	FormatWindowsExport = "windows-event-jsonl"
	FormatJournal       = "journal.export"
	FormatAudit         = "audit.log"
	FormatLinuxState    = "live-state.tsv"
	FormatKubernetes    = "fartex/kubernetes-evidence/v1"
	FormatImported      = "json"
	FormatImportedGZIP  = "gzip-json"
	FormatImportedZIP   = "zip"
	FormatImportedTAR   = "tar"

	schemaVersion = "1.10.0"
	parserVersion = "m3.ocsf.1"
	mappingDigest = "983d78e1ed1dd33df85d8e4f0c0ff1fd9b282e291edcf88d6b5893fa13f188a9"

	maxSourceBytes = 256 << 20
	maxRecordBytes = 256 << 10
	maxStringBytes = 16 << 10
	maxFields      = 256
	maxDepth       = 24
	maxBinding     = 256

	nativeOmission analysis.CoverageReason = "native_fields_omitted"
)

var (
	ErrInvalidInput = errors.New("invalid normalization input")
	ErrSourceDenied = errors.New("normalization scope denied")
	ErrSourceLimit  = errors.New("normalization source limit exceeded")
	validDigest     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	validRevision   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
)

// MappingPin binds a generation to the crosswalk implemented by this parser.
// A replay may allocate a new generation of the same crosswalk.
type MappingPin struct {
	Version string
	SHA256  string
}

func CurrentMapping() MappingPin {
	return MappingPin{Version: "m3.1", SHA256: mappingDigest}
}

// Input comes from verified custody, a registered source profile and the
// current processing grant. Authorize consults live authority for the bound
// object. The caller must also check authority at durable publication.
type Input struct {
	Ref            analysis.RawRef
	SourceID       string
	SourceVersion  string
	ManifestSHA256 string
	Format         string
	Profile        string
	Mapping        MappingPin
	Clock          analysis.TimeInput
	Classification reach.Classification
	Authorize      func(context.Context, analysis.RawRef) error
	Dumper         *chainsaw.Dumper
}

// Normalize borrows an authorized, custody-verified source for the duration of
// the call. Native EVTX uses the descriptor returned by StageVerified on the
// same authorized attempt. It returns counts even when a run ends partway.
func Normalize(ctx context.Context, input Input, src io.ReaderAt, size int64, emit func(analysis.Event) error) (analysis.Coverage, error) {
	p := normalizer{ctx: ctx, input: input, send: emit, coverage: analysis.Coverage{Unknown: true}}
	if err := ctx.Err(); err != nil {
		return p.coverage, err
	}
	if err := checkAuthority(ctx, input); err != nil {
		p.gap(analysis.CoveragePolicy)
		return p.coverage, err
	}
	if size > maxSourceBytes {
		p.skip(analysis.CoverageLimit)
		return p.coverage, ErrSourceLimit
	}
	if src == nil || emit == nil || size != input.Ref.Size || input.Format != input.Ref.Format ||
		!validObject(input.Ref) || !validBinding(input.SourceID) || !validBinding(input.SourceVersion) ||
		!validBinding(input.Profile) || !validDigest.MatchString(input.ManifestSHA256) ||
		!validRevision.MatchString(input.Mapping.Version) || input.Mapping.SHA256 != mappingDigest ||
		len(input.Clock.Zone) > maxBinding || len(input.Clock.Basis) > maxBinding || len(input.Clock.Claimed) > maxBinding {
		p.skip(analysis.CoverageMalformed)
		return p.coverage, ErrInvalidInput
	}
	if isArchive(input.Format) && input.Profile != "kubernetes-audit" && input.Profile != "cloudtrail-management" {
		p.gap(analysis.CoveragePolicy)
		return p.coverage, ErrSourceDenied
	}
	if input.Format != FormatEVTX {
		src = attemptReader{ctx: ctx, src: src}
	}
	var err error
	switch input.Format {
	case FormatEVTX, FormatWindowsExport:
		err = parseWindows(&p, src, size)
	case FormatJournal:
		err = parseJournal(&p, src, size)
	case FormatAudit:
		err = parseAudit(&p, src, size)
	case FormatLinuxState:
		err = parseLinuxState(&p, src, size)
	case FormatKubernetes:
		err = parseKubernetes(&p, src, size)
	case FormatImported, FormatImportedGZIP, FormatImportedZIP, FormatImportedTAR:
		err = parseImported(&p, src, size)
	default:
		p.skip(analysis.CoverageUnsupported)
	}
	if err == nil {
		err = ctx.Err()
	}
	return p.coverage, err
}

func checkAuthority(ctx context.Context, input Input) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if input.Classification != reach.Ordinary || input.Authorize == nil {
		return ErrSourceDenied
	}
	if err := input.Authorize(ctx, input.Ref); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrSourceDenied
	}
	return ctx.Err()
}

func isArchive(format string) bool {
	return format == FormatImportedGZIP || format == FormatImportedZIP || format == FormatImportedTAR
}

func validBinding(text string) bool {
	return len(text) <= maxBinding && strings.TrimSpace(text) != "" && utf8.ValidString(text)
}

func validObject(ref analysis.RawRef) bool {
	return ref.Size > 0 && validBinding(ref.CaseID) && validBinding(ref.EvidenceID) &&
		validBinding(ref.Format) && validDigest.MatchString(ref.SHA256)
}

type attemptReader struct {
	ctx context.Context
	src io.ReaderAt
}

func (r attemptReader) ReadAt(b []byte, offset int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.ReadAt(b, offset)
}

type normalizer struct {
	ctx      context.Context
	input    Input
	send     func(analysis.Event) error
	coverage analysis.Coverage
}

type record struct {
	locator, claimed, nativeTime, basis string
	precision                           time.Duration
	class                               int32
	category, activity                  int
	partial                             bool
	fields                              map[string]string
	objects                             map[string]any
	losses                              []analysis.CoverageReason
}

func (p *normalizer) skip(reason analysis.CoverageReason) {
	p.coverage.Skipped++
	p.gap(reason)
}

func (p *normalizer) gap(reason analysis.CoverageReason) {
	p.coverage.Unknown = true
	if !slices.Contains(p.coverage.ReasonCodes, reason) {
		p.coverage.ReasonCodes = append(p.coverage.ReasonCodes, reason)
	}
}

// records frames lines by byte offset; a too-large record is drained to its
// boundary without retaining discarded bytes, so the next line can recover.
func (p *normalizer) records(src io.ReaderAt, size int64, visit func(int64, []byte) error) error {
	reader := bufio.NewReaderSize(io.NewSectionReader(src, 0, size), 32<<10)
	var line []byte
	var at, start int64
	oversize := false
	for {
		if err := p.ctx.Err(); err != nil {
			return err
		}
		part, err := reader.ReadSlice('\n')
		at += int64(len(part))
		data := bytes.TrimSuffix(part, []byte{'\n'})
		oversize = oversize || len(line)+len(data) > maxRecordBytes
		if !oversize {
			line = append(line, data...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil && err != io.EOF {
			p.gap(analysis.CoverageSourceGap)
			return err
		}
		if err == io.EOF && at != size {
			p.skip(analysis.CoverageSourceGap)
			return nil
		}
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if oversize {
			p.skip(analysis.CoverageLimit)
		} else if len(line) != 0 {
			if err := visit(start, line); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return nil
		}
		start, line, oversize = at, line[:0], false
	}
}

func offsetLocator(offset int64) string { return "offset:" + strconv.FormatInt(offset, 10) }

// memberLocator labels a validated member. Its result is only a custody
// locator and is never interpreted as a local file name.
func memberLocator(member string, offset int64) string {
	parts := strings.Split(member, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return "offset:" + strings.Join(parts, "/") + "#" + strconv.FormatInt(offset, 10)
}

func (p *normalizer) emit(row record) error {
	if err := checkAuthority(p.ctx, p.input); err != nil {
		p.gap(analysis.CoveragePolicy)
		return err
	}
	ref := p.input.Ref
	ref.Locator = row.locator
	id := analysis.EventID(ref)
	if id == "" {
		p.skip(analysis.CoverageMalformed)
		return nil
	}
	clock := p.input.Clock
	clock.Claimed = row.claimed
	if row.basis != "" {
		clock.Basis = row.basis
	}
	if clock.Precision >= 0 {
		clock.Precision = max(clock.Precision, row.precision)
	}
	event := analysis.Event{
		Ref: ref, ID: id, SourceID: p.input.SourceID,
		ParserVersion: parserVersion + "/" + p.input.Format, SchemaVersion: schemaVersion, MappingVersion: p.input.Mapping.Version,
		Time: analysis.ResolveTime(clock), ClassUID: row.class, Fields: row.fields,
	}
	if event.Fields == nil {
		event.Fields = make(map[string]string)
	}
	event.Fields["manifest_sha256"] = p.input.ManifestSHA256
	event.Fields["source_version"] = p.input.SourceVersion
	event.Fields["source_profile"] = p.input.Profile
	event.Fields["mapping_digest"] = p.input.Mapping.SHA256
	if row.nativeTime != "" {
		event.Fields["native_time"] = row.nativeTime
	}
	losses := append(row.losses, nativeOmission)
	switch {
	case event.Time.BestUTC == nil:
		event.Fields["mapping_state"] = "unmapped"
		losses = append(losses, analysis.CoverageMissingField)
	case row.partial:
		event.Fields["mapping_state"] = "partial"
		losses = append(losses, analysis.CoverageMissingField)
	default:
		event.Fields["mapping_state"] = "specific"
		if row.class == 0 {
			event.Fields["mapping_state"] = "base"
		}
		if event.Time.BestUTC.Nanosecond()%int(time.Millisecond) != 0 {
			losses = append(losses, analysis.CoveragePrecision)
		}
		var err error
		event.OCSF, err = project(row, event)
		if err != nil || len(event.OCSF) > analysis.MaxOCSFBytes {
			p.skip(analysis.CoverageLimit)
			return nil
		}
	}
	var codes []string
	for _, loss := range losses {
		if !slices.Contains(codes, string(loss)) {
			codes = append(codes, string(loss))
		}
	}
	event.Fields["mapping_losses"] = strings.Join(codes, ",")
	if err := event.Validate(); err != nil {
		p.skip(analysis.CoverageMalformed)
		return nil
	}
	if err := p.send(event); err != nil {
		return err
	}
	for _, loss := range losses {
		p.gap(loss)
	}
	if row.class > 0 && event.OCSF != nil {
		p.coverage.Parsed++
	} else {
		p.coverage.Fallback++
	}
	return nil
}

func project(row record, event analysis.Event) (json.RawMessage, error) {
	object := row.objects
	if object == nil {
		object = make(map[string]any)
	}
	original := event.Time.Claimed
	if row.nativeTime != "" {
		original = row.nativeTime
	}
	metadata := map[string]any{
		"version": schemaVersion, "original_time": original,
		"product": map[string]string{"name": event.Fields["source_profile"]},
		"transformation_info_list": []map[string]string{
			{"name": event.MappingVersion, "uid": event.Fields["mapping_digest"], "lang": "Go"},
		},
	}
	if row.class == 201004 {
		metadata["extensions"] = []map[string]string{{"name": "win", "version": schemaVersion}}
	}
	object["activity_id"] = row.activity
	object["category_uid"] = row.category
	object["class_uid"] = row.class
	object["type_uid"] = int64(row.class)*100 + int64(row.activity)
	object["severity_id"] = 0
	object["time"] = event.Time.BestUTC.UnixMilli()
	object["metadata"] = metadata
	return json.Marshal(object)
}

func decodeObject(raw []byte) (map[string]any, analysis.CoverageReason) {
	return decodeObjectWithNativeBytes(raw, maxStringBytes)
}

// decodeObjectWithNativeBytes permits only the top-level Kubernetes envelope's
// encoded native_bytes field to use its separate, fixed collector limit.
func decodeObjectWithNativeBytes(raw []byte, maxNativeBytes int) (map[string]any, analysis.CoverageReason) {
	if len(raw) > maxRecordBytes {
		return nil, analysis.CoverageLimit
	}
	if !utf8.Valid(raw) {
		return nil, analysis.CoverageMalformed
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	bounds := jsonBounds{decoder: decoder, native: maxNativeBytes}
	value, reason := bounds.value(1, maxStringBytes)
	if reason != "" {
		return nil, reason
	}
	object, ok := value.(map[string]any)
	if _, err := decoder.Token(); !ok || err != io.EOF {
		return nil, analysis.CoverageMalformed
	}
	return object, ""
}

type jsonBounds struct {
	decoder *json.Decoder
	native  int
	fields  int
}

func (b *jsonBounds) value(depth, stringCap int) (any, analysis.CoverageReason) {
	b.fields++
	if depth > maxDepth || b.fields > maxFields {
		return nil, analysis.CoverageLimit
	}
	token, err := b.decoder.Token()
	if err != nil {
		return nil, analysis.CoverageMalformed
	}
	switch tok := token.(type) {
	case string:
		if len(tok) > stringCap {
			return nil, analysis.CoverageLimit
		}
	case json.Number:
		if len(tok) > maxStringBytes {
			return nil, analysis.CoverageLimit
		}
	case json.Delim:
		if tok == '{' {
			return b.object(depth)
		}
		if tok == '[' {
			var list []any
			for b.decoder.More() {
				value, reason := b.value(depth+1, maxStringBytes)
				if reason != "" {
					return nil, reason
				}
				list = append(list, value)
			}
			return list, b.close(']')
		}
		return nil, analysis.CoverageMalformed
	}
	return token, ""
}

func (b *jsonBounds) object(depth int) (map[string]any, analysis.CoverageReason) {
	object := make(map[string]any)
	for b.decoder.More() {
		token, err := b.decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, analysis.CoverageMalformed
		}
		if len(key) > maxStringBytes {
			return nil, analysis.CoverageLimit
		}
		if _, exists := object[key]; exists {
			return nil, analysis.CoverageMalformed
		}
		limit := maxStringBytes
		if depth == 1 && key == "native_bytes" {
			limit = b.native
		}
		value, reason := b.value(depth+1, limit)
		if reason != "" {
			return nil, reason
		}
		object[key] = value
	}
	return object, b.close('}')
}

func (b *jsonBounds) close(end json.Delim) analysis.CoverageReason {
	if token, err := b.decoder.Token(); err != nil || token != end {
		return analysis.CoverageMalformed
	}
	return ""
}
