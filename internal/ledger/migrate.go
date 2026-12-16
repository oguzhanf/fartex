package ledger

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// The same advisory lock serializes ledger migration writes across API processes.
const migrationLockKey int64 = 0x466172746578

type migration struct {
	version int
	path    string
}

// Migrate applies pending embedded migrations and returns the number committed.
func Migrate(ctx context.Context, pool *pgxpool.Pool) (applied int, err error) {
	return migrate(ctx, pool, 0)
}

func migrate(ctx context.Context, pool *pgxpool.Pool, maxVersion int) (applied int, err error) {
	migrations, err := embeddedMigrations()
	if err != nil {
		return 0, err
	}

	err = migrationTransaction(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			CREATE TABLE IF NOT EXISTS schema_migrations (
				version int PRIMARY KEY,
				applied_at timestamptz NOT NULL DEFAULT now()
			)
		`)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("create ledger migration table: %w", err)
	}

	for _, migration := range migrations {
		if maxVersion > 0 && migration.version > maxVersion {
			break
		}
		var recorded bool
		err := migrationTransaction(ctx, pool, func(tx pgx.Tx) error {
			const recordedQuery = "SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)"
			if err := tx.QueryRow(ctx, recordedQuery, migration.version).Scan(&recorded); err != nil {
				return err
			}
			if recorded {
				// Logical restores retain the migration history. Reconcile even
				// when there is no schema change, under the same owner lock.
				if migration.version == 41 {
					// From 0048 the launcher invokes an unconditional containment
					// reset. Only use that path on startup if the switch is missing
					// or belongs to a different physical database.
					var admission bool
					if err := tx.QueryRow(ctx, recordedQuery, 48).Scan(&admission); err != nil {
						return err
					}
					sweep := "SELECT cancel_restored_approvals()"
					if admission {
						sweep = `SELECT CASE WHEN EXISTS (
							SELECT FROM containment_stop_state WHERE incarnation=credential_broker_incarnation()
						) THEN cancel_restored_decisions() ELSE cancel_restored_approvals() END`
					}
					_, err := tx.Exec(ctx, sweep)
					return err
				}
				return nil
			}
			sql, err := migrationFiles.ReadFile(migration.path)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "INSERT INTO schema_migrations (version) VALUES ($1)", migration.version)
			if err == nil && migration.version == 25 {
				// An upgrade is visible only once every existing case has a baseline.
				return checkpointGraphs(ctx, tx)
			}
			if err == nil && migration.version == 26 {
				return upgradeIdentities(ctx, tx)
			}
			return err
		})
		if err != nil {
			return applied, fmt.Errorf("apply ledger migration %04d: %w", migration.version, err)
		}
		if !recorded {
			applied++
		}
	}
	return applied, nil
}

func LatestSchemaVersion() (int, error) {
	migrations, err := embeddedMigrations()
	if err != nil {
		return 0, err
	}
	return migrations[len(migrations)-1].version, nil
}

func migrationTransaction(ctx context.Context, pool *pgxpool.Pool, migrate func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1::bigint)", migrationLockKey); err != nil {
			return err
		}
		return migrate(tx)
	})
}

func embeddedMigrations() ([]migration, error) {
	files, err := fs.Glob(migrationFiles, "migrations/*.sql")
	if err != nil {
		return nil, err
	}
	return orderMigrations(files)
}

func orderMigrations(files []string) ([]migration, error) {
	if len(files) == 0 {
		return nil, fmt.Errorf("no ledger migrations found")
	}
	migrations := make([]migration, 0, len(files))
	for _, file := range files {
		prefix, suffix, found := strings.Cut(path.Base(file), "_")
		version, err := strconv.Atoi(prefix)
		if !found || len(prefix) != 4 || strings.Trim(prefix, "0123456789") != "" || err != nil ||
			!strings.HasSuffix(suffix, ".sql") || suffix == ".sql" {
			return nil, fmt.Errorf("invalid ledger migration name %q", file)
		}
		migrations = append(migrations, migration{version: version, path: file})
	}
	sort.Slice(migrations, func(i, j int) bool {
		return migrations[i].version < migrations[j].version
	})
	for index, migration := range migrations {
		if index > 0 && migrations[index-1].version == migration.version {
			return nil, fmt.Errorf("duplicate ledger migration version %04d", migration.version)
		}
		if migration.version != index+1 {
			return nil, fmt.Errorf("expected ledger migration version %04d, found %04d", index+1, migration.version)
		}
	}
	return migrations, nil
}
