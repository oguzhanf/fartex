package ledger_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
	"github.com/oguzhanf/fartex/internal/reach"
)

type m6Human struct {
	context.Context
	c.Actor
}

type m6Fixture struct {
	db                              *ledger.DB
	roles                           *ledgertest.Roles
	caseID                          string
	admin, requester, first, second m6Human
	pub                             ed25519.PublicKey
	key                             ed25519.PrivateKey
	in                              c.ProposalInput
	state                           c.ObservedState
	reg                             ledger.ContainmentTargetRegistration
	right                           ledger.ContainmentDelegationChange
	scope                           c.PolicyScope
	protection                      c.Protection
}

func m6New(t *testing.T) *m6Fixture {
	t.Helper()
	r := ledgertest.OpenRoles(t)
	db := r.Owner
	x, _ := seedCase(t, db)
	f := &m6Fixture{roles: r, db: db, caseID: x.ID}
	var err error
	f.pub, f.key, err = ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var now time.Time
	if err = db.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	now = now.UTC()
	until := now.Add(15 * time.Minute)
	mustExec(t, db, `INSERT INTO reach_cases VALUES ($1,'example-tenant',1)`, x.ID)
	mustExec(t, db, `UPDATE containment_stop_state SET active=false`)
	mustExec(t, db, `INSERT INTO containment_control(tenant_id,armed,generation,verification_key) VALUES ('example-tenant',true,1,$1)`, []byte(f.pub))
	person := func(name string, admin bool) m6Human {
		id, token := ledger.NewID(), ledger.NewID()
		mustExec(t, db, `INSERT INTO operators(id,name) VALUES($1,$2)`, id, name)
		mustExec(t, db, `INSERT INTO sessions(id,operator_id,token_hash,created_at,expires_at) VALUES(gen_random_uuid(),$1,$2,$3,$4)`, id, auth.HashToken(token), now, until)
		mustExec(t, db, `INSERT INTO containment_members(case_id,operator_id,human_id,named_human,administrator,expires_at)
			VALUES($1,$2,gen_random_uuid(),true,$3,$4)`, x.ID, id, admin, until)
		return m6Human{ledger.WithContainmentSession(t.Context(), token), c.Actor{OperatorID: id, ReauthenticatedAt: now}}
	}
	f.admin = person("example-admin", true)
	f.requester = person("example-requester", false)
	f.first = person("example-first", false)
	f.second = person("example-second", false)
	ref := c.DefinitionRef{Kind: c.IsolateHost, Direction: c.Apply, Platform: c.Windows, Version: 1}
	d, _ := c.Lookup(ref)
	target := c.TargetRef{ID: "example-asset", Revision: 1, Kind: c.Endpoint}
	identity := c.Identity{Kind: c.Endpoint, PeerID: "example-peer", ConfigDigest: [32]byte{1}, Endpoint: c.EndpointIdentity{
		AssetID: target.ID, ClientID: "example-client", OSBuild: "example-build", BootID: "example-boot", BootGeneration: 1, EnrolmentGeneration: 1}}
	f.protection = c.Protection{TenantID: "example-tenant", CaseID: x.ID, Target: target, Identity: identity, Class: "windows_client", HostClass: "windows_client",
		Revision: 1, Independent: true, OwnerEnrolled: true, GroupsComplete: true, DependenciesClear: true, ObservedAt: now, ValidUntil: until,
		TransitivePrivilege: c.Clear, PrimaryGroupPrivilege: c.Clear, DomainController: c.Clear, FartexHost: c.Clear, ControlPlane: c.Clear,
		EndpointAgent: c.Clear, Responder: c.Clear, EmergencyAccess: c.Clear, Privileged: c.Clear, ServiceIdentity: c.Clear}
	digest, _ := f.protection.Digest()
	f.state = c.ObservedState{Target: target, Identity: identity, Control: d.Before, PathID: "example-path", StateDigest: [32]byte{2}, ObservedAt: now,
		ProtectRevision: 1, ProtectionDigest: digest, EvidenceIDs: []string{"example-evidence"}, DependencyIDs: []string{"example-dependency"}, ExceptionIDs: []string{"example-exception"}}
	f.scope = c.PolicyScope{TenantID: "example-tenant", CaseID: x.ID, Target: target, Definition: ref, AuthorityRevision: 1, CredentialRevision: 1,
		Connected: true, Verified: true, ReadAuthorized: true, CaseOpen: true, Armed: true, StopGeneration: 1, CaseExpiresAt: until, IdentityExpiresAt: until,
		AuthorityExpiresAt: until, CredentialExpiresAt: now.Add(3 * time.Minute)}
	f.reg = ledger.ContainmentTargetRegistration{ReceiptID: ledger.NewID(), Target: target, Definition: ref}
	receipt := c.QualificationReceipt{Definition: ref, Profile: d.QualificationProfile, Digest: [32]byte{3}}
	mustExec(t, db, `INSERT INTO containment_inventory(id,case_id,scope,observed,protection,receipt,observer)
		VALUES($1,$2,$3,$4,$5,$6,'example-observer')`, f.reg.ReceiptID, x.ID, f.scope, f.state, f.protection, receipt)
	f.in = c.ProposalInput{Definition: ref, Target: target, Reason: c.HarmfulPath, EvidenceIDs: f.state.EvidenceIDs}
	f.right = ledger.ContainmentDelegationChange{TargetID: target.ID, Class: f.protection.Class, Definition: ref, Right: "approve", ExpiresAt: until}
	return f
}

func (f *m6Fixture) register(t *testing.T) {
	t.Helper()
	if got, err := f.db.RegisterContainmentTarget(f.admin.Context, f.caseID, f.admin.Actor, f.reg); err != nil || got != f.in.Target {
		t.Fatalf("register: %v %v", got, err)
	}
	for _, p := range []m6Human{f.requester, f.first, f.second} {
		change := f.right
		change.OperatorID = p.OperatorID
		if p.OperatorID == f.requester.OperatorID {
			change.Right = "request"
		}
		if err := f.db.SetContainmentDelegation(f.admin.Context, f.caseID, f.admin.Actor, change); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *m6Fixture) preview(t *testing.T) c.DecisionInput {
	t.Helper()
	q := f.requester
	v, err := f.db.ProposeContainment(q.Context, f.caseID, q.Actor, f.in)
	if err != nil {
		t.Fatal(err)
	}
	return f.refresh(t, v.Preview.Input.RequestID)
}

func (f *m6Fixture) refresh(t *testing.T, id string) c.DecisionInput {
	t.Helper()
	q := f.requester
	if _, err := f.db.PrepareContainment(q.Context, f.caseID, id, q.Actor, f.state); err == nil {
		t.Fatal("production trusted a fixture")
	}
	p, err := ledger.FixturePrepare(f.db, q.Context, f.caseID, id, q.Actor, f.state, ledger.FixtureFacts)
	if err != nil {
		t.Fatal(err)
	}
	if p.Input.ApprovalExpiresAt != f.scope.CredentialExpiresAt || p.Input.ApprovalExpiresAt.Sub(p.Input.CreatedAt) > 5*time.Minute {
		t.Fatal("deadline exceeds credential or preview ceiling")
	}
	digest, err := p.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return c.DecisionInput{Kind: c.Approve, RequestID: id, Revision: p.Input.Revision, Digest: digest}
}

func (f *m6Fixture) sign(_ context.Context, g c.Grant) ([]byte, error) { return c.SignGrant(f.key, g) }

func (f *m6Fixture) decide(p m6Human, in c.DecisionInput, sign ledger.ContainmentSigner) error {
	_, err := ledger.FixtureDecide(f.db, p.Context, f.caseID, p.Actor, in, sign, ledger.FixtureFacts)
	return err
}

func (f *m6Fixture) rows(t *testing.T, decisions, grants, jobs int) {
	t.Helper()
	for table, want := range map[string]int{"containment_decisions": decisions, "containment_grants": grants, "containment_jobs": jobs} {
		if n := count(t, f.db, "SELECT count(*) FROM "+table); n != want {
			t.Fatalf("%s rows %d, want %d", table, n, want)
		}
	}
}

func TestM6DecisionBindsPreviewAndTwoPeople(t *testing.T) {
	f := m6New(t)
	f.register(t)
	in := f.preview(t)
	if _, err := f.db.DecideContainment(f.first.Context, f.caseID, f.first.Actor, in, f.sign); err == nil {
		t.Fatal("unqualified production approval")
	}
	for _, p := range []m6Human{f.requester, {f.requester.Context, f.first.Actor}, {t.Context(), f.first.Actor},
		{f.first.Context, c.Actor{OperatorID: f.first.OperatorID, RunID: ledger.NewID(), WorkerID: "example-model", LeaseGeneration: 1}},
		{f.first.Context, c.Actor{OperatorID: f.first.OperatorID, ReauthenticatedAt: f.first.ReauthenticatedAt.Add(time.Microsecond)}}} {
		if f.decide(p, in, f.sign) == nil {
			t.Fatal("accepted self, session spoof, or model")
		}
	}
	if _, err := ledger.FixtureDecide(f.db, f.first.Context, ledger.NewID(), f.first.Actor, in, f.sign, ledger.FixtureFacts); err == nil {
		t.Fatal("cross-case")
	}
	stale := in
	stale.Digest[0]++
	if f.decide(f.first, stale, f.sign) == nil {
		t.Fatal("stale digest")
	}
	stale = in
	stale.Revision++
	if f.decide(f.first, stale, f.sign) == nil {
		t.Fatal("stale revision")
	}
	mustExec(t, f.db, `UPDATE operators SET name='EXAMPLE-REQUESTER' WHERE id=$1`, f.first.OperatorID)
	if f.decide(f.first, in, f.sign) == nil {
		t.Fatal("case variant of same person")
	}
	mustExec(t, f.db, `UPDATE operators SET name='example-first' WHERE id=$1`, f.first.OperatorID)
	if f.decide(f.first, in, nil) == nil || count(t, f.db, "SELECT count(*) FROM containment_requests WHERE id=$1 AND status='awaiting_approval' AND revision=$2", in.RequestID, in.Revision) != 1 {
		t.Fatal("caller errors or a missing signer invalidated a valid preview")
	}
	if ledger.FixtureDeadline(f.scope.CredentialExpiresAt, f.scope.CredentialExpiresAt) {
		t.Fatal("exact deadline accepted")
	}
	if !ledger.FixtureDeadline(f.scope.CredentialExpiresAt.Add(-time.Microsecond), f.scope.CredentialExpiresAt) {
		t.Fatal("premature expiry")
	}
	mustExec(t, f.db, `UPDATE containment_inventory SET scope=jsonb_set(scope,'{AuthorityRevision}','2')`)
	if f.decide(f.first, in, f.sign) == nil {
		t.Fatal("stale authority")
	}
	mustExec(t, f.db, `UPDATE containment_inventory SET scope=$1`, f.scope)
	in = f.refresh(t, in.RequestID)
	mustExec(t, f.db, `UPDATE containment_inventory SET observer='example-other'`)
	if f.decide(f.first, in, f.sign) == nil {
		t.Fatal("accepted a different observer")
	}
	mustExec(t, f.db, `UPDATE containment_inventory SET observer='example-observer'`)
	in = f.refresh(t, in.RequestID)
	mustExec(t, f.db, `UPDATE containment_delegations SET revision=revision+1 WHERE operator_id=$1`, f.requester.OperatorID)
	if f.decide(f.first, in, f.sign) == nil {
		t.Fatal("stale requester")
	}
	f.rows(t, 0, 0, 0)
	if count(t, f.db, `SELECT count(*) FROM audit_log WHERE action='containment.drift'`) == 0 {
		t.Fatal("no durable drift refusal")
	}
}

func TestM6DecisionDisconnectInvalidatesPreview(t *testing.T) {
	f := m6New(t)
	f.register(t)
	in := f.preview(t)
	mustExec(t, f.db, `UPDATE containment_inventory SET scope=jsonb_set(scope,'{Connected}','false')`)
	if f.decide(f.first, in, f.sign) == nil {
		t.Fatal("disconnected approval")
	}
	mustExec(t, f.db, `UPDATE containment_inventory SET scope=$1`, f.scope)
	if f.decide(f.first, in, f.sign) == nil {
		t.Fatal("reconnection revived the stale preview")
	}
	f.rows(t, 0, 0, 0)
	if count(t, f.db, "SELECT count(*) FROM containment_requests WHERE id=$1 AND status='proposed' AND preview IS NULL AND revision>$2", in.RequestID, in.Revision) != 1 {
		t.Fatal("confirmed drift did not retire the preview")
	}
	fresh := f.refresh(t, in.RequestID)
	if fresh.Revision <= in.Revision || fresh.Digest == in.Digest || f.decide(f.first, fresh, f.sign) != nil {
		t.Fatal("fresh decision unavailable")
	}
	f.rows(t, 1, 1, 1)
}

func TestM6DecisionAtomicSingleUse(t *testing.T) {
	f := m6New(t)
	f.register(t)
	in := f.preview(t)
	boom := errors.New("example signer failure")
	if !errors.Is(f.decide(f.first, in, func(context.Context, c.Grant) ([]byte, error) { return nil, boom }), boom) {
		t.Fatal("signer error lost")
	}
	f.rows(t, 0, 0, 0)
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	stamp := f.state.ObservedAt
	collection := reach.Binding{RequestID: in.RequestID, Revision: in.Revision, CollectionID: ledger.NewID(), JobID: ledger.NewID(),
		AuthorityRecord: "example-read", Requester: reach.Membership{ID: f.requester.OperatorID, Revision: 1}, Approver: reach.Membership{ID: f.first.OperatorID, Revision: 1},
		Scope: reach.Scope{CaseID: f.caseID, TenantID: f.scope.TenantID, WindowStart: stamp.Add(-time.Hour), WindowEnd: stamp, ExpiresAt: f.scope.CredentialExpiresAt}}
	binding, err := collection.Sign(key)
	if err != nil || collection.Verify(key, binding) != nil {
		t.Fatal("invalid collection fixture")
	}
	for _, bad := range []ledger.ContainmentSigner{
		func(ctx context.Context, g c.Grant) ([]byte, error) { g.JobID = ledger.NewID(); return f.sign(ctx, g) },
		func(_ context.Context, g c.Grant) ([]byte, error) {
			_, other, _ := ed25519.GenerateKey(rand.Reader)
			return c.SignGrant(other, g)
		},
		func(context.Context, c.Grant) ([]byte, error) { return binding, nil },
	} {
		if f.decide(f.first, in, bad) == nil {
			t.Fatal("accepted substitution, wrong key, or collection binding")
		}
		f.rows(t, 0, 0, 0)
	}
	mustExec(t, f.db, `ALTER TABLE audit_log ADD CONSTRAINT example_audit_fail CHECK(action <> 'containment.approved')`)
	if f.decide(f.first, in, f.sign) == nil {
		t.Fatal("audit failure accepted")
	}
	f.rows(t, 0, 0, 0)
	mustExec(t, f.db, `ALTER TABLE audit_log DROP CONSTRAINT example_audit_fail`)
	done := make(chan error, 2)
	start := make(chan struct{})
	for _, p := range []m6Human{f.first, f.second} {
		go func() { <-start; done <- f.decide(p, in, f.sign) }()
	}
	close(start)
	a, b := <-done, <-done
	if (a == nil) == (b == nil) {
		t.Fatalf("expected one winner: %v / %v", a, b)
	}
	f.rows(t, 1, 1, 1)
	var grant c.Grant
	if err := f.db.QueryRow(t.Context(), "SELECT binding FROM containment_grants").Scan(&grant); err != nil || c.VerifyGrant(f.pub, grant) != nil || grant.ExpiresAt != f.scope.CredentialExpiresAt {
		t.Fatalf("stored signature: %v", err)
	}
	if count(t, f.db, `SELECT count(*) FROM audit_log WHERE action='containment.approved'`) != 1 {
		t.Fatal("wrong approval audit count")
	}
	in.Kind = c.Cancel
	if err := f.decide(f.requester, in, nil); err != nil {
		t.Fatal(err)
	}
	if count(t, f.db, `SELECT count(*) FROM containment_jobs WHERE status='cancelled'`) != 1 {
		t.Fatal("cancel failed to fence job")
	}
	f.rows(t, 2, 1, 1)
}

func TestM6DecisionRegistryRequiresDelegation(t *testing.T) {
	f := m6New(t)
	agent := c.Actor{RunID: ledger.NewID(), WorkerID: "example-worker", LeaseGeneration: 1}
	if _, err := f.roles.Agents.RegisterContainmentTarget(t.Context(), f.caseID, agent, f.reg); err == nil {
		t.Fatal("agent registration")
	}
	if _, err := f.db.RegisterContainmentTarget(f.first.Context, f.caseID, f.first.Actor, f.reg); err == nil {
		t.Fatal("undelegated registration")
	}
	for _, field := range strings.Fields("TransitivePrivilege PrimaryGroupPrivilege DomainController FartexHost ControlPlane EndpointAgent Responder EmergencyAccess Privileged ServiceIdentity") {
		protection, observed := f.protection, f.state
		reflect.ValueOf(&protection).Elem().FieldByName(field).SetUint(uint64(c.Protected))
		observed.ProtectionDigest, _ = protection.Digest()
		mustExec(t, f.db, `UPDATE containment_inventory SET protection=$1,observed=$2`, protection, observed)
		if _, err := f.db.RegisterContainmentTarget(f.admin.Context, f.caseID, f.admin.Actor, f.reg); err == nil {
			t.Fatal(field)
		}
	}
	protection, observed := f.protection, f.state
	protection.Identity.Endpoint.AssetID = "example-different"
	observed.Identity = protection.Identity
	observed.ProtectionDigest, _ = protection.Digest()
	mustExec(t, f.db, `UPDATE containment_inventory SET protection=$1,observed=$2`, protection, observed)
	if _, err := f.db.RegisterContainmentTarget(f.admin.Context, f.caseID, f.admin.Actor, f.reg); err == nil {
		t.Fatal("registered a different asset under the requested target")
	}
	mustExec(t, f.db, `UPDATE containment_inventory SET protection=$1,observed=$2`, f.protection, f.state)
	f.register(t)
	if _, err := f.db.RegisterContainmentTarget(f.admin.Context, f.caseID, f.admin.Actor, f.reg); err == nil {
		t.Fatal("stale registry revision")
	}
	mustExec(t, f.db, `UPDATE containment_inventory SET scope=jsonb_set(scope,'{IdentityExpiresAt}',to_jsonb(clock_timestamp()-interval '1 second'))`)
	if _, err := f.db.ProposeContainment(f.requester.Context, f.caseID, f.requester.Actor, f.in); err == nil {
		t.Fatal("proposal against expired identity")
	}
	mustExec(t, f.db, `UPDATE containment_inventory SET scope=$1`, f.scope)
	change := f.right
	change.OperatorID = f.admin.OperatorID
	if f.db.SetContainmentDelegation(f.admin.Context, f.caseID, f.admin.Actor, change) == nil {
		t.Fatal("self assignment")
	}
	if _, err := f.db.ProposeContainment(f.first.Context, f.caseID, f.first.Actor, f.in); err == nil {
		t.Fatal("approver requested without delegation")
	}
	f.rows(t, 0, 0, 0)
	in := f.preview(t)
	in.Kind = c.Refuse
	if err := f.decide(f.first, in, nil); err != nil {
		t.Fatal(err)
	}
	f.rows(t, 1, 0, 0)
}

func TestM6DecisionAgentAdoption(t *testing.T) {
	f := m6New(t)
	f.register(t)
	run := claimRun(t, &agentWorld{roles: f.roles}, f.caseID)
	ctx := t.Context()
	agent := c.Actor{RunID: run.ID, WorkerID: "agents-test", LeaseGeneration: 1}
	if _, err := f.roles.Agents.ProposeContainment(ctx, f.caseID, agent, f.in); err == nil {
		t.Fatal("unbound read scope")
	}
	mustExec(t, f.db, `INSERT INTO containment_members(case_id,operator_id,named_human,can_propose,expires_at)
	SELECT $1,id,false,true,clock_timestamp()+interval '10 minutes' FROM operators WHERE name='operator'`, f.caseID)
	v, err := f.roles.Agents.ProposeContainment(ctx, f.caseID, agent, f.in)
	if err != nil {
		t.Fatal(err)
	}
	p := v.Preview.Input
	if p.RequesterID != "" || v.State != "proposed" || len(v.Decisions) != 0 {
		t.Fatal("agent acquired human authority")
	}
	digest, err := c.ProposalDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	in := c.DecisionInput{RequestID: p.RequestID, Revision: p.Revision, Digest: digest, Kind: c.Adopt}
	q := f.requester
	bad := in
	bad.Digest[0]++
	if _, err = f.db.AdoptContainment(q.Context, f.caseID, q.Actor, bad); err == nil {
		t.Fatal("adoption with wrong digest")
	}
	if _, err = f.db.AdoptContainment(q.Context, f.caseID, q.Actor, in); err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.AdoptContainment(q.Context, f.caseID, q.Actor, in); err == nil {
		t.Fatal("duplicate adoption")
	}
	preview, err := ledger.FixturePrepare(f.db, q.Context, f.caseID, p.RequestID, q.Actor, f.state, ledger.FixtureFacts)
	if err != nil || preview.Input.RequesterID != q.OperatorID || preview.Input.ProposalID != run.ID {
		t.Fatalf("adoption lineage: %v", err)
	}
	f.rows(t, 0, 0, 0)
}

func TestM6DecisionInvalidation(t *testing.T) {
	for _, kind := range []string{"disable", "restore", "admitted"} {
		t.Run(kind, func(t *testing.T) {
			f := m6New(t)
			f.register(t)
			in := f.preview(t)
			if err := f.decide(f.first, in, f.sign); err != nil {
				t.Fatal(err)
			}
			want := "cancelled"
			switch kind {
			case "disable":
				mustExec(t, f.roles.API, `SELECT kit_disable_operator($1,clock_timestamp())`, f.first.OperatorID)
			case "restore":
				pending := f.preview(t)
				mustExec(t, f.db, `UPDATE containment_control SET incarnation='example-former'`)
				mustExec(t, f.db, `UPDATE containment_requests SET incarnation='example-former'`)
				if count(t, f.db, "SELECT cancel_restored_approvals()") != 2 || count(t, f.db, "SELECT cancel_restored_decisions()") != 0 {
					t.Fatal("restore fence not idempotent")
				}
				if count(t, f.db, "SELECT count(*) FROM containment_requests WHERE id=$1 AND status='cancelled'", pending.RequestID) != 1 {
					t.Fatal("restored pending request remained available")
				}
				if count(t, f.db, "SELECT count(*) FROM containment_control WHERE NOT armed AND generation=2 AND incarnation=credential_broker_incarnation()") != 1 {
					t.Fatal("restore retained armed state")
				}
			case "admitted":
				mustExec(t, f.db, `UPDATE containment_jobs SET status='admitted'`)
				in.Kind = c.Cancel
				if err := f.decide(f.requester, in, nil); err != nil {
					t.Fatal(err)
				}
				want = "admitted"
			}
			if count(t, f.db, "SELECT count(*) FROM containment_jobs WHERE status=$1", want) != 1 {
				t.Fatal("wrong job fence")
			}
			if f.decide(f.second, in, f.sign) == nil {
				t.Fatal("reused invalidated request")
			}
		})
	}
}

func TestM6DecisionExpiresWhileSigning(t *testing.T) {
	f := m6New(t)
	f.register(t)
	var expires time.Time
	if err := f.db.QueryRow(t.Context(), "SELECT clock_timestamp()+interval '1 second'").Scan(&expires); err != nil {
		t.Fatal(err)
	}
	f.scope.CredentialExpiresAt = expires.UTC()
	mustExec(t, f.db, "UPDATE containment_inventory SET scope=$1", f.scope)
	in := f.preview(t)
	signed := false
	err := f.decide(f.first, in, func(ctx context.Context, g c.Grant) ([]byte, error) {
		_, err := f.db.Exec(ctx, "SELECT pg_sleep(greatest(0,extract(epoch FROM $1::timestamptz-clock_timestamp())))", g.ExpiresAt)
		if err != nil {
			return nil, err
		}
		signed = true
		return f.sign(ctx, g)
	})
	if !signed || err == nil {
		t.Fatalf("expired callback signed=%t, err=%v", signed, err)
	}
	f.rows(t, 0, 0, 0)
}

func m6Recovery(t *testing.T, requesterOwns bool) (*m6Fixture, c.ParentOperation, c.RecoveryClearance) {
	t.Helper()
	f := m6New(t)
	apply := f.in.Definition
	parent := c.ParentOperation{TenantID: f.scope.TenantID, CaseID: f.caseID, OperationID: "example-parent",
		Definition: apply, Target: f.state.Target, Identity: f.state.Identity, EffectDigest: [32]byte{9}, Applied: true}
	f.in.Definition.Direction = c.Recover
	f.in.Reason, f.in.ParentOperationID = c.OwnerClearance, parent.OperationID
	f.scope.Definition, f.right.Definition, f.reg.Definition = f.in.Definition, f.in.Definition, f.in.Definition
	d, _ := c.Lookup(f.in.Definition)
	f.state.Control = d.Before
	receipt := c.QualificationReceipt{Definition: d.Ref, Profile: d.QualificationProfile, Digest: [32]byte{5}}
	mustExec(t, f.db, "UPDATE containment_inventory SET scope=$1,observed=$2,receipt=$3", f.scope, f.state, receipt)
	f.register(t)
	owner := f.right
	owner.Right, owner.OperatorID = "clear", f.second.OperatorID
	if requesterOwns {
		owner.OperatorID = f.requester.OperatorID
	}
	if err := f.db.SetContainmentDelegation(f.admin.Context, f.caseID, f.admin.Actor, owner); err != nil {
		t.Fatal(err)
	}
	clearance := c.RecoveryClearance{OwnerID: owner.OperatorID, ParentOperationID: parent.OperationID, ParentIdentity: parent.Identity,
		ParentEffectDigest: parent.EffectDigest, IssuedAt: f.state.ObservedAt, ExpiresAt: f.scope.IdentityExpiresAt}
	mustExec(t, f.db, "INSERT INTO containment_parents VALUES($1,$2,$3)", f.caseID, parent.OperationID, parent)
	mustExec(t, f.db, "INSERT INTO containment_clearances SELECT $1,$2,$3,id FROM sessions WHERE operator_id=$4",
		f.caseID, parent.OperationID, clearance, owner.OperatorID)
	return f, parent, clearance
}

func TestM6DecisionRecoveryReloadsIndependentFacts(t *testing.T) {
	f, parent, clearance := m6Recovery(t, false)
	in := f.preview(t)
	if f.decide(f.second, in, f.sign) == nil {
		t.Fatal("owner approved own clearance")
	}
	mustExec(t, f.db, "UPDATE containment_parents SET applied_effect=jsonb_set(applied_effect,'{Applied}','false')")
	if f.decide(f.first, in, f.sign) == nil {
		t.Fatal("accepted unapplied parent")
	}
	mustExec(t, f.db, "UPDATE containment_parents SET applied_effect=$1", parent)
	in = f.refresh(t, in.RequestID)
	mustExec(t, f.db, "UPDATE containment_clearances SET clearance=jsonb_set(clearance,'{ParentEffectDigest,0}','1')")
	if f.decide(f.first, in, f.sign) == nil {
		t.Fatal("accepted changed clearance")
	}
	mustExec(t, f.db, "UPDATE containment_clearances SET clearance=$1", clearance)
	in = f.refresh(t, in.RequestID)
	mustExec(t, f.db, "UPDATE containment_delegations SET revision=2 WHERE permission='clear'")
	if f.decide(f.first, in, f.sign) == nil {
		t.Fatal("accepted changed owner delegation")
	}
	f.rows(t, 0, 0, 0)
	if err := f.decide(f.first, f.preview(t), f.sign); err != nil {
		t.Fatal(err)
	}
	f.rows(t, 1, 1, 1)
	var signed c.Grant
	if err := f.db.QueryRow(t.Context(), "SELECT binding FROM containment_grants").Scan(&signed); err != nil || signed.OwnerDelegationRevision != 2 || c.VerifyGrant(f.pub, signed) != nil {
		t.Fatalf("owner delegation missing from recovery signature: %v", err)
	}
	mustExec(t, f.roles.API, `SELECT kit_disable_operator($1,clock_timestamp())`, clearance.OwnerID)
	if count(t, f.db, "SELECT count(*) FROM containment_jobs WHERE status='cancelled'") != 1 {
		t.Fatal("disabled owner retained queued authority")
	}
}

func TestM6DecisionRejectsContendedRequester(t *testing.T) {
	f := m6New(t)
	f.register(t)
	in := f.preview(t)
	tx, err := f.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	// Disable starts by locking this row, then invalidates the request.
	if _, err = tx.Exec(t.Context(), "SELECT FROM operators WHERE id=$1 FOR UPDATE", f.requester.OperatorID); err != nil {
		t.Fatal(err)
	}
	p := f.first
	ctx, cancel := context.WithTimeout(p.Context, 2*time.Second)
	p.Context = ctx
	defer cancel()
	if err := f.decide(p, in, f.sign); !errors.Is(err, reach.ErrContainmentDenied) || p.Err() != nil {
		t.Fatalf("approval waited for a conflicting disable or succeeded: %v", err)
	}
	f.rows(t, 0, 0, 0)
}

func TestM6DecisionMemberIdentity(t *testing.T) {
	f := m6New(t)
	f.register(t)
	in := f.preview(t)
	id := ledger.NewID()
	mustExec(t, f.db, "INSERT INTO operators(id,name) VALUES($1,'  EXAMPLE-REQUESTER  ')", id)
	if _, err := f.db.Exec(t.Context(), `INSERT INTO containment_members(case_id,operator_id,human_id,named_human,expires_at)
		VALUES($1,$2,gen_random_uuid(),true,$3)`, f.caseID, id, f.right.ExpiresAt); err == nil {
		t.Fatal("accepted a duplicate normalized name under a different human key")
	}
	mustExec(t, f.db, "UPDATE operators SET name='example-alias' WHERE id=$1", id)
	if _, err := f.db.Exec(t.Context(), `INSERT INTO containment_members(case_id,operator_id,human_id,named_human,expires_at)
		SELECT case_id,$1,human_id,true,expires_at FROM containment_members WHERE case_id=$2 AND operator_id=$3`, id, f.caseID, f.requester.OperatorID); err == nil {
		t.Fatal("accepted the same human under another operator UUID")
	}
	if _, err := f.db.Exec(t.Context(), "UPDATE containment_members SET human_id=gen_random_uuid() WHERE operator_id=$1", f.requester.OperatorID); err == nil {
		t.Fatal("stable member identity was mutable")
	}
	mustExec(t, f.db, "UPDATE operators SET name=' EXAMPLE-REQUESTER ' WHERE id=$1", f.first.OperatorID)
	if err := f.decide(f.first, in, f.sign); !errors.Is(err, reach.ErrContainmentDenied) {
		t.Fatalf("renamed member collision accepted: %v", err)
	}
	if err := f.decide(f.second, in, f.sign); !errors.Is(err, reach.ErrContainmentDenied) {
		t.Fatalf("requester collision survived a different approver: %v", err)
	}
	f.rows(t, 0, 0, 0)
}

func TestM6DecisionDualRights(t *testing.T) {
	f := m6New(t)
	f.register(t)
	d := f.right
	d.OperatorID = f.requester.OperatorID
	if err := f.db.SetContainmentDelegation(f.admin.Context, f.caseID, f.admin.Actor, d); err != nil {
		t.Fatal(err)
	}
	in := f.preview(t)
	for _, id := range []string{d.OperatorID, strings.ToUpper(d.OperatorID)} {
		p := f.requester
		p.OperatorID = id
		if err := f.decide(p, in, f.sign); !errors.Is(err, reach.ErrContainmentDenied) {
			t.Fatalf("self-approval with both rights: %v", err)
		}
	}
	f.rows(t, 0, 0, 0)
}

func TestM6DecisionRecoverySeparation(t *testing.T) {
	f, _, _ := m6Recovery(t, true)
	q := f.requester
	v, err := f.db.ProposeContainment(q.Context, f.caseID, q.Actor, f.in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ledger.FixturePrepare(f.db, q.Context, f.caseID, v.Preview.Input.RequestID, q.Actor, f.state, ledger.FixtureFacts); !errors.Is(err, reach.ErrContainmentDenied) {
		t.Fatalf("owner cleared own recovery request: %v", err)
	}
	f.rows(t, 0, 0, 0)
}

func TestM6DecisionSignerDeadline(t *testing.T) {
	f := m6New(t)
	f.register(t)
	in := f.preview(t)
	release := make(chan struct{})
	defer close(release)
	started, done := make(chan context.Context, 1), make(chan error, 1)
	go func() {
		done <- f.decide(f.first, in, func(ctx context.Context, g c.Grant) ([]byte, error) {
			started <- ctx
			<-release
			return f.sign(ctx, g)
		})
	}()
	var signing context.Context
	select {
	case signing = <-started:
		if end, ok := signing.Deadline(); !ok || time.Until(end) > 2*time.Second {
			t.Fatal("signer received no bounded context")
		}
	case err := <-done:
		t.Fatalf("did not reach signer: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("signer did not start")
	}
	select {
	case err := <-done:
		if !errors.Is(err, reach.ErrContainmentDenied) || signing.Err() != context.DeadlineExceeded {
			t.Fatalf("expected bounded signing denial, got %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("blocked signer held the case lock without a deadline")
	}
	mustExec(t, f.db, "SELECT id FROM cases WHERE id=$1 FOR UPDATE NOWAIT", f.caseID)
	f.rows(t, 0, 0, 0)
}

func TestM6DecisionNilContext(t *testing.T) {
	f := m6New(t)
	var ctx context.Context
	if _, err := f.db.RegisterContainmentTarget(ctx, f.caseID, f.admin.Actor, f.reg); !errors.Is(err, reach.ErrContainmentDenied) {
		t.Fatalf("nil context in guarded transaction: %v", err)
	}
	for _, agent := range []bool{false, true} {
		p := f.requester.Actor
		if agent {
			p = c.Actor{RunID: ledger.NewID(), WorkerID: "agents-test", LeaseGeneration: 1}
		}
		func() {
			defer func() {
				if recover() != nil {
					t.Errorf("nil context panic, agent=%v", agent)
				}
			}()
			if _, err := f.db.ProposeContainment(ctx, f.caseID, p, f.in); !errors.Is(err, reach.ErrContainmentDenied) {
				t.Errorf("nil context, agent=%v: %v", agent, err)
			}
		}()
	}
}

func TestM6DecisionDelegationRevocation(t *testing.T) {
	f := m6New(t)
	f.register(t)
	in := f.preview(t)
	d := f.right
	d.OperatorID, d.ExpectedRevision, d.ExpiresAt = f.first.OperatorID, 1, time.Time{}
	if err := f.db.SetContainmentDelegation(f.admin.Context, f.caseID, f.admin.Actor, d); err != nil {
		t.Fatalf("immediate revocation failed: %v", err)
	}
	if err := f.db.SetContainmentDelegation(f.admin.Context, f.caseID, f.admin.Actor, d); !errors.Is(err, reach.ErrContainmentDenied) {
		t.Fatalf("stale revocation: %v", err)
	}
	if err := f.decide(f.first, in, f.sign); !errors.Is(err, reach.ErrContainmentDenied) {
		t.Fatalf("revoked approver retained authority: %v", err)
	}
	if count(t, f.db, "SELECT count(*) FROM containment_delegations WHERE operator_id=$1 AND revision=2 AND expires_at<=clock_timestamp()", d.OperatorID) != 1 ||
		count(t, f.db, "SELECT count(*) FROM audit_log WHERE action='containment.revoked'") != 1 {
		t.Fatal("missing revocation or audit")
	}
	f.rows(t, 0, 0, 0)
}

func TestM6DecisionGrantorAuthority(t *testing.T) {
	for _, change := range []string{
		"UPDATE operators SET disabled_at=clock_timestamp() WHERE id=$1",
		"UPDATE containment_members SET administrator=false WHERE operator_id=$1",
		"UPDATE containment_members SET expires_at=clock_timestamp() WHERE operator_id=$1",
	} {
		t.Run(change, func(t *testing.T) {
			f := m6New(t)
			f.register(t)
			// Keep the approval session independently valid. The requester's
			// grantor must be checked again when loading locked facts.
			mustExec(t, f.db, "UPDATE containment_members SET administrator=true WHERE operator_id=$1", f.second.OperatorID)
			d := f.right
			d.OperatorID, d.ExpectedRevision = f.first.OperatorID, 1
			if err := f.db.SetContainmentDelegation(f.second.Context, f.caseID, f.second.Actor, d); err != nil {
				t.Fatal(err)
			}
			in := f.preview(t)
			mustExec(t, f.db, change, f.admin.OperatorID)
			if err := f.decide(f.first, in, f.sign); !errors.Is(err, reach.ErrContainmentDenied) {
				t.Errorf("approval survived loss of granting authority: %v", err)
			}
			if _, err := f.db.ProposeContainment(f.requester.Context, f.caseID, f.requester.Actor, f.in); !errors.Is(err, reach.ErrContainmentDenied) {
				t.Errorf("proposal survived loss of granting authority: %v", err)
			}
			f.rows(t, 0, 0, 0)
		})
	}
}

func TestM6DecisionSafeErrors(t *testing.T) {
	f := m6New(t)
	f.register(t)
	in := f.preview(t)
	mustExec(t, f.db, "ALTER TABLE audit_log ADD CONSTRAINT example_internal_detail CHECK(action <> 'containment.approved')")
	if err := f.decide(f.first, in, f.sign); err != reach.ErrContainmentDenied {
		t.Errorf("audit failure exposed an internal error of type %T", err)
	}
	f.rows(t, 0, 0, 0)
	in.Kind = c.Cancel
	mustExec(t, f.db, `INSERT INTO containment_decisions(request_id,kind,actor_id,at,revision,digest)
		VALUES($1,'cancel',$2,clock_timestamp(),$3,$4)`, in.RequestID, f.requester.OperatorID, in.Revision, in.Digest[:])
	if err := f.decide(f.requester, in, nil); err != reach.ErrContainmentDenied {
		t.Errorf("duplicate cancellation exposed an internal error of type %T", err)
	}
	f.rows(t, 1, 0, 0)
}

func TestM6DecisionProductionTrust(t *testing.T) {
	f := m6New(t)
	f.register(t)
	in := f.preview(t)
	called := false
	_, err := f.db.DecideContainment(f.first.Context, f.caseID, f.first.Actor, in, func(ctx context.Context, g c.Grant) ([]byte, error) {
		called = true
		return f.sign(ctx, g)
	})
	if called || !errors.Is(err, reach.ErrContainmentDenied) {
		t.Fatalf("unqualified approval reached signer=%v, error=%v", called, err)
	}
	f.rows(t, 0, 0, 0)
}

func TestM6DecisionCrossTenantKey(t *testing.T) {
	f := m6New(t)
	f.register(t)
	in := f.preview(t)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.db, "INSERT INTO containment_control(tenant_id,armed,generation,verification_key) VALUES('example-other',true,1,$1)", []byte(pub))
	called := false
	err = f.decide(f.first, in, func(_ context.Context, g c.Grant) ([]byte, error) {
		called = true
		return c.SignGrant(key, g)
	})
	if !called || !errors.Is(err, reach.ErrContainmentDenied) {
		t.Fatalf("cross-tenant signature reached signer=%v, error=%v", called, err)
	}
	f.rows(t, 0, 0, 0)
}

func TestM6DecisionFinalPolicyCheck(t *testing.T) {
	f := m6New(t)
	f.register(t)
	in := f.preview(t)
	calls := 0
	check := func(ctx context.Context, p *reach.GoPolicy, facts c.PolicyInput, r c.PolicyRules) error {
		calls++
		if calls == 3 {
			return reach.ErrContainmentDenied
		}
		return ledger.FixtureFacts(ctx, p, facts, r)
	}
	if _, err := ledger.FixtureDecide(f.db, f.first.Context, f.caseID, f.first.Actor, in, f.sign, check); err == nil || calls != 3 {
		t.Fatal("did not recheck authority after the audit write")
	}
	f.rows(t, 0, 0, 0)
	if count(t, f.db, "SELECT count(*) FROM audit_log WHERE action='containment.approved'") != 0 {
		t.Fatal("retained approval audit after failed final check")
	}
}
