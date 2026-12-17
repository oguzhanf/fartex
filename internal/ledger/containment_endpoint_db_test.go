package ledger_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/ledger"
)

const enrollEndpoint = `INSERT INTO containment_endpoints(tenant_id,target_id,generation,verification_key)
	VALUES($1,$2,$3,$4)`

func (a *m6Admission) enroll(t *testing.T) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a.endpointKey = key
	mustExec(t, a.db, enrollEndpoint, a.scope.TenantID, a.state.Target.ID, a.state.Identity.Endpoint.EnrolmentGeneration, []byte(pub))
}

func endpointSignature(key ed25519.PrivateKey, i c.Intent, state c.ObservedState) []byte {
	digest, err := c.EndpointProofDigest(i, state)
	if err != nil {
		return nil
	}
	return ed25519.Sign(key, digest[:])
}

func (a *m6Admission) redeem(ctx context.Context, i c.Intent, state c.ObservedState) (c.Intent, error) {
	return ledger.FixtureRedeem(a.verifier, ctx, i, state, endpointSignature(a.endpointKey, i, state), ledger.FixtureFacts)
}

func TestM6EndpointProofRequired(t *testing.T) {
	a := m6AdmissionNew(t)
	a.approve(t)
	x := a.claim(t)
	i := a.admit(t, x)
	if i.EndpointNonce == ([32]byte{}) {
		t.Fatal("missing server challenge")
	}
	local := a.state
	local.ObservedAt = local.ObservedAt.Add(time.Microsecond)
	local.EvidenceIDs = []string{"endpoint-evidence"}
	valid := endpointSignature(a.endpointKey, i, local)
	foreign := a.target(t, false, c.Apply, false, "")
	foreign.enroll(t)
	other := i
	other.EndpointNonce[0] ^= 1
	for _, tc := range []struct {
		name   string
		invite c.Intent
		sig    []byte
	}{
		{"missing", i, nil},
		{"short", i, []byte{1}},
		{"wrong key", i, endpointSignature(a.key, i, local)},
		{"another endpoint", i, endpointSignature(foreign.endpointKey, i, local)},
		{"wrong observation", i, endpointSignature(a.endpointKey, i, a.state)},
		{"wrong challenge", other, endpointSignature(a.endpointKey, other, local)},
		{"signature from another challenge", i, endpointSignature(a.endpointKey, other, local)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ledger.FixtureRedeem(a.verifier, t.Context(), tc.invite, local, tc.sig, ledger.FixtureFacts)
			m6Denied(t, got, err)
			a.effects(t, 0)
		})
	}
	if count(t, a.executor, "SELECT count(*) FROM containment_admit($1,$2,$3,$4,$5)", x, a.state, i, i.TargetDigest, i.EffectDigest) != 0 {
		t.Fatal("executor redeemed through raw SQL")
	}
	a.effects(t, 0)
	got, err := ledger.FixtureRedeem(a.verifier, t.Context(), i, local, valid, ledger.FixtureFacts)
	if err != nil || got.OperationID != i.OperationID || got.EndpointNonce != ([32]byte{}) {
		t.Fatalf("valid fresh proof failed or leaked challenge: %v", err)
	}
	if count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE job_id=$1 AND endpoint_nonce IS NULL", x.JobID) != 1 {
		t.Fatal("challenge remained after final admission")
	}
	got, err = ledger.FixtureRedeem(a.verifier, t.Context(), i, local, valid, ledger.FixtureFacts)
	m6Denied(t, got, err)
	a.effects(t, 1)
}

func TestM6EndpointTrust(t *testing.T) {
	a := m6AdmissionNew(t)
	f := &observationFixture{m6Admission: a}
	f.provision(t, "1 hour")
	writer, executor := sha256.Sum256([]byte("writer")), sha256.Sum256([]byte("exec"))
	for _, key := range [][]byte{a.pub, f.intent.ObserverKey, writer[:], executor[:], make([]byte, 32), {1}} {
		if _, err := a.db.Exec(t.Context(), enrollEndpoint, a.scope.TenantID, a.state.Target.ID, 1, key); err == nil {
			t.Fatal("registered invalid or shared key")
		}
	}
	a.approve(t)
	for _, db := range []*ledger.DB{a.executor, a.verifier, a.roles.API, a.roles.Agents,
		m6Login(t, a.m6Fixture, ledger.RoleContainmentObserver), m6Login(t, a.m6Fixture, ledger.RoleContainmentBroker)} {
		if count(t, db, "SELECT count(*) WHERE has_table_privilege('containment_endpoints','SELECT,INSERT,UPDATE,DELETE,TRUNCATE')") != 0 {
			t.Fatal("runtime role has direct endpoint registry access")
		}
	}
	var unexpected string
	if err := a.verifier.QueryRow(t.Context(), `SELECT coalesce(string_agg(oid::regprocedure::text,', '),'')
		FROM pg_proc WHERE pronamespace=current_schema()::regnamespace
		AND has_function_privilege(oid,'EXECUTE')<>(proname IN ('containment_facts','containment_deny','containment_admit','containment_endpoint_facts'))`).Scan(&unexpected); err != nil || unexpected != "" {
		t.Fatalf("unexpected verifier privileges %s (%v)", unexpected, err)
	}
	for _, stmt := range []string{"UPDATE containment_endpoints SET generation=2", "DELETE FROM containment_endpoints"} {
		if _, err := a.db.Exec(t.Context(), stmt); err == nil {
			t.Fatal("rewrote endpoint trust")
		}
	}
	i := a.admit(t, a.claim(t))
	mustExec(t, a.db, "SELECT cancel_restored_approvals()")
	if count(t, a.db, "SELECT count(*) FROM containment_endpoints WHERE incarnation=''") != 1 {
		t.Fatal("same-incarnation restore retained endpoint trust")
	}
	got, err := a.redeem(t.Context(), i, a.state)
	m6Denied(t, got, err)
	a.effects(t, 0)
}

func TestM6EndpointProofGeneration(t *testing.T) {
	for _, fault := range []string{"retired", "replaced", "wrong generation", "missing"} {
		t.Run(fault, func(t *testing.T) {
			a := m6AdmissionNew(t)
			a.approve(t)
			x := a.claim(t)
			var i c.Intent
			if fault == "retired" || fault == "replaced" {
				i = a.admit(t, x)
			}
			mustExec(t, a.db, "UPDATE containment_endpoints SET incarnation=''")
			if fault == "replaced" {
				a.enroll(t)
			}
			if fault == "wrong generation" {
				mustExec(t, a.db, enrollEndpoint, a.scope.TenantID, a.state.Target.ID, 2, []byte(a.endpointKey.Public().(ed25519.PublicKey)))
			}
			var got c.Intent
			var err error
			if i.OperationID == "" {
				got, err = ledger.FixtureAdmit(a.executor, t.Context(), x, a.state, ledger.FixtureFacts)
			} else {
				got, err = a.redeem(t.Context(), i, a.state)
			}
			m6Denied(t, got, err)
			a.effects(t, 0)
		})
	}
}

func TestM6EndpointChallengeFence(t *testing.T) {
	a := m6AdmissionNew(t)
	a.approve(t)
	ctx := t.Context()
	x := a.claim(t)
	const admit = "SELECT count(*) FROM containment_admit($1,$2,$3,$4,$5)"
	g, err := a.executor.LoadContainmentGrant(ctx, x)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := g.Preview.Digest()
	if err != nil {
		t.Fatal(err)
	}
	target, effect := c.IntentDigests(g.Preview, digest)
	if count(t, a.verifier, admit, x, a.state, nil, target, effect) != 0 {
		t.Fatal("verifier issued its own challenge")
	}
	first := a.admit(t, x)
	mustExec(t, a.executor, "SELECT containment_deny($1,false)", x)
	if count(t, a.db, "SELECT count(*) FROM containment_jobs WHERE endpoint_nonce IS NOT NULL OR endpoint_id IS NOT NULL") != 0 {
		t.Fatal("released lease retained its enrollment or nonce")
	}
	i := a.admit(t, a.claim(t))
	if first.EndpointNonce == i.EndpointNonce {
		t.Fatal("reissued an old challenge on a new lease")
	}
	forged := i
	forged.EndpointNonce = first.EndpointNonce
	if count(t, a.verifier, admit, i.Execution, a.state, forged, i.TargetDigest, i.EffectDigest) != 0 {
		t.Fatal("SQL accepted a replaced nonce")
	}
	tx, err := a.verifier.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var nonce [32]byte
	if err := tx.QueryRow(ctx, "SELECT nonce FROM containment_endpoint_facts($1)", i.Execution).Scan(&nonce); err != nil || nonce != i.EndpointNonce {
		t.Fatalf("verifier challenge: %v", err)
	}
	var pgErr *pgconn.PgError
	if _, err := a.db.Exec(ctx, "SELECT FROM containment_endpoints FOR NO KEY UPDATE NOWAIT"); !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("endpoint trust unlocked during verification: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := a.redeem(ctx, i, a.state); err != nil {
		t.Fatal(err)
	}
	a.effects(t, 1)
}

func TestM6EndpointProofState(t *testing.T) {
	for _, fault := range []string{"old", "future", "boot", "digest", "control"} {
		t.Run(fault, func(t *testing.T) {
			a := m6AdmissionNew(t)
			a.approve(t)
			i := a.admit(t, a.claim(t))
			local := a.state
			switch fault {
			case "old":
				local.ObservedAt = local.ObservedAt.Add(-5 * time.Minute)
			case "future":
				local.ObservedAt = local.ObservedAt.Add(time.Hour)
			case "boot":
				local.Identity.Endpoint.BootID = "new-boot"
			case "digest":
				local.StateDigest[0]++
			case "control":
				local.Control = "changed"
			}
			if len(endpointSignature(a.endpointKey, i, local)) != ed25519.SignatureSize {
				t.Fatal("fixture lacks a valid endpoint signature")
			}
			got, err := a.redeem(t.Context(), i, local)
			m6Denied(t, got, err)
			a.effects(t, 0)
		})
	}
}
