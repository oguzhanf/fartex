package ledger_test

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestM4IdentityMergeReverse(t *testing.T) {
	ctx := context.Background()
	r := ledgertest.OpenRoles(t)
	c, a := assertionFixture(t, r.Owner)
	outsider := ledger.NewID()
	mustExec(t, r.Owner, `INSERT INTO operators(id,name) VALUES ($1,'review-outsider')`, outsider)
	other, err := r.Owner.CreateCase(ctx, outsider, "review-outsider", "Other case")
	if err != nil {
		t.Fatal(err)
	}
	foreign := assertionEntity(t, r.Owner, other.ID, "host")
	hosts := make([]string, 3)
	for i := range hosts {
		hosts[i] = assertionEntity(t, r.Owner, c.ID, "host")
	}
	slices.Sort(hosts)
	ref := assertionSource(t, r.Owner, c)
	a.Predicate, a.TargetID = "ran_on", hosts[2]
	for _, host := range hosts[:2] {
		alias := a
		alias.ID, alias.IdempotencyKey = ledger.NewID(), ledger.NewID()
		alias.SourceID, alias.TargetID = assertionEntity(t, r.Owner, c.ID, "process"), host
		recordAssertion(t, r.API, c, alias)
	}
	first := recordAssertion(t, r.API, c, a)
	snapshot := func(at ledger.GraphRevision) ledger.GraphSnapshot {
		t.Helper()
		g, err := r.API.GraphAt(ctx, c.ID, c.CreatedBy, at)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	before := snapshot(first)
	check := func(at ledger.GraphRevision, want []string, target string) {
		t.Helper()
		g := snapshot(at)
		var ids []string
		for _, n := range g.Nodes {
			if n.EntityKind == "host" {
				ids = append(ids, n.ID)
			}
		}
		slices.Sort(ids)
		if !slices.Equal(ids, want) || !reflect.DeepEqual(g.Assertions, before.Assertions) {
			t.Fatalf("at %d got hosts %v, citations %+v", at, ids, g.Assertions)
		}
		for _, e := range g.Edges {
			if e.Kind == "ran_on" && e.Source == a.SourceID && e.Target == target &&
				slices.Equal(e.AssertionIDs, []string{a.ID}) && e.SupportCount == 1 {
				return
			}
		}
		t.Fatalf("missing projected relationship to %s at %d", target, at)
	}
	check(first, hosts, hosts[2])
	input := ledger.MergeInput{LeftID: hosts[1], RightID: hosts[0], Reason: "Inventory confirms alias",
		IdempotencyKey: ledger.NewID(), Expected: first, Evidence: []ledger.SupportRef{ref}}
	merge := func(in ledger.MergeInput) (ledger.MergeRecord, error) {
		return r.API.MergeEntities(ctx, c.ID, c.CreatedBy, in)
	}
	if _, err := r.API.MergeEntities(ctx, c.ID, outsider, input); err == nil {
		t.Fatal("unscoped reviewer merged entities")
	}
	for _, mutate := range []func(*ledger.MergeInput){
		func(m *ledger.MergeInput) { m.RightID = foreign },
		func(m *ledger.MergeInput) { m.RightID = a.SourceID },
		func(m *ledger.MergeInput) { m.RightID = m.LeftID },
		func(m *ledger.MergeInput) { m.Expected-- },
		func(m *ledger.MergeInput) { m.Reason = " " },
		func(m *ledger.MergeInput) { m.Evidence = nil },
		func(m *ledger.MergeInput) { m.Evidence[0].Locator = "fabricated" },
	} {
		bad := input
		bad.Evidence = slices.Clone(input.Evidence)
		mutate(&bad)
		if _, err := merge(bad); err == nil {
			t.Fatalf("accepted invalid merge %+v", bad)
		}
	}
	// Two independent decisions made at the same head must serialize.
	compete := func(decide func(int) (ledger.MergeRecord, error)) ledger.MergeRecord {
		t.Helper()
		type result struct {
			record ledger.MergeRecord
			err    error
		}
		start := make(chan struct{})
		results := make(chan result, 2)
		for i := range 2 {
			go func() {
				<-start
				m, err := decide(i)
				results <- result{m, err}
			}()
		}
		close(start)
		x, y := <-results, <-results
		if (x.err == nil) == (y.err == nil) {
			t.Fatalf("expected one winner, got %v and %v", x.err, y.err)
		}
		if x.err == nil {
			return x.record
		}
		return y.record
	}
	ab := compete(func(i int) (ledger.MergeRecord, error) {
		in := input
		in.IdempotencyKey = ledger.NewID()
		return merge(in)
	})
	if ab.ID == "" || ab.ActorID != c.CreatedBy || ab.Revision != first+1 || ab.CanonicalID != hosts[0] {
		t.Fatalf("merge record %+v", ab)
	}
	if retry, err := merge(ab.Input); err != nil || !reflect.DeepEqual(retry, ab) {
		t.Fatalf("merge retry %+v, %v", retry, err)
	}
	changed := ab.Input
	changed.Reason, changed.Expected = "New rationale", ab.Revision
	if _, err := merge(changed); err == nil {
		t.Fatal("accepted divergent retry")
	}
	input.LeftID, input.RightID, input.Expected = hosts[2], hosts[1], ab.Revision
	input.Evidence = a.Evidence
	bc, err := merge(input)
	if err != nil || bc.CanonicalID != hosts[0] || bc.Revision != ab.Revision+1 {
		t.Fatalf("transitive merge %+v, %v", bc, err)
	}
	check(0, hosts[:1], hosts[0])
	// Losing access to the A-B citation hides the original canonical path.
	// B-C is still reviewable and its undo must cite the visible component.
	mustExec(t, r.Owner, `DELETE FROM analysis_readers WHERE evidence_id=$1`, ref.EvidenceID)
	check(0, hosts[:2], hosts[1])
	if _, err := merge(bc.Input); err == nil {
		t.Fatal("merge retry disclosed a hidden canonical path")
	}
	undoVisible := func() ledger.MergeRecord {
		t.Helper()
		got, err := r.API.ReverseEntityMerge(ctx, c.ID, c.CreatedBy, bc.ID, bc.Revision, "Withdraw visible link")
		if err != nil || got.ID != bc.ID || got.CanonicalID != hosts[1] || got.ReversedAt == nil || *got.ReversedAt != bc.Revision+1 {
			t.Fatalf("reversing visible B-C after A-B revocation returned %+v, %v", got, err)
		}
		return got
	}
	reversed := undoVisible()
	if !reflect.DeepEqual(reversed, undoVisible()) {
		t.Fatal("retry returned a different scoped reversal")
	}
	check(0, hosts, hosts[2])
	mustExec(t, r.Owner, `INSERT INTO analysis_readers(case_id,evidence_id,actor_id) VALUES ($1,$2,$3)`, c.ID, ref.EvidenceID, c.CreatedBy)
	input.Expected, input.IdempotencyKey = *reversed.ReversedAt, ledger.NewID()
	bc, err = merge(input)
	if err != nil || bc.CanonicalID != hosts[0] {
		t.Fatalf("renewed transitive merge %+v, %v", bc, err)
	}
	claim := ledger.IdentityClaim{EntityID: hosts[2], Kind: "short", Value: "workstation",
		Scope: ledger.IdentityScope{ObservationScope: "source-1"}, Evidence: a.Evidence[0]}
	observed, err := r.API.RecordIdentityClaims(ctx, c.ID, c.CreatedBy, []ledger.IdentityClaim{claim})
	if err != nil || observed != bc.Revision+1 {
		t.Fatalf("subsequent observation %d, %v", observed, err)
	}
	if retry, err := r.API.RecordIdentityClaims(ctx, c.ID, c.CreatedBy, []ledger.IdentityClaim{claim}); err != nil || retry != observed {
		t.Fatalf("claim retry %d, %v", retry, err)
	}
	check(0, hosts[:1], hosts[0])
	reverse := func(actor, id string, expected ledger.GraphRevision, reason string) (ledger.MergeRecord, error) {
		return r.API.ReverseEntityMerge(ctx, c.ID, actor, id, expected, reason)
	}
	if _, err := reverse(outsider, ab.ID, observed, "Unauthorized"); err == nil {
		t.Fatal("unscoped reviewer reversed merge")
	}
	if _, err := reverse(c.CreatedBy, ab.ID, bc.Revision, "Stale"); err == nil {
		t.Fatal("stale reversal succeeded")
	}
	undo := compete(func(i int) (ledger.MergeRecord, error) {
		return reverse(c.CreatedBy, ab.ID, observed, []string{"Inventory correction", "Alias withdrawn"}[i])
	})
	if undo.ReversedAt == nil || *undo.ReversedAt != observed+1 || undo.ID != ab.ID {
		t.Fatalf("reversal %+v", undo)
	}
	var reason string
	if err := r.Owner.QueryRow(ctx, `SELECT reason FROM identity_reversals WHERE case_id=$1 AND merge_id=$2`, c.ID, ab.ID).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if retry, err := reverse(c.CreatedBy, ab.ID, observed, reason); err != nil || !reflect.DeepEqual(undo, retry) {
		t.Fatalf("reversal retry %+v, %v", retry, err)
	}
	check(0, hosts[:2], hosts[1])
	check(first, hosts, hosts[2])
	check(bc.Revision, hosts[:1], hosts[0])
	race := ab.Input
	race.Expected, race.IdempotencyKey = *undo.ReversedAt, ledger.NewID()
	winner := compete(func(i int) (ledger.MergeRecord, error) {
		if i == 0 {
			return merge(race)
		}
		return reverse(c.CreatedBy, bc.ID, race.Expected, "Withdraw second link")
	})
	if winner.ReversedAt == nil {
		rollback, err := reverse(c.CreatedBy, winner.ID, winner.Revision, "Recheck inventory")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reverse(c.CreatedBy, bc.ID, *rollback.ReversedAt, "Withdraw second link"); err != nil {
			t.Fatal(err)
		}
	}
	check(0, hosts, hosts[2])
	after := snapshot(0)
	if !reflect.DeepEqual(before.Edges, after.Edges) || !reflect.DeepEqual(before.Nodes, after.Nodes) {
		t.Fatal("original node or edge identities were not restored")
	}
	suspicion := ledger.AssertionInput{ID: ledger.NewID(), IdempotencyKey: ledger.NewID(),
		SourceID: hosts[0], TargetID: hosts[2], Predicate: "possible_alias", Certainty: "possible", Review: "unreviewed",
		Evidence: []ledger.SupportRef{ref}, Reason: &ledger.Reasoning{RuleID: "alias-review", Version: "1", Explanation: "Check the inventory entry."}}
	recordAssertion(t, r.API, c, suspicion)
	suspicion.ID, suspicion.IdempotencyKey, suspicion.Certainty = ledger.NewID(), ledger.NewID(), "observed"
	if _, err := r.API.RecordAssertions(ctx, c.ID, c.CreatedBy, []ledger.AssertionInput{suspicion}); err == nil {
		t.Fatal("alias suspicion promoted to observation")
	}
	stable := []ledger.IdentityClaim{
		{EntityID: hosts[0], Kind: "stable", Value: "host-a", Scope: ledger.IdentityScope{Authority: "inventory"}, Evidence: ref},
		{EntityID: hosts[2], Kind: "stable", Value: "host-c", Scope: ledger.IdentityScope{Authority: "inventory"}, Evidence: ref},
	}
	current, err := r.API.RecordIdentityClaims(ctx, c.ID, c.CreatedBy, stable)
	if err != nil {
		t.Fatal(err)
	}
	again := ab.Input
	again.Expected, again.IdempotencyKey = current, ledger.NewID()
	link, err := merge(again)
	if err != nil {
		t.Fatal(err)
	}
	input.Expected, input.IdempotencyKey = link.Revision, ledger.NewID()
	if _, err := merge(input); err == nil || snapshot(0).Revision != link.Revision {
		t.Fatal("accepted conflicting stable IDs through a common alias")
	}
	if _, err := reverse(c.CreatedBy, link.ID, link.Revision, "Separate inventory periods"); err != nil {
		t.Fatal(err)
	}
	periods := []ledger.IdentityClaim{claim, claim}
	periods[0].EntityID, periods[0].ValidUntil = hosts[1], &t0
	periods[1].ValidFrom = &t0
	current, err = r.API.RecordIdentityClaims(ctx, c.ID, c.CreatedBy, periods)
	if err != nil {
		t.Fatal(err)
	}
	input.Expected, input.IdempotencyKey = current, ledger.NewID()
	if _, err := merge(input); err == nil || snapshot(0).Revision != current {
		t.Fatal("merged disjoint validity periods")
	}
	mustExec(t, r.Owner, `DELETE FROM analysis_readers WHERE evidence_id=$1`, ref.EvidenceID)
	check(bc.Revision, hosts[:2], hosts[1])
	if _, err := merge(ab.Input); err == nil {
		t.Fatal("retry disclosed merge after evidence revocation")
	}
	if _, err := merge(bc.Input); err == nil {
		t.Fatal("retry disclosed a transitive canonical ID after evidence revocation")
	}
}
