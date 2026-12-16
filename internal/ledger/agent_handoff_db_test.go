package ledger_test

import (
	"reflect"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestM5RouteAdmissionAndUsageLedger(t *testing.T) {
	ctx := t.Context()
	f := m5Fixture(t)
	child := f.child(t)
	mustExec(t, f.admin, "UPDATE agent_epochs SET max_output=20")
	a, b := f.turn(t, f.lead), f.turn(t, child)
	a.Operation, b.Operation = "generate", "count"
	route, left, err := f.db.AgentRouteBounds(ctx, a.Lease, 80)
	if err != nil || route != "fixture" || left != 20 {
		t.Fatalf("route bounds %q %d %v", route, left, err)
	}
	forged := a
	forged.RouteID = "fixture-alt"
	if _, err := f.db.ReserveAgentTurn(ctx, forged); err == nil {
		t.Fatal("accepted alternate without transition")
	}
	results := make(chan ledger.AgentTurnPermit, 2)
	for _, in := range []ledger.AgentTurnAdmission{a, b} {
		go func() {
			p, _ := f.db.ReserveAgentTurn(ctx, in)
			results <- p
		}()
	}
	p, q := <-results, <-results
	if (p.ID == "") == (q.ID == "") {
		t.Fatalf("expected one permit, got %q %q", p.ID, q.ID)
	}
	if p.ID == "" {
		p = q
	}
	if err := f.admin.StopAgentTree(ctx, f.caseID, f.lead, f.actor); err != nil {
		t.Fatal(err)
	}
	if f.db.ConsumeAgentTurn(ctx, p.ID, a.Digest) == nil || f.db.ConsumeAgentTurn(ctx, p.ID, b.Digest) == nil ||
		count(t, f.admin, "SELECT count(*) FROM agent_permits WHERE state='cancelled'") != 1 {
		t.Fatal("tree stop did not revoke pending dispatch")
	}
}

func TestM5ReplayLedgerAttribution(t *testing.T) {
	ctx := t.Context()
	f := m5Fixture(t)
	a := f.turn(t, f.lead)
	a.Operation = "replay"
	if _, err := f.db.ReserveAgentTurn(ctx, a); err == nil {
		t.Fatal("ordinary epoch accepted replay")
	}
	mustExec(t, f.admin, "UPDATE agent_authorities SET replay_only=true")
	for _, op := range []string{"", "generate", "count"} {
		other := a
		other.Operation = op
		if _, err := f.db.ReserveAgentTurn(ctx, other); err == nil {
			t.Fatalf("replay accepted operation %q", op)
		}
	}
	id := f.reserve(t, a)
	mustExec(t, f.admin, "UPDATE agent_authorities SET replay_only=false")
	if f.db.ConsumeAgentTurn(ctx, id, a.Digest) == nil {
		t.Fatal("replay permit survived authority change")
	}
	mustExec(t, f.admin, "UPDATE agent_authorities SET replay_only=true")
	if err := f.db.ConsumeAgentTurn(ctx, id, a.Digest); err != nil {
		t.Fatal(err)
	}
	receipt := ledger.AgentTurnReceipt{Disposition: "settled", Outcome: "refusal", Provider: "openai_compatible", Model: "fixture", InputTokens: 5, OutputTokens: 2, SpendMicros: 7}
	if f.db.SettleAgentTurn(ctx, id, receipt) == nil {
		t.Fatal("replay relabeled as served model")
	}
	receipt.Provider, receipt.Model = "replay", "replay"
	if err := f.db.SettleAgentTurn(ctx, id, receipt); err != nil {
		t.Fatal(err)
	}
	if count(t, f.admin, "SELECT count(*) FROM agent_permits WHERE provider='replay' AND model='replay' AND operation='replay' AND state='settled' AND spend_micros=7") != 1 {
		t.Fatal("missing synthetic replay debit")
	}
	if _, created, err := f.db.StartAgentFallback(ctx, a.Lease, "fixture-alt"); err == nil || created {
		t.Fatal("replay started a fallback")
	}
}

func TestM5RouteLedgerExpiredExercise(t *testing.T) {
	exercise := ledger.NewID()
	f := m5WithExercise(t, &exercise)
	a := f.turn(t, f.lead)
	a.Operation = "generate"
	id := f.reserve(t, a)
	if _, left, err := f.db.AgentRouteBounds(t.Context(), a.Lease, 80); err != nil || left != 0 {
		t.Fatalf("pending reservation not charged: %d %v", left, err)
	}
	mustExec(t, f.admin, "UPDATE agent_permits SET deadline=clock_timestamp()-interval '1 second' WHERE id=$1", id)
	if _, left, err := f.db.AgentRouteBounds(t.Context(), a.Lease, 80); err != nil || left != 20 {
		t.Fatalf("expired reservation still charged: %d %v", left, err)
	}
	a.TurnID = ledger.NewID()
	f.reserve(t, a)
}

func TestM5RouteLedgerRevocation(t *testing.T) {
	t.Run("active workers", func(t *testing.T) {
		f := m5Fixture(t)
		child := f.child(t)
		a := f.turn(t, child)
		a.Operation = "generate"
		id := f.reserve(t, a)
		mustExec(t, f.admin, "UPDATE agent_epochs SET max_active=1")
		if f.db.ConsumeAgentTurn(t.Context(), id, a.Digest) == nil {
			t.Fatal("dispatched above revised concurrency cap")
		}
	})
	for name, change := range map[string]string{
		"case":      "UPDATE cases SET status='closed'",
		"authority": "UPDATE agent_authorities SET revoked=true",
	} {
		t.Run(name, func(t *testing.T) {
			f := m5Fixture(t)
			a := f.turn(t, f.lead)
			a.Operation = "generate"
			id := f.reserve(t, a)
			mustExec(t, f.admin, change)
			if f.db.ConsumeAgentTurn(t.Context(), id, a.Digest) == nil {
				t.Fatal("consumed after losing authority")
			}
		})
	}
}

func TestM5RouteLedgerFallback(t *testing.T) {
	ctx := t.Context()
	f := m5Fixture(t)
	child := f.child(t)
	mustExec(t, f.admin, "UPDATE agent_workers SET max_output=23 WHERE id=root_id")
	a := f.turn(t, f.lead)
	a.Operation = "generate"
	id := f.reserve(t, a)
	if err := f.db.ConsumeAgentTurn(ctx, id, a.Digest); err != nil {
		t.Fatal(err)
	}
	receipt := ledger.AgentTurnReceipt{Disposition: "settled", Outcome: "refusal", InputTokens: 10, OutputTokens: 7, SpendMicros: 17}
	if err := f.db.SettleAgentTurn(ctx, id, receipt); err != nil {
		t.Fatal(err)
	}
	receipt.Outcome = "success"
	if f.db.SettleAgentTurn(ctx, id, receipt) == nil {
		t.Fatal("overwrote settled outcome")
	}
	if _, created, err := f.db.StartAgentFallback(ctx, a.Lease, "fixture-alt"); err == nil || created {
		t.Fatal("missing fallback policy accepted")
	}
	mustExec(t, f.admin, "UPDATE agent_authorities SET allow_fallback=true")
	next, created, err := f.db.StartAgentFallback(ctx, a.Lease, "fixture-alt")
	if err != nil || !created || next.ID == "" || next.ID == f.lead || next.CaseID != f.caseID {
		t.Fatalf("successor %+v %t %v", next, created, err)
	}
	if _, created, _ := f.db.StartAgentFallback(ctx, a.Lease, "fixture-alt"); created {
		t.Fatal("duplicate successor")
	}
	if active, err := f.db.AgentFallbackActive(ctx, a.Lease); err != nil || !active {
		t.Fatalf("missing active successor: %v %v", active, err)
	}
	for _, change := range []func(*ledger.AgentRunLease){
		func(l *ledger.AgentRunLease) { l.Generation++ },
		func(l *ledger.AgentRunLease) { l.ActorID = ledger.NewID() },
		func(l *ledger.AgentRunLease) { l.EpochID = ledger.NewID() },
		func(l *ledger.AgentRunLease) { l.RootID = ledger.NewID() },
		func(l *ledger.AgentRunLease) { l.Role = "analysis" },
		func(l *ledger.AgentRunLease) { l.Deadline = l.Deadline.Add(1) },
	} {
		wrong := a.Lease
		change(&wrong)
		if active, _ := f.db.AgentFallbackActive(ctx, wrong); active {
			t.Fatal("accepted mismatched predecessor")
		}
	}
	for _, old := range []string{child, f.lead} {
		if _, _, err := f.db.AgentLease(ctx, old, 1); err == nil {
			t.Fatal("retired worker retained lease")
		}
	}
	b := f.turn(t, next.ID)
	if b.Lease.RootID != f.lead || b.Lease.EpochID != f.epoch || b.Lease.Deadline != a.Lease.Deadline ||
		b.Lease.Role != a.Lease.Role || !reflect.DeepEqual(b.Scope, a.Scope) {
		t.Fatal("successor changed authority or deadline")
	}
	route, left, err := f.db.AgentRouteBounds(ctx, b.Lease, 80)
	if err != nil || route != "fixture-alt" || left != 16 {
		t.Fatalf("shared route bounds %q %d %v", route, left, err)
	}
	b.RouteID, b.Operation = route, "generate"
	if _, err := f.db.ReserveAgentTurn(ctx, b); err == nil {
		t.Fatal("successor escaped root output limit")
	}
	b.OutputTokens = left
	b.Operation = ""
	if _, err := f.db.ReserveAgentTurn(ctx, b); err == nil {
		t.Fatal("successor admitted legacy operation")
	}
	b.Operation = "generate"
	alt := f.reserve(t, b)
	if count(t, f.admin, "SELECT count(*) FROM agent_permits WHERE provider='openai_compatible' AND outcome='refusal'") != 1 ||
		count(t, f.admin, "SELECT count(*) FROM agent_permits WHERE provider='anthropic' AND model='claude-haiku-5-5'") != 1 {
		t.Fatal("missing immutable segment attribution")
	}
	mustExec(t, f.admin, "UPDATE agent_authorities SET allow_fallback=false")
	if f.db.ConsumeAgentTurn(ctx, alt, b.Digest) == nil {
		t.Fatal("dispatched after route grant revoked")
	}
	if active, _ := f.db.AgentFallbackActive(ctx, a.Lease); active {
		t.Fatal("watched a revoked successor")
	}
	mustExec(t, f.admin, "UPDATE agent_authorities SET allow_fallback=true")
	if err := f.admin.StopAgentTree(ctx, f.caseID, f.lead, f.actor); err != nil {
		t.Fatal(err)
	}
	if active, err := f.db.AgentFallbackActive(ctx, a.Lease); err != nil || active {
		t.Fatalf("expected no successor after stop: %v %v", active, err)
	}
}

func TestM5RouteLedgerReconciledTimeout(t *testing.T) {
	ctx := t.Context()
	f := m5Fixture(t)
	mustExec(t, f.admin, "UPDATE agent_authorities SET allow_fallback=true")
	a := f.turn(t, f.lead)
	a.Operation = "generate"
	id := f.reserve(t, a)
	if err := f.db.ConsumeAgentTurn(ctx, id, a.Digest); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SettleAgentTurn(ctx, id, ledger.AgentTurnReceipt{Disposition: "unknown", Outcome: "timeout"}); err != nil {
		t.Fatal(err)
	}
	if count(t, f.admin, "SELECT count(*) FROM agent_permits WHERE state='unknown' AND spend_micros=100") != 1 {
		t.Fatal("lost ambiguous charge")
	}
	if err := f.db.SettleAgentTurn(ctx, id, ledger.AgentTurnReceipt{Disposition: "settled", Outcome: "refusal", SpendMicros: 5, InputTokens: 5}); err != nil {
		t.Fatal(err)
	}
	if _, created, err := f.db.StartAgentFallback(ctx, a.Lease, "fixture-alt"); err == nil || created {
		t.Fatal("reconciliation triggered fallback after ambiguous delivery")
	}
	if count(t, f.admin, "SELECT count(*) FROM agent_permits WHERE state='settled' AND outcome='timeout' AND spend_micros=5") != 1 {
		t.Fatal("reconciliation changed the delivery outcome")
	}
}

func TestM5RouteLedgerDeniedFallback(t *testing.T) {
	for _, outcome := range []string{"authentication", "malformed", "timeout", "budget", "policy", "unknown", "unavailable"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := t.Context()
			f := m5Fixture(t)
			mustExec(t, f.admin, "UPDATE agent_authorities SET allow_fallback=true")
			a := f.turn(t, f.lead)
			a.Operation = "generate"
			id := f.reserve(t, a)
			if err := f.db.ConsumeAgentTurn(ctx, id, a.Digest); err != nil {
				t.Fatal(err)
			}
			disposition := "settled"
			if outcome == "unknown" {
				disposition = "unknown"
			}
			if outcome == "unavailable" {
				mustExec(t, f.admin, "UPDATE agent_epochs SET max_attempts=1")
			}
			if err := f.db.SettleAgentTurn(ctx, id, ledger.AgentTurnReceipt{Disposition: disposition, Outcome: outcome}); err != nil {
				t.Fatal(err)
			}
			if _, created, err := f.db.StartAgentFallback(ctx, a.Lease, "fixture-alt"); err == nil || created ||
				count(t, f.admin, "SELECT count(*) FROM agent_workers WHERE active AND id=root_id") != 1 {
				t.Fatal("unauthorized or exhausted transition")
			}
		})
	}
}

func TestM5RouteLedgerHandoff(t *testing.T) {
	ctx := t.Context()
	f := m5Fixture(t)
	roles := ledgertest.RolesFor(t, f.admin)
	a := f.turn(t, f.lead)
	h := ledger.AgentHandoff{Reason: "provider prose", NextAction: "review"}
	if f.db.PauseAgentRun(ctx, a.Lease, h) == nil {
		t.Fatal("stored provider prose")
	}
	h.Reason = "fallback_complete"
	if f.db.PauseAgentRun(ctx, a.Lease, h) == nil {
		t.Fatal("unverified alternate acknowledgement")
	}
	h.Reason = "unavailable"
	h.Evidence = []ledger.Citation{{Kind: "evidence", ID: ledger.NewID()}}
	if f.db.PauseAgentRun(ctx, a.Lease, h) == nil {
		t.Fatal("stored unverified citation")
	}
	h.Evidence = nil
	if err := ledgertest.OpenScopedWorker(t, f.admin).PauseAgentRun(ctx, a.Lease, h); err != nil {
		t.Fatal(err)
	}
	_ = f.db.PauseAgentRun(ctx, a.Lease, h)
	got, err := roles.API.AgentRunHandoff(ctx, f.caseID, f.actor, f.lead)
	if err != nil || got.Reason != h.Reason || got.NextAction != h.NextAction || got.BlockedAt.IsZero() ||
		count(t, f.admin, "SELECT count(*) FROM agent_handoffs") != 1 ||
		count(t, f.admin, "SELECT count(*) FROM audit_log WHERE action='agent.handoff'") != 1 {
		t.Fatalf("handoff %+v %v", got, err)
	}
	if _, err := roles.API.AgentRunHandoff(ctx, f.caseID, ledger.NewID(), f.lead); err == nil {
		t.Fatal("handoff exposed to wrong actor")
	}
	if _, err := f.db.ReserveAgentTurn(ctx, a); err == nil {
		t.Fatal("paused run still dispatchable")
	}
}

func TestM5RouteLedgerUpgrade(t *testing.T) {
	ctx := t.Context()
	db := ledgertest.OpenUnmigrated(t)
	if n, err := ledger.MigrateTo(ctx, db.Pool, 30); err != nil || n != 30 {
		t.Fatalf("schema 30: %d %v", n, err)
	}
	f := m5World{db, db, ledger.NewID(), ledger.NewID(), ledger.NewID(), ledger.NewID()}
	mustExec(t, db, "INSERT INTO operators(id,name,investigator) VALUES ($1,'operator',true)", f.actor)
	mustExec(t, db, "INSERT INTO cases(id,ref,title,created_by) VALUES ($1,'C-0030','Fixture',$2)", f.caseID, f.actor)
	mustExec(t, db, "SELECT agent_fixture_epoch($1,$2,$3,NULL,$4)", f.epoch, f.caseID, f.actor, f.lead)
	a := f.turn(t, f.lead)
	id := f.reserve(t, a)
	if err := db.ConsumeAgentTurn(ctx, id, a.Digest); err != nil {
		t.Fatal(err)
	}
	if n, err := ledger.Migrate(ctx, db.Pool); err != nil || n < 1 {
		t.Fatalf("upgrade from 30: %d %v", n, err)
	}
	if count(t, db, "SELECT count(*) FROM agent_authorities WHERE allow_fallback") != 0 ||
		count(t, db, "SELECT count(*) FROM agent_permits WHERE id=$1 AND state='consumed' AND provider='fixture' AND model='fixture' AND operation='' AND spend_micros=100", id) != 1 {
		t.Fatal("upgrade changed historical accounting or enabled fallback")
	}
	if err := db.SettleAgentTurn(ctx, id, ledger.AgentTurnReceipt{Disposition: "settled", Provider: "fixture", Model: "fixture", InputTokens: 2, SpendMicros: 2}); err != nil {
		t.Fatal(err)
	}
	checkM5GatewayGrants(t, db)
}
