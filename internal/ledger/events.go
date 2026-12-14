package ledger

import (
	"context"
	"encoding/json"
	"time"
)

// EventGraphChanged is an invalidation only. Revision numbers and all graph
// content come from the scoped graph read, never the shared case stream.
const EventGraphChanged = "graph.changed"

// CaseEvent is a row of case_events.
type CaseEvent struct {
	ID      int64           `json:"id"`
	CaseID  string          `json:"case_id"`
	At      time.Time       `json:"at"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// CaseEventsAfter returns up to limit events of a case with id > after, in id
// order. Writers lock the case row, so ids of one case commit in order and a
// reader that remembers the last id never skips an event.
func (db *DB) CaseEventsAfter(ctx context.Context, caseID string, after int64, limit int) ([]CaseEvent, error) {
	rows, err := db.Query(ctx,
		`SELECT id, case_id::text, at, type, payload FROM case_events WHERE case_id = $1 AND id > $2 ORDER BY id LIMIT $3`,
		caseID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []CaseEvent
	for rows.Next() {
		var e CaseEvent
		var payload []byte
		if err := rows.Scan(&e.ID, &e.CaseID, &e.At, &e.Type, &payload); err != nil {
			return nil, err
		}
		e.At = e.At.UTC()
		if e.Type == EventGraphChanged {
			payload = []byte("{}")
		}
		e.Payload = json.RawMessage(payload)
		events = append(events, e)
	}
	return events, rows.Err()
}
