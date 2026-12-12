package api

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/ledger"
)

const maxTitleChars = 200

// ledgerReady answers 503 when the server has no ledger. A request that got
// past the session check has a ledger, so this only guards a misconfiguration.
func (s *Server) ledgerReady(w http.ResponseWriter) bool {
	if s.backend.Ledger == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "The ledger is not available yet. Try again shortly.")
		return false
	}
	return true
}

func writeNotFound(w http.ResponseWriter, what string) {
	writeError(w, http.StatusNotFound, "not_found", "This "+what+" does not exist. Check the link or go back to the case list.")
}

// idParam reads the {id} of the path. A value that is not a UUID is a 404, so
// the database never sees it.
func idParam(w http.ResponseWriter, r *http.Request, what string) (string, bool) {
	id := r.PathValue("id")
	if !ledger.ValidID(id) {
		writeNotFound(w, what)
		return "", false
	}
	return id, true
}

// writeLedgerError maps a ledger error to a response. Details go to the log,
// never to the client.
func writeLedgerError(w http.ResponseWriter, err error, what string) {
	if errors.Is(err, ledger.ErrNotFound) {
		writeNotFound(w, what)
		return
	}
	log.Printf("ledger error: %v", err)
	writeError(w, http.StatusInternalServerError, "internal",
		"Fartex could not read or write the ledger. Check that the database is running and try again.")
}

func (s *Server) listCases(w http.ResponseWriter, r *http.Request) {
	if !s.ledgerReady(w) {
		return
	}
	cases, err := s.backend.Ledger.ListCases(r.Context())
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": cases})
}

func (s *Server) createCase(w http.ResponseWriter, r *http.Request) {
	if !s.ledgerReady(w) {
		return
	}
	var body struct {
		Title string `json:"title"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", `Send a JSON body like {"title": "Case title"}.`)
		return
	}
	title, ok := cleanTitle(body.Title)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_title",
			"The title must be 1 to 200 characters of text on one line.")
		return
	}
	session := sessionFrom(r.Context())
	created, err := s.backend.Ledger.CreateCase(r.Context(), session.Operator.ID, session.Operator.Name, title)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// cleanTitle trims a case title and checks it: 1 to 200 characters, valid text,
// no control characters.
func cleanTitle(title string) (string, bool) {
	title = strings.TrimSpace(title)
	if title == "" || !utf8.ValidString(title) || utf8.RuneCountInString(title) > maxTitleChars {
		return "", false
	}
	for _, r := range title {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return title, true
}

func (s *Server) getCase(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	found, err := s.backend.Ledger.GetCase(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	writeJSON(w, http.StatusOK, found)
}

func (s *Server) listFindings(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	findings, err := s.backend.Ledger.ListFindings(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": findings})
}

func (s *Server) getFinding(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "finding")
	if !ok || !s.ledgerReady(w) {
		return
	}
	finding, err := s.backend.Ledger.GetFinding(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "finding")
		return
	}
	writeJSON(w, http.StatusOK, finding)
}
