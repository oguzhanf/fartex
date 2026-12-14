package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
)

// Page sizes of the entity route. They are variables so that a test can make a
// page small.
var (
	entityFindingsPageSize   = 50
	entityNeighboursPageSize = 100
)

type entityFindingsPage struct {
	Items      []ledger.EntityFinding `json:"items"`
	NextCursor *string                `json:"next_cursor"`
	Total      int                    `json:"total"`
}

type entityNeighboursPage struct {
	Items      []ledger.EntityNeighbour `json:"items"`
	NextCursor *string                  `json:"next_cursor"`
	Total      int                      `json:"total"`
}

type entityResponse struct {
	ledger.EntityDetail
	Findings   entityFindingsPage   `json:"findings"`
	Neighbours entityNeighboursPage `json:"neighbours"`
}

// getEntity sends one entity of a case with the findings that involve it and the
// entities next to it in the graph. Both lists are bounded and paged: the page of
// findings goes on with findings_cursor, the page of neighbours with
// neighbours_cursor. A cursor belongs to the entity that made it.
func (s *Server) getEntity(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "entity")
	if !ok || !s.ledgerReady(w) {
		return
	}
	entity, err := s.backend.Ledger.GetEntity(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "entity")
		return
	}
	if !s.caseExists(w, r, entity.CaseID, "entity") {
		return
	}
	query := r.URL.Query()
	var afterFinding *ledger.PageKey
	if cursor := query.Get("findings_cursor"); cursor != "" {
		parts, ok := decodeCursor(cursor, 3)
		at, okTime := time.Time{}, false
		if ok {
			at, okTime = parseMicro(parts[1])
		}
		if !ok || parts[0] != id || !okTime || !ledger.ValidID(parts[2]) {
			badRequest(w, cursorMessage)
			return
		}
		afterFinding = &ledger.PageKey{At: at, ID: parts[2]}
	}
	var afterNeighbour *ledger.NeighbourKey
	if cursor := query.Get("neighbours_cursor"); cursor != "" {
		parts, ok := decodeCursor(cursor, 3)
		count, err := int64(0), error(nil)
		if ok {
			count, err = strconv.ParseInt(parts[1], 10, 64)
		}
		if !ok || parts[0] != id || err != nil || count < 0 || !ledger.ValidID(parts[2]) {
			badRequest(w, cursorMessage)
			return
		}
		afterNeighbour = &ledger.NeighbourKey{Count: count, ID: parts[2]}
	}

	ctx := r.Context()
	findings, moreFindings, err := s.backend.Ledger.EntityFindings(ctx, id, entity.CaseID, afterFinding, entityFindingsPageSize)
	if err != nil {
		writeLedgerError(w, err, "entity")
		return
	}
	totalFindings, err := s.backend.Ledger.EntityFindingCount(ctx, id, entity.CaseID)
	if err != nil {
		writeLedgerError(w, err, "entity")
		return
	}
	neighbours, moreNeighbours, err := s.backend.Ledger.EntityNeighbours(ctx, id, entity.CaseID, afterNeighbour, entityNeighboursPageSize)
	if err != nil {
		writeLedgerError(w, err, "entity")
		return
	}
	totalNeighbours, err := s.backend.Ledger.EntityNeighbourCount(ctx, id, entity.CaseID)
	if err != nil {
		writeLedgerError(w, err, "entity")
		return
	}

	entity.Display = showText(entity.Display)
	entity.Attrs = shownJSON(entity.Attrs)
	response := entityResponse{EntityDetail: entity,
		Findings:   entityFindingsPage{Items: findings, Total: totalFindings},
		Neighbours: entityNeighboursPage{Items: neighbours, Total: totalNeighbours}}
	for i := range response.Findings.Items {
		response.Findings.Items[i].Title = showText(response.Findings.Items[i].Title)
	}
	for i := range response.Neighbours.Items {
		response.Neighbours.Items[i].Entity.Display = showText(response.Neighbours.Items[i].Entity.Display)
	}
	if moreFindings && len(findings) > 0 {
		last := findings[len(findings)-1]
		c := encodeCursor(id, formatTime(last.CreatedAt), last.ID)
		response.Findings.NextCursor = &c
	}
	if moreNeighbours && len(neighbours) > 0 {
		last := neighbours[len(neighbours)-1]
		c := encodeCursor(id, strconv.FormatInt(last.Count, 10), last.EdgeID)
		response.Neighbours.NextCursor = &c
	}
	writeJSON(w, http.StatusOK, response)
}
