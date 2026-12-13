package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

func (s *Server) getBrokeredContent(w http.ResponseWriter, r *http.Request) {
	caseID, actor, ok := s.reachCase(w, r)
	if !ok {
		return
	}
	id := r.PathValue("evidence")
	if !ledger.ValidID(id) {
		writeNotFound(w, "brokered evidence")
		return
	}
	ctx := r.Context()
	db := s.backend.Ledger
	item, err := db.BrokeredDownload(ctx, caseID, actor.ID, id, false)
	if err != nil {
		writeBrokeredDownloadError(w, err)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Use GET for a brokered evidence download.")
		return
	}
	store := s.backend.BrokeredEvidence
	if store == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "Brokered evidence downloads are unavailable.")
		return
	}
	extendWriteDeadline(w)
	content, err := store.OpenRecorded(ctx, item.SHA256, item.Size)
	if err != nil {
		if errors.Is(err, evidence.ErrIntegrity) || errors.Is(err, evidence.ErrTooLarge) {
			writeError(w, http.StatusConflict, "integrity", "The original failed its custody integrity check.")
		} else {
			writeBrokeredDownloadError(w, err)
		}
		return
	}
	defer content.Close()
	if session, ok := s.authenticate(w, r); !ok || session.Operator.ID != actor.ID {
		return
	}
	admitted, err := db.BrokeredDownload(ctx, caseID, actor.ID, id, true)
	if err != nil {
		writeBrokeredDownloadError(w, err)
		return
	}
	if admitted != item {
		writeError(w, http.StatusConflict, "integrity", "The original failed its custody integrity check.")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", `attachment; filename="evidence-`+id+`.bin"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Accept-Ranges", "none")
	w.Header().Set("Content-Length", strconv.FormatInt(content.Size(), 10))
	w.WriteHeader(http.StatusOK)
	if _, err := sendHeldBack(w, content, content.Size()); err != nil && !errors.Is(err, errClientGone) {
		panic(http.ErrAbortHandler)
	}
}

func writeBrokeredDownloadError(w http.ResponseWriter, err error) {
	if errors.Is(err, ledger.ErrNotFound) || errors.Is(err, reach.ErrDenied) {
		writeNotFound(w, "brokered evidence")
		return
	}
	writeError(w, http.StatusServiceUnavailable, "unavailable", "Brokered evidence downloads are unavailable.")
}
