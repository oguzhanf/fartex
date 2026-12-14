package ledger

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/oguzhanf/fartex/internal/auth"
)

var _ auth.OperatorStore = (*DB)(nil)

func (db *DB) CreateOperator(ctx context.Context, op auth.Operator, hash []byte, at, expires time.Time) (auth.Operator, error) {
	op.ID = NewID()
	if op.Name == "" {
		op.Name = "operator-" + op.ID
	}
	var created bool
	err := db.QueryRow(ctx, `SELECT kit_add_operator($1,$2,$3,$4,$5,$6,$7,$8)`,
		op.ID, op.Name, op.Investigator, op.Approver, op.Admin, hash, at, expires).Scan(&created)
	if err != nil {
		return auth.Operator{}, err
	}
	if !created {
		return auth.Operator{}, auth.ErrOperatorExists
	}
	return op, nil
}

func (db *DB) CreateOperatorLink(ctx context.Context, id string, hash []byte, at, expires time.Time) error {
	if !ValidID(id) {
		return auth.ErrOperatorUnavailable
	}
	return db.issueOperatorLink(ctx, &id, hash, at, expires)
}

func (db *DB) issueOperatorLink(ctx context.Context, recipient *string, hash []byte, at, expires time.Time) error {
	var issued bool
	if err := db.QueryRow(ctx, `SELECT kit_issue_operator_link($1,$2,$3,$4)`, recipient, hash, at, expires).Scan(&issued); err != nil {
		return err
	}
	if !issued {
		return auth.ErrOperatorUnavailable
	}
	return nil
}

func (db *DB) ListOperators(ctx context.Context) ([]auth.Operator, error) {
	rows, err := db.Query(ctx, `SELECT id::text,name,investigator,approver,reach_admin,disabled_at FROM operators ORDER BY created_at,id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (auth.Operator, error) {
		var op auth.Operator
		err := row.Scan(&op.ID, &op.Name, &op.Investigator, &op.Approver, &op.Admin, &op.DisabledAt)
		return op, err
	})
}

func (db *DB) DisableOperator(ctx context.Context, id string, at time.Time) error {
	if !ValidID(id) {
		return auth.ErrOperatorUnavailable
	}
	var disabled bool
	if err := db.QueryRow(ctx, `SELECT kit_disable_operator($1,$2)`, id, at).Scan(&disabled); err != nil {
		return err
	}
	if !disabled {
		return auth.ErrOperatorUnavailable
	}
	return nil
}
