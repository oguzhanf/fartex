package ocsf

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/collector/brokered/importexport"
	"github.com/oguzhanf/fartex/internal/reach"
)

const (
	importAuth            = "native-auth"
	importGeneric         = "native-generic"
	importKubernetesAudit = "kubernetes-audit"
	importCloudTrail      = "cloudtrail-management"
	// The M2 staged format validator checks the same aggregate and ratio
	// before normalization opens a reader for any member.
	maxImportExpansion = 16 << 20
	maxImportRatio     = 64
)

func parseImported(p *normalizer, src io.ReaderAt, size int64) error {
	switch p.input.Profile {
	case importAuth, importGeneric:
		if p.input.Format != FormatImported {
			p.gap(analysis.CoveragePolicy)
			return ErrSourceDenied
		}
	case importKubernetesAudit, importCloudTrail:
	default:
		p.skip(analysis.CoverageUnsupported)
		return nil
	}
	if size > importexport.MaxStagedBytes {
		p.skip(analysis.CoverageLimit)
		return nil
	}
	if p.input.Format == FormatImported {
		data, err := readImport(p.ctx, io.NewSectionReader(src, 0, size), size)
		if err != nil {
			return p.importFailure(err)
		}
		if int64(len(data)) != size {
			p.skip(analysis.CoverageSourceGap)
			return nil
		}
		return p.importDocument("", data)
	}
	// M2 marks all archives restricted. Only independently classified and
	// registered audit exports can reach this branch. Validate all members
	// before projecting the first, and never extract or open a member path.
	var format importexport.Format
	switch p.input.Format {
	case FormatImportedGZIP:
		format = importexport.FormatGZIP
	case FormatImportedZIP:
		format = importexport.FormatZIP
	case FormatImportedTAR:
		format = importexport.FormatTAR
	default:
		p.skip(analysis.CoverageUnsupported)
		return nil
	}
	if err := importexport.ValidateStagedFormat(p.ctx, format, src, size); err != nil {
		return p.importFailure(err)
	}
	switch format {
	case importexport.FormatGZIP:
		data := bufio.NewReader(io.NewSectionReader(src, 0, size))
		decoder, err := gzip.NewReader(data)
		if err != nil {
			return p.importFailure(err)
		}
		defer decoder.Close()
		decoder.Multistream(false)
		member, err := readImport(p.ctx, decoder, min(maxImportExpansion, maxImportRatio*size))
		if err != nil {
			return p.importFailure(err)
		}
		if _, err := data.ReadByte(); err != io.EOF {
			return p.importFailure(reach.ErrDenied)
		}
		return p.importDocument("gzip-json", member)
	case importexport.FormatZIP:
		return p.zipImport(src, size)
	case importexport.FormatTAR:
		return p.tarImport(src, size)
	}
	return nil
}

func readImport(ctx context.Context, reader io.Reader, limit int64) ([]byte, error) {
	return io.ReadAll(&boundedImportReader{ctx: ctx, src: reader, remaining: limit})
}

type boundedImportReader struct {
	ctx       context.Context
	src       io.Reader
	remaining int64
}

func (r *boundedImportReader) Read(dst []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.src.Read(dst[:min(int64(len(dst)), r.remaining+1, 32<<10)])
	if int64(n) > r.remaining {
		return 0, reach.ErrBounds
	}
	if n == 0 && err == nil {
		return 0, io.ErrNoProgress
	}
	r.remaining -= int64(n)
	return n, err
}

func (p *normalizer) importFailure(err error) error {
	if ctxErr := p.ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	reason := analysis.CoverageMalformed
	if errors.Is(err, reach.ErrBounds) {
		reason = analysis.CoverageLimit
	}
	p.skip(reason)
	return nil
}

func (p *normalizer) zipImport(src io.ReaderAt, size int64) error {
	container, err := zip.NewReader(src, size)
	if err != nil {
		return p.importFailure(err)
	}
	remaining := min(maxImportExpansion, size*maxImportRatio)
	for _, file := range container.File {
		if err := p.ctx.Err(); err != nil {
			return err
		}
		if file.FileInfo().IsDir() {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(file.Name), ".json") {
			p.skip(analysis.CoverageUnsupported)
			continue
		}
		cap := min(remaining, maxImportRatio*int64(file.CompressedSize64))
		if file.UncompressedSize64 > uint64(cap) {
			return p.importFailure(reach.ErrBounds)
		}
		decoder, err := file.Open()
		if err != nil {
			return p.importFailure(err)
		}
		data, err := readImport(p.ctx, decoder, int64(file.UncompressedSize64))
		closeErr := decoder.Close()
		if err != nil || closeErr != nil || uint64(len(data)) != file.UncompressedSize64 {
			return p.importFailure(errors.Join(err, closeErr))
		}
		remaining -= int64(len(data))
		if err := p.importDocument(file.Name, data); err != nil {
			return err
		}
	}
	return nil
}

func (p *normalizer) tarImport(src io.ReaderAt, size int64) error {
	container := tar.NewReader(io.NewSectionReader(src, 0, size))
	var remaining int64 = maxImportExpansion
	for {
		if err := p.ctx.Err(); err != nil {
			return err
		}
		file, err := container.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return p.importFailure(err)
		}
		if file.Typeflag == tar.TypeDir {
			continue
		}
		if file.Size < 0 || file.Size > remaining {
			return p.importFailure(reach.ErrBounds)
		}
		remaining -= file.Size
		if !strings.HasSuffix(strings.ToLower(file.Name), ".json") {
			p.skip(analysis.CoverageUnsupported)
			continue
		}
		data, err := readImport(p.ctx, container, file.Size)
		if err != nil || int64(len(data)) != file.Size {
			return p.importFailure(err)
		}
		if err := p.importDocument(file.Name, data); err != nil {
			return err
		}
	}
}

type importSpan struct {
	start, end int
}

func (p *normalizer) importDocument(member string, data []byte) error {
	if err := p.ctx.Err(); err != nil {
		return err
	}
	if !utf8.Valid(data) || !json.Valid(data) {
		return p.importFailure(reach.ErrDenied)
	}
	start := importSpace(data, 0)
	if p.input.Profile == importCloudTrail || p.input.Profile == importKubernetesAudit {
		if data[start] != '{' {
			p.skip(analysis.CoverageUnsupported)
			return nil
		}
		keys, reason := importDocumentKeys(data, start)
		if reason != "" {
			p.skip(reason)
			return nil
		}
		if p.input.Profile == importCloudTrail && len(keys) == 1 {
			if records, ok := keys["Records"]; ok {
				return p.importArray(member, data, records, false)
			}
		}
		if kind := importKeyText(data, keys["kind"]); kind == "EventList" {
			items, ok := keys["items"]
			if p.input.Profile != importKubernetesAudit || !ok || importKeyText(data, keys["apiVersion"]) != "audit.k8s.io/v1" {
				p.skip(analysis.CoverageUnsupported)
				return nil
			}
			return p.importArray(member, data, items, true)
		}
	}
	return p.importRecord(member, start, data[start:importValueEnd(data, start)], false)
}

func (p *normalizer) importArray(member string, data []byte, span importSpan, auditList bool) error {
	if data[span.start] != '[' {
		p.skip(analysis.CoverageMalformed)
		return nil
	}
	start := importSpace(data, span.start+1)
	if data[start] == ']' {
		p.gap(analysis.CoverageSourceGap)
		return nil
	}
	for {
		if err := p.ctx.Err(); err != nil {
			return err
		}
		end := importValueEnd(data, start)
		if err := p.importRecord(member, start, data[start:end], auditList); err != nil {
			return err
		}
		separator := importSpace(data, end)
		if data[separator] == ']' {
			return nil
		}
		start = importSpace(data, separator+1)
	}
}

// The whole bounded document has passed JSON syntax validation. Walk the
// outer object without decoding members or allocating for record contents.
func importDocumentKeys(data []byte, start int) (map[string]importSpan, analysis.CoverageReason) {
	fields := make(map[string]importSpan)
	for pos := importSpace(data, start+1); data[pos] != '}'; {
		keyEnd := importValueEnd(data, pos)
		if len(fields) >= maxFields || keyEnd-pos > maxStringBytes {
			return nil, analysis.CoverageLimit
		}
		var key string
		if err := json.Unmarshal(data[pos:keyEnd], &key); err != nil {
			return nil, analysis.CoverageMalformed
		}
		if _, duplicate := fields[key]; duplicate {
			return nil, analysis.CoverageMalformed
		}
		valueStart := importSpace(data, importSpace(data, keyEnd)+1)
		valueEnd := importValueEnd(data, valueStart)
		fields[key] = importSpan{valueStart, valueEnd}
		pos = importSpace(data, valueEnd)
		if data[pos] == ',' {
			pos = importSpace(data, pos+1)
		}
	}
	return fields, ""
}

func importKeyText(data []byte, span importSpan) string {
	if span.end-span.start > 128 || span.end == span.start {
		return ""
	}
	var result string
	_ = json.Unmarshal(data[span.start:span.end], &result)
	return result
}

func importSpace(data []byte, pos int) int {
	for pos < len(data) {
		switch data[pos] {
		case ' ', '\t', '\n', '\r':
			pos++
		default:
			return pos
		}
	}
	return pos
}

func importValueEnd(data []byte, start int) int {
	switch data[start] {
	case '"':
		return importStringEnd(data, start)
	case '[', '{':
		depth := 1
		for pos := start + 1; ; pos++ {
			switch data[pos] {
			case '"':
				pos = importStringEnd(data, pos) - 1
			case '[', '{':
				depth++
			case ']', '}':
				depth--
				if depth == 0 {
					return pos + 1
				}
			}
		}
	default:
		for pos := start + 1; pos < len(data); pos++ {
			switch data[pos] {
			case ',', '}', ']', ' ', '\t', '\n', '\r':
				return pos
			}
		}
		return len(data)
	}
}

func importStringEnd(data []byte, start int) int {
	for pos := start + 1; ; pos++ {
		switch data[pos] {
		case '\\':
			pos++
		case '"':
			return pos + 1
		}
	}
}

func (p *normalizer) importRecord(member string, offset int, raw []byte, auditList bool) error {
	object, reason := decodeObject(raw)
	if reason != "" {
		p.skip(reason)
		return nil
	}
	locator := offsetLocator(int64(offset))
	if member != "" {
		locator = memberLocator(member, int64(offset))
	}
	r := record{locator: locator, fields: make(map[string]string), objects: make(map[string]any)}
	switch p.input.Profile {
	case importAuth:
		// This is the current M2 known-positive schema. It has no timestamp,
		// actor or endpoint, so the approval does not create an OCSF event.
		event, outcome := importText(object, "event"), importText(object, "outcome")
		if len(object) != 2 || event != "login" || (outcome != "allowed" && outcome != "denied") {
			p.skip(analysis.CoverageUnsupported)
			return nil
		}
		r.fields["event"], r.fields["outcome"] = event, outcome
	case importGeneric:
		r.claimed = importText(object, "timestamp")
		r.basis = "native-export-time"
		r.losses = append(r.losses, analysis.CoverageUnsupported)
	case importKubernetesAudit:
		if reason := importAuditEvent(&r, object, auditList); reason != "" {
			p.skip(reason)
			return nil
		}
	case importCloudTrail:
		if reason := importCloudTrailEvent(&r, object); reason != "" {
			p.skip(reason)
			return nil
		}
	}
	r.precision = nativeTimestampPrecision(r.claimed)
	return p.emit(r)
}

func importAuditEvent(r *record, native map[string]any, auditList bool) analysis.CoverageReason {
	// An audit EventList establishes the element type. Standalone audit
	// events supply both fields themselves. Explicit conflicts still fail.
	_, explicitKind := native["kind"]
	_, explicitVersion := native["apiVersion"]
	if ((!auditList || explicitKind) && importText(native, "kind") != "Event") ||
		((!auditList || explicitVersion) && importText(native, "apiVersion") != "audit.k8s.io/v1") {
		return analysis.CoverageUnsupported
	}
	level := importText(native, "level")
	switch level {
	case "Metadata", "Request", "RequestResponse":
	default:
		return analysis.CoverageUnsupported
	}
	stage, uid := importText(native, "stage"), importText(native, "auditID")
	switch stage {
	case "RequestReceived", "ResponseStarted", "ResponseComplete", "Panic":
	default:
		return analysis.CoverageUnsupported
	}
	if uid == "" || !strings.HasPrefix(importText(native, "requestURI"), "/") {
		return analysis.CoverageMalformed
	}
	r.claimed, r.basis = importText(native, "stageTimestamp"), "kubernetes-api-audit-stage"
	requestTime := importText(native, "requestReceivedTimestamp")
	start, startErr := time.Parse(time.RFC3339Nano, requestTime)
	end, endErr := time.Parse(time.RFC3339Nano, r.claimed)
	if startErr != nil || endErr != nil || end.Before(start) {
		return analysis.CoverageMalformed
	}
	verb := importText(native, "verb")
	r.fields["audit_id"], r.fields["audit_stage"], r.fields["audit_level"] = uid, stage, level
	r.fields["request_time"], r.fields["audit_verb"] = requestTime, verb
	activity := 0
	switch verb {
	case "create":
		activity = 1
	case "get":
		activity = 2
	case "update", "patch":
		activity = 3
	case "delete", "deletecollection":
		activity = 4
	case "list":
		activity = 5
	}
	if activity == 0 {
		r.losses = append(r.losses, analysis.CoverageUnsupported)
		return ""
	}
	userInfo := winObject(native, "user")
	user := winUser(importText(userInfo, "username"), importText(userInfo, "uid"))
	sourceIPs, _ := native["sourceIPs"].([]any)
	var source map[string]any
	if len(sourceIPs) > 0 {
		// Earlier forwarded addresses can be supplied by the requester.
		source = winEndpoint(sourceIPs[len(sourceIPs)-1], nil)
	}
	operation := map[string]any{"operation": verb, "version": "audit.k8s.io/v1"}
	r.typed(6003, 6, activity, projectionField{"actor", winActor(user, nil)}, projectionField{"api", operation}, projectionField{"src_endpoint", source})
	if resource := importText(winObject(native, "objectRef"), "resource"); resource != "" {
		r.fields["audit_resource"] = resource
	}
	if stage == "ResponseStarted" || stage == "ResponseComplete" || stage == "Panic" {
		status, ok := winUint(winObject(native, "responseStatus")["code"])
		if ok && status >= 100 && status <= 599 {
			r.objects["status_code"] = strconv.FormatUint(status, 10)
			switch {
			case status >= 400:
				r.objects["status_id"] = 2
			case status >= 200 && status < 300:
				r.objects["status_id"] = 1
			}
		}
	}
	return ""
}

func importCloudTrailEvent(r *record, native map[string]any) analysis.CoverageReason {
	version := importText(native, "eventVersion")
	major, minor, found := strings.Cut(version, ".")
	revision, err := strconv.ParseUint(minor, 10, 8)
	if !found || major != "1" || err != nil || revision < 7 ||
		importText(native, "eventCategory") != "Management" || native["managementEvent"] != true ||
		importText(native, "eventType") != "AwsApiCall" {
		return analysis.CoverageUnsupported
	}
	uid := importText(native, "eventID")
	if uid == "" {
		return analysis.CoverageMalformed
	}
	r.claimed, r.basis = importText(native, "eventTime"), "cloudtrail-event-time"
	r.fields["provider_event_id"] = uid
	r.fields["native_event_version"] = version
	service, operation := importText(native, "eventSource"), importText(native, "eventName")
	r.fields["api_service"], r.fields["api_operation"] = service, operation
	activity := cloudTrailActivity(service, operation)
	if activity == 0 {
		r.losses = append(r.losses, analysis.CoverageUnsupported)
		return ""
	}
	if readOnly, ok := native["readOnly"].(bool); ok && readOnly != (activity == 2 || activity == 5) {
		return analysis.CoverageMalformed
	}
	userInfo := winObject(native, "userIdentity")
	actor := winActor(winUser(importText(userInfo, "userName"), importText(userInfo, "principalId")), nil)
	api := map[string]any{
		"operation": operation,
		"service":   map[string]any{"name": service},
	}
	var endpoint map[string]any
	ip, ipErr := netip.ParseAddr(importText(native, "sourceIPAddress"))
	if ipErr == nil && ip.Zone() == "" {
		endpoint = map[string]any{"ip": ip.String()}
	}
	r.typed(6003, 6, activity, projectionField{"actor", actor}, projectionField{"api", api}, projectionField{"src_endpoint", endpoint})
	if sourceErr := importText(native, "errorCode"); sourceErr != "" {
		r.objects["status_id"] = 2
		r.objects["status_code"] = sourceErr
	}
	return ""
}

func cloudTrailActivity(service, operation string) int {
	switch service {
	case "ec2.amazonaws.com":
		switch operation {
		case "RunInstances":
			return 1
		case "DescribeInstances":
			return 2
		case "TerminateInstances":
			return 4
		}
	case "iam.amazonaws.com":
		switch operation {
		case "CreateUser":
			return 1
		case "GetUser":
			return 2
		case "UpdateUser":
			return 3
		case "DeleteUser":
			return 4
		case "ListUsers":
			return 5
		}
	case "cloudtrail.amazonaws.com":
		switch operation {
		case "CreateTrail":
			return 1
		case "GetTrail", "DescribeTrails":
			return 2
		case "UpdateTrail":
			return 3
		case "DeleteTrail":
			return 4
		case "ListTrails":
			return 5
		}
	case "s3.amazonaws.com":
		switch operation {
		case "CreateBucket":
			return 1
		case "DeleteBucket":
			return 4
		case "ListBuckets":
			return 5
		}
	}
	return 0
}

func importText(input map[string]any, key string) string {
	text, _ := input[key].(string)
	return text
}
