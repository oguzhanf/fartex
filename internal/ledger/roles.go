package ledger

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The database roles of the services. Migration 0008_roles.sql creates them and
// grants each only what its code needs. Each service connects as its own role;
// only the one-shot migration step connects as the owner.
const (
	RoleAPI       = "fartex_api"
	RoleCollector = "fartex_collector"
	RoleDetect    = "fartex_detect"
	// RoleAgents is the investigator (M1d). Migration 0010_agents.sql creates it.
	RoleAgents = "fartex_agents"
	// RoleScopedWorker is only provisioned by the offline fixture harness.
	RoleScopedWorker = "fartex_scoped_worker"
	// Brokered collection services receive passwords only once independently wired.
	RoleConnectors = "fartex_connectors"
	RoleCustody    = "fartex_custody"
	// Analysis workers are provisioned only when their isolated lanes are enabled.
	RoleNormalizer = "fartex_normalizer"
	RoleScanner    = "fartex_scanner"
	// RoleBriefs is a fixture-only NOLOGIN role. Never provision a password.
	RoleBriefs      = "fartex_briefs"
	RoleBriefWorker = "fartex_brief_worker"
	// Task 12 provisions these independently. None is a default service.
	RoleExecutor            = "fartex_executor"
	RoleContainmentObserver = "fartex_containment_observer"
	RoleContainmentBroker   = "fartex_containment_broker"
	RoleContainmentVerifier = "fartex_containment_verifier"
)

// ServiceRoles lists the roles of the services.
var ServiceRoles = []string{RoleAPI, RoleCollector, RoleDetect, RoleAgents}

// scramIterations is the PBKDF2 iteration count of the verifiers, the default of PostgreSQL.
const scramIterations = 4096

// ScramVerifier is the SCRAM-SHA-256 verifier that PostgreSQL stores for a
// password: "SCRAM-SHA-256$<iterations>:<salt>$<StoredKey>:<ServerKey>". The
// server can check a sign-in with it and cannot recover the password from it.
// The password must already be in the form that SCRAM uses (plain ASCII for the
// generated secrets, so no normalisation step is needed).
func ScramVerifier(password string, salt []byte, iterations int) string {
	salted, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	if err != nil {
		// Not reachable: the length and the hash are fixed.
		panic("ledger: pbkdf2: " + err.Error())
	}
	mac := func(key []byte, text string) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(text))
		return h.Sum(nil)
	}
	clientKey := mac(salted, "Client Key")
	stored := sha256.Sum256(clientKey)
	serverKey := mac(salted, "Server Key")
	enc := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", iterations, enc(salt), enc(stored[:]), enc(serverKey))
}

// SetRolePasswords sets the password of each named service role. It must run as
// the owner. It computes the SCRAM verifier here and sends only that, so the
// password never reaches the server, its logs or a statement text. Unknown
// roles and empty or multi-line passwords are refused.
func SetRolePasswords(ctx context.Context, pool *pgxpool.Pool, passwords map[string]string) error {
	roles := slices.Concat(ServiceRoles, []string{RoleConnectors, RoleCustody, RoleNormalizer, RoleScanner,
		RoleExecutor, RoleContainmentObserver, RoleContainmentBroker, RoleContainmentVerifier})
	for role, password := range passwords {
		if !slices.Contains(roles, role) {
			return fmt.Errorf("%q is not a Fartex service role", role)
		}
		if password == "" || strings.ContainsAny(password, "\r\n\x00") {
			return errors.New("a role password is empty or has a line break")
		}
	}
	for _, role := range roles {
		password, ok := passwords[role]
		if !ok {
			continue
		}
		salt := make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return err
		}
		verifier := ScramVerifier(password, salt, scramIterations)
		// The role name comes from the fixed list and the verifier is base64 and
		// punctuation, so quoting is a second line of defence, not the first.
		statement := "ALTER ROLE " + role + " PASSWORD '" + strings.ReplaceAll(verifier, "'", "''") + "'"
		if _, err := pool.Exec(ctx, statement); err != nil {
			return fmt.Errorf("set the password of %s: %w", role, err)
		}
	}
	return nil
}

// MigrateTo applies the pending embedded migrations up to and including
// maxVersion (0 means all) and returns the number committed. Migrate is
// MigrateTo with no limit. A limit exists so a test can build the schema of an
// earlier version and upgrade it.
func MigrateTo(ctx context.Context, pool *pgxpool.Pool, maxVersion int) (applied int, err error) {
	return migrate(ctx, pool, maxVersion)
}
