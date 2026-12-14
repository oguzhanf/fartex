package api

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/safetext"
)

type detectionPageView struct {
	Items      []detectionOccurrenceView `json:"items"`
	NextCursor *string                   `json:"next_cursor"`
	Truncated  bool                      `json:"truncated"`
}

type detectionOccurrenceView struct {
	OccurrenceID      string                 `json:"occurrence_id"`
	FindingID         string                 `json:"finding_id"`
	Receipts          []detectionReceiptView `json:"receipts"`
	ReceiptsTruncated bool                   `json:"receipts_truncated"`
}

type detectionReceiptView struct {
	Engine              string                `json:"engine"`
	EngineVersion       string                `json:"engine_version"`
	RuleID              string                `json:"rule_id"`
	RuleVersion         string                `json:"rule_version"`
	RuleDigest          string                `json:"rule_digest"`
	PackDigest          string                `json:"pack_digest"`
	CanonicalDetectorID string                `json:"canonical_detector_id"`
	Authors             []safetext.Text       `json:"authors"`
	EventID             string                `json:"event_id"`
	Ref                 eventReferenceView    `json:"ref"`
	ParserVersion       string                `json:"parser_version"`
	SchemaVersion       string                `json:"schema_version"`
	MappingVersion      string                `json:"mapping_version"`
	GenerationID        string                `json:"generation_id"`
	SegmentID           string                `json:"segment_id"`
	CompilerVersion     string                `json:"compiler_version"`
	FieldMapVersion     string                `json:"field_map_version"`
	FileOffsets         []detectionOffsetView `json:"file_offsets"`
}

type detectionOffsetView struct {
	Offset int64 `json:"offset"`
	Length int64 `json:"length"`
}

func detectionReceipt(m analysis.FindingMatch) detectionReceiptView {
	ref := m.Ref
	view := detectionReceiptView{
		Engine: m.Engine, EngineVersion: m.EngineVersion, RuleID: m.RuleID, RuleVersion: m.RuleVersion,
		RuleDigest: m.RuleDigest, PackDigest: m.PackDigest, CanonicalDetectorID: m.CanonicalDetectorID,
		Authors: make([]safetext.Text, 0, len(m.Authors)), EventID: m.EventID,
		Ref:           eventReferenceView{ref.CaseID, ref.EvidenceID, ref.SHA256, ref.Size, ref.Format, ref.Locator},
		ParserVersion: m.ParserVersion, SchemaVersion: m.SchemaVersion, MappingVersion: m.MappingVersion,
		GenerationID: m.GenerationID, SegmentID: m.SegmentID, CompilerVersion: m.CompilerVersion,
		FieldMapVersion: m.FieldMapVersion, FileOffsets: make([]detectionOffsetView, 0, len(m.FileOffsets)),
	}
	for _, author := range m.Authors {
		view.Authors = append(view.Authors, projectEventText(author, 256))
	}
	for _, pos := range m.FileOffsets {
		view.FileOffsets = append(view.FileOffsets, detectionOffsetView{pos.Offset, pos.Length})
	}
	return view
}

type detectionQuery struct {
	evidenceID string
	after      int64
	limit      int
}

func parseDetectionQuery(raw string) (detectionQuery, bool) {
	q := detectionQuery{limit: 50}
	if len(raw) > 512 {
		return q, false
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return q, false
	}
	for key, entries := range values {
		if len(entries) != 1 {
			return q, false
		}
		value := entries[0]
		switch key {
		case "evidence_id":
			if !ledger.ValidID(value) {
				return q, false
			}
			q.evidenceID = value
		case "limit":
			q.limit, err = strconv.Atoi(value)
			if err != nil || q.limit < 1 || q.limit > 100 {
				return q, false
			}
		case "cursor":
			q.after, err = strconv.ParseInt(value, 10, 64)
			if err != nil || q.after < 1 || strconv.FormatInt(q.after, 10) != value {
				return q, false
			}
		default:
			return q, false
		}
	}
	return q, true
}

func (s *Server) getAnalysisDetections(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), eventProgressTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	scope, ok := s.beginAnalysisRequest(w, r)
	if !ok {
		return
	}
	q, ok := parseDetectionQuery(r.URL.RawQuery)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_query", "Check the evidence ID and detection cursor and use a page limit between 1 and 100.")
		return
	}
	db := s.backend.Ledger
	var links []ledger.CaseLakeOccurrence
	var next int64
	var err error
	if q.evidenceID == "" {
		links, next, err = db.FindCaseLakeOccurrences(ctx, scope.caseID, scope.actorID, q.after, q.limit)
	} else {
		var sourceLinks []ledger.LakeOccurrenceLink
		sourceLinks, next, err = db.FindLakeOccurrences(ctx, scope.caseID, q.evidenceID, scope.actorID, q.after, q.limit)
		for _, link := range sourceLinks {
			links = append(links, ledger.CaseLakeOccurrence{LakeOccurrenceLink: link, EvidenceID: q.evidenceID})
		}
	}
	if err != nil {
		writeEventReadError(w, err, "case")
		return
	}
	page := detectionPageView{Items: make([]detectionOccurrenceView, 0, len(links)), Truncated: next != 0}
	if next != 0 {
		page.NextCursor = reachString(strconv.FormatInt(next, 10))
	}
	for _, link := range links {
		receipts, err := db.ReadLakeMatchReceipts(ctx, scope.caseID, link.EvidenceID, scope.actorID, link.OccurrenceID)
		if err != nil {
			writeEventReadError(w, err, "case")
			return
		}
		const maxReceipts = 8
		item := detectionOccurrenceView{
			OccurrenceID: strconv.FormatInt(link.OccurrenceID, 10), FindingID: link.FindingID,
			ReceiptsTruncated: len(receipts) > maxReceipts,
		}
		for _, receipt := range receipts[:min(len(receipts), maxReceipts)] {
			if receipt.OccurrenceID != link.OccurrenceID || receipt.Ref.CaseID != scope.caseID || receipt.Ref.EvidenceID != link.EvidenceID ||
				receipt.EventID != analysis.EventID(receipt.Ref) || receipt.FindingMatch.Validate() != nil {
				writeNotFound(w, "case")
				return
			}
			item.Receipts = append(item.Receipts, detectionReceipt(receipt.FindingMatch))
		}
		page.Items = append(page.Items, item)
	}
	s.writeAnalysisJSON(w, r, scope, analysis.Snapshot{}, page, false)
}
