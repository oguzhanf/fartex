package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// EntityDetail is one entity of a case. Its findings and neighbours are read
// page by page with EntityFindings and EntityNeighbours.
type EntityDetail struct {
	ID        string          `json:"id"`
	CaseID    string          `json:"case_id"`
	Kind      string          `json:"kind"`
	Display   string          `json:"display"`
	Attrs     json.RawMessage `json:"attrs"`
	FirstSeen *time.Time      `json:"first_seen"`
	LastSeen  *time.Time      `json:"last_seen"`
}

// GetEntity reads one entity. ErrNotFound when there is none.
func (db *DB) GetEntity(ctx context.Context, id string) (EntityDetail, error) {
	var e EntityDetail
	var attrs []byte
	err := db.QueryRow(ctx, `SELECT id::text, case_id::text, kind, display, attrs, first_seen, last_seen FROM entities WHERE id = $1`, id).
		Scan(&e.ID, &e.CaseID, &e.Kind, &e.Display, &attrs, &e.FirstSeen, &e.LastSeen)
	if errors.Is(err, pgx.ErrNoRows) {
		return EntityDetail{}, ErrNotFound
	}
	if err != nil {
		return EntityDetail{}, err
	}
	e.Attrs = json.RawMessage(attrs)
	if len(e.Attrs) == 0 {
		e.Attrs = json.RawMessage(`{}`)
	}
	e.FirstSeen, e.LastSeen = utcPtr(e.FirstSeen), utcPtr(e.LastSeen)
	return e, nil
}

// EntityFinding is a finding that involves an entity, with the roles it has there.
type EntityFinding struct {
	ID        string    `json:"id"`
	Ref       *string   `json:"ref"`
	Title     string    `json:"title"`
	Severity  *string   `json:"severity"`
	Certainty *string   `json:"certainty"`
	Roles     []string  `json:"roles"`
	CreatedAt time.Time `json:"created_at"`
}

// entityFindingIDs is the set of findings that involve the entity $1: the findings
// that link it and the findings whose host it is.
const entityFindingIDs = `SELECT finding_id AS id FROM finding_entities WHERE entity_id = $1
	UNION SELECT id FROM findings WHERE host_entity_id = $1 AND case_id = $2`

// EntityFindingCount counts the findings that involve an entity.
func (db *DB) EntityFindingCount(ctx context.Context, entityID, caseID string) (int, error) {
	var n int
	err := db.QueryRow(ctx, `SELECT count(*) FROM (`+entityFindingIDs+`) s`, entityID, caseID).Scan(&n)
	return n, err
}

// EntityFindings returns up to limit findings of the entity, newest first, after
// the key of the page before (a keyset on created_at and id, so a finding that
// arrives meanwhile does not move the pages), and whether there are more.
func (db *DB) EntityFindings(ctx context.Context, entityID, caseID string, after *PageKey, limit int) ([]EntityFinding, bool, error) {
	list := &sqlArgs{entityID, caseID}
	where := ""
	if after != nil {
		where = ` WHERE (f.created_at, f.id) < (` + list.add(after.At) + `, ` + list.add(after.ID) + `::uuid)`
	}
	query := `SELECT f.id::text, f.ref, f.title, f.severity, f.certainty, f.created_at,
		COALESCE((SELECT array_agg(DISTINCT fe.role ORDER BY fe.role) FROM finding_entities fe WHERE fe.finding_id = f.id AND fe.entity_id = $1), '{}')::text[],
		(f.host_entity_id = $1)
		FROM findings f JOIN (` + entityFindingIDs + `) s ON s.id = f.id` + where +
		` ORDER BY f.created_at DESC, f.id DESC LIMIT ` + list.add(limit+1)
	rows, err := db.Query(ctx, query, []any(*list)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	items := []EntityFinding{}
	for rows.Next() {
		var item EntityFinding
		var isHost *bool
		if err := rows.Scan(&item.ID, &item.Ref, &item.Title, &item.Severity, &item.Certainty, &item.CreatedAt, &item.Roles, &isHost); err != nil {
			return nil, false, err
		}
		item.CreatedAt = item.CreatedAt.UTC()
		if isHost != nil && *isHost {
			item.Roles = append(item.Roles, "host")
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(items) > limit
	if more {
		items = items[:limit]
	}
	return items, more, nil
}

// EntityNeighbour is an entity that shares an edge with another one. Direction is
// "out" when the edge leaves the entity that was asked for and "in" when it arrives.
type EntityNeighbour struct {
	EdgeID    string          `json:"edge_id"`
	EdgeKind  string          `json:"edge_kind"`
	Label     string          `json:"label,omitempty"`
	Direction string          `json:"direction"`
	Certainty string          `json:"certainty"`
	Count     int64           `json:"count"`
	FirstSeen *time.Time      `json:"first_seen"`
	LastSeen  *time.Time      `json:"last_seen"`
	Entity    NeighbourEntity `json:"entity"`
}

// NeighbourEntity is the entity at the other end of an edge.
type NeighbourEntity struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Display string `json:"display"`
}

// NeighbourKey is where a page of neighbours stops. The next page holds edges
// with a lower count, or the same count and a lower id.
type NeighbourKey struct {
	Count int64
	ID    string
}

// EntityNeighbourCount counts the edges of an entity.
func (db *DB) EntityNeighbourCount(ctx context.Context, entityID, caseID string) (int, error) {
	var n int
	err := db.QueryRow(ctx, `SELECT count(*) FROM edges WHERE case_id = $2 AND (src_entity_id = $1 OR dst_entity_id = $1)`, entityID, caseID).Scan(&n)
	return n, err
}

// EntityNeighbours returns up to limit edges of the entity with the entity at the
// other end, the busiest edges first, and whether there are more.
func (db *DB) EntityNeighbours(ctx context.Context, entityID, caseID string, after *NeighbourKey, limit int) ([]EntityNeighbour, bool, error) {
	list := &sqlArgs{entityID, caseID}
	where := ""
	if after != nil {
		where = ` AND (e.count, e.id) < (` + list.add(after.Count) + `, ` + list.add(after.ID) + `::uuid)`
	}
	query := `SELECT e.id::text, e.kind, CASE WHEN e.src_entity_id = $1 THEN 'out' ELSE 'in' END, e.certainty, e.count,
		e.first_seen, e.last_seen, n.id::text, n.kind, n.display
		FROM edges e JOIN entities n ON n.id = CASE WHEN e.src_entity_id = $1 THEN e.dst_entity_id ELSE e.src_entity_id END
		WHERE e.case_id = $2 AND (e.src_entity_id = $1 OR e.dst_entity_id = $1)` + where +
		` ORDER BY e.count DESC, e.id DESC LIMIT ` + list.add(limit+1)
	rows, err := db.Query(ctx, query, []any(*list)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	items := []EntityNeighbour{}
	for rows.Next() {
		var item EntityNeighbour
		if err := rows.Scan(&item.EdgeID, &item.EdgeKind, &item.Direction, &item.Certainty, &item.Count, &item.FirstSeen, &item.LastSeen,
			&item.Entity.ID, &item.Entity.Kind, &item.Entity.Display); err != nil {
			return nil, false, err
		}
		item.FirstSeen, item.LastSeen = utcPtr(item.FirstSeen), utcPtr(item.LastSeen)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(items) > limit
	if more {
		items = items[:limit]
	}
	return items, more, nil
}
