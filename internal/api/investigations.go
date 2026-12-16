package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/safetext"
)

var (
	investigationsPageSize     = 50
	stepsPageSize              = 50
	investigationNotesPageSize = 50
)

const (
	maxRunDetailNotes        = 500
	maxShownStepPayloadBytes = 32 << 10
	maxShownPayloadBytes     = 64 << 10
	maxShownPayloadDepth     = 16
	maxShownPayloadValues    = 512
)

type investigationRun struct {
	ledger.AgentRun
	Active bool `json:"active"`
}

func investigationRunOf(run ledger.AgentRun) investigationRun {
	run.Message = showText(run.Message)
	// The model is plain text by the rules of the database and of the code, and it is
	// shown like every other string from a stored row: a row that is older than those
	// rules, or written by hand, still cannot put a control or a direction character
	// on the screen.
	run.ModelFamily, run.ModelID = showTextPtr(run.ModelFamily), showTextPtr(run.ModelID)
	return investigationRun{AgentRun: run, Active: run.Status == ledger.AgentQueued || run.Status == ledger.AgentRunning}
}

type investigationPage[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

func (s *Server) startInvestigation(w http.ResponseWriter, r *http.Request) {
	caseID, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) || !s.caseExists(w, r, caseID, "case") {
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	var body *struct{}
	if err := decoder.Decode(&body); err != io.EOF &&
		(err != nil || body == nil || decoder.Decode(new(json.RawMessage)) != io.EOF) {
		badRequest(w, "Send an empty body or an empty JSON object.")
		return
	}
	if !readModelStatus(s.backend.ModelStatusDir).Configured {
		writeError(w, http.StatusConflict, "model_not_configured",
			"Connect a model before starting an investigation. Run: fartex model set")
		return
	}

	run, created, err := s.backend.Ledger.StartInvestigation(r.Context(), caseID, sessionFrom(r.Context()).Operator.Name)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, investigationRunOf(run))
}

func (s *Server) listInvestigations(w http.ResponseWriter, r *http.Request) {
	caseID, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) || !s.caseExists(w, r, caseID, "case") {
		return
	}
	after, ok := investigationCasePageKey(r, caseID, "investigations")
	if !ok {
		badRequest(w, cursorMessage)
		return
	}
	runs, more, err := s.backend.Ledger.AgentRunsPage(r.Context(), caseID, after, investigationsPageSize)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	page := investigationPage[investigationRun]{Items: make([]investigationRun, len(runs))}
	for i, run := range runs {
		page.Items[i] = investigationRunOf(run)
	}
	if more {
		last := runs[len(runs)-1]
		cursor := encodeCursor(caseID, "investigations", formatTime(last.CreatedAt), last.ID)
		page.NextCursor = &cursor
	}
	writeJSON(w, http.StatusOK, page)
}

type investigationStep struct {
	ledger.AgentStep
	PayloadBytes int `json:"payload_bytes"`
}

type investigationDetail struct {
	Run   investigationRun                     `json:"run"`
	Steps investigationPage[investigationStep] `json:"steps"`
	Notes []investigationNote                  `json:"notes"`
}

func (s *Server) getInvestigation(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "investigation")
	if !ok || !s.ledgerReady(w) {
		return
	}
	ctx := r.Context()
	run, err := s.backend.Ledger.GetAgentRun(ctx, id)
	if errors.Is(err, ledger.ErrNotFound) {
		s.rosterInvestigation(w, r, id, false)
		return
	}
	if err != nil {
		writeLedgerError(w, err, "investigation")
		return
	}
	if !s.caseExists(w, r, run.CaseID, "investigation") {
		return
	}
	after, ok := investigationStepSequence(r, id)
	if !ok {
		badRequest(w, cursorMessage)
		return
	}
	steps, more, err := s.backend.Ledger.AgentSteps(ctx, run.ID, after, stepsPageSize)
	if err != nil {
		writeLedgerError(w, err, "investigation")
		return
	}
	page := investigationPage[investigationStep]{Items: make([]investigationStep, len(steps))}
	for i, step := range steps {
		page.Items[i], err = investigationStepOf(step)
		if err != nil {
			writeLedgerError(w, err, "investigation")
			return
		}
	}
	if more {
		cursor := encodeCursor(id, strconv.Itoa(steps[len(steps)-1].Seq))
		page.NextCursor = &cursor
	}
	notes, err := s.backend.Ledger.AgentRunNotes(ctx, run.CaseID, run.ID, maxRunDetailNotes)
	if err != nil {
		writeLedgerError(w, err, "investigation")
		return
	}
	views, err := s.investigationNoteViews(r, run.CaseID, notes)
	if err != nil {
		writeLedgerError(w, err, "investigation")
		return
	}
	writeJSON(w, http.StatusOK, investigationDetail{Run: investigationRunOf(run), Steps: page, Notes: views})
}

func (s *Server) stopInvestigation(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "investigation")
	if !ok || !s.ledgerReady(w) {
		return
	}
	legacy, err := s.backend.Ledger.GetAgentRun(r.Context(), id)
	if errors.Is(err, ledger.ErrNotFound) {
		s.rosterInvestigation(w, r, id, true)
		return
	}
	if err != nil {
		writeLedgerError(w, err, "investigation")
		return
	}
	if r.ContentLength != 0 {
		var cmd rosterStop
		if !briefBody(w, r, &cmd) || cmd.CaseID != legacy.CaseID {
			writeNotFound(w, "investigation")
			return
		}
	}
	if _, err := s.backend.Ledger.GraphAccessScope(r.Context(), legacy.CaseID, sessionFrom(r.Context()).Operator.ID); err != nil {
		writeLedgerError(w, err, "investigation")
		return
	}
	run, err := s.backend.Ledger.RequestAgentStop(r.Context(), id)
	if errors.Is(err, ledger.ErrAgentRunNotActive) {
		writeError(w, http.StatusConflict, "investigation_not_active", "This investigation has already ended.")
		return
	}
	if err != nil {
		writeLedgerError(w, err, "investigation")
		return
	}
	writeJSON(w, http.StatusOK, investigationRunOf(run))
}

func (s *Server) listInvestigationNotes(w http.ResponseWriter, r *http.Request) {
	caseID, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) || !s.caseExists(w, r, caseID, "case") {
		return
	}
	after, ok := investigationCasePageKey(r, caseID, "notes")
	if !ok {
		badRequest(w, cursorMessage)
		return
	}
	notes, more, err := s.backend.Ledger.AgentCaseNotesPage(r.Context(), caseID, after, investigationNotesPageSize)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	views, err := s.investigationNoteViews(r, caseID, notes)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	page := investigationPage[investigationNote]{Items: views}
	if more {
		last := notes[len(notes)-1]
		cursor := encodeCursor(caseID, "notes", formatTime(last.CreatedAt), last.ID)
		page.NextCursor = &cursor
	}
	writeJSON(w, http.StatusOK, page)
}

func investigationCursor(r *http.Request) (string, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	return query.Get("cursor"), err == nil && len(query["cursor"]) <= 1
}

func investigationCasePageKey(r *http.Request, caseID, list string) (*ledger.PageKey, bool) {
	cursor, ok := investigationCursor(r)
	if !ok || cursor == "" {
		return nil, ok
	}
	parts, ok := decodeCursor(cursor, 4)
	if !ok || parts[0] != caseID || parts[1] != list || !ledger.ValidID(parts[3]) {
		return nil, false
	}
	at, ok := parseMicro(parts[2])
	if !ok || at.Year() < 1 || at.Year() > 9999 {
		return nil, false
	}
	return &ledger.PageKey{At: at, ID: parts[3]}, true
}

func investigationStepSequence(r *http.Request, runID string) (int, bool) {
	cursor, ok := investigationCursor(r)
	if !ok || cursor == "" {
		return 0, ok
	}
	parts, ok := decodeCursor(cursor, 2)
	if !ok || parts[0] != runID {
		return 0, false
	}
	seq, err := strconv.ParseInt(parts[1], 10, 32)
	return int(seq), err == nil && seq > 0
}

func investigationStepOf(step ledger.AgentStep) (investigationStep, error) {
	view := investigationStep{AgentStep: step, PayloadBytes: len(step.Payload)}
	view.Summary = showText(step.Summary)
	if view.PayloadBytes > maxShownStepPayloadBytes {
		encoded, err := truncatedPayload(view.PayloadBytes)
		view.Payload = encoded
		return view, err
	}
	encoded, err := showInvestigationJSON(step.Payload)
	if err != nil {
		return investigationStep{}, err
	}
	view.Payload = encoded
	return view, nil
}

func showInvestigationJSON(raw json.RawMessage) ([]byte, error) {
	if len(raw) > maxShownPayloadBytes {
		return truncatedPayload(len(raw))
	}
	if !json.Valid(raw) {
		return nil, errors.New("invalid display payload")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var payload any
	if err := decoder.Decode(&payload); err != nil {
		return nil, err
	}
	remaining := maxShownPayloadValues
	if !boundedDisplayPayload(payload, 0, &remaining) {
		return truncatedPayload(len(raw))
	}
	shown, err := json.Marshal(showInvestigationPayload(payload))
	if len(shown) > maxShownPayloadBytes {
		return truncatedPayload(len(raw))
	}
	return shown, err
}

func truncatedPayload(size int) ([]byte, error) {
	return json.Marshal(map[string]any{"truncated": true, "bytes": size})
}

func boundedDisplayPayload(value any, depth int, remaining *int) bool {
	if depth > maxShownPayloadDepth || *remaining == 0 {
		return false
	}
	*remaining--
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			if !boundedDisplayPayload(item, depth+1, remaining) {
				return false
			}
		}
	case map[string]any:
		for _, item := range value {
			if !boundedDisplayPayload(item, depth+1, remaining) {
				return false
			}
		}
	}
	return true
}

func shownJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	encoded, err := showInvestigationJSON(raw)
	if err != nil {
		return json.RawMessage(`{"unavailable":true}`)
	}
	return encoded
}

func showInvestigationPayload(value any) any {
	switch value := value.(type) {
	case string:
		return showText(value)
	case []any:
		for i, child := range value {
			value[i] = showInvestigationPayload(child)
		}
	case map[string]any:
		shown := make(map[string]any, len(value))
		for _, key := range slices.Sorted(maps.Keys(value)) {
			label := safetext.Show(key, 512)
			// Keep both values if two keys become the same display text.
			for _, exists := shown[label]; exists; _, exists = shown[label] {
				label += " "
			}
			shown[label] = showInvestigationPayload(value[key])
		}
		return shown
	}
	return value
}

type investigationNote struct {
	ledger.AgentNote
	Citations []map[string]any `json:"citations"`
}

// shownNote is a note as a reader sees it: its text and the model that wrote it go
// through showText, like every other string from a stored row.
func shownNote(note ledger.AgentNote) ledger.AgentNote {
	note.Text = showText(note.Text)
	note.ModelFamily, note.ModelID = showTextPtr(note.ModelFamily), showTextPtr(note.ModelID)
	return note
}

func (s *Server) investigationNoteViews(r *http.Request, caseID string, notes []ledger.AgentNote) ([]investigationNote, error) {
	targets, err := s.backend.Ledger.AgentCitationTargets(r.Context(), caseID, notes)
	if err != nil {
		return nil, err
	}
	items := make([]investigationNote, 0, len(notes))
	for _, note := range notes {
		note = shownNote(note)
		citations := make([]map[string]any, 0, len(note.Citations))
		for _, cite := range note.Citations {
			target, found := targets[cite]
			citations = append(citations, investigationCitation(cite, target, found))
		}
		items = append(items, investigationNote{AgentNote: note, Citations: citations})
	}
	return items, nil
}

func investigationCitation(cite ledger.Citation, target ledger.AgentCitationTarget, found bool) map[string]any {
	view := map[string]any{"kind": showText(cite.Kind), "id": showText(cite.ID), "label": "Item no longer available", "href": nil}
	if !found {
		return view
	}
	switch cite.Kind {
	case ledger.CiteFinding:
		view["label"] = showText(target.Display)
		if target.Ref != nil {
			view["label"] = showText(*target.Ref + " " + target.Display)
		}
		view["ref"] = showTextPtr(target.Ref)
		view["href"] = "/api/v1/findings/" + cite.ID
	case ledger.CiteEntity:
		view["label"] = showText(target.Display)
		view["entity_kind"] = showText(target.EntityKind)
		view["href"] = "/api/v1/entities/" + cite.ID
	case ledger.CiteEvidence:
		view["label"] = showText(target.Display)
		view["href"] = "/api/v1/evidence/" + cite.ID
	case ledger.CiteOccurrence:
		view["label"] = "Occurrence"
		if target.Ref != nil {
			view["label"] = showText(*target.Ref) + " occurrence"
		}
		view["finding_id"] = target.FindingID
		view["finding_ref"] = showTextPtr(target.Ref)
		view["href"] = "/api/v1/findings/" + target.FindingID + "/occurrences"
	}
	return view
}
