package ledger_test

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/ledger"
)

func dispatchBinding(i c.Intent) c.DispatchBinding {
	writer, executor := sha256.Sum256([]byte("writer")), sha256.Sum256([]byte("exec"))
	return c.DispatchBinding{WriterID: "source-writer", WriterKey: writer[:], ExecutorID: i.Execution.WorkerID,
		ExecutorKey: executor[:], CredentialRevision: i.Grant.Preview.Input.CredentialRevision}
}

type dispatchFixture struct {
	*observationFixture
	broker *ledger.DB
	i      c.Intent
	b      c.DispatchBinding
}

func newDispatchFixture(t *testing.T) *dispatchFixture {
	t.Helper()
	a := m6AdmissionNew(t).target(t, true, c.Apply, false, "")
	a.approve(t)
	i := a.admit(t, a.claim(t))
	f := &observationFixture{m6Admission: a, observer: m6Login(t, a.m6Fixture, ledger.RoleContainmentObserver), intent: i}
	f.provision(t, "1 hour")
	return &dispatchFixture{f, m6Login(t, a.m6Fixture, ledger.RoleContainmentBroker), i, dispatchBinding(i)}
}

func (f *dispatchFixture) receipt(t *testing.T) c.DispatchReceipt {
	t.Helper()
	var now time.Time
	if err := f.db.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	return c.DispatchReceipt{OperationID: f.i.OperationID, AdmissionEpoch: f.i.AdmissionEpoch,
		TargetDigest: f.i.TargetDigest, EffectDigest: f.i.EffectDigest, PeerID: f.state.Identity.PeerID,
		Status: c.ReceiptAcknowledged, ProviderRef: "provider-1", EvidenceRef: "evidence-1", SourceTime: now.UTC(), Binding: f.b}
}

func (f *dispatchFixture) begin(t *testing.T) error {
	return ledger.FixtureBeginDispatch(f.broker, t.Context(), f.i, f.b, ledger.FixtureFacts)
}

func (f *dispatchFixture) expireLease(t *testing.T) {
	t.Helper()
	// Simulate elapsed time on an immutable job in this disposable fixture.
	mustExec(t, f.db, `ALTER TABLE containment_jobs DISABLE TRIGGER containment_job_fence;
		UPDATE containment_jobs SET lease_until=clock_timestamp();
		ALTER TABLE containment_jobs ENABLE TRIGGER containment_job_fence`)
}

func (f *dispatchFixture) denied(t *testing.T) {
	t.Helper()
	for _, db := range []*ledger.DB{f.executor, f.broker} {
		if facts, err := ledger.FixtureDispatchFacts(db, t.Context(), f.i.Execution, ledger.FixtureFacts); err == nil || !reflect.DeepEqual(facts, c.DispatchFacts{}) {
			t.Fatal("stale authority returned dispatch facts")
		}
	}
	if f.begin(t) == nil || count(t, f.db, "SELECT count(*) FROM containment_dispatches") != 0 {
		t.Fatal("stale authority consumed dispatch")
	}
	f.effects(t, 1)
}

func TestM6DispatchCrashAndRetry(t *testing.T) {
	f := newDispatchFixture(t)
	ctx, x := t.Context(), f.i.Execution
	if _, err := f.broker.ContainmentDispatchFacts(ctx, x); err == nil || f.broker.BeginContainmentDispatch(ctx, f.i, f.b) == nil {
		t.Fatal("synthetic profile acquired production authority")
	}
	for _, db := range []*ledger.DB{f.executor, f.broker} {
		facts, err := ledger.FixtureDispatchFacts(db, ctx, x, ledger.FixtureFacts)
		if err != nil || facts.Started || !reflect.DeepEqual(facts.Current, f.state) ||
			!reflect.DeepEqual(facts.Intent, f.i) || !reflect.DeepEqual(facts.GrantKey, f.pub) || c.ValidateDispatchFacts(x, facts) != nil {
			t.Fatalf("unstarted facts: %v", err)
		}
	}
	if f.broker.RecordContainmentDispatch(ctx, x, f.receipt(t)) == nil {
		t.Fatal("receipt before durable dispatch")
	}
	for _, mutate := range []func(*c.Intent){
		func(i *c.Intent) { i.Execution.LeaseGeneration++ },
		func(i *c.Intent) { i.Execution.WorkerID = "other" },
		func(i *c.Intent) { i.Execution.Incarnation = "other" },
		func(i *c.Intent) { i.Execution.StopGeneration++ },
		func(i *c.Intent) { i.Execution.JobID = ledger.NewID() },
		func(i *c.Intent) { i.OperationID = "other" },
		func(i *c.Intent) { i.TargetDigest[0] ^= 1 },
		func(i *c.Intent) { i.EffectDigest[0] ^= 1 },
		func(i *c.Intent) { i.AdmissionEpoch++ },
		func(i *c.Intent) { i.Grant.Approver.OperatorID = ledger.NewID() },
		func(i *c.Intent) { i.SourceDeadline = i.SourceDeadline.Add(time.Microsecond) },
	} {
		i := f.i
		mutate(&i)
		if ledger.FixtureBeginDispatch(f.broker, ctx, i, f.b, ledger.FixtureFacts) == nil {
			t.Fatal("broker consumed substituted intent")
		}
		if i.Execution != x {
			if got, ok, err := f.executor.LoadContainmentIntent(ctx, i.Execution); err == nil || ok || !reflect.DeepEqual(got, c.Intent{}) {
				t.Fatal("disclosed intent to foreign lease")
			}
		}
	}
	for _, mutate := range []func(*c.DispatchBinding){
		func(b *c.DispatchBinding) { b.WriterID = "other" },
		func(b *c.DispatchBinding) { b.ExecutorID = "other" },
		func(b *c.DispatchBinding) { b.WriterKey = f.pub },
		func(b *c.DispatchBinding) { b.ExecutorKey = f.pub },
		func(b *c.DispatchBinding) { b.WriterKey = f.intent.ObserverKey },
		func(b *c.DispatchBinding) { b.ExecutorKey = f.intent.ObserverKey },
		func(b *c.DispatchBinding) { b.CredentialRevision++ },
	} {
		b := f.b
		mutate(&b)
		if ledger.FixtureBeginDispatch(f.broker, ctx, f.i, b, ledger.FixtureFacts) == nil {
			t.Fatal("broker consumed wrong identity")
		}
		if _, err := f.broker.Exec(ctx, "SELECT containment_dispatch_begin($1,$2)", f.i, b); err == nil {
			t.Fatal("SQL consumed wrong identity")
		}
	}
	mustExec(t, f.db, "ALTER TABLE audit_log ADD CONSTRAINT no_begin CHECK(action<>'containment.dispatch_started')")
	if f.begin(t) == nil || count(t, f.db, "SELECT count(*) FROM containment_dispatches") != 0 {
		t.Fatal("failed audit consumed delivery")
	}
	mustExec(t, f.db, "ALTER TABLE audit_log DROP CONSTRAINT no_begin")
	start, done := make(chan struct{}), make(chan error, 2)
	for range 2 {
		go func() { <-start; done <- f.begin(t) }()
	}
	close(start)
	first, second := <-done, <-done
	if (first == nil) == (second == nil) || count(t, f.db, "SELECT count(*) FROM audit_log WHERE action='containment.dispatch_started'") != 1 {
		t.Fatalf("competing deliveries: %v %v", first, second)
	}
	// The provider may have changed the target. Lose the response and the broker.
	replacement := m6Login(t, f.m6Fixture, ledger.RoleContainmentBroker)
	facts, err := ledger.FixtureDispatchFacts(replacement, ctx, x, ledger.FixtureFacts)
	if err != nil || !facts.Started || ledger.FixtureBeginDispatch(replacement, ctx, f.i, f.b, ledger.FixtureFacts) == nil {
		t.Fatal("lost reply permitted another dispatch")
	}
	if count(t, f.db, "SELECT count(*) FROM containment_dispatches WHERE operation_id=$1 AND binding=$2", x.OperationID, f.b) != 1 ||
		count(t, f.db, "SELECT count(*) FROM containment_dispatch_receipts") != 0 {
		t.Fatal("missing broker binding or invented acknowledgement")
	}
	for _, db := range []*ledger.DB{f.executor, f.observer} {
		got, ok, err := db.LoadContainmentIntent(ctx, x)
		if err != nil || !ok || got.AdmittedAt.IsZero() || got.ObserverGeneration != f.intent.ObserverGeneration ||
			!reflect.DeepEqual(got.ObserverKey, f.intent.ObserverKey) || got.WriterID != f.b.WriterID {
			t.Fatalf("missing independent reconciliation facts: %v", err)
		}
	}
	f.expireLease(t)
	if _, ok, err := f.executor.ClaimContainment(ctx, "replacement"); ok || err != nil || f.begin(t) == nil {
		t.Fatal("lease expiry released dispatch")
	}
	if v := f.record(t, f.signed(t, f.evidence(t))); !v.Contained {
		t.Fatal("independent observation after lost reply failed")
	}
	f.effects(t, 1)
}

func TestM6DispatchStopDuringDelivery(t *testing.T) {
	f := newDispatchFixture(t)
	ctx, x := t.Context(), f.i.Execution
	if err := f.begin(t); err != nil {
		t.Fatal(err)
	}
	m6Switch(t, f.m6Admission, 1, c.Stop, "")
	f.expireLease(t)
	r := f.receipt(t)
	for _, mutate := range []func(*c.DispatchReceipt){
		func(r *c.DispatchReceipt) { r.Status = "contained" },
		func(r *c.DispatchReceipt) { r.PeerID = "other" },
		func(r *c.DispatchReceipt) { r.OperationID = "other" },
		func(r *c.DispatchReceipt) { r.TargetDigest[0] ^= 1 },
		func(r *c.DispatchReceipt) { r.EffectDigest[0] ^= 1 },
		func(r *c.DispatchReceipt) { r.AdmissionEpoch++ },
		func(r *c.DispatchReceipt) { r.SourceTime = f.i.SourceDeadline },
		func(r *c.DispatchReceipt) { r.SourceTime = f.state.ObservedAt },
		func(r *c.DispatchReceipt) { r.ProviderRef = "https://invalid" },
		func(r *c.DispatchReceipt) { r.EvidenceRef = "" },
		func(r *c.DispatchReceipt) { r.Binding.WriterID = "other" },
		func(r *c.DispatchReceipt) { r.Binding.ExecutorKey = f.pub },
	} {
		bad := r
		mutate(&bad)
		if f.broker.RecordContainmentDispatch(ctx, x, bad) == nil {
			t.Fatal("substituted receipt")
		}
		if _, err := f.broker.Exec(ctx, "SELECT containment_dispatch_record($1,$2)", x, bad); err == nil {
			t.Fatal("SQL accepted substituted receipt")
		}
	}
	mustExec(t, f.db, "ALTER TABLE audit_log ADD CONSTRAINT no_ack CHECK(action<>'containment.acknowledged')")
	if f.broker.RecordContainmentDispatch(ctx, x, r) == nil || count(t, f.db, "SELECT count(*) FROM containment_dispatch_receipts") != 0 {
		t.Fatal("unacknowledged audit failure")
	}
	mustExec(t, f.db, "ALTER TABLE audit_log DROP CONSTRAINT no_ack")
	for range 2 {
		if err := f.broker.RecordContainmentDispatch(ctx, x, r); err != nil {
			t.Fatal(err)
		}
	}
	r.ProviderRef = "other"
	if f.broker.RecordContainmentDispatch(ctx, x, r) == nil || count(t, f.db, "SELECT count(*) FROM audit_log WHERE action='containment.acknowledged'") != 1 ||
		count(t, f.db, "SELECT count(*) FROM containment_dispatch_receipts WHERE operation_id=$1", x.OperationID) != 1 {
		t.Fatal("lost receipt retry mutated history")
	}
	for _, table := range []string{"containment_dispatch_receipts", "containment_dispatches"} {
		if _, err := f.db.Exec(ctx, "UPDATE "+table+" SET operation_id=operation_id"); err == nil {
			t.Fatal("mutable " + table)
		}
	}
	if v, err := f.view(); !errors.Is(err, ledger.ErrNoContainmentObservation) || v.Contained {
		t.Fatal("ack established independent effect")
	}
	f.effects(t, 1)
}

func TestM6DispatchCurrentAuthority(t *testing.T) {
	for _, fact := range []string{"signature", "key", "protection", "disconnected", "generation", "incarnation", "disabled-approver", "closed-case", "lease", "stop", "restore", "profile", "snapshot", "changed", "observer"} {
		t.Run(fact, func(t *testing.T) {
			f := newDispatchFixture(t)
			switch fact {
			case "lease":
				f.expireLease(t)
			case "stop":
				m6Switch(t, f.m6Admission, 1, c.Stop, "")
			case "restore":
				mustExec(t, f.db, "SELECT cancel_restored_approvals()")
			case "profile":
				mustExec(t, f.db, "UPDATE containment_admission_profiles SET incarnation=''")
			case "observer":
				mustExec(t, f.db, "UPDATE containment_observers SET incarnation=''")
			case "snapshot":
				mustExec(t, f.db, `UPDATE containment_inventory SET observed=jsonb_set(observed,'{StateDigest,0}','99')`)
			default:
				f.changeJobFact(t, fact, "approve", "admitted")
			}
			f.denied(t)
			switch fact {
			case "signature", "key":
				if _, ok, err := f.executor.LoadContainmentIntent(t.Context(), f.i.Execution); err == nil || ok {
					t.Fatal("invalid grant read for reconciliation")
				}
			case "lease", "stop", "restore":
				if _, ok, err := f.executor.LoadContainmentIntent(t.Context(), f.i.Execution); err != nil || !ok {
					t.Fatal("lost historical admission")
				}
			}
		})
	}
}

func TestM6DispatchInvitationAndLease(t *testing.T) {
	a := m6AdmissionNew(t)
	a.approve(t)
	ctx := t.Context()
	old := a.claim(t)
	mustExec(t, a.db, "UPDATE containment_jobs SET lease_until=clock_timestamp()")
	x := a.claim(t)
	broker := m6Login(t, a.m6Fixture, ledger.RoleContainmentBroker)
	for _, db := range []*ledger.DB{a.executor, broker} {
		facts, err := ledger.FixtureDispatchFacts(db, ctx, x, ledger.FixtureFacts)
		if err != nil || facts.Started || facts.Intent.AdmissionEpoch != 0 || c.ValidateDispatchGrant(x, facts) != nil {
			t.Fatalf("preflight: %v", err)
		}
		if _, err = ledger.FixtureDispatchFacts(db, ctx, old, ledger.FixtureFacts); err == nil {
			t.Fatal("old generation accepted")
		}
	}
	i := a.admit(t, x)
	f := &observationFixture{m6Admission: a, intent: i}
	f.provision(t, "1 hour")
	facts, err := ledger.FixtureDispatchFacts(a.executor, ctx, x, ledger.FixtureFacts)
	if err != nil || !facts.AdmittedAt.IsZero() || facts.Started || !reflect.DeepEqual(facts.Intent, i) || c.ValidateDispatchFacts(x, facts) != nil {
		t.Fatalf("invitation unavailable or treated as a final admission: %v", err)
	}
	if _, ok, err := a.executor.LoadContainmentIntent(ctx, x); ok || err != nil || ledger.FixtureBeginDispatch(broker, ctx, i, dispatchBinding(i), ledger.FixtureFacts) == nil {
		t.Fatal("invitation conferred authority")
	}
	final, err := a.redeem(ctx, i, a.state)
	if err != nil || ledger.FixtureBeginDispatch(broker, ctx, i, dispatchBinding(i), ledger.FixtureFacts) == nil {
		t.Fatalf("invitation replay: %v", err)
	}
	if err = ledger.FixtureBeginDispatch(broker, ctx, final, dispatchBinding(final), ledger.FixtureFacts); err != nil {
		t.Fatal(err)
	}
	a.effects(t, 1)
}

func TestM6DispatchObserverRequiresCommittedIdentities(t *testing.T) {
	f := newDispatchFixture(t)
	ctx := t.Context()
	early := f.signed(t, f.evidence(t))
	if _, err := f.observer.RecordContainmentObservation(ctx, early); err == nil {
		t.Fatal("admission alone established effect")
	}
	if err := f.begin(t); err != nil {
		t.Fatal(err)
	}
	if _, err := f.observer.RecordContainmentObservation(ctx, early); err == nil {
		t.Fatal("pre-dispatch source time established effect")
	}
	if _, err := f.observer.Exec(ctx, rawAttest, early); err == nil {
		t.Fatal("SQL accepted pre-dispatch source time")
	}
	// Simulate inconsistent imported identity metadata. Observer trust labels
	// alone cannot exclude the actual writer and executor behind a dispatch.
	for _, field := range []string{"WriterKey", "ExecutorKey", "WriterID", "ExecutorID"} {
		var collision any = ed25519.PublicKey(f.intent.ObserverKey)
		if field == "WriterID" || field == "ExecutorID" {
			collision = f.intent.ObserverID
		}
		mustExec(t, f.db, "ALTER TABLE containment_dispatches DISABLE TRIGGER USER")
		value, err := json.Marshal(collision)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, f.db, `UPDATE containment_dispatches SET binding=jsonb_set(binding,ARRAY[$1::text],$2::jsonb)`, field, value)
		mustExec(t, f.db, "ALTER TABLE containment_dispatches ENABLE TRIGGER USER")
		o := f.signed(t, f.evidence(t))
		if _, err := f.observer.Exec(ctx, rawAttest, o); err == nil {
			t.Fatalf("trusted label despite actual %s collision", field)
		}
		mustExec(t, f.db, "ALTER TABLE containment_dispatches DISABLE TRIGGER USER")
		mustExec(t, f.db, "UPDATE containment_dispatches SET binding=$1", f.b)
		mustExec(t, f.db, "ALTER TABLE containment_dispatches ENABLE TRIGGER USER")
	}
	if !f.record(t, f.signed(t, f.evidence(t))).Contained {
		t.Fatal("independent control failed")
	}
}

func TestM6DispatchHistoricalWriterAfterRotation(t *testing.T) {
	f := newDispatchFixture(t)
	ctx, x := t.Context(), f.i.Execution
	if err := f.begin(t); err != nil {
		t.Fatal(err)
	}
	r := f.receipt(t)
	mustExec(t, f.db, "UPDATE containment_observers SET incarnation=''")
	i, ok, err := f.executor.LoadContainmentIntent(ctx, x)
	if err != nil || !ok || i.WriterID != r.Binding.WriterID || i.ObserverID != "" {
		t.Fatalf("retired observer obscured committed writer: %v", err)
	}
	if _, ok, err := f.observer.LoadContainmentIntent(ctx, x); err == nil || ok {
		t.Fatal("retired observer retained access")
	}
	if err := f.broker.RecordContainmentDispatch(ctx, x, r); err != nil {
		t.Fatalf("lost late acknowledgement: %v", err)
	}
	// Current configuration pins new credentials for future dispatches.
	// This old operation must still use the original identities.
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	f.key, f.intent.ObserverGeneration = key, ledger.NewID()
	mustExec(t, f.db, `INSERT INTO containment_observers(tenant_id,observer_id,writer_id,verification_key,writer_key,executor_key,generation,expires_at)
		VALUES($1,$2,'new-writer',$3,sha256('new-writer'::bytea),sha256('new-exec'::bytea),$4,clock_timestamp()+interval '1 hour')`,
		f.scope.TenantID, f.intent.ObserverID, []byte(pub), f.intent.ObserverGeneration)
	i, ok, err = f.observer.LoadContainmentIntent(ctx, x)
	if err != nil || !ok || i.WriterID != r.Binding.WriterID || !reflect.DeepEqual(i.ObserverKey, pub) {
		t.Fatalf("rotation changed historical identity: %v", err)
	}
	if _, err = ledger.FixtureDispatchFacts(f.broker, ctx, x, ledger.FixtureFacts); err == nil {
		t.Fatal("replacement credentials preserved the old live writer")
	}
	if !f.record(t, f.signed(t, f.evidence(t))).Contained {
		t.Fatal("independent reconciliation blocked after rotation")
	}
}

func TestM6DispatchRestorePreservesFence(t *testing.T) {
	f := newDispatchFixture(t)
	ctx, x := t.Context(), f.i.Execution
	if err := f.begin(t); err != nil {
		t.Fatal(err)
	}
	if err := f.broker.RecordContainmentDispatch(ctx, x, f.receipt(t)); err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.db, "SELECT cancel_restored_approvals()")
	if _, err := ledger.FixtureDispatchFacts(f.broker, ctx, x, ledger.FixtureFacts); err == nil || f.begin(t) == nil {
		t.Fatal("restored broker resumed a historical operation")
	}
	_, err := f.broker.Exec(ctx, "SELECT containment_dispatch_begin($1,$2)", f.i, f.b)
	requireObservationRefusal(t, err)
	if count(t, f.db, `SELECT count(*) FROM containment_dispatches d
		JOIN containment_dispatch_receipts r USING(operation_id) JOIN containment_admissions a USING(operation_id)
		JOIN containment_jobs j USING(job_id) WHERE d.operation_id=$1 AND j.status='admitted' AND d.binding=$2`, x.OperationID, f.b) != 1 {
		t.Fatal("restore lost dispatch evidence or its reservation")
	}
	f.effects(t, 1)
}

func TestM6DispatchStopBeforeCommit(t *testing.T) {
	f := newDispatchFixture(t)
	ctx := t.Context()
	tx, err := f.broker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT containment_dispatch_begin($1,$2)", f.i, f.b); err != nil {
		t.Fatal(err)
	}
	m6Switch(t, f.m6Admission, 1, c.Stop, "")
	if err := tx.Commit(ctx); err == nil || count(t, f.db, "SELECT count(*) FROM containment_dispatches") != 0 ||
		count(t, f.db, "SELECT count(*) FROM audit_log WHERE action='containment.dispatch_started'") != 0 {
		t.Fatal("uncommitted delivery crossed stop")
	}
	f.effects(t, 1)
}

func TestM6DispatchRoleBoundaries(t *testing.T) {
	f := newDispatchFixture(t)
	ctx := t.Context()
	if count(t, f.broker, `SELECT count(*) FROM pg_roles p WHERE rolname=current_user AND rolcanlogin AND rolconnlimit=16
		AND NOT (rolsuper OR rolinherit OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls)
		AND NOT EXISTS(SELECT FROM pg_auth_members WHERE roleid=p.oid OR member=p.oid)`) != 1 ||
		count(t, f.broker, `SELECT count(*) FROM pg_settings WHERE unit='ms' AND (name,setting) IN
		(('lock_timeout','300'),('statement_timeout','2000'),('idle_in_transaction_session_timeout','3000'))`) != 3 {
		t.Fatal("unbounded broker role")
	}
	if count(t, f.broker, `SELECT count(*) FROM pg_proc WHERE pronamespace=current_schema()::regnamespace AND (
		has_function_privilege(oid,'EXECUTE')<>(oid IN ('containment_dispatch_facts(jsonb)'::regprocedure,
		'containment_dispatch_begin(jsonb,jsonb)'::regprocedure,'containment_dispatch_record(jsonb,jsonb)'::regprocedure,
		'containment_locked_dispatch(jsonb)'::regprocedure))
		OR has_function_privilege(oid,'EXECUTE WITH GRANT OPTION'))`) != 0 {
		t.Fatal("broker grant scope")
	}
	for _, db := range []*ledger.DB{f.executor, f.observer, f.roles.API, f.roles.Agents, f.roles.Collector, f.roles.Detect, nil} {
		if ledger.FixtureBeginDispatch(db, ctx, f.i, f.b, ledger.FixtureFacts) == nil {
			t.Fatal("non-broker consumed dispatch")
		}
	}
	if err := f.begin(t); err != nil {
		t.Fatal(err)
	}
	r := f.receipt(t)
	for _, db := range []*ledger.DB{f.executor, f.observer, f.roles.API, f.roles.Agents, f.roles.Collector, f.roles.Detect, nil} {
		if db.RecordContainmentDispatch(ctx, f.i.Execution, r) == nil {
			t.Fatal("non-broker recorded receipt")
		}
		if db != nil {
			_, err := db.Exec(ctx, "SELECT containment_dispatch_record($1,$2)", f.i.Execution, r)
			requireObservationRefusal(t, err)
		}
		if db != f.observer && db != f.executor {
			if _, ok, err := db.LoadContainmentIntent(ctx, f.i.Execution); err == nil || ok {
				t.Fatal("intent leaked")
			}
		}
	}
	if _, ok, err := f.broker.LoadContainmentIntent(ctx, f.i.Execution); err == nil || ok {
		t.Fatal("broker received historical read access")
	}
	tx, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SET LOCAL ROLE fartex_containment_broker"); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, "SELECT containment_dispatch_record($1,$2)", f.i.Execution, r)
	requireObservationRefusal(t, err)
	if err := f.broker.RecordContainmentDispatch(ctx, f.i.Execution, r); err != nil {
		t.Fatalf("broker receipt: %v", err)
	}
	_, err = f.executor.Exec(ctx, "SELECT containment_dispatch_begin($1,$2)", f.i, f.b)
	requireObservationRefusal(t, err)
}

func TestM6DispatchWatcherDoesNotBlock(t *testing.T) {
	f := newDispatchFixture(t)
	ctx := t.Context()
	if err := f.begin(t); err != nil {
		t.Fatal(err)
	}
	// Check the Go watcher actually selects the non-locking projection.
	writer, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, "SELECT FROM containment_control FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	if facts, err := ledger.FixtureDispatchFacts(f.broker, ctx, f.i.Execution, ledger.FixtureFacts); err != nil || !facts.Started {
		t.Errorf("watcher waited on the tenant writer: %v", err)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	partial := f.evidence(t)
	partial.Controls = nil // Keep the reservation live until stop.
	o := f.signed(t, partial)
	// Keep a successful poll open so any row locks are held through both
	// concurrent operations. A loop of short polls could miss the conflict.
	tx, err := f.broker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	const poll = "SELECT count(*) FROM containment_dispatch_facts($1) WHERE projection->>'Started'='true'"
	var n int
	if err := tx.QueryRow(ctx, poll, f.i.Execution).Scan(&n); err != nil || n != 1 {
		t.Fatalf("live watcher poll returned %d: %v", n, err)
	}
	if v, err := f.observer.RecordContainmentObservation(ctx, o); err != nil || v.Contained || len(v.Gaps) == 0 {
		t.Errorf("watcher blocked independent attestation: %v", err)
	}
	if err := tx.QueryRow(ctx, poll, f.i.Execution).Scan(&n); err != nil || n != 1 {
		t.Fatalf("partial observation lost watcher: %d, %v", n, err)
	}
	m6Switch(t, f.m6Admission, 1, c.Stop, "")
	if count(t, f.db, `SELECT count(*) FROM containment_stop_state CROSS JOIN containment_control k
		WHERE active AND NOT cleanup_pending AND k.generation=2`) != 1 {
		t.Error("watcher deferred stop cleanup")
	}
	if err := tx.QueryRow(ctx, poll, f.i.Execution).Scan(&n); err != nil || n != 0 {
		t.Fatalf("watcher missed stop: %d, %v", n, err)
	}
}

func TestM6DispatchFunctionSettings(t *testing.T) {
	a := m6AdmissionNew(t)
	// Include private helpers and functions upgraded in place by 0050.
	for signature, definer := range map[string]bool{
		"audit_append(timestamptz,text,text,text,text,jsonb)":                     true,
		"containment_facts(jsonb)":                                                true,
		"containment_endpoint_facts(jsonb)":                                       true,
		"containment_endpoint_guard()":                                            false,
		"containment_recovery_check(uuid)":                                        false,
		"containment_job_guard()":                                                 false,
		"containment_locked_facts(jsonb,text)":                                    false,
		"containment_locked_dispatch(jsonb)":                                      true,
		"containment_snapshot_participant(uuid,text)":                             false,
		"containment_snapshot_facts(jsonb,text)":                                  false,
		"containment_dispatch_facts(jsonb)":                                       true,
		"containment_dispatch_begin(jsonb,jsonb)":                                 true,
		"containment_dispatch_record(jsonb,jsonb)":                                true,
		"containment_dispatch_fence()":                                            true,
		"containment_intent(jsonb)":                                               true,
		"containment_observation_snapshot(text,uuid)":                             false,
		"containment_attest(jsonb,jsonb)":                                         true,
		"containment_release_unresolved(uuid,bytea,timestamptz,text,bigint,uuid)": true,
		"containment_release_verified(text,bytea,text)":                           true,
		"containment_release_audit()":                                             false,
	} {
		if count(t, a.db, `SELECT count(*) FROM pg_proc p WHERE p.oid=to_regprocedure($1)
			AND p.pronamespace=current_schema()::regnamespace AND p.prosecdef=$2
			AND p.proconfig @> ARRAY[format('search_path=pg_catalog, %I, pg_temp',current_schema())]
			AND NOT EXISTS (SELECT FROM aclexplode(coalesce(p.proacl,acldefault('f',p.proowner))) acl
				WHERE acl.grantee=0 AND acl.privilege_type='EXECUTE')`, signature, definer) != 1 {
			t.Errorf("missing or unsafe dispatch function %s", signature)
		}
	}
}

func TestM6DispatchAuditArms(t *testing.T) {
	a := m6AdmissionNew(t)
	ctx := t.Context()
	// Neither login has direct EXECUTE. Exercise the inner check under a
	// transaction-local fixture grant and roll back even accepted entries.
	for _, role := range []string{ledger.RoleExecutor, ledger.RoleContainmentBroker} {
		for _, action := range []string{"containment.dispatch_started", "containment.acknowledged", "containment.attested", "containment.claimed"} {
			for _, object := range []string{"containment_dispatch", "containment_observation"} {
				tx, err := a.db.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, "GRANT EXECUTE ON FUNCTION audit_append(timestamptz,text,text,text,text,jsonb) TO "+role+"; SET LOCAL ROLE "+role); err != nil {
					tx.Rollback(ctx)
					t.Fatal(err)
				}
				_, err = tx.Exec(ctx, "SELECT audit_append(clock_timestamp(),'fixture',$1,$2,'fixture','{}')", action, object)
				tx.Rollback(ctx)
				allow := object == "containment_dispatch" && ((role == ledger.RoleContainmentBroker && action == "containment.dispatch_started") ||
					(role == ledger.RoleExecutor && action == "containment.acknowledged"))
				if allow != (err == nil) {
					t.Fatalf("unexpected audit permission for %s %s %s: %v", role, action, object, err)
				}
				if !allow {
					requireObservationRefusal(t, err)
				}
			}
		}
	}
}
