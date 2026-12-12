package api

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/oguzhanf/fartex/internal/ledger"
)

// evidenceView is an evidence item as the case screen reads it: the stored fields,
// what to call its kind, and where its analysis stands.
type evidenceView struct {
	ledger.EvidenceItem
	DisplayKind string                  `json:"display_kind"`
	Analysis    ledger.EvidenceAnalysis `json:"analysis"`
}

// displayKind is what the screen calls an item. Kind is what the sender said,
// and it does not change; an event log is named for what the stored bytes are.
func displayKind(item ledger.EvidenceItem) string {
	if item.EventLog {
		return "Windows event log"
	}
	return item.Kind
}

func (s *Server) evidenceViews(ctx context.Context, items []ledger.EvidenceItem) ([]evidenceView, error) {
	analyses, err := s.backend.Ledger.EvidenceAnalyses(ctx, items)
	if err != nil {
		return nil, err
	}
	views := make([]evidenceView, len(items))
	for i, item := range items {
		views[i] = evidenceView{EvidenceItem: item, DisplayKind: displayKind(item), Analysis: analyses[item.ID]}
	}
	return views, nil
}

// analysisOf is the analysis state of one item. A failure to read it is logged and
// the item is still returned, so a stored upload is never reported as lost.
func (s *Server) analysisOf(ctx context.Context, item ledger.EvidenceItem) (string, ledger.EvidenceAnalysis) {
	views, err := s.evidenceViews(ctx, []ledger.EvidenceItem{item})
	if err != nil {
		log.Printf("reading the analysis state failed: %v", err)
		return displayKind(item), ledger.EvidenceAnalysis{Status: "not_analysed"}
	}
	return views[0].DisplayKind, views[0].Analysis
}

func (s *Server) getDetection(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	overview, err := s.backend.Ledger.Detection(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	writeJSON(w, http.StatusOK, overview)
}

// analyseEvidence asks for an analysis of an event log. The same file with the
// same engine and rules is analysed once: asking again changes nothing and says so.
func (s *Server) analyseEvidence(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "evidence item")
	if !ok || !s.ledgerReady(w) {
		return
	}
	owner, err := s.backend.Ledger.GetEvidence(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "evidence item")
		return
	}
	if !s.caseExists(w, r, owner.CaseID, "evidence item") {
		return
	}
	session := sessionFrom(r.Context())
	result, err := s.backend.Ledger.AnalyseEvidence(r.Context(), id, session.Operator.Name)
	if errors.Is(err, ledger.ErrNotEventLog) {
		writeError(w, http.StatusUnprocessableEntity, "not_event_log", ledger.MessageNotEventLog)
		return
	}
	if err != nil {
		writeLedgerError(w, err, "evidence item")
		return
	}
	item, err := s.backend.Ledger.GetEvidence(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "evidence item")
		return
	}
	_, analysis := s.analysisOf(r.Context(), item)
	status := http.StatusOK
	if result.Queued {
		status = http.StatusAccepted
	}
	writeJSON(w, status, map[string]any{"queued": result.Queued, "message": result.Message, "analysis": analysis})
}
