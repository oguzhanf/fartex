package ledger_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// Pin fixture checkpoints to the synthetic incident clock, independent of CI time.
func replayClock(t *testing.T, db *ledger.DB, caseID string, from, through time.Time) {
	t.Helper()
	mustExec(t, db, "ALTER TABLE graph_revisions DISABLE TRIGGER graph_revisions_immutable")
	defer mustExec(t, db, "ALTER TABLE graph_revisions ENABLE TRIGGER graph_revisions_immutable")
	mustExec(t, db, `UPDATE graph_revisions SET recorded_at=CASE WHEN revision=1 THEN $2::timestamptz ELSE $3::timestamptz END WHERE case_id=$1`, caseID, from, through)
}

func TestM4GraphReplayKnowledge(t *testing.T) {
	ctx := t.Context()
	r := ledgertest.OpenRoles(t)
	c, a := assertionFixture(t, r.Owner)
	a.EventTime = analysis.ResolveTime(analysis.TimeInput{Claimed: "2026-01-02T12:00:00Z", Basis: "fixture"})
	first := recordAssertion(t, r.API, c, a)
	replayClock(t, r.Owner, c.ID, a.EventTime.BestUTC.Add(-time.Hour), *a.EventTime.BestUTC)
	read := func(q ledger.ReplayQuery) ledger.ReplayPage {
		t.Helper()
		page, err := r.API.ReadGraphReplay(ctx, c.ID, c.CreatedBy, q)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	old := ledger.ReplayQuery{Mode: "revision", KnownAt: first}
	before := read(old)
	p := before.Projection
	if p.Revision != first || p.CaseStatus != "open" || len(p.Edges) != 1 || p.Edges[0].ID != a.ID || p.KnownFrom.IsZero() || p.RecordedAt.IsZero() || p.Scope != "" || len(before.UnknownTime) != 0 {
		t.Fatalf("cutoff: %+v", before)
	}
	late := a
	late.ID, late.IdempotencyKey = ledger.NewID(), ledger.NewID()
	late.EventTime = analysis.ResolveTime(analysis.TimeInput{Claimed: "2026-01-02T11:00:00Z", Basis: "fixture"})
	recordAssertion(t, r.API, c, late)
	if err := r.API.SetCaseStatus(ctx, c.ID, c.CreatedBy, "contained"); err != nil {
		t.Fatal(err)
	}
	a.Review, a.Expected, a.IdempotencyKey = "rejected", first, ledger.NewID()
	head := recordAssertion(t, r.API, c, a)
	if !reflect.DeepEqual(read(old), before) {
		t.Fatal("late evidence, posture or correction rewrote the cutoff")
	}
	incident := ledger.ReplayQuery{Mode: "incident", KnownAt: head, From: late.EventTime.BestUTC, Through: a.EventTime.BestUTC}
	now := read(incident).Projection
	if now.CaseStatus != "contained" || now.Revision != head || len(now.Edges) != 1 || now.Edges[0].ID != late.ID || !reflect.DeepEqual(now.Edges[0].EventTime, late.EventTime) {
		t.Fatalf("later knowledge: %+v", now)
	}
	foundEvidence := false
	for _, n := range now.Nodes {
		if n.ID == "evidence:"+late.Evidence[0].EvidenceID && n.Kind == ledger.NodeEvidence && n.SHA256 != "" {
			foundEvidence = true
		}
	}
	if !foundEvidence {
		t.Fatal("incident pivot lost the visible historical evidence node")
	}
	old.Limit = 1
	old.Cursor = read(old).NextCursor
	if old.Cursor == "" {
		t.Fatal("missing cursor")
	}
	merge, err := r.API.MergeEntities(ctx, c.ID, c.CreatedBy, ledger.MergeInput{
		LeftID: a.SourceID, RightID: a.TargetID, Evidence: a.Evidence,
		Reason: "Fixture inventory match", Expected: head, IdempotencyKey: ledger.NewID(),
	})
	if err != nil {
		t.Fatal(err)
	}
	undo, err := r.API.ReverseEntityMerge(ctx, c.ID, c.CreatedBy, merge.ID, merge.Revision, "Distinct fixture processes")
	if err != nil || undo.ReversedAt == nil {
		t.Fatalf("reverse merge: %v", err)
	}
	merged := read(ledger.ReplayQuery{Mode: "revision", KnownAt: merge.Revision}).Projection
	restored := read(ledger.ReplayQuery{Mode: "revision", KnownAt: *undo.ReversedAt}).Projection
	if len(merged.Edges) != 1 || merged.Edges[0].SourceID != merge.CanonicalID || merged.Edges[0].TargetID != merge.CanonicalID ||
		len(restored.Edges) != 1 || restored.Edges[0].SourceID != a.SourceID || restored.Edges[0].TargetID != a.TargetID {
		t.Fatal("replay did not preserve the historical merge and reversal")
	}
	if read(old).Projection.Revision != first {
		t.Fatal("page moved after a later commit")
	}
	mustExec(t, r.Owner, "DELETE FROM analysis_readers WHERE evidence_id=$1", a.Evidence[0].EvidenceID)
	if _, err := r.API.ReadGraphReplay(ctx, c.ID, c.CreatedBy, old); !errors.Is(err, ledger.ErrGraphReset) {
		t.Fatalf("withdrawn page: %v", err)
	}
	old.Cursor = ""
	for _, q := range []ledger.ReplayQuery{incident, old} {
		hidden := read(q)
		if len(hidden.Projection.Nodes)+len(hidden.Projection.Edges)+len(hidden.UnknownTime)+len(hidden.Projection.Coverage) != 0 || hidden.NextCursor != "" {
			t.Fatalf("withdrawn evidence exposed: %+v", hidden)
		}
	}
}

func TestM4GraphReplayMissingCheckpoint(t *testing.T) {
	ctx := t.Context()
	r := ledgertest.OpenRoles(t)
	c, a := assertionFixture(t, r.Owner)
	head := recordAssertion(t, r.API, c, a)
	q := ledger.ReplayQuery{Mode: "revision", KnownAt: head, Limit: 1}
	page, err := r.API.ReadGraphReplay(ctx, c.ID, c.CreatedBy, q)
	if err != nil || page.NextCursor == "" || head <= 1 {
		t.Fatalf("need a paged replay after revision one: %v", err)
	}
	// Simulate losing all checkpoints, then retaining only the later one.
	mustExec(t, r.Owner, "ALTER TABLE graph_revisions DISABLE TRIGGER graph_revisions_immutable")
	defer mustExec(t, r.Owner, "ALTER TABLE graph_revisions ENABLE TRIGGER graph_revisions_immutable")
	for _, retained := range []ledger.GraphRevision{0, head} {
		mustExec(t, r.Owner, "UPDATE graph_revisions SET checkpoint=(revision=$2) WHERE case_id=$1", c.ID, retained)
		q.Cursor = page.NextCursor
		if _, err := r.API.ReadGraphReplay(ctx, c.ID, c.CreatedBy, q); !errors.Is(err, ledger.ErrGraphReset) {
			t.Fatalf("retained %d, unavailable continuation: %v", retained, err)
		}
		q.Cursor = ""
		if _, err := r.API.ReadGraphReplay(ctx, c.ID, c.CreatedBy, q); !errors.Is(err, ledger.ErrNotFound) {
			t.Fatalf("retained %d, unavailable history: %v", retained, err)
		}
	}
}

func TestM4GraphReplayClocks(t *testing.T) {
	ctx := t.Context()
	r := ledgertest.OpenRoles(t)
	c, a := assertionFixture(t, r.Owner)
	from := time.Date(2026, 1, 2, 11, 0, 0, 0, time.UTC)
	through := from.Add(time.Second)
	bound := 900 * time.Millisecond
	var head ledger.GraphRevision
	expected := map[string]analysis.EventTime{}
	for i, claim := range []string{"2026-01-02T14:59:59+04:00", "2026-01-02T11:00:01Z", "2026-01-02T11:00:02Z", "unknown", "", "2026-01-02T11:00:03Z", "2026-01-02T10:59:58Z"} {
		a.ID, a.IdempotencyKey = ledger.NewID(), ledger.NewID()
		a.EventTime = analysis.ResolveTime(analysis.TimeInput{Claimed: claim, Zone: "Asia/Dubai", Basis: "fixture", Precision: 100 * time.Millisecond, ErrorBound: &bound, ObservedAt: t0, IngestedAt: t0})
		head = recordAssertion(t, r.API, c, a)
		if i < 5 {
			expected[a.ID] = a.EventTime
		}
	}
	replayClock(t, r.Owner, c.ID, from, through)
	early, late := from.Add(-time.Hour), through.Add(time.Hour)
	for _, point := range []time.Time{early, late, from.Add(time.Nanosecond)} {
		page, err := r.API.ReadGraphReplay(ctx, c.ID, c.CreatedBy, ledger.ReplayQuery{
			Mode: "incident", KnownAt: head, From: &point, Through: &point,
		})
		want := 0
		if point.After(from) && point.Before(through) {
			want = 1
		}
		if err != nil || len(page.Projection.Edges) != want || len(page.UnknownTime) != 2 {
			t.Fatalf("incident instant %s: %d dated, %d unknown, %v", point, len(page.Projection.Edges), len(page.UnknownTime), err)
		}
	}
	q := ledger.ReplayQuery{Mode: "incident", KnownAt: head, From: &early, Through: &late, Limit: 1}
	for pages := 0; ; pages++ {
		page, err := r.API.ReadGraphReplay(ctx, c.ID, c.CreatedBy, q)
		if err != nil || pages > 12 {
			t.Fatalf("page %d: %v", pages, err)
		}
		p := page.Projection
		if p.Scope != "" || p.NextCursor != "" || p.Revision != head || len(page.UnknownTime)+len(p.Edges)+len(p.Coverage) > 1 {
			t.Fatalf("unbounded or drifted: %+v", page)
		}
		for _, group := range [][]ledger.Assertion{p.Edges, page.UnknownTime} {
			for _, edge := range group {
				want, ok := expected[edge.ID]
				if !ok || !reflect.DeepEqual(want, edge.EventTime) || (want.BestUTC == nil) != (len(page.UnknownTime) > 0) || len(p.Nodes) != 2 || edge.Predicate != "started" {
					t.Fatalf("wrong interval, lost endpoints or invented edge: %+v", page)
				}
				delete(expected, edge.ID)
			}
		}
		if page.NextCursor == "" {
			break
		}
		q.Cursor = page.NextCursor
		if pages == 0 {
			changed := through.Add(-time.Nanosecond)
			bad := q
			bad.Through = &changed
			if _, err := r.API.ReadGraphReplay(ctx, c.ID, c.CreatedBy, bad); !errors.Is(err, ledger.ErrGraphReset) {
				t.Fatalf("changed horizon: %v", err)
			}
		}
	}
	if len(expected) > 0 {
		t.Fatalf("missing touching bounds or unknown times: %+v", expected)
	}
}
