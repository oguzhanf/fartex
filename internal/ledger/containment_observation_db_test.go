package ledger_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

type observationFixture struct {
	*m6Admission
	observer   *ledger.DB
	intent     c.Intent
	key        ed25519.PrivateKey
	dispatched time.Time
}

func newObservationFixture(t *testing.T, direction c.Direction) *observationFixture {
	t.Helper()
	if direction == c.Recover {
		r := newRecoveryFixture(t)
		r.approve(t)
		return startObservation(t, r.m6Admission, r.admit(t, r.claim(t)), r.parent)
	}
	return startApplication(t, m6AdmissionNew(t).target(t, true, direction, false, ""))
}

func startApplication(t *testing.T, a *m6Admission) *observationFixture {
	t.Helper()
	a.approve(t)
	i := a.admit(t, a.claim(t))
	if a.in.Target.Kind != c.Directory {
		var err error
		i, err = a.redeem(t.Context(), i, a.state)
		if err != nil {
			t.Fatal(err)
		}
	}
	return startObservation(t, a, i, nil)
}

// Reuse the provisioned observer generation when exercising multiple operations
// in the same tenant. The signed observation and custody proof are per operation.
func startObservation(t *testing.T, a *m6Admission, i c.Intent, previous *observationFixture) *observationFixture {
	t.Helper()
	f := &observationFixture{m6Admission: a, intent: i}
	if previous == nil {
		f.observer = m6Login(t, a.m6Fixture, ledger.RoleContainmentObserver)
		f.provision(t, "1 hour")
	} else {
		f.observer, f.key = previous.observer, previous.key
		f.intent.ObserverID, f.intent.WriterID = previous.intent.ObserverID, previous.intent.WriterID
		f.intent.ObserverKey, f.intent.ObserverGeneration = previous.intent.ObserverKey, previous.intent.ObserverGeneration
	}
	broker := m6Login(t, a.m6Fixture, ledger.RoleContainmentBroker)
	if err := ledger.FixtureBeginDispatch(broker, t.Context(), i, dispatchBinding(i), ledger.FixtureFacts); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(t.Context(), "SELECT admitted_at,started_at FROM containment_admissions JOIN containment_dispatches USING(operation_id) WHERE operation_id=$1", i.OperationID).Scan(&f.intent.AdmittedAt, &f.dispatched); err != nil {
		t.Fatal(err)
	}
	f.intent.AdmittedAt = f.intent.AdmittedAt.UTC()
	return f
}

func (f *observationFixture) provision(t *testing.T, ttl string) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.provisionKey(t, f.scope.TenantID, ttl, key)
}

func (f *observationFixture) provisionKey(t *testing.T, tenant, ttl string, key ed25519.PrivateKey) {
	t.Helper()
	i := &f.intent
	pub := key.Public().(ed25519.PublicKey)
	i.ObserverID, i.WriterID, i.ObserverKey, i.ObserverGeneration = "example-observer", "source-writer", pub, ledger.NewID()
	f.key = key
	mustExec(t, f.db, `INSERT INTO containment_observers(tenant_id,observer_id,writer_id,verification_key,writer_key,executor_key,generation,expires_at)
		VALUES($1,$2,$3,$4,sha256('writer'::bytea),sha256('exec'::bytea),$5,clock_timestamp()+$6::text::interval)`,
		tenant, i.ObserverID, i.WriterID, []byte(pub), i.ObserverGeneration, ttl)
}

func (f *observationFixture) evidence(t *testing.T) c.Observation {
	t.Helper()
	var now time.Time
	if err := f.db.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	return f.evidenceAt(t, now)
}

func (f *observationFixture) evidenceAt(t *testing.T, now time.Time) c.Observation {
	t.Helper()
	i := f.intent
	id := ledger.NewID()
	original := []byte("independent fixture record " + id)
	mustExec(t, f.db, `INSERT INTO containment_observation_evidence(id,operation_id,generation,source_time,original)
		VALUES($1,$2,$3,$4,$5)`, id, i.OperationID, i.ObserverGeneration, now, original)
	o := c.Observation{OperationID: i.OperationID, CaseID: f.caseID, TenantID: f.scope.TenantID, Identity: f.state.Identity,
		PostStateDigest: [32]byte{8},
		PathID:          f.state.PathID, AdmissionEpoch: i.AdmissionEpoch, TargetDigest: i.TargetDigest, EffectDigest: i.EffectDigest,
		ObserverID: i.ObserverID, ObserverGeneration: i.ObserverGeneration, ArtifactRevision: 1, ProfileRevision: 1,
		SourceTime: now.UTC(), ObservedAt: now.UTC(), EvidenceIDs: []string{id}, EvidenceDigests: [][32]byte{sha256.Sum256(original)}}
	var err error
	o.Controls, o.Effects, err = c.RequiredObservationChecks(i)
	if err != nil {
		t.Fatal(err)
	}
	for j := range o.Controls {
		o.Controls[j].Result = c.CheckPass
	}
	for j := range o.Effects {
		o.Effects[j].Result = c.CheckPass
	}
	return o
}

func (f *observationFixture) signed(t *testing.T, o c.Observation) c.Observation {
	t.Helper()
	signed, err := c.SignObservation(o, f.key)
	if err != nil {
		t.Fatal(err)
	}
	// The owner connection models the independent custody feed. Deliberate
	// invalid inputs receive no proof and must still fail at ingestion.
	if err := f.db.StageContainmentReleaseProof(t.Context(), signed); err != nil && !errors.Is(err, reach.ErrContainmentDenied) {
		t.Fatal(err)
	}
	return signed
}

func (f *observationFixture) denied(t *testing.T, db *ledger.DB, ctx context.Context, o c.Observation) {
	t.Helper()
	if v, err := db.RecordContainmentObservation(ctx, o); !errors.Is(err, reach.ErrContainmentDenied) || !reflect.DeepEqual(v, c.Verdict{}) {
		t.Fatalf("expected empty denial, got %+v %v", v, err)
	}
}

func TestM6ObservationRoleAndCustody(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	ctx := t.Context()
	var unexpected string
	err := f.observer.QueryRow(ctx, `WITH allowed(oid) AS (VALUES
		('containment_observation_facts(text)'::regprocedure), ('containment_attest(jsonb,jsonb)'::regprocedure),
		('containment_intent(jsonb)'::regprocedure), ('containment_release_verified(text,bytea,text)'::regprocedure))
		SELECT coalesce(string_agg(p.oid::regprocedure::text,', '),'') FROM pg_proc p
		WHERE p.pronamespace=current_schema()::regnamespace AND (
			has_function_privilege(p.oid,'EXECUTE')<>(p.oid IN (SELECT oid FROM allowed))
			OR has_function_privilege(p.oid,'EXECUTE WITH GRANT OPTION')
			OR EXISTS (SELECT FROM aclexplode(coalesce(p.proacl,acldefault('f',p.proowner))) acl
				WHERE acl.grantee=0 AND acl.privilege_type='EXECUTE'))`).Scan(&unexpected)
	if err != nil || unexpected != "" {
		t.Fatalf("observer EXECUTE mismatch %s (%v)", unexpected, err)
	}
	for _, role := range []string{ledger.RoleExecutor, ledger.RoleContainmentObserver, ledger.RoleContainmentBroker, ledger.RoleAPI, ledger.RoleAgents, ledger.RoleCollector, ledger.RoleDetect} {
		if count(t, f.db, `SELECT count(*) FROM pg_proc WHERE pronamespace=current_schema()::regnamespace
			AND proname IN ('containment_observation_facts','containment_attest','containment_observation_view')
			AND has_function_privilege($1::name,oid,'EXECUTE')=
				(CASE WHEN proname='containment_observation_view' THEN $1::name='fartex_api'
				ELSE $1::name='fartex_containment_observer' END)`, role) != 3 {
			t.Fatalf("unexpected observation permissions for %s", role)
		}
	}
	if count(t, f.db, `SELECT count(*) FROM pg_proc WHERE pronamespace=current_schema()::regnamespace
		AND proname IN ('containment_observation_facts','containment_attest','containment_observation_view')
		AND prosecdef AND format('search_path=pg_catalog, %I, pg_temp',current_schema())=ANY(proconfig)`) != 3 {
		t.Fatal("unfenced observation functions")
	}
	o := f.evidence(t)
	s := f.signed(t, o)
	for _, db := range []*ledger.DB{f.roles.Agents, f.roles.Collector, f.roles.API, f.executor, f.roles.Detect, nil} {
		f.denied(t, db, ctx, s)
	}
	var absent context.Context
	f.denied(t, f.observer, absent, s)
	for _, change := range []func(*c.Observation){
		func(o *c.Observation) { o.CaseID = ledger.NewID() },
		func(o *c.Observation) { o.Identity.Directory.ObjectID = ledger.NewID() },
		func(o *c.Observation) { o.ObserverID = f.intent.WriterID },
		func(o *c.Observation) { o.ObserverGeneration = ledger.NewID() },
		func(o *c.Observation) { o.EvidenceIDs = []string{ledger.NewID()} },
		func(o *c.Observation) { o.EvidenceDigests = [][32]byte{{9}} },
	} {
		bad := o
		change(&bad)
		f.denied(t, f.observer, ctx, f.signed(t, bad))
	}
	f.denied(t, f.observer, ctx, o)
	if count(t, f.db, "SELECT count(*) FROM containment_observations") != 0 {
		t.Fatal("untrusted observations committed")
	}
	m6Switch(t, f.m6Admission, 1, c.Stop, "")
	v, err := f.observer.RecordContainmentObservation(ctx, s)
	if err != nil || !v.Contained || !reflect.DeepEqual(v.EvidenceIDs, o.EvidenceIDs) {
		t.Fatalf("independent observation while stopped: %+v %v", v, err)
	}
	if retry, err := f.observer.RecordContainmentObservation(ctx, s); err != nil || !reflect.DeepEqual(retry, v) {
		t.Fatalf("lost commit retry: %+v %v", retry, err)
	}
	conflict := o
	conflict.Controls = nil
	f.denied(t, f.observer, ctx, f.signed(t, conflict))
	view := func() (c.Verdict, error) {
		return f.roles.API.ContainmentVerdict(f.first.Context, f.caseID, o.OperationID, f.first.OperatorID)
	}
	if got, err := view(); err != nil || !reflect.DeepEqual(got, v) {
		t.Fatalf("current verdict: %+v %v", got, err)
	}
	for _, tc := range []struct {
		ctx           context.Context
		caseID, actor string
	}{{absent, f.caseID, f.first.OperatorID}, {ctx, f.caseID, f.first.OperatorID},
		{f.first.Context, ledger.NewID(), f.first.OperatorID}, {f.first.Context, f.caseID, f.second.OperatorID}} {
		if got, err := f.roles.API.ContainmentVerdict(tc.ctx, tc.caseID, o.OperationID, tc.actor); err == nil || got.Contained {
			t.Fatal("verdict disclosed outside authenticated scope")
		}
	}
	partial := f.evidence(t)
	partial.Controls = nil
	gap, err := f.observer.RecordContainmentObservation(ctx, f.signed(t, partial))
	if err != nil || gap.Contained || len(gap.Gaps) == 0 || count(t, f.db, "SELECT count(*) FROM audit_log WHERE action='containment.attested'") != 2 {
		t.Fatalf("missing auditable gap %+v %v", gap, err)
	}
	if got, err := view(); err != nil || !reflect.DeepEqual(got, gap) {
		t.Fatal("superseded positive result remained current")
	}
	for _, table := range []string{"containment_observations", "containment_observation_evidence"} {
		if _, err := f.db.Exec(ctx, "DELETE FROM "+table); err == nil {
			t.Fatal("mutable custody")
		}
	}
	mustExec(t, f.db, "SELECT cancel_restored_approvals()")
	if _, err := view(); err == nil || count(t, f.db, "SELECT count(*) FROM containment_observations") != 2 {
		t.Fatal("restore trusted or lost history")
	}
	f.denied(t, f.observer, ctx, f.signed(t, f.evidence(t)))
}

func TestM6ObservationRawSQLCannotVerify(t *testing.T) {
	f := newObservationFixture(t, c.Recover)
	o := f.signed(t, f.evidence(t))
	v, err := f.observer.RecordContainmentObservation(t.Context(), o)
	if err != nil || !v.VerifiedRecovery {
		t.Fatalf("recovery %+v %v", v, err)
	}
	forged := f.signed(t, f.evidence(t))
	forged.Signature[0] ^= 1
	// A raw caller can at worst submit a candidate. No SQL verdict is trusted.
	mustExec(t, f.observer, `SELECT containment_attest($1,jsonb_build_object('At',clock_timestamp(),'Digest',repeat('0',64)))`, forged)
	if got, err := f.roles.API.ContainmentVerdict(f.first.Context, f.caseID, o.OperationID, f.first.OperatorID); err == nil || got.VerifiedRecovery {
		t.Fatal("raw SQL established a verdict")
	}
	f.effects(t, 2)
}

func TestM6ObservationTrustAndAtomicity(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	o := f.signed(t, f.evidence(t))
	mustExec(t, f.db, "ALTER TABLE audit_log ADD CONSTRAINT reject_attestation CHECK(action<>'containment.attested')")
	f.denied(t, f.observer, t.Context(), o)
	if count(t, f.db, "SELECT count(*) FROM containment_observations") != 0 {
		t.Fatal("failed audit left a candidate")
	}
	mustExec(t, f.db, "ALTER TABLE audit_log DROP CONSTRAINT reject_attestation")
	if v, err := f.observer.RecordContainmentObservation(t.Context(), o); err != nil || !v.Contained {
		t.Fatalf("record %+v %v", v, err)
	}
	mustExec(t, f.db, "UPDATE containment_members SET expires_at=clock_timestamp() WHERE operator_id=$1", f.first.OperatorID)
	if _, err := f.roles.API.ContainmentVerdict(f.first.Context, f.caseID, o.OperationID, f.first.OperatorID); err == nil {
		t.Fatal("expired member read a verdict")
	}
}

func TestM6ObservationSourceOrdering(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	base := f.dispatched.UTC().Add(10 * time.Microsecond)
	record := func(o c.Observation) c.Verdict {
		t.Helper()
		s := f.signed(t, o)
		v, err := f.observer.RecordContainmentObservation(t.Context(), s)
		if err != nil {
			t.Fatalf("record at %v: %v", o.SourceTime, err)
		}
		got, err := f.roles.API.ContainmentVerdict(f.first.Context, f.caseID, o.OperationID, f.first.OperatorID)
		if err != nil || !reflect.DeepEqual(v, got) {
			t.Fatalf("latest report %+v %v, want %+v", got, err, v)
		}
		if retry, err := f.observer.RecordContainmentObservation(t.Context(), s); err != nil || !reflect.DeepEqual(retry, v) {
			t.Fatalf("retry changed verdict %+v %v", retry, err)
		}
		return v
	}
	positive := f.evidenceAt(t, base)
	positive.ObservedAt = base.Add(10 * time.Microsecond)
	if !record(positive).Contained {
		t.Fatal("initial observation failed")
	}
	negative := f.evidenceAt(t, base.Add(2*time.Microsecond))
	negative.Effects[0].Result = c.CheckFail
	if v := record(negative); v.Contained || len(v.Gaps) == 0 {
		t.Fatal("newer negative with earlier collection time did not supersede positive")
	}
	for _, offset := range []time.Duration{3, 3, 5} {
		o := f.evidenceAt(t, base.Add(offset*time.Microsecond))
		o.ObservedAt = o.SourceTime.Add(time.Microsecond)
		o.ClockUncertainty = time.Microsecond
		v := record(o)
		if v.Contained || v.VerifiedRecovery || v.State != "unknown" || !slices.Contains(v.Gaps, "clock_overlap") {
			t.Fatalf("ambiguous chronology conferred verification %+v", v)
		}
	}
	if !record(f.evidenceAt(t, base.Add(7*time.Microsecond))).Contained {
		t.Fatal("strictly later evidence did not resolve gap")
	}
	if count(t, f.db, "SELECT count(*) FROM audit_log WHERE action='containment.attested'") != 6 {
		t.Fatal("missing or duplicated reports")
	}
}

func (f *observationFixture) view() (c.Verdict, error) {
	return f.roles.API.ContainmentVerdict(f.first.Context, f.caseID, f.intent.OperationID, f.first.OperatorID)
}

func (f *observationFixture) record(t *testing.T, o c.Observation) c.Verdict {
	t.Helper()
	v, err := f.observer.RecordContainmentObservation(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestM6ObservationPollingAndBusy(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	ctx := t.Context()
	o := f.signed(t, f.evidence(t))
	if v, err := f.view(); !errors.Is(err, ledger.ErrNoContainmentObservation) || errors.Is(err, reach.ErrContainmentDenied) || !reflect.DeepEqual(v, c.Verdict{}) {
		t.Fatalf("authorized empty view: %+v %v", v, err)
	}
	if _, err := f.roles.API.ContainmentVerdict(f.first.Context, f.caseID, o.OperationID, f.second.OperatorID); !errors.Is(err, reach.ErrContainmentDenied) || errors.Is(err, ledger.ErrNoContainmentObservation) {
		t.Fatalf("unauthorized empty view: %v", err)
	}
	tx, err := f.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// Allow FK key-share locks so only the explicit admission lock contends.
	if _, err = tx.Exec(ctx, "SELECT FROM containment_admissions FOR NO KEY UPDATE"); err != nil {
		t.Fatal(err)
	}
	if v, err := f.observer.RecordContainmentObservation(ctx, o); !errors.Is(err, ledger.ErrContainmentBusy) || errors.Is(err, reach.ErrContainmentDenied) || !reflect.DeepEqual(v, c.Verdict{}) {
		t.Fatalf("contended admission: %+v %v", v, err)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	f.record(t, o)
	var token []byte
	if err = f.db.QueryRow(ctx, "SELECT token_hash FROM sessions WHERE operator_id=$1", f.first.OperatorID).Scan(&token); err != nil {
		t.Fatal(err)
	}
	poll, err := f.roles.API.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer poll.Rollback(ctx)
	var rows int
	if err = poll.QueryRow(ctx, "SELECT count(*) FROM containment_observation_view($1,$2,$3,$4)", f.caseID, o.OperationID, f.first.OperatorID, token).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("poll: %d %v", rows, err)
	}
	// Hold a completed poll open while another transaction records a gap
	// and the operator stops. Neither writer may wait on the poll.
	next := f.evidence(t)
	next.Controls = nil
	gap := f.record(t, f.signed(t, next))
	m6Switch(t, f.m6Admission, 1, c.Stop, "")
	if count(t, f.db, "SELECT count(*) FROM containment_stop_state WHERE active AND NOT cleanup_pending") != 1 {
		t.Fatal("open poll delayed stop cleanup")
	}
	if got, err := f.view(); err != nil || got.Contained || !reflect.DeepEqual(got, gap) {
		t.Fatalf("view after concurrent update %+v %v", got, err)
	}
}

func TestM6ObservationGoBounds(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	o := f.signed(t, f.evidence(t))
	o.Signature = make([]byte, ed25519.SignatureSize)
	f.denied(t, f.observer, t.Context(), o)
	o.PathID = strings.Repeat("x", 131073)
	if c.ValidateObservationSize(o) == nil {
		t.Fatal("Go accepted oversized report")
	}
	// A query would hit the lock and return Busy. Size denial must precede SQL.
	tx, err := f.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err = tx.Exec(t.Context(), "SELECT FROM containment_admissions FOR NO KEY UPDATE"); err != nil {
		t.Fatal(err)
	}
	f.denied(t, f.observer, t.Context(), o)
}

func TestM6ObservationStaleRead(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	o := f.signed(t, f.evidence(t))
	if !f.record(t, o).Contained {
		t.Fatal("missing initial verification")
	}
	// Advance only the disposable API connection's final DB clock query.
	// The guarded function retains its own pg_catalog-first search path.
	mustExec(t, f.db, `CREATE FUNCTION clock_timestamp() RETURNS timestamptz LANGUAGE sql AS $$
		SELECT pg_catalog.clock_timestamp() + interval '6 minutes' $$;
		DO $$ BEGIN EXECUTE format('GRANT EXECUTE ON FUNCTION %I.clock_timestamp() TO fartex_api',current_schema()); END $$`)
	cfg := f.roles.RoleConfig(ledger.RoleAPI)
	cfg.ConnConfig.RuntimeParams["search_path"] += ",pg_catalog"
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	api := &ledger.DB{Pool: pool}
	v, err := api.ContainmentVerdict(f.first.Context, f.caseID, o.OperationID, f.first.OperatorID)
	if err != nil || v.Contained || v.Freshness != c.CheckFail || !slices.Contains(v.Gaps, "stale") {
		t.Fatalf("expired DB verdict %+v %v", v, err)
	}
}

const rawAttest = `SELECT containment_attest($1,jsonb_build_object('At',clock_timestamp(),'Digest',repeat('0',64)))`

func requireObservationRefusal(t *testing.T, err error) {
	t.Helper()
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "42501" {
		t.Fatalf("expected SQL refusal, got %v", err)
	}
}

func TestM6ObservationRawBounds(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	ctx := t.Context()
	o := f.signed(t, f.evidence(t))
	// Every original exists and has the same timestamp and digest. Only
	// the reference count/order changes between these SQL candidates.
	ids := make([]string, 65)
	for j := range ids {
		ids[j] = ledger.NewID()
	}
	slices.Sort(ids)
	original := []byte("independent fixture record")
	mustExec(t, f.db, `INSERT INTO containment_observation_evidence(id,operation_id,generation,source_time,original)
		SELECT ref::uuid,$2,$3,$4,$5 FROM unnest($1::text[]) ref`, ids, o.OperationID, o.ObserverGeneration, o.SourceTime, original)
	for name, refs := range map[string][]string{"empty": {}, "too many": ids, "duplicate": {ids[0], ids[0]}, "unsorted": {ids[1], ids[0]}} {
		t.Run(name, func(t *testing.T) {
			bad := o
			bad.EvidenceIDs = refs
			bad.EvidenceDigests = make([][32]byte, len(refs))
			for j := range refs {
				bad.EvidenceDigests[j] = sha256.Sum256(original)
			}
			_, err := f.observer.Exec(ctx, rawAttest, bad)
			requireObservationRefusal(t, err)
		})
	}
	for _, d := range []time.Duration{-time.Microsecond, time.Nanosecond} {
		bad := o
		bad.ClockUncertainty = d
		_, err := f.observer.Exec(ctx, rawAttest, bad)
		requireObservationRefusal(t, err)
	}
	bad := o
	bad.TenantID = "other-tenant"
	_, err := f.observer.Exec(ctx, rawAttest, bad)
	requireObservationRefusal(t, err)
	var oversized []byte
	var n int
	err = f.db.QueryRow(ctx, `WITH padded AS (SELECT $1::jsonb || '{"padding":""}'::jsonb AS j),
		sized AS (SELECT j || jsonb_build_object('padding',repeat('x',131073-octet_length(j::text))) AS report FROM padded)
		SELECT report,octet_length(report::text) FROM sized`, o).Scan(&oversized, &n)
	if err != nil || n != 131073 {
		t.Fatalf("size fixture: %d %v", n, err)
	}
	_, err = f.observer.Exec(ctx, rawAttest, oversized)
	requireObservationRefusal(t, err)
	_, err = f.observer.Exec(ctx, `SELECT audit_append(clock_timestamp(),'example-observer','containment.attested','containment_observation','fixture','{}')`)
	requireObservationRefusal(t, err)
	// Positive SQL control, then a source interval wholly before PriorLower.
	newer := f.signed(t, f.evidence(t))
	mustExec(t, f.observer, rawAttest, newer)
	_, err = f.observer.Exec(ctx, rawAttest, o)
	requireObservationRefusal(t, err)
	if count(t, f.db, "SELECT count(*) FROM containment_observations") != 1 || count(t, f.db, "SELECT count(*) FROM audit_log WHERE action='containment.attested'") != 1 {
		t.Fatal("unexpected candidate or audit count")
	}
}

func TestM6ObservationSessionUser(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	ctx := t.Context()
	o := f.signed(t, f.evidence(t))
	var token []byte
	if err := f.db.QueryRow(ctx, "SELECT token_hash FROM sessions WHERE operator_id=$1", f.first.OperatorID).Scan(&token); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		role, sql string
		args      []any
	}{
		{ledger.RoleContainmentObserver, "SELECT containment_observation_facts($1)", []any{o.OperationID}},
		{ledger.RoleContainmentObserver, rawAttest, []any{o}},
		{ledger.RoleAPI, "SELECT * FROM containment_observation_view($1,$2,$3,$4)", []any{o.CaseID, o.OperationID, f.first.OperatorID, token}},
	} {
		tx, err := f.db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, "SET LOCAL ROLE "+tc.role); err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(ctx, tc.sql, tc.args...)
		requireObservationRefusal(t, err)
	}
}

func TestM6ObservationWorkerIdentity(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for name, worker := range map[string]string{"ID": "example-observer", "key": hex.EncodeToString(pub)} {
		t.Run(name, func(t *testing.T) {
			a := m6AdmissionNew(t).target(t, true, c.Apply, false, "")
			a.approve(t)
			x, ok, err := a.executor.ClaimContainment(t.Context(), worker)
			if err != nil || !ok {
				t.Fatalf("claim: %v %v", ok, err)
			}
			i := a.admit(t, x)
			f := &observationFixture{m6Admission: a, observer: m6Login(t, a.m6Fixture, ledger.RoleContainmentObserver), intent: i}
			broker := m6Login(t, a.m6Fixture, ledger.RoleContainmentBroker)
			f.provisionKey(t, f.scope.TenantID, "1 hour", key)
			if ledger.FixtureBeginDispatch(broker, t.Context(), i, dispatchBinding(i), ledger.FixtureFacts) == nil {
				t.Fatal("worker impersonating observer consumed dispatch")
			}
			_, err = broker.Exec(t.Context(), "SELECT containment_dispatch_begin($1,$2)", i, dispatchBinding(i))
			requireObservationRefusal(t, err)
			if name == "ID" {
				// The observer ID is pinned in the immutable approval. A
				// valid dispatch can never be produced for this lease.
				return
			}
			// First deliver with an independent key. Reprovision the
			// colliding key and require denial for the existing dispatch.
			mustExec(t, f.db, "UPDATE containment_observers SET incarnation=''")
			f.provision(t, "1 hour")
			if err = ledger.FixtureBeginDispatch(broker, t.Context(), i, dispatchBinding(i), ledger.FixtureFacts); err != nil {
				t.Fatal(err)
			}
			mustExec(t, f.db, "UPDATE containment_observers SET incarnation=''")
			f.provisionKey(t, f.scope.TenantID, "1 hour", key)
			o := f.signed(t, f.evidence(t))
			_, err = f.observer.Exec(t.Context(), rawAttest, o)
			requireObservationRefusal(t, err)
			f.denied(t, f.observer, t.Context(), o)
		})
	}
}

func TestM6ObservationCrossTenantTrust(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	mustExec(t, f.db, "UPDATE containment_observers SET incarnation=''")
	f.provisionKey(t, "other-tenant", "1 hour", f.key)
	o := f.signed(t, f.evidence(t))
	_, err := f.observer.Exec(t.Context(), rawAttest, o)
	requireObservationRefusal(t, err)
	f.denied(t, f.observer, t.Context(), o)
}

func TestM6ObservationGeneration(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	ctx := t.Context()
	for _, change := range []string{"verification_key=sha256('changed'::bytea)", "executor_key=sha256('changed'::bytea)", "writer_id='changed'", "generation=gen_random_uuid()", "expires_at=clock_timestamp()+interval '1 day'", "incarnation='changed'"} {
		if _, err := f.db.Exec(ctx, "UPDATE containment_observers SET "+change); err == nil {
			t.Fatalf("mutable generation: %s", change)
		}
	}
	if _, err := f.db.Exec(ctx, "DELETE FROM containment_observers"); err == nil {
		t.Fatal("deleted generation")
	}
	// A different incarnation is stale even without an explicit restore.
	mustExec(t, f.db, `CREATE OR REPLACE FUNCTION credential_broker_incarnation() RETURNS text
		LANGUAGE sql SET search_path=pg_catalog AS $$ SELECT 'fixture-restored'::text $$`)
	f.provision(t, "1 hour")
	if count(t, f.db, "SELECT count(*) FROM containment_observers") != 2 {
		t.Fatal("stale row blocked provisioning or was lost")
	}
}

func TestM6ObservationRestoreReconciliation(t *testing.T) {
	t.Run("same incarnation", func(t *testing.T) { testObservationRestore(t, false) })
	t.Run("different incarnation", func(t *testing.T) { testObservationRestore(t, true) })
}

func testObservationRestore(t *testing.T, changed bool) {
	f := newObservationFixture(t, c.Apply)
	before := f.evidence(t)
	before.Controls = nil
	old := f.signed(t, before)
	f.record(t, old)
	f.jobStatus(t, "admitted")
	if changed {
		mustExec(t, f.db, `CREATE OR REPLACE FUNCTION credential_broker_incarnation() RETURNS text
			LANGUAGE sql SET search_path=pg_catalog AS $$ SELECT 'fixture-restored'::text $$`)
	}
	mustExec(t, f.db, "SELECT cancel_restored_approvals()")
	f.provision(t, "1 hour")
	f.denied(t, f.observer, t.Context(), old)
	if got, err := f.view(); err == nil || got.Contained {
		t.Fatal("new trust revived historical report")
	}
	v := f.record(t, f.signed(t, f.evidence(t)))
	if got, err := f.view(); err != nil || !v.Reconciliation || !reflect.DeepEqual(v, got) {
		t.Fatalf("reconciliation %+v view %+v %v", v, got, err)
	}
	mustExec(t, f.db, "UPDATE containment_stop_operators SET incarnation=credential_broker_incarnation()")
	m6Review(t, f.m6Admission, 2)
	if _, err := f.stop(f.first, 2, c.ProposeRearm, ""); err != nil ||
		count(t, f.db, "SELECT count(*) FROM containment_stop_state WHERE active AND generation=2") != 1 ||
		count(t, f.db, "SELECT count(*) FROM containment_jobs WHERE status='done'") != 1 ||
		count(t, f.db, "SELECT count(*) FROM containment_observations") != 2 {
		t.Fatalf("fresh reconciliation must preserve history, complete the job and leave the deployment stopped: %v", err)
	}
}

func TestM6ObservationExpiredObserver(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	mustExec(t, f.db, "UPDATE containment_observers SET incarnation=''")
	f.provision(t, "1 second")
	v := f.record(t, f.signed(t, f.evidence(t)))
	mustExec(t, f.db, `SELECT pg_sleep(greatest(0,extract(epoch FROM expires_at-clock_timestamp())::float8)) FROM containment_observers WHERE incarnation<>''`)
	f.denied(t, f.observer, t.Context(), f.signed(t, f.evidence(t)))
	if got, err := f.view(); err != nil || !got.Contained || !reflect.DeepEqual(got, v) {
		t.Fatalf("expiry invalidated prior verification %+v %v", got, err)
	}
}

func TestM6ObservationCompetingWriters(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	a := f.signed(t, f.evidence(t))
	b := f.signed(t, f.evidenceAt(t, a.SourceTime))
	start := make(chan struct{})
	type result struct {
		o   c.Observation
		v   c.Verdict
		err error
	}
	done := make(chan result, 2)
	for _, o := range []c.Observation{a, b} {
		go func() {
			<-start
			v, err := f.observer.RecordContainmentObservation(t.Context(), o)
			done <- result{o, v, err}
		}()
	}
	close(start)
	results := []result{<-done, <-done}
	verified := 0
	for _, r := range results {
		if errors.Is(r.err, ledger.ErrContainmentBusy) {
			r.v = f.record(t, r.o)
		} else if r.err != nil {
			t.Fatal(r.err)
		}
		if r.v.Contained {
			verified++
		}
	}
	v, err := f.view()
	if verified != 1 || err != nil || v.Contained || !slices.Contains(v.Gaps, "clock_overlap") ||
		count(t, f.db, "SELECT count(*) FROM containment_observations") != 2 || count(t, f.db, "SELECT count(*) FROM audit_log WHERE action='containment.attested'") != 2 {
		t.Fatalf("racing observers: verified=%d latest=%+v %v", verified, v, err)
	}
}

func TestM6ObservationAttestDuringStop(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	o := f.signed(t, f.evidence(t))
	start := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		<-start
		_, err := f.observer.RecordContainmentObservation(t.Context(), o)
		done <- err
	}()
	close(start)
	stopped, err := f.stop(f.admin, 1, c.Stop, "")
	recordErr := <-done
	if err != nil || !stopped.Active {
		t.Fatalf("stop %+v %v", stopped, err)
	}
	if errors.Is(recordErr, ledger.ErrContainmentBusy) {
		f.record(t, o)
	} else if recordErr != nil {
		t.Fatal(recordErr)
	}
	if v, err := f.view(); err != nil || !v.Contained || count(t, f.db, "SELECT count(*) FROM containment_jobs WHERE status='done'") != 1 ||
		count(t, f.db, "SELECT count(*) FROM containment_observations") != 1 {
		t.Fatalf("attest vs stop %+v %v", v, err)
	}
}

func TestM6ObservationKeySeparation(t *testing.T) {
	f := newObservationFixture(t, c.Apply)
	mustExec(t, f.db, "UPDATE containment_observers SET incarnation=''")
	other := []byte(strings.Repeat("x", 32))
	for _, tc := range []struct {
		name                  string
		key, writer, executor []byte
	}{
		{"writer", f.intent.ObserverKey, f.intent.ObserverKey, other},
		{"executor", f.intent.ObserverKey, other, f.intent.ObserverKey},
		{"missing executor", f.intent.ObserverKey, other, nil},
		{"decision", f.pub, other, []byte(strings.Repeat("z", 32))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.intent.ObserverGeneration = ledger.NewID()
			_, err := f.db.Exec(t.Context(), `INSERT INTO containment_observers(tenant_id,observer_id,writer_id,verification_key,writer_key,executor_key,generation,expires_at)
				VALUES($1,$2,$3,$4,$5,$6,$7,clock_timestamp()+interval '1 hour')`,
				f.scope.TenantID, f.intent.ObserverID, f.intent.WriterID, tc.key, tc.writer, tc.executor, f.intent.ObserverGeneration)
			if err != nil {
				var pg *pgconn.PgError
				if !errors.As(err, &pg) || (pg.Code != "23514" && pg.Code != "23502" && pg.Code != "42501") {
					t.Fatal(err)
				}
				return
			}
			o := f.signed(t, f.evidence(t))
			_, err = f.observer.Exec(t.Context(), rawAttest, o)
			requireObservationRefusal(t, err)
			f.denied(t, f.observer, t.Context(), o)
			mustExec(t, f.db, "UPDATE containment_observers SET incarnation='' WHERE incarnation<>''")
		})
	}
}
