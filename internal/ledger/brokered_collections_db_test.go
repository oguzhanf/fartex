package ledger_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oguzhanf/fartex/internal/collector/brokered"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
	"github.com/oguzhanf/fartex/internal/reach"
)

type brokeredFixture struct {
	reachFixture
	connectorDB, custodyDB *ledger.DB
	executor, custodian    *ledger.BrokeredLedger
	signer                 evidence.CustodySigner
	custodyKey             evidence.CustodyVerificationKey
}

func newBrokeredFixture(t *testing.T) brokeredFixture {
	t.Helper()
	return brokeredFixtureWithRoles(t, ledgertest.OpenRoles(t))
}

func brokeredFixtureWithRoles(t *testing.T, roles *ledgertest.Roles) brokeredFixture {
	t.Helper()
	f := brokeredFixture{reachFixture: newReachFixture(t, roles)}
	f.scope.Limits.Deadline = 30 * time.Second
	mustExec(t, roles.Owner, "UPDATE reach_targets SET authority=jsonb_set(authority,'{scope,limits,deadline_ns}',to_jsonb($1::bigint))", int64(f.scope.Limits.Deadline))
	if err := ledger.SetRolePasswords(t.Context(), roles.Owner.Pool, map[string]string{
		ledger.RoleConnectors: ledgertest.TestRolePassword(ledger.RoleConnectors),
		ledger.RoleCustody:    ledgertest.TestRolePassword(ledger.RoleCustody),
	}); err != nil {
		t.Fatal(err)
	}
	f.connectorDB = openBrokeredRole(t, roles, ledger.RoleConnectors)
	f.custodyDB = openBrokeredRole(t, roles, ledger.RoleCustody)
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.custodyKey = evidence.CustodyVerificationKey{Reference: "fixture-custody", PublicKey: public}
	f.signer, err = evidence.NewEd25519CustodySigner(f.custodyKey.Reference, private)
	if err != nil {
		t.Fatal(err)
	}
	policy := reach.GoPolicy{Revision: f.scope.PolicyRevision}
	f.executor = ledger.NewBrokered(f.connectorDB, policy, f.key, f.custodyKey)
	f.custodian = ledger.NewBrokered(f.custodyDB, policy, f.key, f.custodyKey)
	return f
}

func openBrokeredRole(t *testing.T, roles *ledgertest.Roles, name string) *ledger.DB {
	t.Helper()
	pool, err := pgxpool.NewWithConfig(t.Context(), roles.RoleConfig(name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	return &ledger.DB{Pool: pool}
}

func TestM2BrokeredStaleApprovalDoesNotBlockQueue(t *testing.T) {
	for _, change := range []string{"approver revision", "approval key"} {
		t.Run(change, func(t *testing.T) {
			f := newBrokeredFixture(t)
			ctx := t.Context()
			owner := f.roles.Owner
			stale := f.approve(t, f.request(t, f.scope))
			mustExec(t, owner, `UPDATE jobs SET run_after=now()-interval '1 minute' WHERE id=$1`, stale.JobID)
			// Free the fixture names for a second case with independent operators.
			mustExec(t, owner, `UPDATE operators SET name='first ' || name WHERE id IN ($1,$2)`, f.requester.ID, f.approver.ID)
			next := newReachFixture(t, f.roles)
			switch change {
			case "approver revision":
				mustExec(t, owner, `UPDATE reach_memberships SET revision=revision+1 WHERE actor_id=$1`, f.approver.ID)
			case "approval key":
				key := make([]byte, 32)
				if _, err := rand.Read(key); err != nil {
					t.Fatal(err)
				}
				policy := reach.GoPolicy{Revision: next.scope.PolicyRevision}
				next.service = ledger.NewReach(f.roles.API, policy, key)
				f.executor = ledger.NewBrokered(f.connectorDB, policy, key, f.custodyKey)
			}
			fresh := next.approve(t, next.request(t, next.scope))
			var claimed bool
			for range 2 {
				a, err := f.executor.ClaimBrokered(ctx, "fixture-worker")
				if a == nil {
					t.Logf("no claim: %v", err)
					continue
				}
				if err != nil || a.Execution.JobID != fresh.JobID || a.CaseID != next.scope.CaseID {
					t.Fatal("unexpected claim or execution of stale approval")
				}
				// A later transaction cannot turn a committed lease into a failed claim.
				refused(t, f.connectorDB, "reject committed claim",
					`SELECT brokered_operate($1,$2,$3,$4,$5,'reject_claim',NULL,0,0,0,0)`,
					a.CaseID, fresh.CollectionID, fresh.JobID, a.Execution.Worker, a.Execution.LeaseGeneration)
				claimed = true
				break
			}
			if !claimed {
				t.Error("second case blocked after two polls")
			}
			var failed bool
			err := owner.QueryRow(ctx, `SELECT status='failed' AND finished_at IS NOT NULL
				AND locked_at IS NULL AND locked_by IS NULL AND error ILIKE '%approval%'
				AND (SELECT count(*) FROM audit_log WHERE action='reach.claim_failed'
					AND object_type='reach_request' AND object_id=$2 AND detail->>'reason'=j.error
					AND detail->>'collection_id'=$3 AND at=j.finished_at)=1
				AND NOT EXISTS (SELECT FROM brokered_sessions WHERE collection_id=$3::text::uuid)
				FROM jobs j WHERE id=$1`, stale.JobID, stale.RequestID, stale.CollectionID).Scan(&failed)
			if err != nil || !failed {
				t.Fatalf("expected failed job, readable reason, one audit record and no session: %v", err)
			}
		})
	}
}

func (f brokeredFixture) start(t *testing.T) (*reach.Attempt, reach.Request) {
	t.Helper()
	r := f.request(t, f.scope)
	g := f.approve(t, r)
	a, err := f.executor.ClaimBrokered(t.Context(), "fixture-worker")
	if err != nil || a == nil || a.Execution.JobID != g.JobID {
		t.Fatalf("claim: %+v, %v", a, err)
	}
	if err := f.executor.BeginBrokeredSession(t.Context(), a.CaseID, a.Execution, a.Scope.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	return a, r
}

func (f brokeredFixture) sign(t *testing.T, a *reach.Attempt, o *evidence.AcquisitionObject, status string) evidence.SignedCustodyRecord {
	t.Helper()
	m, err := f.signer.SignManifest(t.Context(), evidence.AcquisitionManifest{
		TenantID: a.Scope.TenantID, CaseID: a.CaseID, CollectionID: a.Execution.CollectionID,
		JobID: a.Execution.JobID, Worker: a.Execution.Worker, LeaseGeneration: a.Execution.LeaseGeneration,
		RequestID: a.RequestID, AuthorityRecord: a.AuthorityRecord, AuthorityDigest: a.AuthorityDigest,
		RequesterID: a.RequesterID, ApproverID: a.ApproverID, Source: a.Scope.Target.Source,
		SourceOwner: a.SourceOwner, CollectorVersion: "fixture-1", ProfileID: a.Scope.Target.ProfileID,
		TargetID: a.Scope.Target.ID, TargetRevision: a.Scope.Target.Revision, PolicyRevision: a.Scope.PolicyRevision,
		ProfileRevision: a.Scope.Target.ProfileRevision, RequestedStart: a.Scope.WindowStart, RequestedEnd: a.Scope.WindowEnd,
		ReceivedAt: time.Now().UTC(), Object: o, Status: status,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func testBrokeredObject(a *reach.Attempt, key string) evidence.AcquisitionObject {
	return evidence.AcquisitionObject{ObjectKey: key, Version: "private-fixture-version",
		OriginalName: "private-fixture-filename", ProviderReceipt: "private-fixture-provider-receipt",
		SourceTime: a.Scope.WindowStart.Add(time.Second), SHA256: hashOf("fixture native bytes"), Size: 20}
}

func assertBrokeredDenied(t *testing.T, err error, boundary string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s passed a denied collection operation", boundary)
	}
}

func (f brokeredFixture) reserve(t *testing.T, a *reach.Attempt, size int64) {
	t.Helper()
	if err := f.executor.ReserveBrokered(t.Context(), a.CaseID, a.Execution, reach.Usage{Objects: 1, Bytes: size}); err != nil {
		t.Fatal(err)
	}
}

func (f brokeredFixture) commit(t *testing.T, a *reach.Attempt, record evidence.SignedCustodyRecord) {
	t.Helper()
	if err := f.custodian.CommitBrokered(t.Context(), a.CaseID, a.Execution, record); err != nil {
		t.Fatal(err)
	}
}

func (f brokeredFixture) checkpoint(t *testing.T, a *reach.Attempt, cursor reach.Cursor) (reach.Checkpoint, evidence.SignedCustodyRecord) {
	t.Helper()
	checkpoint := reach.Checkpoint{Cursor: cursor, Coverage: reach.Coverage{State: reach.CoverageUnknown}}
	return checkpoint, f.signCheckpoint(t, a, checkpoint)
}

func (f brokeredFixture) signCheckpoint(t *testing.T, a *reach.Attempt, checkpoint reach.Checkpoint) evidence.SignedCustodyRecord {
	t.Helper()
	record, err := f.signer.SignCheckpoint(t.Context(), evidence.CheckpointReceipt{
		TenantID: a.Scope.TenantID, CaseID: a.CaseID, CollectionID: a.Execution.CollectionID,
		JobID: a.Execution.JobID, Worker: a.Execution.Worker, LeaseGeneration: a.Execution.LeaseGeneration,
		RequestID: a.RequestID, CursorSHA256: hashOf(string(checkpoint.Cursor)), RecordedAt: time.Now().UTC(), Coverage: checkpoint.Coverage,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func TestM2ExecutorLedgerDurableGap(t *testing.T) {
	const previous = 15
	latest, err := ledger.LatestSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fresh", "upgraded from 15"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			var f brokeredFixture
			if name == "fresh" {
				f = newBrokeredFixture(t)
			} else {
				old := ledgertest.OpenUnmigrated(t)
				if applied, err := ledger.MigrateTo(ctx, old.Pool, previous); err != nil || applied != previous {
					t.Fatalf("migrate to %d: applied %d migrations, %v", previous, applied, err)
				}
				if version, err := old.SchemaVersion(ctx); err != nil || version != previous {
					t.Fatalf("schema before upgrade = %d, %v; want %d", version, err, previous)
				}
				if applied, err := ledger.Migrate(ctx, old.Pool); err != nil || applied != latest-previous {
					t.Fatalf("upgrade %d to %d: applied %d migrations, %v; want %d", previous, latest, applied, err, latest-previous)
				}
				if version, err := old.SchemaVersion(ctx); err != nil || version != latest {
					t.Fatalf("schema after upgrade = %d, %v; want %d", version, err, latest)
				}
				f = brokeredFixtureWithRoles(t, ledgertest.RolesFor(t, old))
			}
			a, _ := f.start(t)
			save := func(c reach.Checkpoint) error {
				return f.custodian.CheckpointBrokered(ctx, a.CaseID, a.Execution, c, f.signCheckpoint(t, a, c))
			}
			initial, receipt := f.checkpoint(t, a, "")
			if err := f.custodian.CheckpointBrokered(ctx, a.CaseID, a.Execution, initial, receipt); err != nil {
				t.Fatal(err)
			}
			c := reach.Checkpoint{Coverage: reach.Coverage{State: reach.CoveragePartial, WindowStart: a.Scope.WindowStart,
				WindowEnd: a.Scope.WindowEnd, Gaps: []string{reach.GapAccessDenied}}}
			for _, tc := range []struct {
				name   string
				change func(*reach.Checkpoint)
			}{
				{"cursor advance", func(cp *reach.Checkpoint) { cp.Cursor = "skip-before-preserving" }},
				{"missing window", func(cp *reach.Checkpoint) { cp.Coverage.WindowStart, cp.Coverage.WindowEnd = time.Time{}, time.Time{} }},
				{"outside grant", func(cp *reach.Checkpoint) { cp.Coverage.WindowEnd = a.Scope.WindowEnd.Add(time.Second) }},
				{"unrecognized reason", func(cp *reach.Checkpoint) { cp.Coverage.Gaps = []string{"source message"} }},
				{"verified with gaps", func(cp *reach.Checkpoint) { cp.Coverage.State = reach.CoverageVerified }},
				{"verified outside grant", func(cp *reach.Checkpoint) {
					cp.Coverage.State = reach.CoverageVerified
					cp.Coverage.Gaps = nil
					cp.Coverage.WindowEnd = a.Scope.WindowEnd.Add(time.Second)
				}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					bad := c
					tc.change(&bad)
					assertBrokeredDenied(t, save(bad), tc.name)
				})
			}
			if err := save(c); err != nil {
				t.Fatalf("same-cursor gap without evidence: %v", err)
			}
			if err := save(c); err != nil {
				t.Fatalf("replay of the same gap: %v", err)
			}
			if n := count(t, f.roles.Owner, "SELECT count(*) FROM brokered_checkpoints"); n != 2 {
				t.Fatalf("got %d checkpoints for initialization and one gap", n)
			}
			var signed evidence.SignedCustodyRecord
			err := f.roles.Owner.Pool.QueryRow(ctx, "SELECT receipt FROM brokered_checkpoints WHERE collection_id=$1 ORDER BY id DESC LIMIT 1", a.Execution.CollectionID).Scan(&signed)
			if err != nil {
				t.Fatal(err)
			}
			cp, err := signed.VerifyCheckpoint(f.custodyKey)
			if err != nil || cp.CursorSHA256 != hashOf("") || cp.Coverage.State != reach.CoveragePartial ||
				!slices.Equal(cp.Coverage.Gaps, c.Coverage.Gaps) || !cp.Coverage.WindowStart.Equal(a.Scope.WindowStart) ||
				!cp.Coverage.WindowEnd.Equal(a.Scope.WindowEnd) {
				t.Fatalf("invalid recorded checkpoint: %+v, %v", cp, err)
			}
			if err := f.executor.EndBrokeredSession(ctx, a.CaseID, a.Execution); err != nil {
				t.Fatal(err)
			}
			result := reach.Outcome{State: reach.OutcomeDenied, Coverage: c.Coverage}
			custody := brokered.NewCustody(nil, nil, f.signer, f.custodian)
			if err := custody.Finish(ctx, *a, "fixture-1", result, nil); err != nil {
				t.Fatalf("finish denied: %v", err)
			}
			err = f.roles.Owner.Pool.QueryRow(ctx, "SELECT receipt FROM brokered_outcomes WHERE collection_id=$1", a.Execution.CollectionID).Scan(&signed)
			if err != nil {
				t.Fatal(err)
			}
			m, err := signed.VerifyManifest(f.custodyKey)
			if err != nil || m.Status != string(reach.OutcomeDenied) || m.Object != nil || m.Coverage.State != reach.CoveragePartial ||
				!slices.Equal(m.Coverage.Gaps, c.Coverage.Gaps) || !m.Coverage.WindowStart.Equal(a.Scope.WindowStart) ||
				!m.Coverage.WindowEnd.Equal(a.Scope.WindowEnd) {
				t.Fatalf("invalid recorded outcome: %+v, %v", m, err)
			}
			if n := count(t, f.roles.Owner, "SELECT count(*) FROM brokered_objects"); n != 0 {
				t.Fatalf("coverage-only attempt stored %d evidence objects", n)
			}
			c.Coverage.Gaps = []string{reach.GapUnavailable}
			assertBrokeredDenied(t, save(c), "closed attempt")
		})
	}
}

func TestM2CustodyLedgerGuardsAdmission(t *testing.T) {
	f := newBrokeredFixture(t)
	a, _ := f.start(t)
	ctx := t.Context()
	o := testBrokeredObject(a, "private-fixture-object")
	f.reserve(t, a, o.Size)
	record := f.sign(t, a, &o, "received")
	bad := record
	bad.Signature = append([]byte(nil), record.Signature...)
	bad.Signature[0] ^= 1
	assertBrokeredDenied(t, f.custodian.CommitBrokered(ctx, a.CaseID, a.Execution, bad), "tampered signature")
	assertBrokeredDenied(t, f.executor.CommitBrokered(ctx, a.CaseID, a.Execution, record), "connector direct custody")
	wrongApprovalKey := make([]byte, len(f.key))
	wrongVerifier := ledger.NewBrokered(f.custodyDB, reach.GoPolicy{Revision: f.scope.PolicyRevision}, wrongApprovalKey, f.custodyKey)
	assertBrokeredDenied(t, wrongVerifier.CommitBrokered(ctx, a.CaseID, a.Execution, record), "invalid approval binding before commit")
	mustExec(t, f.roles.Owner, "UPDATE reach_memberships SET can_approve=false WHERE actor_id=$1", f.approver.ID)
	assertBrokeredDenied(t, f.custodian.CommitBrokered(ctx, a.CaseID, a.Execution, record), "withdrawn authority before commit")
	mustExec(t, f.roles.Owner, "UPDATE reach_memberships SET can_approve=true WHERE actor_id=$1", f.approver.ID)
	if n := count(t, f.roles.Owner, "SELECT count(*) FROM brokered_objects"); n != 0 {
		t.Fatal("failed admission wrote evidence")
	}
	mustExec(t, f.roles.Owner, "ALTER TABLE brokered_audit ADD CONSTRAINT fixture_no_custody CHECK (action <> 'reach.received') NOT VALID")
	assertBrokeredDenied(t, f.custodian.CommitBrokered(ctx, a.CaseID, a.Execution, record), "custody audit failure")
	for _, table := range []string{"brokered_artifacts", "brokered_objects"} {
		if n := count(t, f.roles.Owner, "SELECT count(*) FROM "+table); n != 0 {
			t.Fatalf("%s retained %d writes after rollback", table, n)
		}
	}
	mustExec(t, f.roles.Owner, "ALTER TABLE brokered_audit DROP CONSTRAINT fixture_no_custody")
	f.commit(t, a, record)
	f.commit(t, a, record)
	if n := count(t, f.roles.Owner, "SELECT count(*) FROM brokered_audit WHERE action='reach.received'"); n != 1 {
		t.Fatalf("idempotent acquisition recorded %d audit receipts, want one", n)
	}
	var stored evidence.SignedCustodyRecord
	if err := f.roles.Owner.QueryRow(ctx, "SELECT receipt FROM brokered_objects").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	m, err := stored.VerifyManifest(f.custodyKey)
	if err != nil || m.Object == nil || m.Object.ObjectKey != o.ObjectKey || m.Object.Version != o.Version || m.Object.ProviderReceipt != o.ProviderReceipt {
		t.Fatalf("portable stored receipt lost source facts: %+v, %v", m.Object, err)
	}
}

func TestM2CustodyLedgerRestrictsSealedOriginals(t *testing.T) {
	f := newBrokeredFixture(t)
	a, _ := f.start(t)
	o := testBrokeredObject(a, "private-fixture-sealed-object")
	o.Restricted = &evidence.RestrictedReceipt{ID: o.SHA256, SHA256: o.SHA256, Size: o.Size}
	f.reserve(t, a, o.Size)
	f.commit(t, a, f.sign(t, a, &o, "received"))
	if n := count(t, f.roles.Owner, "SELECT count(*) FROM brokered_artifacts WHERE restricted"); n != 1 {
		t.Fatalf("protected sealed receipts = %d, want one", n)
	}
	if n := count(t, f.roles.Owner, "SELECT count(*) FROM brokered_rotation"); n != 1 {
		t.Fatalf("owner rotation tasks = %d, want one", n)
	}
	for _, role := range []*ledger.DB{f.roles.API, f.roles.Agents, f.roles.Detect, f.roles.Collector, f.connectorDB} {
		refused(t, role, "ordinary role reads sealed receipts", "SELECT receipt FROM brokered_objects")
		refused(t, role, "ordinary role counts sealed receipts", "SELECT count(*) FROM brokered_audit")
	}
	if n := count(t, f.roles.Owner, "SELECT count(*) FROM case_events WHERE payload::text LIKE '%' || $1 || '%' OR payload::text LIKE '%private-fixture%'", o.SHA256); n != 0 {
		t.Fatal("sealed or source data leaked in case events")
	}
	items, err := f.roles.API.ListEvidence(t.Context(), a.CaseID)
	if err != nil || len(items) != 0 {
		t.Fatalf("ordinary list contains sealed evidence: %+v, %v", items, err)
	}
}

func TestM2ExecutorLedgerFencesTakeoverAndKeepsSourceLinks(t *testing.T) {
	f := newBrokeredFixture(t)
	a, _ := f.start(t)
	ctx := t.Context()
	future, futureReceipt := f.checkpoint(t, a, "private-fixture-future")
	assertBrokeredDenied(t, f.custodian.CheckpointBrokered(ctx, a.CaseID, a.Execution, future, futureReceipt), "checkpoint before durable evidence")
	initial, receipt := f.checkpoint(t, a, "")
	if err := f.custodian.CheckpointBrokered(ctx, a.CaseID, a.Execution, initial, receipt); err != nil {
		t.Fatal(err)
	}
	o := testBrokeredObject(a, "private-fixture-first-key")
	f.reserve(t, a, o.Size)
	original := f.sign(t, a, &o, "received")
	f.commit(t, a, original)
	mustExec(t, f.roles.Owner, "UPDATE jobs SET locked_at=clock_timestamp()-interval '46 seconds' WHERE id=$1", a.Execution.JobID)
	assertBrokeredDenied(t, f.executor.ReserveBrokered(ctx, a.CaseID, a.Execution, reach.Usage{Requests: 1}), "expired lease read")
	assertBrokeredDenied(t, f.custodian.CommitBrokered(ctx, a.CaseID, a.Execution, original), "expired lease commit")
	if b, err := f.executor.ClaimBrokered(ctx, "fixture-replacement"); err != nil || b != nil {
		t.Fatalf("claimed with an unconfirmed old session: %+v, %v", b, err)
	}
	if err := f.executor.EndBrokeredSession(ctx, a.CaseID, a.Execution); err != nil {
		t.Fatalf("confirmed old session closure: %v", err)
	}
	b, err := f.executor.ClaimBrokered(ctx, "fixture-replacement")
	if err != nil || b == nil || b.Execution.JobID != a.Execution.JobID || b.Execution.LeaseGeneration != a.Execution.LeaseGeneration+1 || b.Previous == nil || b.Previous.Cursor != initial.Cursor {
		t.Fatalf("takeover did not resume the durable checkpoint: %+v, %v", b, err)
	}
	if err := f.executor.BeginBrokeredSession(ctx, b.CaseID, b.Execution, b.Scope.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	assertBrokeredDenied(t, f.executor.TouchBrokered(ctx, a.CaseID, a.Execution), "old worker touch")
	assertBrokeredDenied(t, f.custodian.FinishBrokered(ctx, a.CaseID, a.Execution, reach.Outcome{State: reach.OutcomeFailed}, f.sign(t, a, nil, "failed")), "stale worker finalize")
	f.reserve(t, b, o.Size)
	f.commit(t, b, f.sign(t, b, &o, "received"))
	o.ObjectKey = "private-fixture-second-key"
	f.reserve(t, b, o.Size)
	f.commit(t, b, f.sign(t, b, &o, "received"))
	if n := count(t, f.roles.Owner, "SELECT count(*) FROM brokered_objects"); n != 2 {
		t.Fatalf("same-version replay and distinct source links produced %d records, want two", n)
	}
	if n := count(t, f.roles.Owner, "SELECT count(*) FROM brokered_artifacts"); n != 1 {
		t.Fatalf("identical bytes produced %d evidence rows, want one", n)
	}
}

func TestM2ExecutorLedgerEnforcesPerGrantBudgetAndStop(t *testing.T) {
	f := newBrokeredFixture(t)
	a, r := f.start(t)
	ctx := t.Context()
	o := testBrokeredObject(a, "private-fixture-key")
	f.reserve(t, a, o.Size)
	f.commit(t, a, f.sign(t, a, &o, "received"))
	for _, use := range []reach.Usage{
		{Requests: a.Scope.Limits.Requests + 1}, {Pages: a.Scope.Limits.Pages + 1}, {Objects: a.Scope.Limits.Objects + 1},
		{Bytes: a.Scope.Limits.Bytes - o.Size + 1}, {Bytes: -1},
	} {
		assertBrokeredDenied(t, f.executor.ReserveBrokered(ctx, a.CaseID, a.Execution, use), "outside cumulative budget")
	}
	if err := f.executor.ReserveBrokered(ctx, a.CaseID, a.Execution, reach.Usage{Bytes: a.Scope.Limits.Bytes - o.Size}); err != nil {
		t.Fatalf("exact remaining budget: %v", err)
	}
	assertBrokeredDenied(t, f.executor.ReserveBrokered(ctx, a.CaseID, a.Execution, reach.Usage{Bytes: 1}), "one byte after exhausting grant")
	if err := f.service.RevokeReach(ctx, a.CaseID, r.ID, r.Revision, f.requester); err != nil {
		t.Fatal(err)
	}
	// Simulate a stale lease row surviving a stop. The immutable decision is
	// an independent fence even when the job appears to be running.
	mustExec(t, f.roles.Owner, "UPDATE jobs SET status='running', locked_by=$2, locked_at=clock_timestamp(), finished_at=NULL WHERE id=$1",
		a.Execution.JobID, a.Execution.Worker)
	o.ObjectKey = "private-fixture-after-stop"
	assertBrokeredDenied(t, f.executor.ReserveBrokered(ctx, a.CaseID, a.Execution, reach.Usage{Requests: 1}), "post-stop read")
	assertBrokeredDenied(t, f.custodian.CommitBrokered(ctx, a.CaseID, a.Execution, f.sign(t, a, &o, "received")), "post-stop commit")
	gap := reach.Checkpoint{Coverage: reach.Coverage{State: reach.CoveragePartial, WindowStart: a.Scope.WindowStart,
		WindowEnd: a.Scope.WindowEnd, Gaps: []string{reach.GapAccessDenied}}}
	assertBrokeredDenied(t, f.custodian.CheckpointBrokered(ctx, a.CaseID, a.Execution, gap, f.signCheckpoint(t, a, gap)), "post-stop gap")
	if n := count(t, f.roles.Owner, "SELECT count(*) FROM brokered_objects"); n != 1 {
		t.Fatalf("stop preserved %d prior committed objects, want one", n)
	}
}

func TestM2ExecutorLedgerRoleIsolation(t *testing.T) {
	f := newBrokeredFixture(t)
	if _, err := f.roles.Owner.EnqueueJob(t.Context(), &f.scope.CaseID, ledger.JobInvestigate, nil, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if a, err := f.executor.ClaimBrokered(t.Context(), "fixture-worker"); err != nil || a != nil {
		t.Fatalf("connector claimed a noncollection job: %+v, %v", a, err)
	}
	if _, err := f.connectorDB.ClaimJob(t.Context(), []string{ledger.JobInvestigate}, "fixture-worker"); err == nil {
		t.Fatal("connector used unrestricted job claimant")
	}
	for _, statement := range []string{
		"UPDATE jobs SET status='done'", "SELECT payload FROM jobs",
		"UPDATE reach_decisions SET kind='approved'", "DELETE FROM reach_requests",
		"DELETE FROM custody_events", "UPDATE audit_log SET detail='{}'", "UPDATE case_events SET payload='{}'",
		"INSERT INTO audit_log (actor,action,object_type,object_id) VALUES ('fixture','reach.approved','reach_request','fixture')",
		"SELECT reach_record_decision(gen_random_uuid(),gen_random_uuid(),1,gen_random_uuid(),'approved',NULL,NULL,NULL)",
	} {
		refused(t, f.connectorDB, "connector has no general-purpose privilege", statement)
	}
}
