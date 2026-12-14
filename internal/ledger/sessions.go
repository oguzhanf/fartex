package ledger

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/oguzhanf/fartex/internal/auth"
)

// DB implements auth.Store.
var _ auth.Store = (*DB)(nil)

func (db *DB) CreateLoginLink(ctx context.Context, tokenHash []byte, createdAt, expiresAt time.Time) error {
	return db.issueOperatorLink(ctx, nil, tokenHash, createdAt, expiresAt)
}

func (db *DB) RedeemLoginLink(ctx context.Context, linkHash, sessionHash []byte, at, sessionExpiresAt time.Time) (auth.Session, error) {
	session := auth.Session{ID: NewID(), ExpiresAt: sessionExpiresAt}
	op := &session.Operator
	err := db.QueryRow(ctx, `SELECT operator_id::text,name,investigator,approver,reach_admin
		FROM kit_redeem_operator_link($1,$2,$3,$4,$5)`, linkHash, sessionHash, session.ID, at, sessionExpiresAt).
		Scan(&op.ID, &op.Name, &op.Investigator, &op.Approver, &op.Admin)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.Session{}, auth.ErrLinkInvalid
	}
	if err != nil {
		return auth.Session{}, err
	}
	return session, nil
}

// RecordLoginFailure writes an audit row for a refused sign-in link. It runs in
// its own transaction, after the sign-in transaction rolled back, so the row
// stays. The reason (malformed, unknown, used, expired) comes from the link
// row, found by hash. Neither the hash nor the token is stored.
func (db *DB) RecordLoginFailure(ctx context.Context, linkHash []byte, at time.Time) error {
	return db.inTx(ctx, func(tx pgx.Tx) error {
		reason := "malformed"
		if linkHash != nil {
			reason = "unknown"
			var used bool
			var expiresAt time.Time
			err := tx.QueryRow(ctx, `SELECT used_at IS NOT NULL, expires_at FROM login_links WHERE token_hash = $1`, linkHash).Scan(&used, &expiresAt)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
			case err != nil:
				return err
			case used:
				reason = "used"
			case !at.Before(expiresAt):
				reason = "expired"
			}
		}
		return writeAudit(ctx, tx, at, "anonymous", "session.login_failed", "login_link", NewID(), map[string]any{"reason": reason})
	})
}

// PurgeExpired deletes sign-in links that have expired, and sessions that have
// expired or were revoked. It writes one audit row when it deleted anything.
func (db *DB) PurgeExpired(ctx context.Context, at time.Time) (links, sessions int64, err error) {
	err = db.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM login_links WHERE expires_at <= $1`, at)
		if err != nil {
			return err
		}
		links = tag.RowsAffected()
		tag, err = tx.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= $1 OR revoked_at IS NOT NULL`, at)
		if err != nil {
			return err
		}
		sessions = tag.RowsAffected()
		if links+sessions == 0 {
			return nil
		}
		return writeAudit(ctx, tx, at, "system", "auth.purged", "auth", "startup",
			map[string]any{"login_links": links, "sessions": sessions})
	})
	return links, sessions, err
}

func (db *DB) SessionByTokenHash(ctx context.Context, tokenHash []byte, at time.Time) (auth.Session, error) {
	var session auth.Session
	op := &session.Operator
	err := db.QueryRow(ctx,
		`SELECT s.id::text, o.id::text, o.name, o.investigator, o.approver, o.reach_admin, s.expires_at
		 FROM sessions s JOIN operators o ON o.id = s.operator_id
		 WHERE s.token_hash = $1 AND s.revoked_at IS NULL AND s.expires_at > $2 AND o.disabled_at IS NULL`,
		tokenHash, at).Scan(&session.ID, &op.ID, &op.Name, &op.Investigator, &op.Approver, &op.Admin, &session.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.Session{}, auth.ErrNoSession
	}
	if err != nil {
		return auth.Session{}, err
	}
	session.ExpiresAt = session.ExpiresAt.UTC()
	return session, nil
}

func (db *DB) RevokeSession(ctx context.Context, tokenHash []byte, at time.Time) error {
	return db.inTx(ctx, func(tx pgx.Tx) error {
		var id, name string
		err := tx.QueryRow(ctx,
			`UPDATE sessions s SET revoked_at = $2
			 FROM operators o
			 WHERE s.token_hash = $1 AND s.revoked_at IS NULL AND o.id = s.operator_id
			 RETURNING s.id::text, o.name`,
			tokenHash, at).Scan(&id, &name)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return writeAudit(ctx, tx, at, name, "session.logout", "session", id, nil)
	})
}
