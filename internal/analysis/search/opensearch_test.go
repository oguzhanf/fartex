package search

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/analysis"
)

type fixtureSearch interface {
	Rebuild(context.Context, QueryScope, []analysis.Event) error
	Query(context.Context, QueryScope, Query) (Result, error)
}

func TestM8TeamSearchScopesAndRebuilds(t *testing.T) {
	checkIndex(t, func(current func() QueryScope) fixtureSearch { return &OpenSearch{Current: current} })
}

func checkIndex(t *testing.T, makeIndex func(func() QueryScope) fixtureSearch) Result {
	t.Helper()
	ctx := t.Context()
	ref := analysis.RawRef{CaseID: "c1", EvidenceID: "e1", SHA256: strings.Repeat("a", 64), Size: 10, Format: "text", Locator: "offset:1"}
	event := analysis.Event{ID: analysis.EventID(ref), Ref: ref, SourceID: "s1", Fields: map[string]string{"field": "value"}}
	next := event
	next.Ref.Locator = "offset:2"
	next.ID = analysis.EventID(next.Ref)
	next.SourceID = "s2"
	rows := []analysis.Event{event, next}
	sorted := []analysis.Event{event, next}
	if next.ID < event.ID {
		sorted[0], sorted[1] = sorted[1], sorted[0]
	}
	scope := QueryScope{ActorID: "a1", CaseID: "c1", Revision: "r1", Manifest: projectionDigest(sorted), EvidenceID: "e1", SHA256: ref.SHA256, Size: 10, Rows: 2}
	current := scope
	index := makeIndex(func() QueryScope { return current })
	q := Query{EqualField: "source_id", EqualValue: "s1", IncludeUnknown: true}
	refuse := func(scope QueryScope, q Query) {
		t.Helper()
		if got, err := index.Query(ctx, scope, q); err == nil || !reflect.DeepEqual(got, Result{}) {
			t.Fatal("unexpected result", got)
		}
	}
	refuse(scope, q)
	if err := index.Rebuild(ctx, scope, rows); err != nil {
		t.Fatal(err)
	}
	result, err := index.Query(ctx, scope, q)
	if err != nil || result.TotalMatches != 1 || !reflect.DeepEqual(result.Events, []analysis.Event{event}) {
		t.Fatal(result, err)
	}
	if err := index.Rebuild(ctx, scope, []analysis.Event{next, event, event}); err != nil {
		t.Fatal(err)
	}
	got, err := index.Query(ctx, scope, Query{Limit: 1, IncludeUnknown: true})
	if err != nil || got.TotalMatches != 2 || len(got.Events) != 1 || got.Events[0].ID != min(event.ID, next.ID) {
		t.Fatal("unbounded or duplicated replay", got, err)
	}
	got.Events[0].ID = "mutated"
	got.Events[0].Fields["field"] = "changed"
	if event.Fields["field"] != "value" {
		t.Fatal("shared input")
	}
	all, err := index.Query(ctx, scope, Query{IncludeUnknown: true})
	if err != nil || len(all.Events) != 2 || all.Events[0].Fields["field"] != "value" {
		t.Fatal("shared result")
	}
	poisoned := []analysis.Event{event, next}
	poisoned[0].SourceID = "other"
	if err := index.Rebuild(ctx, scope, poisoned); err == nil {
		t.Fatal("accepted changed content")
	}
	for _, mode := range []string{"actor", "case", "revision", "manifest", "foreign hit", "digest", "missing", "pressure", "limit", "field"} {
		t.Run(mode, func(t *testing.T) {
			bad := scope
			badRows := append([]analysis.Event(nil), rows...)
			switch mode {
			case "actor":
				bad.ActorID = "a2"
			case "case":
				bad.CaseID = "c2"
			case "revision":
				bad.Revision = "r2"
			case "manifest":
				bad.Manifest = "m2"
			case "foreign hit":
				badRows[0].Ref.CaseID = "c2"
			case "digest":
				badRows[0].Ref.SHA256 = strings.Repeat("b", 64)
			case "missing":
				badRows = badRows[:1]
			case "pressure":
				if err := index.Rebuild(ctx, scope, make([]analysis.Event, maxIndexRows+1)); err != analysis.ErrQueryLimit {
					t.Fatal("backpressure missing")
				}
				return
			case "limit":
				refuse(scope, Query{Limit: analysis.MaxQueryRows + 1})
				return
			case "field":
				refuse(scope, Query{EqualField: "unsupported"})
				return
			}
			badRows[0].ID = analysis.EventID(badRows[0].Ref)
			if bad != scope {
				refuse(bad, q)
			}
			if err := index.Rebuild(ctx, bad, badRows); err == nil {
				t.Fatal("accepted invalid rebuild")
			}
		})
	}
	again, err := index.Query(ctx, scope, q)
	if err != nil || !reflect.DeepEqual(again, result) {
		t.Fatal("failed rebuild damaged index")
	}
	current.Revision = "r2"
	refuse(scope, q)
	refuse(current, q)
	return result
}
