package api

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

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
	ctx := r.Context()
	actor := sessionFrom(ctx).Operator.ID
	access, err := s.backend.Ledger.GraphAccessScope(ctx, entity.CaseID, actor)
	if err != nil {
		writeLedgerError(w, err, "entity")
		return
	}
	snapshot, err := s.backend.Ledger.GraphAt(ctx, entity.CaseID, actor, 0)
	if err != nil {
		writeLedgerError(w, err, "entity")
		return
	}
	nodes, edges := legacyGraph(snapshot)
	key := "entity:" + id
	n := nodes[key]
	if n == nil {
		writeNotFound(w, "entity")
		return
	}
	response := entityResponse{EntityDetail: ledger.EntityDetail{
		ID: id, CaseID: entity.CaseID, Kind: showText(n.EntityKind), Display: showText(n.Label),
		Attrs: shownJSON(n.Attrs), FirstSeen: n.FirstSeen, LastSeen: n.LastSeen,
	}}
	roles := make(map[string][]string)
	neighbours := []ledger.EntityNeighbour{}
	for _, e := range edges {
		if e.Kind == ledger.EdgeInvolves && e.Target == key {
			roles[e.Source] = append(roles[e.Source], e.Role)
			continue
		}
		if e.Source != key && e.Target != key || e.Count == nil {
			continue
		}
		other, direction := nodes[e.Target], "out"
		if e.Source != key {
			other, direction = nodes[e.Source], "in"
		}
		if other.Kind != ledger.NodeEntity {
			continue
		}
		neighbours = append(neighbours, ledger.EntityNeighbour{
			EdgeID: e.ID, EdgeKind: e.Kind, Label: e.Label, Direction: direction, Certainty: e.Certainty,
			Count: *e.Count, FirstSeen: e.FirstSeen, LastSeen: e.LastSeen,
			Entity: ledger.NeighbourEntity{ID: strings.TrimPrefix(other.ID, "entity:"), Kind: showText(other.EntityKind), Display: showText(other.Label)},
		})
	}
	findings := []ledger.EntityFinding{}
	for source, names := range roles {
		f := nodes[source]
		if f.Kind != ledger.NodeFinding || f.At == nil {
			continue
		}
		item := ledger.EntityFinding{ID: strings.TrimPrefix(source, "finding:"), Title: showText(f.Label),
			Severity: showTextPtr(f.Severity), Certainty: showTextPtr(f.Certainty), Roles: names, CreatedAt: *f.At}
		if f.Ref != "" {
			ref := showText(f.Ref)
			item.Ref = &ref
		}
		findings = append(findings, item)
	}
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].CreatedAt.Equal(findings[j].CreatedAt) {
			return findings[i].ID > findings[j].ID
		}
		return findings[i].CreatedAt.After(findings[j].CreatedAt)
	})
	sort.Slice(neighbours, func(i, j int) bool {
		if neighbours[i].Count == neighbours[j].Count {
			return neighbours[i].EdgeID > neighbours[j].EdgeID
		}
		return neighbours[i].Count > neighbours[j].Count
	})

	// Bind page positions to this ordered, visible result and operator.
	// Never page unfiltered rows or report totals from the raw aggregates.
	sum := sha256.New()
	if err := json.NewEncoder(sum).Encode([]any{actor, access, entity.CaseID, id, snapshot.Revision, findings, neighbours}); err != nil {
		writeLedgerError(w, err, "entity")
		return
	}
	scope := sum.Sum(nil)
	query := r.URL.Query()
	response.Findings.Total, response.Neighbours.Total = len(findings), len(neighbours)
	response.Findings.Items, response.Findings.NextCursor, ok = legacyPage(findings, scope, "findings", query.Get("findings_cursor"), entityFindingsPageSize)
	if !ok {
		badRequest(w, cursorMessage)
		return
	}
	response.Neighbours.Items, response.Neighbours.NextCursor, ok = legacyPage(neighbours, scope, "neighbours", query.Get("neighbours_cursor"), entityNeighboursPageSize)
	if !ok {
		badRequest(w, cursorMessage)
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func legacyPage[T any](items []T, scope []byte, kind, cursor string, size int) ([]T, *string, bool) {
	token := func(offset int) string {
		return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%x/%s/%d", scope, kind, offset))))
	}
	start := 0
	if cursor != "" {
		for start = size; start < len(items) && token(start) != cursor; start += size {
		}
		if start >= len(items) {
			return nil, nil, false
		}
	}
	end := min(start+size, len(items))
	var next *string
	if end < len(items) {
		value := token(end)
		next = &value
	}
	return items[start:end], next, true
}
