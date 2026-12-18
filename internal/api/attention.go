package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/oguzhanf/fartex/internal/ledger"
)

func (s *Server) registerAttentionRoutes() {
	s.routes.add("GET", "/api/v1/attention", false, s.getAttention)
	s.routes.add("GET", "/api/v1/cases/{id}/attention", false, s.getAttention)
}

func (s *Server) getAttention(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.ledgerReady(w) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), eventReadTimeout)
	defer cancel()
	actor := sessionFrom(ctx).Operator.ID
	id := r.PathValue("id")
	if id != "" {
		if err := s.backend.Ledger.AttentionCaseAccess(ctx, actor, id); err != nil {
			writeGraphError(w, err)
			return
		}
	}
	q, ok := graphParams(r, "cursor", "limit", "preview", "revision")
	limit, valid := graphLimit(q)
	if !ok || !valid || limit > 100 {
		badRequest(w, "Check the attention cursor and page size.")
		return
	}
	var page ledger.AttentionPage
	var review *reachRequestView
	var err error
	if q.Has("preview") || q.Has("revision") {
		rev, valid := positiveRevision(q.Get("revision"))
		if id == "" || len(q) != 2 || !valid || !ledger.ValidID(q.Get("preview")) {
			badRequest(w, "Send only a collection request ID and its positive revision for this case.")
			return
		}
		item, row, previewErr := s.backend.Ledger.ReadAttentionPreview(ctx, actor, id, q.Get("preview"), rev)
		if errors.Is(previewErr, ledger.ErrGraphReset) {
			writeStaleReachPreview(w)
			return
		}
		if previewErr != nil {
			writeReachError(w, previewErr)
			return
		}
		view := showReachRequest(row, actor)
		review = &view
		page.Items = []ledger.AttentionItem{item}
	} else {
		page, err = s.backend.Ledger.ReadAttention(ctx, actor, id, q.Get("cursor"), limit)
	}
	if errors.Is(err, ledger.ErrGraphReset) {
		writeError(w, http.StatusConflict, "attention_reset", "Refresh the decisions and start on the first page.")
		return
	}
	if err != nil {
		writeGraphError(w, err)
		return
	}
	current, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if current.Operator.ID != actor {
		writeNotFound(w, "case")
		return
	}
	body := map[string]any{"items": page.Items, "nextCursor": reachString(page.NextCursor)}
	if review != nil {
		body["review"] = review
	}
	writeJSON(w, http.StatusOK, body)
}
