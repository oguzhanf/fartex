package ledger_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
	"github.com/oguzhanf/fartex/internal/reach"
)

type restoreRead struct{ ctx context.Context }

func (restoreRead) Close() error { return nil }

// This exercises a logical ledger restore with the separate credential volume
// retained. It does not prescribe queue or approval handling after recovery.
func TestM2CredentialRestoreCannotReopenGrants(t *testing.T) {
	if os.Getenv("FARTEX_TEST_DB_URL") == "" {
		t.Skip(ledgertest.SkipMessage)
	}
	for _, tool := range []string{"pg_dump", "pg_restore"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("logical restore requires PostgreSQL client tool %s", tool)
		}
	}
	for _, change := range []string{"rotate", "revoke"} {
		t.Run(change, func(t *testing.T) {
			checkCredentialRestore(t, change)
		})
	}
}

func checkCredentialRestore(t *testing.T, change string) {
	ctx := t.Context()
	f := newBrokeredFixture(t)
	incarnation := func() string {
		t.Helper()
		id, err := f.executor.StoreIncarnation(ctx)
		if err != nil || id == "" {
			t.Fatal("cannot read ledger incarnation")
		}
		return id
	}
	before := incarnation()
	root := t.TempDir()
	keyFile := filepath.Join(root, "key")
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil || os.WriteFile(keyFile, key[:], 0600) != nil {
		t.Fatal("cannot prepare disposable broker key")
	}
	clear(key[:])
	dials := 0
	dial := func(ctx context.Context, scope reach.Scope, use func(func(broker.Secret) error) error) (broker.Connection, error) {
		dials++
		if scope != f.scope {
			return nil, reach.ErrDenied
		}
		return restoreRead{ctx}, use(func(broker.Secret) error { return nil })
	}
	start := func(id string) *broker.Broker {
		t.Helper()
		b, err := broker.NewForIncarnation(filepath.Join(root, "volume"), keyFile, id,
			f.executor.ForBrokerIncarnation(id), map[string]broker.Dialer{f.scope.Target.ProfileID: dial})
		if err != nil {
			t.Fatal("cannot open incarnation-specific credential store")
		}
		return b
	}
	binding := f.scope.Target.CredentialBinding
	store := func(b *broker.Broker) int64 {
		t.Helper()
		var raw [32]byte
		if _, err := rand.Read(raw[:]); err != nil {
			t.Fatal("cannot generate fixture credential")
		}
		secret := broker.NewSecret(raw[:])
		clear(raw[:])
		defer secret.Destroy()
		rev, err := b.Store(binding, secret, time.Now().Add(5*time.Minute))
		if err != nil || rev <= 0 {
			t.Fatal("cannot store fixture binding")
		}
		return rev
	}
	old := start(before)
	revision := store(old)
	f.scope.Target.CredentialRevision = revision
	mustExec(t, f.roles.Owner, `UPDATE reach_targets SET authority=jsonb_set(authority,
		'{scope,target,credential_revision}',to_jsonb($1::bigint)) WHERE target_id=$2`, revision, f.scope.Target.ID)
	a, _ := f.start(t)
	conn, err := old.Open(ctx, a.Execution)
	if err != nil || conn == nil || dials != 1 || broker.CheckSession(conn.(restoreRead).ctx) != nil {
		t.Fatal("fixture must admit the original read")
	}
	restore := snapshotBrokerLedger(t, f, a.Execution)
	if change == "rotate" {
		if store(old) <= revision {
			t.Fatal("rotation did not advance binding revision")
		}
	} else if err := old.Revoke(binding); err != nil {
		t.Fatal("cannot revoke fixture binding")
	}
	if !errors.Is(broker.CheckSession(conn.(restoreRead).ctx), reach.ErrDenied) {
		t.Fatal("original read survived binding change")
	}
	deny := func(b *broker.Broker, phase string) {
		t.Helper()
		c, err := b.Open(ctx, a.Execution)
		if c != nil || !errors.Is(err, reach.ErrDenied) || !errors.Is(err, reach.ErrNoSession) || dials != 1 {
			t.Fatalf("%s: stale grant must be denied before dial", phase)
		}
	}
	deny(start(before), "restart after binding change")
	restore()
	after := incarnation()
	if after == before {
		t.Fatal("logical restore reused ledger incarnation")
	}
	if _, _, err := f.executor.ForBrokerIncarnation(before).VerifyBrokerOpen(ctx, a.Execution); !errors.Is(err, reach.ErrDenied) {
		t.Fatal("restored ledger did not reject old broker incarnation")
	}
	deny(old, "retained broker")
	fresh := start(after)
	if err := fresh.Revoke(binding); err == nil || errors.Is(err, broker.ErrSealed) {
		t.Fatal("restored namespace must open without the prior binding")
	}
	deny(fresh, "empty namespace")
	if store(fresh) == revision {
		t.Fatal("credential re-entry reused approved revision")
	}
	deny(fresh, "after re-entry")
	if !time.Now().Before(a.Deadline) {
		t.Fatal("restore outlasted original grant, replay checks inconclusive")
	}
}

// Scope the archive to the generated test schema. Keep both the dump and
// client diagnostics out of files and test logs.
func snapshotBrokerLedger(t *testing.T, f brokeredFixture, execution reach.Execution) func() {
	t.Helper()
	ctx := t.Context()
	owner := f.roles.Owner
	cfg := owner.Pool.Config().ConnConfig
	schema := cfg.RuntimeParams["search_path"]
	if !regexp.MustCompile(`^t_[0-9a-f]{16}$`).MatchString(schema) {
		t.Fatal("expected isolated ledgertest schema")
	}
	client := func(tool string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, tool, args...)
		cmd.Env = append(cmd.Environ(), "PGHOST="+cfg.Host, "PGPORT="+strconv.Itoa(int(cfg.Port)),
			"PGUSER="+cfg.User, "PGPASSWORD="+cfg.Password, "PGDATABASE="+cfg.Database)
		return cmd
	}
	var archive bytes.Buffer
	dump := client("pg_dump", "--no-password", "--format=custom", "--schema="+schema, "--strict-names")
	dump.Stdout = &archive
	if err := dump.Run(); err != nil || archive.Len() == 0 {
		t.Fatal("fixture pg_dump failed")
	}
	return func() {
		t.Helper()
		mustExec(t, owner, "DROP SCHEMA "+schema+" CASCADE")
		restore := client("pg_restore", "--no-password", "--single-transaction", "--dbname="+cfg.Database)
		restore.Stdin = &archive
		if err := restore.Run(); err != nil {
			t.Fatal("fixture pg_restore failed")
		}
		owner.Pool.Reset()
		f.connectorDB.Pool.Reset()
		var live bool
		err := owner.QueryRow(ctx, `SELECT EXISTS (SELECT FROM brokered_sessions
			WHERE collection_id=$1 AND worker=$2 AND generation=$3 AND closed_at IS NULL
			AND access_until>clock_timestamp())`, execution.CollectionID, execution.Worker, execution.LeaseGeneration).Scan(&live)
		if err != nil || !live {
			t.Fatal("restore did not preserve the unexpired session intent")
		}
	}
}
