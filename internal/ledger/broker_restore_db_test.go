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
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
	"github.com/oguzhanf/fartex/internal/reach"
)

type restoreRead struct{ ctx context.Context }

func (restoreRead) Close() error { return nil }

// Simulate the changed relation identity without running the recovery step.
// All grants, signatures, leases and registered authority still match.
func TestM2RestoreFencesRequestsBeforeSweep(t *testing.T) {
	ctx := t.Context()
	f := newBrokeredFixture(t)
	a, _ := f.start(t)
	pending := f.request(t, f.scope)
	queued := f.approve(t, f.request(t, f.scope))
	owner := f.roles.Owner
	legacy := ledger.NewReach(owner, reach.GoPolicy{Revision: f.scope.PolicyRevision}, f.key)
	if _, err := legacy.VerifyReach(ctx, a.CaseID, a.Execution); err != nil {
		t.Fatal("original lease must be usable")
	}
	mustExec(t, owner, "ALTER TABLE schema_migrations RENAME TO test_prior_migrations")
	mustExec(t, owner, "CREATE TABLE schema_migrations AS TABLE test_prior_migrations")
	if _, err := f.service.ApproveReach(ctx, a.CaseID, pending.ID, pending.Revision, f.approver); !errors.Is(err, reach.ErrDenied) {
		t.Error("restored pending request accepted a decision")
	}
	if _, err := legacy.VerifyReach(ctx, a.CaseID, a.Execution); !errors.Is(err, reach.ErrDenied) {
		t.Error("legacy verifier accepted the restored lease")
	}
	if err := f.executor.ReserveBrokered(ctx, a.CaseID, a.Execution, reach.Usage{Requests: 1}); !errors.Is(err, reach.ErrDenied) {
		t.Error("restored live session could dispatch a read")
	}
	if err := owner.TouchJob(ctx, a.Execution.JobID, a.Execution.Worker); sqlState(err) != "42501" {
		t.Error("legacy worker could renew a restored lease")
	}
	assertNoRestoreClaim(t, f)
	if count(t, owner, "SELECT count(*) FROM jobs WHERE id=$1 AND status='queued' AND attempts=0", queued.JobID) != 1 {
		t.Error("claim changed the restored queued job")
	}
	if !time.Now().Before(a.Deadline) {
		t.Fatal("fixture outlasted the lease")
	}
}

func assertNoRestoreClaim(t *testing.T, f brokeredFixture) {
	t.Helper()
	if a, err := f.executor.ClaimBrokered(t.Context(), "fixture-worker"); err != nil || a != nil {
		t.Error("expected no claimable brokered job")
	}
	if j, err := f.roles.Owner.ClaimJob(t.Context(), []string{ledger.JobReach}, "fixture-worker"); err != nil || j != nil {
		t.Error("expected no claimable legacy collection job")
	}
}

func TestM2RestoreSweepIsAtomicAndScoped(t *testing.T) {
	ctx := t.Context()
	f := newBrokeredFixture(t)
	owner := f.roles.Owner
	pending := f.request(t, f.scope)
	queued := f.request(t, f.scope)
	old := f.approve(t, queued)
	denied := f.request(t, f.scope)
	if err := f.service.DenyReach(ctx, f.scope.CaseID, denied.ID, denied.Revision, f.approver); err != nil {
		t.Fatal("cannot prepare terminal request")
	}
	mustExec(t, owner, "ALTER TABLE schema_migrations RENAME TO test_prior_migrations")
	mustExec(t, owner, "CREATE TABLE schema_migrations AS TABLE test_prior_migrations")
	current := f.request(t, f.scope)
	fresh := f.approve(t, f.request(t, f.scope))

	mustExec(t, owner, `ALTER TABLE audit_log ADD CONSTRAINT fixture_no_cancellation
		CHECK (action <> 'reach.cancelled_after_restore') NOT VALID`)
	var n int
	if err := owner.QueryRow(ctx, "SELECT cancel_restored_approvals()").Scan(&n); sqlState(err) != "23514" {
		t.Fatal("sweep must fail when the audit write fails")
	}
	if count(t, owner, "SELECT count(*) FROM reach_restore_cancellations") != 0 ||
		count(t, owner, "SELECT count(*) FROM case_events WHERE type='reach.cancelled_after_restore'") != 0 ||
		count(t, owner, "SELECT count(*) FROM jobs WHERE id=$1 AND status='queued'", old.JobID) != 1 {
		t.Fatal("failed sweep left partial changes")
	}
	mustExec(t, owner, "ALTER TABLE audit_log DROP CONSTRAINT fixture_no_cancellation")
	sweepRestoredRequests(t, f, 2)
	sweepRestoredRequests(t, f, 0)
	assertRestoreCancellation(t, f, pending)
	assertRestoreCancellation(t, f, queued)
	if count(t, owner, "SELECT count(*) FROM reach_restore_cancellations") != 2 {
		t.Fatal("sweep cancelled current or terminal requests")
	}
	if v, err := f.roles.API.ReachRequest(ctx, f.scope.CaseID, denied.ID, f.approver.ID); err != nil || v.State != "denied" {
		t.Fatal("sweep changed a prior denial")
	}
	if a, err := f.executor.ClaimBrokered(ctx, "fixture-worker"); err != nil || a == nil || a.Execution.JobID != fresh.JobID {
		t.Fatal("sweep affected the current approval")
	}
	f.approve(t, current)
}

// This exercises a logical ledger restore with the separate credential volume
// retained, including pending, queued and already dispatched requests.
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
	a, running := f.start(t)
	pending := f.request(t, f.scope)
	queued := f.request(t, f.scope)
	grant := f.approve(t, queued)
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
	assertNoRestoreClaim(t, f)
	// Recovery must run on ordinary startup even when the dump already
	// contains the latest schema and there are no migrations to apply.
	if n, err := ledger.Migrate(ctx, f.roles.Owner.Pool); err != nil || n != 0 {
		t.Fatalf("startup after logical restore applied %d migrations: %v", n, err)
	}
	checkCancelled := func(phase string) {
		t.Helper()
		assertNoRestoreClaim(t, f)
		for _, r := range []reach.Request{pending, queued, running} {
			assertRestoreCancellation(t, f, r)
		}
		if count(t, f.roles.Owner, "SELECT count(*) FROM reach_decisions WHERE request_id=$1", pending.ID) != 0 {
			t.Fatal("restored pending request acquired a decision")
		}
		// A pending request never had execution IDs. Supplying its request
		// ID in their place cannot authorize a session.
		for _, e := range []reach.Execution{
			{CollectionID: pending.ID, JobID: pending.ID, Worker: "fixture-worker", LeaseGeneration: 1},
			{CollectionID: grant.CollectionID, JobID: grant.JobID, Worker: "fixture-worker", LeaseGeneration: 1},
			a.Execution,
		} {
			if err := f.executor.BeginBrokeredSession(ctx, a.CaseID, e, f.scope.ExpiresAt); !errors.Is(err, reach.ErrDenied) {
				t.Fatalf("%s: restored request admitted dispatch", phase)
			}
			if err := f.executor.ReserveBrokered(ctx, a.CaseID, e, reach.Usage{Requests: 1}); !errors.Is(err, reach.ErrDenied) {
				t.Fatalf("%s: restored request admitted a reservation", phase)
			}
			if c, err := fresh.Open(ctx, e); c != nil || !errors.Is(err, reach.ErrDenied) || !errors.Is(err, reach.ErrNoSession) || dials != 1 {
				t.Fatalf("%s: restored request must be denied before dial", phase)
			}
		}
		if count(t, f.roles.Owner, `SELECT count(*) FROM jobs WHERE id IN ($1,$2) AND status='failed'
			AND locked_by IS NULL AND locked_at IS NULL`, grant.JobID, a.Execution.JobID) != 2 {
			t.Fatal("restored jobs were not fenced")
		}
		if count(t, f.roles.Owner, `SELECT count(*) FROM brokered_sessions WHERE collection_id=$1 AND closed_at IS NULL`, a.Execution.CollectionID) != 1 ||
			count(t, f.roles.Owner, "SELECT count(*) FROM brokered_outcomes") != 0 {
			t.Fatal("cancellation must not certify closure or invent an outcome for an uncertain read")
		}
		if count(t, f.roles.Owner, `SELECT count(*) FROM audit_log WHERE action='reach.cancelled_after_restore'
			AND (detail->>'reconciliation_required')::boolean = (object_id=$1::text)`, running.ID) != 3 {
			t.Fatal("only the previously dispatched read requires reconciliation")
		}
	}
	checkCancelled("empty namespace")
	rebound := store(fresh)
	if rebound == revision {
		t.Fatal("credential re-entry reused approved revision")
	}
	f.scope.Target.CredentialRevision = rebound
	mustExec(t, f.roles.Owner, `UPDATE reach_targets SET authority=jsonb_set(authority,
		'{scope,target,credential_revision}',to_jsonb($1::bigint)) WHERE target_id=$2`, rebound, f.scope.Target.ID)
	checkCancelled("after re-entry")
	preview := f.request(t, f.scope)
	sweepRestoredRequests(t, f, 0)
	assertNoRestoreClaim(t, f)
	if _, err := f.service.ApproveReach(ctx, a.CaseID, preview.ID, preview.Revision, f.requester); !errors.Is(err, reach.ErrDenied) {
		t.Fatal("fresh request allowed self-approval")
	}
	approved := f.approve(t, preview)
	sweepRestoredRequests(t, f, 0)
	for _, r := range []reach.Request{pending, queued, running} {
		assertRestoreCancellation(t, f, r)
	}
	next, err := f.executor.ClaimBrokered(ctx, "fixture-worker")
	if err != nil || next == nil || next.RequestID != preview.ID || next.Execution.JobID != approved.JobID {
		t.Fatal("fresh approval did not produce a claimable job")
	}
	if err := f.executor.BeginBrokeredSession(ctx, next.CaseID, next.Execution, next.Scope.ExpiresAt); err != nil {
		t.Fatal("fresh approval did not admit dispatch")
	}
	c, err := fresh.Open(ctx, next.Execution)
	if err != nil || c == nil || dials != 2 || broker.CheckSession(c.(restoreRead).ctx) != nil {
		t.Fatal("fresh approval did not authorize exactly one new read")
	}
	if err := fresh.Revoke(binding); err != nil {
		t.Fatal("cannot release fixture binding")
	}
	if !time.Now().Before(a.Deadline) {
		t.Fatal("restore outlasted original grant, replay checks inconclusive")
	}
}

func sweepRestoredRequests(t *testing.T, f brokeredFixture, want int) {
	t.Helper()
	var got int
	if err := f.roles.Owner.QueryRow(t.Context(), "SELECT cancel_restored_approvals()").Scan(&got); err != nil {
		t.Fatalf("restore sweep: %v", err)
	}
	if got != want {
		t.Fatalf("cancelled %d requests, want %d", got, want)
	}
}

func assertRestoreCancellation(t *testing.T, f brokeredFixture, r reach.Request) {
	t.Helper()
	ctx := t.Context()
	v, err := f.roles.API.ReachRequest(ctx, f.scope.CaseID, r.ID, f.approver.ID)
	if err != nil || v.State != "cancelled" || v.CanApprove || v.JobStatus != "" || v.OutcomeStatus != "" {
		t.Fatal("restored request must appear cancelled and unavailable for approval")
	}
	if _, err := f.service.ApproveReach(ctx, f.scope.CaseID, r.ID, r.Revision, f.approver); !errors.Is(err, reach.ErrDenied) {
		t.Fatal("cancelled request accepted approval")
	}
	for _, query := range []string{
		`SELECT count(*) FROM reach_restore_cancellations WHERE request_id=$1 AND reason='Cancelled after restore — request again'`,
		`SELECT count(*) FROM audit_log WHERE object_id=$1::text AND action='reach.cancelled_after_restore'`,
		`SELECT count(*) FROM case_events WHERE payload->>'request_id'=$1::text AND type='reach.cancelled_after_restore'`,
	} {
		if count(t, f.roles.Owner, query, r.ID) != 1 {
			t.Fatalf("expected exactly one cancellation record for %s", query)
		}
	}
}

// Scope the archive to the generated test schema. Keep both the dump and
// client diagnostics out of files and test logs.
func snapshotBrokerLedger(t *testing.T, f brokeredFixture, execution reach.Execution) func() {
	t.Helper()
	ctx := t.Context()
	owner := f.roles.Owner
	restore := snapshotLedger(t, owner)
	return func() {
		t.Helper()
		restore()
		f.roles.API.Pool.Reset()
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

func snapshotLedger(t *testing.T, owner *ledger.DB) func() {
	t.Helper()
	ctx := t.Context()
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
	}
}
