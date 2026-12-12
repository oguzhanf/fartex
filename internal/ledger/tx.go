package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrNotFound means the case, evidence or finding does not exist.
var ErrNotFound = errors.New("not found")

// now is the application clock. Times are UTC and cut to microseconds, which
// is what PostgreSQL keeps, so a value reads back exactly as it was written.
func now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

func (db *DB) inTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, db.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn)
}

func mustJSON(value any) []byte {
	if value == nil {
		return []byte("{}")
	}
	data, err := json.Marshal(value)
	if err != nil {
		panic("ledger: cannot encode JSON: " + err.Error())
	}
	return data
}

func writeAudit(ctx context.Context, tx pgx.Tx, at time.Time, actor, action, objectType, objectID string, detail any) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO audit_log (at, actor, action, object_type, object_id, detail) VALUES ($1, $2, $3, $4, $5, $6)`,
		at, actor, action, objectType, objectID, mustJSON(detail))
	return err
}

// lockCase takes a row lock on the case. Every transaction that writes
// case_events locks the case first and keeps the lock until it commits. That
// makes event ids for one case commit in id order, so a reader that polls
// "id > last" never skips an event. It always locks the case before anything
// else, so transactions cannot deadlock.
func lockCase(ctx context.Context, tx pgx.Tx, caseID string) error {
	var id string
	err := tx.QueryRow(ctx, `SELECT id::text FROM cases WHERE id = $1 FOR UPDATE`, caseID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// writeCaseEvent adds a case event. The case must be locked with lockCase.
func writeCaseEvent(ctx context.Context, tx pgx.Tx, caseID string, at time.Time, eventType string, payload any) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO case_events (case_id, at, type, payload) VALUES ($1, $2, $3, $4)`,
		caseID, at, eventType, mustJSON(payload))
	return err
}
