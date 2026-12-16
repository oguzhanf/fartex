package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/analysis/export"
	"github.com/oguzhanf/fartex/internal/lakequery"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// EventReader reads a ledger-issued snapshot through the private query broker.
type EventReader interface {
	Search(context.Context, analysis.Snapshot, analysis.Query) (analysis.QueryPage, error)
	GetEvent(context.Context, analysis.Snapshot, string) (analysis.Event, error)
}

var _ EventReader = (*lakequery.Client)(nil)

const (
	eventReadTimeout     = 15 * time.Second
	eventExportTimeout   = 25 * time.Second
	eventProgressTimeout = 5 * time.Second
	eventCSVRowLimit     = 10_000
)

type eventSearchView struct {
	Items         []eventRecordView `json:"items"`
	NextCursor    *string           `json:"next_cursor"`
	TotalMatches  uint64            `json:"total_matches"`
	Truncated     bool              `json:"truncated"`
	Coverage      eventCoverageView `json:"coverage"`
	SnapshotID    *string           `json:"snapshot_id"`
	SnapshotToken string            `json:"snapshot_token"`
}

var eventQueryTime = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

func parseEventQuery(raw string, csv bool) (analysis.Query, error) {
	q := analysis.Query{Limit: analysis.DefaultQueryRows}
	if len(raw) > 32<<10 {
		return q, lakequery.ErrQuery
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return q, lakequery.ErrQuery
	}
	if csv {
		q.Limit = analysis.MaxQueryRows
	}
	for key, entries := range values {
		if len(entries) != 1 {
			return q, lakequery.ErrQuery
		}
		value := entries[0]
		switch key {
		case "from", "to":
			if !eventQueryTime.MatchString(value) {
				return q, lakequery.ErrQuery
			}
			at, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				return q, lakequery.ErrQuery
			}
			normalized := at.UTC()
			if key == "from" {
				q.From = &normalized
			} else {
				q.To = &normalized
			}
		case "equal_field":
			q.EqualField = value
		case "equal_value":
			q.EqualValue = value
		case "contains":
			q.Contains = value
		case "include_unknown":
			if value != "true" && value != "false" {
				return q, lakequery.ErrQuery
			}
			q.IncludeUnknown = value == "true"
		case "limit":
			limit, err := strconv.Atoi(value)
			if csv || err != nil || limit < 1 || limit > analysis.MaxQueryRows {
				return q, lakequery.ErrQuery
			}
			q.Limit = limit
		case "snapshot_token":
			if !csv || value == "" {
				return q, lakequery.ErrQuery
			}
			if len(value) > analysis.MaxQueryCursor {
				return q, lakequery.ErrStaleCursor
			}
			q.SnapshotToken = value
		case "cursor":
			if csv {
				return q, lakequery.ErrQuery
			}
			if len(value) > analysis.MaxQueryCursor {
				return q, lakequery.ErrStaleCursor
			}
			q.Cursor = value
		default:
			return q, lakequery.ErrQuery
		}
	}
	if err := q.Validate(); err != nil {
		return q, lakequery.ErrQuery
	}
	return q, nil
}

type analysisRequestScope struct {
	caseID, actorID string
	progress        analysis.Progress
}

// The restricted progress function authorizes the actor's case membership and
// scopes all visible work to the actor's live grants before returning counts.
func (s *Server) beginAnalysisRequest(w http.ResponseWriter, r *http.Request) (analysisRequestScope, bool) {
	id, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return analysisRequestScope{}, false
	}
	scope := analysisRequestScope{caseID: id, actorID: sessionFrom(r.Context()).Operator.ID}
	progress, err := s.backend.Ledger.AnalysisProgress(r.Context(), scope.caseID, scope.actorID)
	if err != nil {
		writeEventReadError(w, err, "case")
		return analysisRequestScope{}, false
	}
	scope.progress = progress
	return scope, true
}

func (s *Server) analysisSnapshot(r *http.Request, scope analysisRequestScope, q analysis.Query) (analysis.Snapshot, error) {
	pinned := q.Cursor != "" || q.SnapshotToken != ""
	if scope.progress.ScopeToken == "" {
		if pinned {
			return analysis.Snapshot{}, lakequery.ErrStaleCursor
		}
		return analysis.Snapshot{Incomplete: true}, nil
	}
	snap, err := s.backend.Ledger.QuerySnapshot(r.Context(), scope.caseID, scope.actorID, q)
	if (errors.Is(err, ledger.ErrNotFound) || err == nil && scope.progress.ScopeToken != snap.ScopeRevision) && pinned {
		return analysis.Snapshot{}, lakequery.ErrStaleCursor
	}
	if err == nil && scope.progress.ScopeToken != snap.ScopeRevision {
		return analysis.Snapshot{}, ledger.ErrNotFound
	}
	return snap, err
}

// Build the full body before the final authority check. This also prevents a
// partial or oversized response from reaching the client.
func (s *Server) writeAnalysisJSON(w http.ResponseWriter, r *http.Request, scope analysisRequestScope, snap analysis.Snapshot, body any, cursor bool) {
	encoded, err := json.Marshal(body)
	if err != nil {
		writeEventReadError(w, err, "case")
		return
	}
	if len(encoded) > analysis.MaxQueryResponse {
		writeEventReadError(w, lakequery.ErrLimit, "case")
		return
	}
	if !s.recheckAnalysisRequest(w, r, scope, snap, cursor) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(encoded)
}

func (s *Server) recheckAnalysisRequest(w http.ResponseWriter, r *http.Request, scope analysisRequestScope, snap analysis.Snapshot, cursor bool) bool {
	session, ok := s.authenticate(w, r)
	if !ok {
		return false
	}
	if session.Operator.ID != scope.actorID {
		writeEventReadError(w, ledger.ErrNotFound, "case")
		return false
	}
	ctx := r.Context()
	var err error
	if snap.ID != "" {
		err = s.backend.Ledger.RecheckQuerySnapshot(ctx, snap)
	} else {
		var latest analysis.Progress
		latest, err = s.backend.Ledger.AnalysisProgress(ctx, scope.caseID, scope.actorID)
		if err == nil && latest.ScopeToken != scope.progress.ScopeToken {
			err = ledger.ErrNotFound
		}
	}
	if err != nil {
		if cursor && errors.Is(err, ledger.ErrNotFound) {
			err = lakequery.ErrStaleCursor
		}
		writeEventReadError(w, err, "case")
	}
	return err == nil
}

func (s *Server) searchEventRecords(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), eventReadTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	scope, ok := s.beginAnalysisRequest(w, r)
	if !ok {
		return
	}
	q, err := parseEventQuery(r.URL.RawQuery, false)
	if err != nil {
		writeEventReadError(w, err, "case")
		return
	}
	snap, err := s.analysisSnapshot(r, scope, q)
	if err != nil {
		writeEventReadError(w, err, "case")
		return
	}
	q.EmptyCoverageState = analysisProgressResponse(scope.progress).State
	page, err := s.readEventPage(ctx, snap, q)
	if err != nil {
		writeEventReadError(w, err, "case")
		return
	}
	view := eventSearchView{
		Items: make([]eventRecordView, 0, len(page.Events)), NextCursor: reachString(page.NextCursor),
		TotalMatches: page.TotalMatches, Truncated: page.NextCursor != "", SnapshotToken: page.SnapshotToken,
		Coverage: eventPageCoverage(page.Coverage, page.CoverageContext), SnapshotID: reachString(page.SnapshotID),
	}
	for _, event := range page.Events {
		view.Items = append(view.Items, eventRecord(event, false))
	}
	s.writeAnalysisJSON(w, r, scope, snap, view, q.Cursor != "")
}

func (s *Server) readEventPage(ctx context.Context, snap analysis.Snapshot, q analysis.Query) (analysis.QueryPage, error) {
	pinned := q.Cursor != "" || q.SnapshotToken != ""
	if !pinned && len(snap.Generations) == 0 && (snap.ID == "" || s.backend.EventReader == nil) {
		return analysis.QueryPage{SnapshotID: snap.ID, Coverage: analysis.Coverage{Unknown: true},
			CoverageContext: snap.CoverageContext(q.EmptyCoverageState)}, nil
	}
	if s.backend.EventReader == nil {
		return analysis.QueryPage{}, lakequery.ErrUnavailable
	}
	page, err := s.backend.EventReader.Search(ctx, snap, q)
	if err != nil {
		return analysis.QueryPage{}, err
	}
	if q.SnapshotToken != "" && q.SnapshotToken != page.SnapshotToken {
		return analysis.QueryPage{}, lakequery.ErrStaleCursor
	}
	if len(page.Events) > q.Limit || len(page.NextCursor) > analysis.MaxQueryCursor || len(page.SnapshotToken) > analysis.MaxQueryCursor ||
		page.NextCursor != "" && (len(page.Events) == 0 || page.NextCursor == q.Cursor) ||
		!validEventRecordID(page.SnapshotID) || !pinned && page.SnapshotID != snap.ID {
		return analysis.QueryPage{}, lakequery.ErrUnavailable
	}
	for _, event := range page.Events {
		if !authorizedEvent(snap, event) {
			return analysis.QueryPage{}, lakequery.ErrForbidden
		}
	}
	return page, nil
}

func (s *Server) getEventRecord(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), eventReadTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	scope, ok := s.beginAnalysisRequest(w, r)
	if !ok {
		return
	}
	id := r.PathValue("event")
	if !validEventRecordID(id) {
		writeNotFound(w, "event record")
		return
	}
	snap, err := s.analysisSnapshot(r, scope, analysis.Query{})
	if err != nil || snap.ID == "" {
		if err == nil {
			err = ledger.ErrNotFound
		}
		writeEventReadError(w, err, "event record")
		return
	}
	if len(snap.Generations) == 0 {
		if s.recheckAnalysisRequest(w, r, scope, snap, false) {
			writeError(w, http.StatusConflict, "coverage_unknown", "Current event coverage cannot determine whether this record is present.")
		}
		return
	}
	if s.backend.EventReader == nil {
		writeEventReadError(w, lakequery.ErrUnavailable, "event record")
		return
	}
	event, err := s.backend.EventReader.GetEvent(ctx, snap, id)
	if err != nil {
		if errors.Is(err, lakequery.ErrForbidden) &&
			eventCoverage(snap.Coverage, snap, scope.progress).State != "complete" {
			if s.recheckAnalysisRequest(w, r, scope, snap, false) {
				writeError(w, http.StatusConflict, "coverage_unknown", "Current event coverage cannot determine whether this record is present.")
			}
			return
		}
		writeEventReadError(w, err, "event record")
		return
	}
	if event.ID != id || !authorizedEvent(snap, event) {
		writeNotFound(w, "event record")
		return
	}
	s.writeAnalysisJSON(w, r, scope, snap, eventRecord(event, true), false)
}

func (s *Server) getAnalysisProgress(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), eventProgressTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	scope, ok := s.beginAnalysisRequest(w, r)
	if !ok {
		return
	}
	view := analysisProgressResponse(scope.progress)
	var snap analysis.Snapshot
	if view.State == "complete" {
		var err error
		snap, err = s.analysisSnapshot(r, scope, analysis.Query{})
		switch {
		case errors.Is(err, lakequery.ErrLimit):
			view.State, view.Reason = "partial", reachString("coverage_limit")
		case err != nil:
			writeEventReadError(w, err, "case")
			return
		case len(snap.Generations) == 0:
			view.State, view.Reason = "pending", reachString("no_coverage")
		case eventCoverage(snap.Coverage, snap, scope.progress).State == "partial":
			view.State, view.Reason = "partial", reachString("coverage_gap")
		}
	}
	s.writeAnalysisJSON(w, r, scope, snap, view, false)
}

func (s *Server) exportEventRecords(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), eventExportTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	scope, ok := s.beginAnalysisRequest(w, r)
	if !ok {
		return
	}
	q, err := parseEventQuery(r.URL.RawQuery, true)
	if err != nil {
		writeEventReadError(w, err, "case")
		return
	}
	snap, err := s.analysisSnapshot(r, scope, q)
	if err != nil {
		writeEventReadError(w, err, "case")
		return
	}
	var buf bytes.Buffer
	var page analysis.QueryPage
	var coverage eventCoverageView
	var rows int
	pinned := q.SnapshotToken != ""
	q.EmptyCoverageState = analysisProgressResponse(scope.progress).State
	seenCursors := map[string]bool{}
	next := func(ctx context.Context) ([]string, error) {
		if len(page.Events) == 0 {
			if len(seenCursors) != 0 && page.NextCursor == "" {
				return nil, io.EOF
			}
			if rows == eventCSVRowLimit {
				return nil, export.ErrLimit
			}
			q.Cursor = page.NextCursor
			if seenCursors[q.Cursor] {
				return nil, lakequery.ErrStaleCursor
			}
			seenCursors[q.Cursor] = true
			result, err := s.readEventPage(ctx, snap, q)
			if err != nil {
				return nil, err
			}
			if q.Cursor == "" {
				q.SnapshotToken = ""
				coverage = eventPageCoverage(result.Coverage, result.CoverageContext)
			} else if result.SnapshotID != page.SnapshotID || result.SnapshotToken != page.SnapshotToken {
				return nil, lakequery.ErrStaleCursor
			} else {
				current := eventPageCoverage(result.Coverage, result.CoverageContext)
				coverage.Unknown = coverage.Unknown || current.Unknown
				if current.State == "unavailable" || coverage.State == "complete" {
					coverage.State = current.State
				}
			}
			page = result
			if len(page.Events) == 0 {
				return nil, io.EOF
			}
		}
		event := page.Events[0]
		page.Events = page.Events[1:]
		rows++
		return eventCSVRow(event), nil
	}
	if err := export.WriteCSV(ctx, &buf, eventCSVColumns, next, eventCSVRowLimit); err != nil {
		writeEventReadError(w, err, "case")
		return
	}
	if !s.recheckAnalysisRequest(w, r, scope, snap, pinned) {
		return
	}
	header := w.Header()
	header.Set("X-Fartex-Coverage", coverage.State)
	header.Set("X-Fartex-Coverage-Unknown", strconv.FormatBool(coverage.Unknown))
	setTypedAttachmentHeaders(header, "text/csv; charset=utf-8", "event-records.csv", int64(buf.Len()))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func writeEventReadError(w http.ResponseWriter, err error, object string) {
	switch {
	case errors.Is(err, lakequery.ErrStaleCursor):
		writeError(w, http.StatusConflict, "stale_cursor", "This event page has expired. Start again without the cursor.")
	case errors.Is(err, ledger.ErrNotFound), errors.Is(err, lakequery.ErrForbidden):
		writeNotFound(w, object)
	case errors.Is(err, lakequery.ErrQuery):
		writeError(w, http.StatusBadRequest, "invalid_query", "Check the event filters and use a page limit between 1 and 200.")
	case errors.Is(err, lakequery.ErrCapacity):
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusTooManyRequests, "query_capacity", "Event query capacity reached. Wait before trying again.")
	case errors.Is(err, lakequery.ErrLimit), errors.Is(err, export.ErrLimit):
		writeError(w, http.StatusUnprocessableEntity, "filter_too_wide", "Narrow the event filters and try again.")
	default:
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusServiceUnavailable, "query_unavailable", "Event analysis is temporarily unavailable. Try again shortly.")
	}
}
