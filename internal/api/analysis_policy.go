package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/oguzhanf/fartex/internal/ledger"
)

func policyIDs(ids []string, limit int) bool {
	if ids == nil || len(ids) > limit {
		return false
	}
	for _, id := range ids {
		if !ledger.ValidID(id) {
			return false
		}
	}
	return true
}

func (s *Server) analysisPolicy(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), eventProgressTimeout)
	defer cancel()
	actor := sessionFrom(ctx).Operator.ID
	db := s.backend.Ledger
	var result any
	var err error
	switch r.Method {
	case http.MethodPut:
		body, valid := decodeReachBody[ledger.AnalysisPolicy](w, r, false)
		if !valid || body.Sources == nil || len(body.Sources) > 4 || !policyIDs(body.Readers, 64) {
			badRequest(w, "Send source names and case reader IDs as arrays.")
			return
		}
		for _, source := range body.Sources {
			switch source {
			case "upload", "ssh", "kubernetes", "import":
			default:
				badRequest(w, "Use a supported analysis source.")
				return
			}
		}
		result, err = db.SetAnalysisPolicy(ctx, id, actor, *body)
	case http.MethodPost:
		body, valid := decodeReachBody[struct {
			EvidenceIDs []string `json:"evidence_ids"`
		}](w, r, false)
		if !valid || len(body.EvidenceIDs) == 0 || !policyIDs(body.EvidenceIDs, 32) {
			badRequest(w, "Select 1 to 32 evidence IDs for approval.")
			return
		}
		result, err = db.BackfillAnalysis(ctx, id, actor, body.EvidenceIDs)
	default:
		result, err = db.GetAnalysisPolicy(ctx, id, actor)
	}
	switch {
	case errors.Is(err, ledger.ErrAnalysisPolicy):
		badRequest(w, "Check the approved sources, eligible readers and evidence for this case.")
	case errors.Is(err, ledger.ErrNotFound):
		writeNotFound(w, "case")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal", "The analysis policy request failed.")
	default:
		writeJSON(w, http.StatusOK, result)
	}
}
