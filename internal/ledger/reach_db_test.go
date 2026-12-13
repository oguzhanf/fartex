package ledger_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
	"github.com/oguzhanf/fartex/internal/reach"
)

type reachFixture struct {
	roles               *ledgertest.Roles
	scope               reach.Scope
	requester, approver reach.Actor
	service             *ledger.ReachLedger
	key                 []byte
}

func newReachFixture(t *testing.T, roles *ledgertest.Roles) reachFixture {
	t.Helper()
	f := reachFixture{roles: roles, requester: reach.Actor{ID: ledger.NewID()}, approver: reach.Actor{ID: ledger.NewID()},
		key: []byte(strings.Repeat("k", 32))}
	mustExec(t, roles.Owner, `INSERT INTO operators (id,name) VALUES ($1,'fixture requester'),($2,'fixture approver')`, f.requester.ID, f.approver.ID)
	c, err := roles.API.CreateCase(t.Context(), f.requester.ID, "fixture requester", "Collection authority")
	if err != nil {
		t.Fatal(err)
	}
	var at time.Time
	if err := roles.Owner.QueryRow(t.Context(), `SELECT clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	at = at.UTC().Truncate(time.Second)
	f.scope = reach.Scope{TenantID: "tenant-a", CaseID: c.ID, PolicyRevision: 1,
		Target: reach.Target{ID: ledger.NewID(), Revision: 1, ProfileID: "brokered:logs", ProfileRevision: 1,
			Operation: "read-logs", Purpose: "investigate", Destination: "fixture.example", Peer: "fixture-peer",
			Source: "logs", Boundary: "fixture-stream", CredentialBinding: "binding", CredentialRevision: 1},
		WindowStart: at.Add(-time.Hour), WindowEnd: at, ExpiresAt: at.Add(time.Minute),
		Limits: reach.Limits{Requests: 3, Pages: 3, Objects: 3, Bytes: 4096, Deadline: time.Second, Concurrent: 1}}
	bounds := f.scope
	bounds.ExpiresAt = at.Add(time.Hour)
	mustExec(t, roles.Owner, `INSERT INTO reach_cases (case_id,tenant_id,policy_revision) VALUES ($1,$2,$3)`, c.ID, bounds.TenantID, bounds.PolicyRevision)
	mustExec(t, roles.Owner, `INSERT INTO reach_targets (case_id,target_id,profile_id,authority) VALUES ($1,$2,$3,$4)`,
		c.ID, bounds.Target.ID, bounds.Target.ProfileID, reach.Authority{Scope: bounds, Owner: "source-owner", Record: "authority-1",
			IdentityVerified: true, Retention: 24 * time.Hour, ExpectedCoverage: "fixture events"})
	mustExec(t, roles.Owner, `INSERT INTO reach_memberships (case_id,target_id,profile_id,actor_id,revision,can_request,can_approve,operation)
		VALUES ($1,$2,$3,$4,1,true,false,$6),($1,$2,$3,$5,1,false,true,$6)`,
		c.ID, bounds.Target.ID, bounds.Target.ProfileID, f.requester.ID, f.approver.ID, bounds.Target.Operation)
	f.service = ledger.NewReach(roles.API, reach.GoPolicy{Revision: 1}, f.key)
	return f
}

func (f reachFixture) request(t *testing.T, scope reach.Scope) reach.Request {
	t.Helper()
	r, err := f.service.RequestReach(t.Context(), scope, f.requester, "fixture reason")
	if err != nil {
		t.Fatal(err)
	}
	if r.ID == "" || r.Revision <= 0 {
		t.Fatalf("bad preview: %+v", r)
	}
	return r
}

func (f reachFixture) approve(t *testing.T, r reach.Request) reach.Grant {
	t.Helper()
	g, err := f.service.ApproveReach(t.Context(), f.scope.CaseID, r.ID, r.Revision, f.approver)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestM2ApprovalIsAtomicAndSingleUse(t *testing.T) {
	f := newReachFixture(t, ledgertest.OpenRoles(t))
	ctx := t.Context()
	r := f.request(t, f.scope)
	other, err := f.roles.API.CreateCase(ctx, f.requester.ID, "fixture requester", "Other case")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ApproveReach(ctx, other.ID, r.ID, r.Revision, f.approver); !errors.Is(err, reach.ErrDenied) {
		t.Fatalf("cross-case approval: %v", err)
	}
	if _, err := f.service.ApproveReach(ctx, f.scope.CaseID, r.ID, r.Revision+1, f.approver); !errors.Is(err, reach.ErrDenied) {
		t.Fatalf("stale preview: %v", err)
	}
	if _, err := f.service.ApproveReach(ctx, f.scope.CaseID, r.ID, r.Revision, f.requester); !errors.Is(err, reach.ErrDenied) {
		t.Fatalf("unapproved actor: %v", err)
	}
	mustExec(t, f.roles.Owner, `UPDATE reach_memberships SET operation='other' WHERE actor_id=$1`, f.approver.ID)
	if _, err := f.service.ApproveReach(ctx, f.scope.CaseID, r.ID, r.Revision, f.approver); !errors.Is(err, reach.ErrDenied) {
		t.Fatalf("different delegated operation: %v", err)
	}
	mustExec(t, f.roles.Owner, `UPDATE reach_memberships SET operation=$2, revision=revision+1 WHERE actor_id=$1`, f.approver.ID, f.scope.Target.Operation)

	checkWrites := func(requestID string, want int) {
		t.Helper()
		for _, query := range []string{
			`SELECT count(*) FROM reach_decisions WHERE request_id = $1 AND kind = 'approved'`,
			`SELECT count(*) FROM audit_log WHERE object_id = $1::text AND action = 'reach.approved'`,
			`SELECT count(*) FROM case_events WHERE payload->>'request_id' = $1::text AND type = 'reach.approved'`,
		} {
			if got := count(t, f.roles.Owner, query, requestID); got != want {
				t.Errorf("%s: got %d, want %d", query, got, want)
			}
		}
	}
	const jobs = `SELECT count(*) FROM jobs WHERE kind = 'reach.collect'`
	results := make(chan error, 8)
	start := make(chan struct{})
	for i := 0; i < cap(results); i++ {
		go func() {
			<-start
			_, err := f.service.ApproveReach(ctx, f.scope.CaseID, r.ID, r.Revision, f.approver)
			results <- err
		}()
	}
	close(start)
	passed := 0
	for i := 0; i < cap(results); i++ {
		err := <-results
		if err == nil {
			passed++
		} else if !errors.Is(err, reach.ErrDenied) {
			t.Errorf("approval race: %v", err)
		}
	}
	if passed != 1 {
		t.Fatalf("%d approvals succeeded, want one", passed)
	}
	checkWrites(r.ID, 1)
	if got := count(t, f.roles.Owner, jobs); got != 1 {
		t.Fatalf("jobs = %d, want one", got)
	}

	pending := f.request(t, f.scope)
	mustExec(t, f.roles.Owner, `ALTER TABLE audit_log ADD CONSTRAINT fixture_no_approval CHECK (action <> 'reach.approved') NOT VALID`)
	if _, err := f.service.ApproveReach(ctx, f.scope.CaseID, pending.ID, pending.Revision, f.approver); err == nil {
		t.Fatal("approval committed without audit")
	}
	checkWrites(pending.ID, 0)
	if got := count(t, f.roles.Owner, jobs); got != 1 {
		t.Fatalf("jobs after rollback = %d, want one", got)
	}
	mustExec(t, f.roles.Owner, `ALTER TABLE audit_log DROP CONSTRAINT fixture_no_approval`)
	f.approve(t, pending)
	checkWrites(pending.ID, 1)

	denied := f.request(t, f.scope)
	if err := f.service.DenyReach(ctx, f.scope.CaseID, denied.ID, denied.Revision, f.approver); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ApproveReach(ctx, f.scope.CaseID, denied.ID, denied.Revision, f.approver); !errors.Is(err, reach.ErrDenied) {
		t.Fatalf("approval after denial: %v", err)
	}
}

func TestM2StopAndExpiryInvalidateGrant(t *testing.T) {
	f := newReachFixture(t, ledgertest.OpenRoles(t))
	ctx := t.Context()
	verifier := ledger.NewReach(f.roles.Owner, reach.GoPolicy{Revision: 1}, f.key)
	assertInvalid := func(g reach.Grant, e reach.Execution) {
		t.Helper()
		if _, err := verifier.VerifyReach(ctx, f.scope.CaseID, e); !errors.Is(err, reach.ErrDenied) {
			t.Fatalf("execution allowed: %v", err)
		}
		if count(t, f.roles.Owner, `SELECT count(*) FROM reach_decisions WHERE collection_id=$1 AND kind='approved' AND binding=$2`, g.CollectionID, g.Binding) != 1 {
			t.Fatal("approval record changed")
		}
	}
	claim := func(g reach.Grant) reach.Execution {
		t.Helper()
		job, err := f.roles.Owner.ClaimJob(ctx, []string{ledger.JobReach}, "fixture-worker")
		if err != nil || job == nil || job.ID != g.JobID {
			t.Fatalf("claimed job = %+v, %v", job, err)
		}
		var payload map[string]string
		if err := json.Unmarshal(job.Payload, &payload); err != nil || len(payload) != 1 || payload["collection_id"] != g.CollectionID {
			t.Fatalf("unexpected payload: %s (%v)", job.Payload, err)
		}
		return reach.Execution{CollectionID: g.CollectionID, JobID: job.ID, Worker: "fixture-worker", LeaseGeneration: job.Attempts}
	}
	t.Run("queued stop", func(t *testing.T) {
		r := f.request(t, f.scope)
		g := f.approve(t, r)
		if err := f.service.RevokeReach(ctx, f.scope.CaseID, r.ID, r.Revision, f.requester); err != nil {
			t.Fatal(err)
		}
		if job, err := f.roles.Owner.ClaimJob(ctx, []string{ledger.JobReach}, "fixture-worker"); err != nil || job != nil {
			t.Fatalf("stopped job claimed: %+v %v", job, err)
		}
		assertInvalid(g, reach.Execution{CollectionID: g.CollectionID, JobID: g.JobID, Worker: "fixture-worker", LeaseGeneration: 1})
	})
	t.Run("active stop and stale lease", func(t *testing.T) {
		r := f.request(t, f.scope)
		g := f.approve(t, r)
		e := claim(g)
		if _, err := verifier.VerifyReach(ctx, f.scope.CaseID, e); err != nil {
			t.Fatalf("current lease denied: %v", err)
		}
		old := e
		mustExec(t, f.roles.Owner, `UPDATE jobs SET attempts=attempts+1 WHERE id=$1`, e.JobID)
		e.LeaseGeneration++
		assertInvalid(g, old)
		other := e
		other.Worker = "other-worker"
		assertInvalid(g, other)
		if _, err := ledger.NewReach(f.roles.Owner, nil, f.key).VerifyReach(ctx, f.scope.CaseID, e); !errors.Is(err, reach.ErrDenied) {
			t.Fatalf("missing evaluator: %v", err)
		}
		if _, err := ledger.NewReach(f.roles.Owner, reach.GoPolicy{Revision: 1}, []byte(strings.Repeat("z", 32))).VerifyReach(ctx, f.scope.CaseID, e); !errors.Is(err, reach.ErrDenied) {
			t.Fatalf("wrong binding key: %v", err)
		}
		mustExec(t, f.roles.Owner, `ALTER TABLE reach_decisions DISABLE TRIGGER reach_decisions_immutable`)
		mustExec(t, f.roles.Owner, `UPDATE reach_decisions SET binding=set_byte(binding,0,get_byte(binding,0) # 1) WHERE job_id=$1`, e.JobID)
		if _, err := verifier.VerifyReach(ctx, f.scope.CaseID, e); !errors.Is(err, reach.ErrDenied) {
			t.Fatalf("tampered approval binding: %v", err)
		}
		mustExec(t, f.roles.Owner, `UPDATE reach_decisions SET binding=$2 WHERE job_id=$1`, e.JobID, g.Binding)
		mustExec(t, f.roles.Owner, `ALTER TABLE reach_decisions ENABLE TRIGGER reach_decisions_immutable`)
		if _, err := verifier.VerifyReach(ctx, f.scope.CaseID, e); err != nil {
			t.Fatalf("current lease denied before stop: %v", err)
		}
		if err := f.service.RevokeReach(ctx, f.scope.CaseID, r.ID, r.Revision, f.approver); err != nil {
			t.Fatal(err)
		}
		assertInvalid(g, e)
		if got := count(t, f.roles.Owner, `SELECT count(*) FROM reach_decisions WHERE request_id=$1 AND kind='revoked'`, r.ID); got != 1 {
			t.Fatalf("revocation decisions = %d", got)
		}
	})
	t.Run("membership withdrawal", func(t *testing.T) {
		g := f.approve(t, f.request(t, f.scope))
		e := claim(g)
		mustExec(t, f.roles.Owner, `UPDATE reach_memberships SET can_request=false,revision=revision+1 WHERE actor_id=$1`, f.requester.ID)
		assertInvalid(g, e)
		mustExec(t, f.roles.Owner, `UPDATE reach_memberships SET can_request=true,revision=revision+1 WHERE actor_id=$1`, f.requester.ID)
		assertInvalid(g, e)
	})
	t.Run("database expiry", func(t *testing.T) {
		s := f.scope
		if err := f.roles.Owner.QueryRow(ctx, `SELECT clock_timestamp() + interval '2 seconds'`).Scan(&s.ExpiresAt); err != nil {
			t.Fatal(err)
		}
		s.ExpiresAt = s.ExpiresAt.UTC()
		s.Limits.Deadline = 100 * time.Millisecond
		r := f.request(t, s)
		g := f.approve(t, r)
		e := claim(g)
		queued := f.approve(t, f.request(t, s))
		pending := f.request(t, s)
		mustExec(t, f.roles.Owner, `SELECT pg_sleep_until($1::timestamptz + interval '1 millisecond')`, s.ExpiresAt)
		assertInvalid(g, e)
		assertInvalid(queued, reach.Execution{CollectionID: queued.CollectionID, JobID: queued.JobID, Worker: "fixture-worker", LeaseGeneration: 1})
		if job, err := f.roles.Owner.ClaimJob(ctx, []string{ledger.JobReach}, "fixture-worker"); err != nil || job != nil {
			t.Fatalf("expired job claimed: %+v %v", job, err)
		}
		if _, err := f.service.ApproveReach(ctx, f.scope.CaseID, pending.ID, pending.Revision, f.approver); !errors.Is(err, reach.ErrDenied) {
			t.Fatalf("expired preview created a grant: %v", err)
		}
	})
}
