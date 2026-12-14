package ocsf

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/analysis"
)

const (
	kubeWorkloadProfile = "brokered:kubernetes-workloads"
	kubeMaxNativeBytes  = 128 << 10 // The collection profile's pod-log bound.
)

var kubeIdentity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

type kubeEnvelope struct {
	fields     map[string]string
	start, end time.Time
	native     []byte
}

func parseKubernetes(p *normalizer, src io.ReaderAt, size int64) error {
	if p.input.Profile != kubeWorkloadProfile {
		p.skip(analysis.CoverageUnsupported)
		return nil
	}
	if size > maxRecordBytes {
		p.skip(analysis.CoverageLimit)
		return nil
	}
	raw := make([]byte, int(size))
	if _, err := io.ReadFull(io.NewSectionReader(src, 0, size), raw); err != nil {
		p.skip(analysis.CoverageMalformed)
		return nil
	}
	object, reason := decodeObjectWithNativeBytes(raw, base64.StdEncoding.EncodedLen(kubeMaxNativeBytes))
	if reason != "" {
		p.skip(reason)
		return nil
	}
	env, reason := readKubeEnvelope(object, p.input.SourceID)
	if reason != "" {
		p.skip(reason)
		return nil
	}
	// The M2 workload acquisition has no control-plane audit capability.
	p.gap(analysis.CoverageSourceGap)
	switch env.fields["kubernetes_kind"] {
	case "event":
		return p.emitKubeEvent(env)
	case "pod-log":
		return p.emitKubeLogs(env)
	case "pod-metadata":
		env.fields["time_lane"] = "observation"
		claim := kubeString(kubeObject(object, "covered_window"), "start")
		return p.emit(record{locator: offsetLocator(0), claimed: claim, basis: "collection_observation", precision: kubePrecision(claim), fields: env.fields})
	default:
		p.skip(analysis.CoverageUnsupported)
		return nil
	}
}

func readKubeEnvelope(object map[string]any, source string) (kubeEnvelope, analysis.CoverageReason) {
	if kubeString(object, "format") != "fartex/kubernetes-evidence/v1" {
		return kubeEnvelope{}, analysis.CoverageUnsupported
	}
	fields := make(map[string]string)
	for _, key := range []string{"cluster", "namespace", "namespace_uid", "pod", "pod_uid", "object_uid"} {
		value := kubeString(object, key)
		if key == "pod" {
			if !kubeName(value) {
				return kubeEnvelope{}, analysis.CoverageMalformed
			}
		} else if !kubeIdentity.MatchString(value) {
			return kubeEnvelope{}, analysis.CoverageMalformed
		}
		fields[key] = value
	}
	if fields["cluster"] != source || kubeString(object, "control_plane_audit") != "unavailable" {
		return kubeEnvelope{}, analysis.CoverageMalformed
	}
	fields["control_plane_audit"] = "unavailable"
	container := kubeString(object, "container")
	if container != "" && !kubeName(container) {
		return kubeEnvelope{}, analysis.CoverageMalformed
	}
	fields["container"] = container
	for _, key := range []string{"image", "image_id", "container_id", "pod_created_at"} {
		if value := kubeString(object, key); value != "" {
			fields[key] = value
		}
	}
	requestedStart, requestedEnd := kubeWindow(kubeObject(object, "requested_window"))
	start, end := kubeWindow(kubeObject(object, "covered_window"))
	if requestedStart.IsZero() || start.IsZero() || !requestedStart.Before(requestedEnd) || !start.Before(end) || start.Before(requestedStart) || end.After(requestedEnd) {
		return kubeEnvelope{}, analysis.CoverageMalformed
	}
	fields["observed_from"] = start.Format(time.RFC3339Nano)
	fields["observed_through_exclusive"] = end.Format(time.RFC3339Nano)
	fields["kubernetes_kind"] = kubeString(object, "kind")
	native := kubeString(object, "native_bytes")
	switch fields["kubernetes_kind"] {
	case "pod-metadata", "pod-log":
		if fields["object_uid"] != fields["pod_uid"] || container == "" {
			return kubeEnvelope{}, analysis.CoverageMalformed
		}
	case "event":
	default:
		return kubeEnvelope{}, analysis.CoverageUnsupported
	}
	if fields["kubernetes_kind"] == "pod-metadata" {
		if native != "" {
			return kubeEnvelope{}, analysis.CoverageMalformed
		}
	} else if native == "" || strings.ContainsAny(native, "\r\n") {
		return kubeEnvelope{}, analysis.CoverageMalformed
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(native)
	if err != nil {
		return kubeEnvelope{}, analysis.CoverageMalformed
	}
	if len(decoded) > kubeMaxNativeBytes {
		return kubeEnvelope{}, analysis.CoverageLimit
	}
	return kubeEnvelope{fields: fields, native: decoded, start: start, end: end}, ""
}

func kubeName(value string) bool {
	if value == "" || len(value) > 253 {
		return false
	}
	for label := range strings.SplitSeq(value, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, character := range label {
			if (character < 'a' || character > 'z') && (character < '0' || character > '9') && character != '-' {
				return false
			}
		}
	}
	return true
}

func kubeString(object map[string]any, key string) string {
	value, _ := object[key].(string)
	return value
}

func kubeObject(object map[string]any, key string) map[string]any {
	value, _ := object[key].(map[string]any)
	return value
}

func kubeWindow(object map[string]any) (time.Time, time.Time) {
	return kubeTime(kubeString(object, "start")), kubeTime(kubeString(object, "end"))
}

func kubeTime(claimed string) time.Time {
	// Collector timestamps are explicit-offset RFC 3339. No default zone is
	// supplied, so a local or unknown-offset clock cannot attest a window.
	value := analysis.ResolveTime(analysis.TimeInput{Claimed: claimed, Basis: "kubernetes_timestamp"})
	if value.BestUTC == nil {
		return time.Time{}
	}
	return *value.BestUTC
}

func kubePrecision(stamp string) time.Duration {
	precision := time.Second
	if _, fraction, found := strings.Cut(stamp, "."); found {
		for _, ch := range fraction {
			if ch < '0' || ch > '9' {
				break
			}
			precision /= 10
		}
	}
	return precision
}

func (e kubeEnvelope) contains(t time.Time) bool {
	return !t.IsZero() && !t.Before(e.start) && t.Before(e.end)
}

func (p *normalizer) emitKubeEvent(env kubeEnvelope) error {
	object, reason := decodeObject(env.native)
	if reason != "" {
		p.skip(reason)
		return nil
	}
	// Type metadata can be absent on individual objects returned by LIST. The
	// authenticated acquisition has already bound the API group and object kind.
	if !optionalKubeType(object, "kind", "Event") || !optionalKubeType(object, "apiVersion", "events.k8s.io/v1") {
		p.skip(analysis.CoverageMalformed)
		return nil
	}
	metadata, regarding := kubeObject(object, "metadata"), kubeObject(object, "regarding")
	f := env.fields
	if kubeString(metadata, "uid") != f["object_uid"] || kubeString(metadata, "namespace") != f["namespace"] ||
		kubeString(metadata, "resourceVersion") == "" || kubeString(regarding, "kind") != "Pod" ||
		kubeString(regarding, "namespace") != f["namespace"] || kubeString(regarding, "name") != f["pod"] ||
		kubeString(regarding, "uid") != f["pod_uid"] {
		p.skip(analysis.CoverageMalformed)
		return nil
	}
	path := kubeString(regarding, "fieldPath")
	container := f["container"]
	if (container == "" && path != "") || (container != "" && path != "spec.containers{"+container+"}") {
		p.skip(analysis.CoverageMalformed)
		return nil
	}
	series := kubeObject(object, "series")
	if object["series"] != nil && series == nil {
		p.skip(analysis.CoverageMalformed)
		return nil
	}
	var first, last time.Time
	var firstClaim, lastClaim string
	for _, stamp := range []string{kubeString(object, "eventTime"), kubeString(object, "deprecatedFirstTimestamp"), kubeString(object, "deprecatedLastTimestamp"), kubeString(series, "lastObservedTime")} {
		if stamp == "" || stamp == "0001-01-01T00:00:00Z" {
			continue
		}
		t := kubeTime(stamp)
		if !env.contains(t) {
			p.skip(analysis.CoverageMalformed)
			return nil
		}
		if first.IsZero() || t.Before(first) {
			first, firstClaim = t, stamp
		}
		if t.After(last) {
			last, lastClaim = t, stamp
		}
	}
	if first.IsZero() {
		p.skip(analysis.CoverageMalformed)
		return nil
	}
	f["event_uid"], f["resource_version"], f["regarding_uid"] = f["object_uid"], kubeString(metadata, "resourceVersion"), f["pod_uid"]
	f["first_observed_time"], f["last_observed_time"] = firstClaim, lastClaim
	f["event_reason"], f["reporting_controller"] = kubeString(object, "reason"), kubeString(object, "reportingController")
	if rawCount, present := series["count"]; present {
		value, ok := rawCount.(json.Number)
		if !ok {
			p.skip(analysis.CoverageMalformed)
			return nil
		}
		count, err := strconv.ParseInt(value.String(), 10, 32)
		if err != nil || count < 0 {
			p.skip(analysis.CoverageMalformed)
			return nil
		}
		f["series_count"] = value.String()
	}
	if note := kubeString(object, "note"); note != "" {
		f["note"] = note
	}
	r := record{locator: memberLocator("native_bytes", 0), claimed: firstClaim, basis: "kubernetes_event", precision: kubePrecision(firstClaim), fields: f,
		objects: make(map[string]any), losses: []analysis.CoverageReason{analysis.CoveragePolicy}}
	if container != "" && f["event_reason"] == "Started" && kubeString(object, "type") == "Normal" &&
		(f["reporting_controller"] == "kubelet" || f["reporting_controller"] == "kubernetes.io/kubelet") {
		r.class, r.category, r.activity = 6002, 6, 3
		r.objects["application"] = map[string]any{"name": container, "type": "Kubernetes container"}
	} else {
		r.losses = append(r.losses, analysis.CoverageUnsupported)
	}
	if first.Before(last) {
		for key, claim := range map[string]string{"start_time": firstClaim, "end_time": lastClaim} {
			clock := p.input.Clock
			clock.Claimed, clock.Basis = claim, r.basis
			if value := analysis.ResolveTime(clock).BestUTC; value != nil {
				r.objects[key] = value.UnixMilli()
			}
		}
	}
	return p.emit(r)
}

func optionalKubeType(object map[string]any, key, expected string) bool {
	value, present := object[key]
	return !present || value == expected
}

func (p *normalizer) emitKubeLogs(env kubeEnvelope) error {
	var offset int64
	for remaining := env.native; len(remaining) != 0; {
		if err := p.ctx.Err(); err != nil {
			return err
		}
		line, rest, complete := bytes.Cut(remaining, []byte{'\n'})
		if !complete {
			p.skip(analysis.CoverageMalformed)
			return nil
		}
		start := offset
		remaining, offset = rest, offset+int64(len(line))+1
		stamp, message, found := bytes.Cut(line, []byte{' '})
		if len(line) > maxRecordBytes || len(message) > maxStringBytes || len(stamp) > maxStringBytes {
			p.skip(analysis.CoverageLimit)
			continue
		}
		claimed := string(stamp)
		if !found || !utf8.Valid(message) || !env.contains(kubeTime(claimed)) {
			p.skip(analysis.CoverageMalformed)
			continue
		}
		fields := make(map[string]string, len(env.fields)+1)
		for k, v := range env.fields {
			fields[k] = v
		}
		r := record{locator: memberLocator("native_bytes", start), claimed: claimed, basis: "pod_log_timestamp", precision: kubePrecision(claimed), fields: fields,
			objects: make(map[string]any)}
		trimmed := bytes.TrimSpace(message)
		if len(trimmed) != 0 && trimmed[0] == '{' {
			object, reason := decodeObject(trimmed)
			if reason != "" {
				p.skip(reason)
				continue
			}
			if kubeString(object, "format") == "fartex/application-log/v1" && kubeString(object, "level") == "error" {
				if text := kubeString(object, "message"); text != "" {
					r.class, r.category, r.activity = 6008, 6, 1
					fields["message"], r.objects["message"] = text, text
				} else {
					p.skip(analysis.CoverageMalformed)
					continue
				}
			}
			r.losses = append(r.losses, analysis.CoveragePolicy)
		} else if len(message) != 0 {
			fields["message"], r.objects["message"] = string(message), string(message)
		}
		if err := p.emit(r); err != nil {
			return err
		}
	}
	return nil
}
