package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/procsec"
)

const (
	migrateWaitTimeout  = 60 * time.Second
	migrateRetryEvery   = 2 * time.Second
	schemaWaitTimeout   = 60 * time.Second
	schemaCheckInterval = 2 * time.Second
)

// migrateCommand is the one-shot step "fartex-api migrate". It is the only
// program that connects to the ledger as its owner. It waits for the ledger,
// applies the migrations, and sets the password of each service role from its
// secret file. It runs at every start, so it is written to be repeated: a
// migration that is applied is skipped and a password is set to the same value
// again. It prints plain progress lines and never a password.
//
// Environment: FARTEX_DB_OWNER_URL (user, host and database, no password),
// FARTEX_DB_OWNER_PASSWORD_FILE, and FARTEX_ROLE_PASSWORD_FILE_API, _COLLECTOR,
// _DETECT and _AGENTS. The separate brokered services can be provisioned
// through FARTEX_ROLE_PASSWORD_FILE_CONNECTORS and _CUSTODY when present.
// The analysis lanes use FARTEX_ROLE_PASSWORD_FILE_NORMALIZER and _SCANNER.
func migrateCommand(ctx context.Context, out io.Writer) error {
	ownerURL := os.Getenv("FARTEX_DB_OWNER_URL")
	if ownerURL == "" {
		return errors.New("The owner connection of the database is missing. Start Fartex with the launcher to set FARTEX_DB_OWNER_URL.")
	}
	ownerPassword, err := procsec.LoadSecret(os.Getenv("FARTEX_DB_OWNER_PASSWORD_FILE"))
	if err != nil {
		return errors.New("The database owner password file could not be read. Check the secrets folder of the Fartex state directory.")
	}
	rolePasswords := map[string]string{}
	for role, env := range map[string]string{
		ledger.RoleAPI:       "FARTEX_ROLE_PASSWORD_FILE_API",
		ledger.RoleCollector: "FARTEX_ROLE_PASSWORD_FILE_COLLECTOR",
		ledger.RoleDetect:    "FARTEX_ROLE_PASSWORD_FILE_DETECT",
		ledger.RoleAgents:    "FARTEX_ROLE_PASSWORD_FILE_AGENTS",
	} {
		password, err := ledger.ReadPasswordFile(os.Getenv(env))
		if err != nil {
			return fmt.Errorf("The password file of the database role %s could not be read. Check the secrets folder of the Fartex state directory.", role)
		}
		rolePasswords[role] = password
	}
	for role, env := range map[string]string{
		ledger.RoleConnectors: "FARTEX_ROLE_PASSWORD_FILE_CONNECTORS",
		ledger.RoleCustody:    "FARTEX_ROLE_PASSWORD_FILE_CUSTODY",
		ledger.RoleNormalizer: "FARTEX_ROLE_PASSWORD_FILE_NORMALIZER",
		ledger.RoleScanner:    "FARTEX_ROLE_PASSWORD_FILE_SCANNER",
	} {
		if path := os.Getenv(env); path != "" {
			password, err := ledger.ReadPasswordFile(path)
			if err != nil {
				return fmt.Errorf("The password file of the database role %s could not be read. Check the secrets folder of the Fartex state directory.", role)
			}
			rolePasswords[role] = password
		}
	}

	database, err := ledger.OpenWithPassword(ctx, ownerURL, ownerPassword)
	if err != nil {
		return errors.New("The database connection settings are invalid. Restart Fartex with the launcher.")
	}
	defer database.Close()
	if err := waitForDatabase(ctx, database, migrateWaitTimeout, migrateRetryEvery); err != nil {
		return errors.New("Fartex could not reach the database within 60 seconds. Check that the database is running and restart Fartex.")
	}
	applied, err := ledger.Migrate(ctx, database.Pool)
	if err != nil {
		return errors.New("Fartex could not apply the ledger migrations. Check that the database is running and that its owner account can update the schema.")
	}
	fmt.Fprintf(out, "The ledger schema is up to date (%d migrations applied now).\n", applied)
	if err := ledger.SetRolePasswords(ctx, database.Pool, rolePasswords); err != nil {
		return errors.New("Fartex could not set the passwords of the database roles. Check that the ledger migrations ran as the database owner.")
	}
	fmt.Fprintf(out, "The passwords of the %d database roles are set.\n", len(rolePasswords))
	return nil
}

// migrateAnalysisCommand provisions only the optional fleet's roles, after
// the ordinary owner migration has completed. It has no schema write path.
func migrateAnalysisCommand(ctx context.Context, out io.Writer) error {
	ownerURL := os.Getenv("FARTEX_DB_OWNER_URL")
	ownerPassword, err := procsec.LoadSecret(os.Getenv("FARTEX_DB_OWNER_PASSWORD_FILE"))
	if err != nil || ownerURL == "" {
		return errors.New("The analysis role setup could not read the database owner configuration.")
	}
	passwords := map[string]string{}
	for role, env := range map[string]string{
		ledger.RoleNormalizer: "FARTEX_ROLE_PASSWORD_FILE_NORMALIZER",
		ledger.RoleScanner:    "FARTEX_ROLE_PASSWORD_FILE_SCANNER",
	} {
		password, err := ledger.ReadPasswordFile(os.Getenv(env))
		if err != nil {
			return fmt.Errorf("The password file of the database role %s could not be read.", role)
		}
		passwords[role] = password
	}
	database, err := ledger.OpenWithPassword(ctx, ownerURL, ownerPassword)
	if err != nil {
		return errors.New("The database connection settings for analysis role setup are invalid.")
	}
	defer database.Close()
	want, err := ledger.LatestSchemaVersion()
	if err != nil {
		return errors.New("The required analysis schema version could not be determined.")
	}
	if err := waitForSchema(ctx, database, want, schemaWaitTimeout, schemaCheckInterval); err != nil {
		return err
	}
	if err := ledger.SetRolePasswords(ctx, database.Pool, passwords); err != nil {
		return errors.New("Fartex could not provision the two analysis roles.")
	}
	fmt.Fprintln(out, "The analysis database roles are ready.")
	return nil
}

// waitForSchema waits until the ledger has the schema version this program is
// built for. The service never migrates: the migrate step does, and the compose
// file starts the services after it. The wait is for a restart in the middle of
// an upgrade.
func waitForSchema(ctx context.Context, database *ledger.DB, want int, timeout, interval time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		attempt, cancelAttempt := context.WithTimeout(ctx, interval)
		version, err := database.SchemaVersion(attempt)
		cancelAttempt()
		if err == nil && version >= want {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("The ledger did not reach the schema that this version of Fartex needs. Check that the ledger-init step finished and that its image is the same version, then restart Fartex.")
		case <-time.After(interval):
		}
	}
}
