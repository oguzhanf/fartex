package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/oguzhanf/fartex/internal/ledger"
)

// newDatabase makes an empty database on the test server and returns the URL of
// the owner. The migrate command runs in the public schema of a real ledger, so
// the test gets a database of its own and drops it at the end.
func newDatabase(t *testing.T) (ownerURL string, name string) {
	t.Helper()
	base := os.Getenv("FARTEX_TEST_DB_URL")
	if base == "" {
		t.Skip("FARTEX_TEST_DB_URL is not set, so this database test is skipped.")
	}
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	name = "fxsec_mig_" + hex.EncodeToString(raw[:])
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		admin.Close(ctx)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
		admin.Close(context.Background())
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String(), name
}

func secretFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// setMigrateEnv gives the migrate command what the compose file gives it: the
// owner URL without a password, and files for the owner and the role passwords.
func setMigrateEnv(t *testing.T, ownerURL string) (roleURL func(role string) string, passwords map[string]string) {
	t.Helper()
	u, err := url.Parse(ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	ownerPassword, _ := u.User.Password()
	dir := t.TempDir()
	noPassword := *u
	noPassword.User = url.User(u.User.Username())
	t.Setenv("FARTEX_DB_OWNER_URL", noPassword.String())
	t.Setenv("FARTEX_DB_OWNER_PASSWORD_FILE", secretFile(t, dir, "db_owner", ownerPassword))
	passwords = map[string]string{
		ledger.RoleAPI: strings.Repeat("a1", 32), ledger.RoleCollector: strings.Repeat("b2", 32), ledger.RoleDetect: strings.Repeat("c3", 32),
		ledger.RoleAgents: strings.Repeat("d4", 32),
	}
	t.Setenv("FARTEX_ROLE_PASSWORD_FILE_API", secretFile(t, dir, "db_api", passwords[ledger.RoleAPI]))
	t.Setenv("FARTEX_ROLE_PASSWORD_FILE_COLLECTOR", secretFile(t, dir, "db_collector", passwords[ledger.RoleCollector]))
	t.Setenv("FARTEX_ROLE_PASSWORD_FILE_DETECT", secretFile(t, dir, "db_detect", passwords[ledger.RoleDetect]))
	t.Setenv("FARTEX_ROLE_PASSWORD_FILE_AGENTS", secretFile(t, dir, "db_agents", passwords[ledger.RoleAgents]))
	return func(role string) string {
		ru := noPassword
		ru.User = url.User(role)
		return ru.String()
	}, passwords
}

func TestMigrateCommandMigratesAsOwnerAndSetsTheRolePasswords(t *testing.T) {
	ownerURL, _ := newDatabase(t)
	roleURL, passwords := setMigrateEnv(t, ownerURL)
	ctx := context.Background()
	var out bytes.Buffer
	if err := migrateCommand(ctx, &out); err != nil {
		t.Fatalf("migrate: %v\n%s", err, out.String())
	}
	for _, secret := range passwords {
		if strings.Contains(out.String(), secret) {
			t.Fatal("the migrate output holds a role password")
		}
	}
	latest, err := ledger.LatestSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	// Each role signs in with its password from the file, and does its first job.
	for role, password := range passwords {
		db, err := ledger.OpenWithPassword(ctx, roleURL(role), password)
		if err != nil {
			t.Fatal(err)
		}
		version, err := db.SchemaVersion(ctx)
		db.Close()
		if err != nil || version != latest {
			t.Errorf("%s: schema version %d, %v; want %d", role, version, err, latest)
		}
	}
	// A second run changes nothing and still works (the step runs at every start).
	out.Reset()
	if err := migrateCommand(ctx, &out); err != nil {
		t.Fatalf("second migrate: %v\n%s", err, out.String())
	}
	// A role does not sign in with another role's password.
	bad, err := ledger.OpenWithPassword(ctx, roleURL(ledger.RoleDetect), passwords[ledger.RoleAPI])
	if err == nil {
		defer bad.Close()
		if _, err := bad.SchemaVersion(ctx); err == nil {
			t.Error("the detect role signed in with the api password")
		}
	}
}

func TestMigrateCommandFailsPlainlyWithoutItsSecrets(t *testing.T) {
	ownerURL, _ := newDatabase(t)
	setMigrateEnv(t, ownerURL)
	t.Setenv("FARTEX_ROLE_PASSWORD_FILE_DETECT", filepath.Join(t.TempDir(), "missing"))
	var out bytes.Buffer
	err := migrateCommand(context.Background(), &out)
	if err == nil {
		t.Fatal("a missing role password file was accepted")
	}
	t.Setenv("FARTEX_DB_OWNER_PASSWORD_FILE", "")
	t.Setenv("FARTEX_DB_OWNER_URL", "")
	if err := migrateCommand(context.Background(), &out); err == nil {
		t.Fatal("a missing owner connection was accepted")
	}
}

func TestMigrateCommandNeverRunsInTheApiService(t *testing.T) {
	// The api connects as its own role, which cannot migrate. Its start waits for
	// the schema that the migrate step made, and does not migrate itself.
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(source), "ledger.Migrate(") {
		t.Error("main.go of the api calls ledger.Migrate: migrations run only in the one-shot step")
	}
}

func TestWaitForSchemaWaitsForTheMigrationStep(t *testing.T) {
	ownerURL, _ := newDatabase(t)
	ctx := context.Background()
	owner, err := ledger.Open(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	latest, _ := ledger.LatestSchemaVersion()

	// An empty database never reaches the latest schema: a plain error, after the wait.
	start := time.Now()
	if err := waitForSchema(ctx, owner, latest, 600*time.Millisecond, 100*time.Millisecond); err == nil {
		t.Fatal("an empty database was accepted")
	} else if strings.Contains(err.Error(), "SELECT") {
		t.Errorf("the message is not plain: %v", err)
	}
	if time.Since(start) < 500*time.Millisecond {
		t.Error("it did not wait")
	}
	// The migration step finishes while the api waits.
	done := make(chan error, 1)
	go func() { done <- waitForSchema(ctx, owner, latest, 20*time.Second, 100*time.Millisecond) }()
	time.Sleep(300 * time.Millisecond)
	if _, err := ledger.Migrate(ctx, owner.Pool); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("after the migration: %v", err)
	}
}

func TestMigrateCommandNeedsThePasswordFileOfTheInvestigatorRole(t *testing.T) {
	ownerURL, _ := newDatabase(t)
	setMigrateEnv(t, ownerURL)
	t.Setenv("FARTEX_ROLE_PASSWORD_FILE_AGENTS", filepath.Join(t.TempDir(), "missing"))
	var out bytes.Buffer
	err := migrateCommand(context.Background(), &out)
	if err == nil || !strings.Contains(err.Error(), ledger.RoleAgents) {
		t.Fatalf("a missing agents password file: err = %v, want a plain error that names %s", err, ledger.RoleAgents)
	}
}

// The investigator role has no password in the migrations. Only the migrate step
// sets it, from FARTEX_ROLE_PASSWORD_FILE_AGENTS. After it the role signs in with that
// password and with no other, and it reads what it must (its own tables). (Roles are
// shared by the whole database server, so the state before the step is not asserted.)
func TestMigrateCommandSetsThePasswordOfTheInvestigatorRole(t *testing.T) {
	ownerURL, _ := newDatabase(t)
	roleURL, passwords := setMigrateEnv(t, ownerURL)
	// A password that no other test or earlier run uses: roles are shared by the whole server, and
	// a password that an earlier test set would hide a step that skips this role.
	passwords[ledger.RoleAgents] = strings.Repeat("e5", 24) + "-" + fmt.Sprint(time.Now().UnixNano())
	t.Setenv("FARTEX_ROLE_PASSWORD_FILE_AGENTS", secretFile(t, t.TempDir(), "db_agents", passwords[ledger.RoleAgents]))
	ctx := context.Background()

	var out bytes.Buffer
	if err := migrateCommand(ctx, &out); err != nil {
		t.Fatalf("migrate: %v\n%s", err, out.String())
	}
	db, err := ledger.OpenWithPassword(ctx, roleURL(ledger.RoleAgents), passwords[ledger.RoleAgents])
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var runs int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM agent_runs`).Scan(&runs); err != nil {
		t.Fatalf("the investigator role cannot read agent_runs with its password: %v", err)
	}
	var user string
	if err := db.QueryRow(ctx, `SELECT current_user`).Scan(&user); err != nil || user != ledger.RoleAgents {
		t.Fatalf("signed in as %q, %v; want %s", user, err, ledger.RoleAgents)
	}
	// It does not sign in with the password of another role.
	for _, other := range []string{ledger.RoleAPI, ledger.RoleCollector, ledger.RoleDetect} {
		bad, err := ledger.OpenWithPassword(ctx, roleURL(ledger.RoleAgents), passwords[other])
		if err != nil {
			continue
		}
		_, err = bad.SchemaVersion(ctx)
		bad.Close()
		if err == nil {
			t.Errorf("the investigator role signed in with the password of %s", other)
		}
	}
}
