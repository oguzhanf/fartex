package api

import (
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/safetext"
)

type eventRecordView struct {
	ID             string                   `json:"id"`
	SourceID       safetext.Text            `json:"source_id"`
	ParserVersion  string                   `json:"parser_version"`
	SchemaVersion  string                   `json:"schema_version"`
	MappingVersion string                   `json:"mapping_version"`
	ClassUID       int32                    `json:"class_uid"`
	Ref            eventReferenceView       `json:"ref"`
	Time           eventClockView           `json:"time"`
	Fields         map[string]safetext.Text `json:"fields"`
	OtherFields    []eventFieldView         `json:"other_fields,omitempty"`
	FieldsClipped  bool                     `json:"fields_truncated"`
	OCSF           *safetext.Text           `json:"ocsf,omitempty"`
}

type eventReferenceView struct {
	CaseID     string `json:"case_id"`
	EvidenceID string `json:"evidence_id"`
	SHA256     string `json:"sha256"`
	Size       int64  `json:"size"`
	Format     string `json:"format"`
	Locator    string `json:"locator"`
}

type eventClockView struct {
	Claimed     safetext.Text `json:"claimed"`
	Zone        safetext.Text `json:"zone"`
	Basis       safetext.Text `json:"basis"`
	BestUTC     *time.Time    `json:"best_utc"`
	EarliestUTC *time.Time    `json:"earliest_utc"`
	LatestUTC   *time.Time    `json:"latest_utc"`
	ObservedAt  *time.Time    `json:"observed_at"`
	IngestedAt  *time.Time    `json:"ingested_at"`
	PrecisionNS int64         `json:"precision_ns"`
	Unknown     bool          `json:"unknown"`
}

type eventFieldView struct {
	Name  safetext.Text `json:"name"`
	Value safetext.Text `json:"value"`
}

// The fixed list fields support rendering and filtering. Detail can also
// display a bounded set of other names without making them JSON keys.
var eventListFields = []string{
	"message", "host", "hostname", "host_name", "channel", "event_code", "record_id",
	"user_name", "process_name", "service_name", "status", "event", "time_lane", "resource_type",
}

func projectEventText(value string, limit int) safetext.Text {
	shown, _ := safetext.Project(value, limit, limit*4)
	return shown
}

func eventRecord(event analysis.Event, detail bool) eventRecordView {
	limit := 256
	if detail {
		limit = 4096
	}
	project := func(value string) safetext.Text { return projectEventText(value, limit) }
	ref := event.Ref
	clock := event.Time
	view := eventRecordView{
		ID: event.ID, SourceID: project(event.SourceID), ParserVersion: event.ParserVersion,
		SchemaVersion: event.SchemaVersion, MappingVersion: event.MappingVersion, ClassUID: event.ClassUID,
		Ref: eventReferenceView{ref.CaseID, ref.EvidenceID, ref.SHA256, ref.Size, ref.Format, ref.Locator},
		Time: eventClockView{
			Claimed: project(clock.Claimed), Zone: project(clock.Zone), Basis: project(clock.Basis),
			BestUTC: analysisUTC(clock.BestUTC), EarliestUTC: analysisUTC(clock.EarliestUTC), LatestUTC: analysisUTC(clock.LatestUTC),
			ObservedAt: analysisUTC(&clock.ObservedAt), IngestedAt: analysisUTC(&clock.IngestedAt),
			PrecisionNS: int64(clock.Precision), Unknown: clock.EarliestUTC == nil || clock.LatestUTC == nil,
		},
		Fields: make(map[string]safetext.Text),
	}
	for _, key := range eventListFields {
		if value, found := event.Fields[key]; found {
			view.Fields[key] = project(value)
		}
	}
	// Bound traversal as well as projection. The query adapter bounds the
	// encoded event before it reaches this display boundary.
	if detail && len(event.Fields) <= 128 {
		keys := make([]string, 0, len(event.Fields)-len(view.Fields))
		for key := range event.Fields {
			if _, found := view.Fields[key]; !found {
				keys = append(keys, key)
			}
		}
		slices.Sort(keys)
		for _, key := range keys[:min(len(keys), 32)] {
			view.OtherFields = append(view.OtherFields, eventFieldView{projectEventText(key, 256), project(event.Fields[key])})
		}
	}
	view.FieldsClipped = len(view.Fields)+len(view.OtherFields) < len(event.Fields)
	if detail && len(event.OCSF) != 0 {
		shown := project(string(event.OCSF))
		view.OCSF = &shown
	}
	return view
}

func authorizedEvent(snap analysis.Snapshot, event analysis.Event) bool {
	ref := event.Ref
	if ref.CaseID != snap.CaseID || !ledger.ValidID(ref.EvidenceID) || event.Validate() != nil {
		return false
	}
	return slices.ContainsFunc(snap.Segments, func(seg analysis.Segment) bool {
		return seg.EvidenceID == ref.EvidenceID && seg.SourceSHA256 == ref.SHA256 &&
			seg.SourceSize == ref.Size && seg.SourceFormat == ref.Format && seg.ParserVersion == event.ParserVersion &&
			seg.SchemaVersion == event.SchemaVersion && seg.MappingVersion == event.MappingVersion &&
			analysis.CompareLocators(ref.Locator, seg.FirstLocator) >= 0 &&
			analysis.CompareLocators(ref.Locator, seg.LastLocator) <= 0
	})
}

func analysisUTC(at *time.Time) *time.Time {
	if at == nil || at.IsZero() {
		return nil
	}
	utc := at.UTC()
	return &utc
}

func csvTime(at *time.Time) string {
	if value := analysisUTC(at); value != nil {
		return value.Format(time.RFC3339Nano)
	}
	return ""
}

var eventCSVColumns = []string{
	"event_id", "source_id", "evidence_id", "sha256", "source_format", "locator",
	"best_utc", "earliest_utc", "latest_utc", "claimed", "zone", "basis", "class_uid", "message",
}

func eventCSVRow(event analysis.Event) []string {
	return []string{
		event.ID, event.SourceID, event.Ref.EvidenceID, event.Ref.SHA256, event.Ref.Format, event.Ref.Locator,
		csvTime(event.Time.BestUTC), csvTime(event.Time.EarliestUTC), csvTime(event.Time.LatestUTC),
		event.Time.Claimed, event.Time.Zone, event.Time.Basis,
		strconv.FormatInt(int64(event.ClassUID), 10), event.Fields["message"],
	}
}

type analysisProgressView struct {
	State           string     `json:"state"`
	Pending         int64      `json:"pending"`
	Deferred        int64      `json:"deferred"`
	Active          int64      `json:"active"`
	Failed          int64      `json:"failed"`
	Covered         int64      `json:"covered"`
	OldestPendingAt *time.Time `json:"oldest_pending_at"`
	LastCoveredAt   *time.Time `json:"last_covered_at"`
	Reason          *string    `json:"reason"`
}

func analysisProgressResponse(p analysis.Progress) analysisProgressView {
	state, reason := "complete", ""
	switch {
	case p.Stale:
		state, reason = "unavailable", "progress_unavailable"
	case p.Covered > 0 && (p.Pending > 0 || p.Deferred > 0 || p.Active > 0 || p.Failed > 0):
		state = "partial"
	case p.Pending > 0 || p.Deferred > 0 || p.Active > 0:
		state = "pending"
	case p.Failed > 0:
		state = "unavailable"
	case p.Covered == 0:
		state, reason = "pending", "no_coverage"
	}
	for _, candidate := range []string{
		"storage_pressure", "resource_limit", "source_unavailable", "worker_lost",
		"attempts_exhausted", "processing_failed", "unsupported", "queue_capacity", "scope_changed",
	} {
		if slices.Contains(p.Reasons, candidate) {
			reason = candidate
			break
		}
	}
	return analysisProgressView{
		State: state, Pending: p.Pending, Deferred: p.Deferred, Active: p.Active, Failed: p.Failed, Covered: p.Covered,
		OldestPendingAt: p.OldestPendingAt, LastCoveredAt: p.LastCoveredAt, Reason: reachString(reason),
	}
}

type eventCoverageView struct {
	State               string               `json:"state"`
	Unknown             bool                 `json:"unknown"`
	Parsed              uint64               `json:"parsed"`
	Fallback            uint64               `json:"fallback"`
	Skipped             uint64               `json:"skipped"`
	VerifiedRanges      []eventCoverageRange `json:"verified_ranges"`
	VerifiedRangesTotal int                  `json:"verified_ranges_total"`
	ReasonCodes         []string             `json:"reason_codes"`
	ReasonCodesTotal    int                  `json:"reason_codes_total"`
	Truncated           bool                 `json:"truncated"`
}

type eventCoverageRange struct {
	FromUTC time.Time `json:"from_utc"`
	ToUTC   time.Time `json:"to_utc"`
}

var eventCoverageReason = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

func eventCoverage(coverage analysis.Coverage, snap analysis.Snapshot, progress analysis.Progress) eventCoverageView {
	return eventPageCoverage(coverage, snap.CoverageContext(analysisProgressResponse(progress).State))
}

func eventPageCoverage(coverage analysis.Coverage, context analysis.QueryCoverageContext) eventCoverageView {
	view := eventCoverageView{
		State: "complete", Parsed: coverage.Parsed, Fallback: coverage.Fallback, Skipped: coverage.Skipped,
		Unknown:             coverage.Unknown || context.Incomplete,
		VerifiedRanges:      make([]eventCoverageRange, 0, min(len(coverage.VerifiedRanges), 1024)),
		VerifiedRangesTotal: len(coverage.VerifiedRanges),
		ReasonCodes:         make([]string, 0, min(len(coverage.ReasonCodes), 32)),
		ReasonCodesTotal:    len(coverage.ReasonCodes),
	}
	for _, scope := range coverage.VerifiedRanges[:min(len(coverage.VerifiedRanges), 1024)] {
		view.VerifiedRanges = append(view.VerifiedRanges, eventCoverageRange{scope.FromUTC.UTC(), scope.ToUTC.UTC()})
	}
	for _, reason := range coverage.ReasonCodes[:min(len(coverage.ReasonCodes), 32)] {
		if eventCoverageReason.MatchString(string(reason)) {
			view.ReasonCodes = append(view.ReasonCodes, string(reason))
		}
	}
	view.Truncated = view.VerifiedRangesTotal > len(view.VerifiedRanges) || view.ReasonCodesTotal > len(view.ReasonCodes)
	switch {
	case context.EmptyState != "":
		view.State = context.EmptyState
		view.Unknown = true
	case view.Unknown || context.Partial || coverage.Fallback > 0 || coverage.Skipped > 0 || len(view.ReasonCodes) != 0:
		view.State = "partial"
	}
	return view
}

func validEventRecordID(id string) bool { return evidence.ValidHash(id) }
