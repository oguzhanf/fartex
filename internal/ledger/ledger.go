package ledger

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type DB struct {
	*pgxpool.Pool
	// blobCheck says whether the stored file for a hash still exists. It is set
	// at start by the programs that share the evidence volume.
	blobCheck func(ctx context.Context, hash string) (bool, error)
	// evtxCheck says whether the stored file for a hash is a Windows event log.
	evtxCheck    func(ctx context.Context, hash string) (bool, error)
	graphReads   graphReadReceipts
	modelCursors agentEventCursors
}

// Open creates the pool without waiting for the database to accept connections.
func Open(ctx context.Context, databaseURL string) (*DB, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	return &DB{Pool: pool}, nil
}

func (db *DB) SchemaVersion(ctx context.Context) (int, error) {
	var version int
	err := db.QueryRow(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&version)
	return version, err
}

// ErrBlobMissing means the file for new evidence is no longer in the evidence
// store: another program removed it while it looked unreferenced. The caller
// puts the bytes again.
var ErrBlobMissing = errors.New("the stored file for this evidence is missing")

// SetBlobCheck installs the check that adding evidence runs, under the lock for
// the hash, to be sure that the file is still stored. Call it once at start,
// before the first request.
func (db *DB) SetBlobCheck(check func(ctx context.Context, hash string) (bool, error)) {
	db.blobCheck = check
}

// lockHash takes a lock, held to the end of the transaction, for one evidence
// hash. Adding evidence and discarding a file both take it, so the decision to
// remove a file and the addition of a row that names it cannot overlap.
func lockHash(ctx context.Context, tx pgx.Tx, hash string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "evidence-hash:"+hash)
	return err
}

// RemoveBlobIfUnreferenced is the decision of evidence.DiscardIfUnreferenced. In
// one transaction, under the lock for the hash, it checks that no evidence row
// names the hash and then calls remove. It reports whether remove was called and
// succeeded.
func (db *DB) RemoveBlobIfUnreferenced(ctx context.Context, hash string, remove func() error) (bool, error) {
	removed := false
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockHash(ctx, tx, hash); err != nil {
			return err
		}
		var used bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM evidence WHERE sha256 = $1)`, hash).Scan(&used); err != nil {
			return err
		}
		if used {
			return nil
		}
		if err := remove(); err != nil {
			return err
		}
		removed = true
		return nil
	})
	return removed && err == nil, err
}

// ReadPasswordFile reads a database password from a secret file: the content,
// without surrounding white space. The error names the file, never the content.
func ReadPasswordFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("the database password file could not be read: %w", err)
	}
	password := strings.TrimSpace(string(data))
	if password == "" {
		return "", errors.New("the database password file is empty")
	}
	return password, nil
}

// OpenWithPassword is Open with a password that is not in the URL. The URL
// carries the user, the host and the database; the password is given on its own
// (read once from a secret file, see ReadPasswordFile) and stays in memory.
func OpenWithPassword(ctx context.Context, databaseURL, password string) (*DB, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	if password != "" {
		config.ConnConfig.Password = password
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	return &DB{Pool: pool}, nil
}

// OpenWithPasswordFile opens the pool with the password read once from a file.
// An empty file name means the URL holds the password (development and tests).
func OpenWithPasswordFile(ctx context.Context, databaseURL, passwordFile string) (*DB, error) {
	if passwordFile == "" {
		return Open(ctx, databaseURL)
	}
	password, err := ReadPasswordFile(passwordFile)
	if err != nil {
		return nil, err
	}
	return OpenWithPassword(ctx, databaseURL, password)
}
