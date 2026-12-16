// Package search models bounded replay of one authorized manifest.
// These fixtures have no network clients or authority over custody.
package search

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"

	"github.com/oguzhanf/fartex/internal/analysis"
)

type Query = analysis.Query
type Result = analysis.QueryPage

// Current scope, including the digest of the sorted unique event projection,
// is supplied by the trusted manifest reader independently of index data.
type QueryScope struct {
	ActorID, CaseID, Revision, Manifest, EvidenceID, SHA256 string
	Size                                                    int64
	Rows                                                    int
}

const maxIndexRows = 1024

type fixtureIndex struct {
	mu    sync.RWMutex
	scope QueryScope
	rows  []analysis.Event
}

func copyEvent(e analysis.Event) analysis.Event {
	e.Fields = maps.Clone(e.Fields)
	e.OCSF = slices.Clone(e.OCSF)
	// This fixture accepts only events with unknown time bounds.
	return e
}

func projectionDigest(rows []analysis.Event) string {
	h := sha256.New()
	if json.NewEncoder(h).Encode(rows) != nil {
		return ""
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (x *fixtureIndex) rebuild(ctx context.Context, current func() QueryScope, s QueryScope, input []analysis.Event) error {
	if current == nil || current() != s || s.ActorID == "" || s.CaseID == "" || s.Manifest == "" || s.Revision == "" || s.Rows < 1 || ctx.Err() != nil {
		return analysis.ErrQueryUnavailable
	}
	if len(input) > maxIndexRows {
		return analysis.ErrQueryLimit
	}
	unique := make(map[string]analysis.Event)
	for _, e := range input {
		if e.Ref.CaseID != s.CaseID || e.Ref.EvidenceID != s.EvidenceID || e.Ref.SHA256 != s.SHA256 || e.Ref.Size != s.Size || e.Validate() != nil ||
			e.Time.EarliestUTC != nil || e.Time.LatestUTC != nil || e.Time.BestUTC != nil {
			return analysis.ErrQueryUnavailable
		}
		if prev, ok := unique[e.ID]; ok && !reflect.DeepEqual(prev, e) {
			return analysis.ErrQueryUnavailable
		}
		unique[e.ID] = copyEvent(e)
	}
	if len(unique) != s.Rows {
		return analysis.ErrQueryUnavailable
	}
	rows := make([]analysis.Event, 0, len(unique))
	for _, id := range slices.Sorted(maps.Keys(unique)) {
		rows = append(rows, unique[id])
	}
	if projectionDigest(rows) != s.Manifest {
		return analysis.ErrQueryUnavailable
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if ctx.Err() != nil || current() != s {
		return analysis.ErrQueryUnavailable
	}
	x.scope, x.rows = s, rows
	return nil
}

// Only unknown-time events and equality on source or event ID are modeled.
// Reject unsupported M3 filters and paging instead of silently widening them.
func (x *fixtureIndex) query(ctx context.Context, current func() QueryScope, s QueryScope, q Query) (Result, error) {
	if err := q.Validate(); err != nil {
		return Result{}, err
	}
	if !q.IncludeUnknown || q.From != nil || q.To != nil || q.Cursor != "" || q.SnapshotToken != "" || q.Contains != "" ||
		(q.EqualField != "" && q.EqualField != "source_id" && q.EqualField != "event_id") {
		return Result{}, analysis.ErrInvalidQuery
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	if current == nil || current() != s || s != x.scope || s.Rows == 0 || ctx.Err() != nil {
		return Result{}, analysis.ErrQueryUnavailable
	}
	if q.Limit == 0 {
		q.Limit = analysis.DefaultQueryRows
	}
	result := Result{SnapshotID: s.Manifest}
	for _, e := range x.rows {
		if q.EqualField == "source_id" && q.EqualValue != e.SourceID || q.EqualField == "event_id" && q.EqualValue != e.ID {
			continue
		}
		result.TotalMatches++
		if len(result.Events) < q.Limit {
			result.Events = append(result.Events, copyEvent(e))
		}
	}
	if current() != s || ctx.Err() != nil {
		return Result{}, analysis.ErrQueryUnavailable
	}
	return result, nil
}

type OpenSearch struct {
	Current func() QueryScope
	index   fixtureIndex
}

func (s *OpenSearch) Rebuild(ctx context.Context, scope QueryScope, rows []analysis.Event) error {
	return s.index.rebuild(ctx, s.Current, scope, rows)
}

func (s *OpenSearch) Query(ctx context.Context, scope QueryScope, q Query) (Result, error) {
	return s.index.query(ctx, s.Current, scope, q)
}
