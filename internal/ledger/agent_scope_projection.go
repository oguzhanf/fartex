package ledger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
)

type AgentReadKind string

type AgentReadQuery struct {
	Kind      AgentReadKind `json:"kind"`
	ID        string        `json:"id"`
	SourceID  string        `json:"source_id"`
	Cursor    string        `json:"cursor"`
	Family    string        `json:"family"`
	Code      string        `json:"code"`
	Predicate string        `json:"predicate"`
	Status    string        `json:"status"`
	Start     time.Time     `json:"start"`
	End       time.Time     `json:"end"`
	Limit     int           `json:"limit"`
	Depth     int           `json:"depth"`
	Revision  int64         `json:"revision"`
}

type AgentReadPage struct {
	Facts              []AgentFact `json:"facts"`
	NextCursor         string      `json:"next_cursor"`
	Coverage           string      `json:"coverage"`
	ProjectionRevision int64       `json:"projection_revision"`
}

type AgentFact struct {
	Kind       string    `json:"kind"`
	ID         string    `json:"id"`
	SourceID   string    `json:"source_id,omitempty"`
	EvidenceID string    `json:"evidence_id,omitempty"`
	EntityID   string    `json:"entity_id,omitempty"`
	RelatedID  string    `json:"related_id,omitempty"`
	Severity   string    `json:"severity,omitempty"`
	Status     string    `json:"status,omitempty"`
	Certainty  string    `json:"certainty,omitempty"`
	Family     string    `json:"family,omitempty"`
	Code       string    `json:"code,omitempty"`
	Predicate  string    `json:"predicate,omitempty"`
	At         time.Time `json:"at"`
	Earliest   time.Time `json:"earliest"`
	Latest     time.Time `json:"latest"`
	Count      int64     `json:"count,omitempty"`
	Revision   int64     `json:"revision,omitempty"`
}

var modelRef = regexp.MustCompile("^[a-f0-9]{64}$")

func (q AgentReadQuery) valid() bool {
	if q.Start.IsZero() || q.End.IsZero() || q.Start.Location() != time.UTC || q.End.Location() != time.UTC ||
		!q.Start.Before(q.End) || q.Limit < 1 || q.Limit > 100 ||
		q.Cursor != "" && !modelRef.MatchString(q.Cursor) || q.ID != "" && !modelRef.MatchString(q.ID) {
		return false
	}
	graph := q.Kind == "list_assertions" || q.Kind == "neighbours" || q.Kind == "get_entity"
	events := q.Kind == "search_events" || q.Kind == "get_event_summary"
	if !events && (q.SourceID != "" || q.Family != "" || q.Code != "") ||
		!graph && (q.Revision != 0 || q.Predicate != "" || q.Status != "") ||
		graph && q.Revision <= 0 || q.Kind != "neighbours" && q.Depth != 0 {
		return false
	}
	switch q.Kind {
	case "case_summary", "list_findings", "list_evidence", "timeline", "list_collections", "list_collection_targets":
		return q.ID == ""
	case "get_finding", "list_occurrences":
		return q.ID != ""
	case "get_entity":
		return q.ID != "" && q.Predicate == "" && q.Status == ""
	case "neighbours":
		return q.ID != "" && q.Depth == 1
	case "list_assertions":
		return true
	case "search_events", "get_event_summary":
		return modelRef.MatchString(q.SourceID) && q.Family == "ocsf" && reviewedEventCode(q.Code) &&
			(q.Kind == "get_event_summary") == (q.ID != "") && (q.Kind == "search_events" || q.Cursor == "")
	}
	return false
}

func reviewedEventCode(code string) bool {
	switch code {
	case "1001", "1006", "1007", "3002", "3006", "3007", "4001", "5010", "5012", "5015", "5016", "6002", "6003", "6008", "201004":
		return true
	}
	return false
}

// AgentEventReader is the private M3 query broker seam. Only the application
// composition root supplies the reader and its separate API-role ledger.
type AgentEventReader interface {
	Search(context.Context, analysis.Snapshot, analysis.Query) (analysis.QueryPage, error)
	GetEvent(context.Context, analysis.Snapshot, string) (analysis.Event, error)
}

type modelLake struct {
	api    *DB
	reader AgentEventReader
}

type modelLakeKey struct{}

// Broker cursors are short-lived random capabilities. Keep them local.
// A projection handle is deterministic across an admission re-read and
// cannot be replayed under a different lease, snapshot or selector.
type agentEventCursor struct {
	binding [32]byte
	token   string
	expires time.Time
}

type agentEventCursors struct {
	mu   sync.Mutex
	byID map[string]agentEventCursor
}

func (c *agentEventCursors) lookup(id string, binding [32]byte) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.byID[id]
	if !ok || s.binding != binding || !time.Now().Before(s.expires) {
		return "", ErrNotFound
	}
	return s.token, nil
}

func (c *agentEventCursors) save(binding [32]byte, last, token string) string {
	sum := sha256.Sum256(append(binding[:], last...))
	id := hex.EncodeToString(sum[:])
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byID == nil {
		c.byID = make(map[string]agentEventCursor)
	}
	if len(c.byID) >= 64 {
		var oldest string
		for key, v := range c.byID {
			if oldest == "" || v.expires.Before(c.byID[oldest].expires) {
				oldest = key
			}
		}
		delete(c.byID, oldest)
	}
	c.byID[id] = agentEventCursor{binding, token, time.Now().Add(2 * time.Minute)}
	return id
}

func WithAgentEventReader(ctx context.Context, api *DB, reader AgentEventReader) context.Context {
	return context.WithValue(ctx, modelLakeKey{}, modelLake{api, reader})
}

// The scope resolution returns only an already granted ordinary evidence ID
// to local code. Never return custody metadata or query descriptors to a model.
type modelProjection struct {
	AgentReadPage
	CaseID string `json:"case_id"`
	Source string `json:"source"`
}

func (db *DB) modelProjection(ctx context.Context, lease AgentRunLease, q AgentReadQuery) (modelProjection, error) {
	var p modelProjection
	err := db.QueryRow(ctx, "SELECT agent_model_projection($1,$2)", lease, q).Scan(&p)
	if err != nil {
		return modelProjection{}, err
	}
	return p, nil
}

func (db *DB) AgentModelProjection(ctx context.Context, lease AgentRunLease, q AgentReadQuery) (AgentReadPage, error) {
	if !q.valid() {
		return AgentReadPage{}, ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	p, err := db.modelProjection(ctx, lease, q)
	if err != nil {
		return AgentReadPage{}, err
	}
	if q.Kind != "search_events" && q.Kind != "get_event_summary" {
		return p.AgentReadPage, nil
	}
	lake, ok := ctx.Value(modelLakeKey{}).(modelLake)
	if !ok || lake.api == nil || lake.reader == nil || !ValidID(p.Source) {
		return AgentReadPage{}, ErrNotFound
	}
	page, err := lake.read(ctx, lease, q, p)
	if err != nil {
		return AgentReadPage{}, err
	}
	now, err := db.modelProjection(ctx, lease, q)
	if err != nil || now.Source != p.Source || now.CaseID != p.CaseID || now.ProjectionRevision != p.ProjectionRevision {
		return AgentReadPage{}, ErrNotFound
	}
	return page, nil
}

func (l modelLake) read(ctx context.Context, lease AgentRunLease, q AgentReadQuery, p modelProjection) (AgentReadPage, error) {
	filter := analysis.Query{From: &q.Start, To: &q.End, IncludeUnknown: true, EqualField: "evidence_id", EqualValue: p.Source, Limit: q.Limit}
	full, err := l.api.QuerySnapshot(ctx, p.CaseID, lease.ActorID, filter)
	if err != nil {
		return AgentReadPage{}, err
	}
	// Do not send even a descriptor for a source outside the run to the
	// broker. The normal M3 recheck verifies this subset against live grants.
	snap := analysis.Snapshot{CaseID: p.CaseID, ActorID: lease.ActorID, ScopeRevision: full.ScopeRevision}
	for _, g := range full.Generations {
		if g.EvidenceID == p.Source {
			snap.Generations = []analysis.QueryGeneration{g}
			if err := mergeQueryCoverage(&snap.Coverage, g.Coverage); err != nil {
				return AgentReadPage{}, err
			}
		}
	}
	if len(snap.Generations) != 1 {
		return AgentReadPage{}, ErrNotFound
	}
	for _, s := range full.Segments {
		if s.EvidenceID == p.Source {
			snap.Segments = append(snap.Segments, s)
		}
	}
	snap.ID = snapshotSeal(snap)
	if err := l.api.RecheckQuerySnapshot(ctx, snap); err != nil {
		return AgentReadPage{}, err
	}
	out := AgentReadPage{ProjectionRevision: p.ProjectionRevision, Coverage: "complete", Facts: []AgentFact{}}
	if snap.Coverage.Unknown || snap.Generations[0].Status != "complete" {
		out.Coverage = "partial"
	}
	var events []analysis.Event
	if q.Kind == "get_event_summary" {
		e, err := l.reader.GetEvent(ctx, snap, q.ID)
		if err != nil || e.ID != q.ID {
			return AgentReadPage{}, ErrNotFound
		}
		events = []analysis.Event{e}
	} else {
		selector := q
		selector.Cursor = ""
		body, err := json.Marshal([]any{lease, selector, snap.ID})
		if err != nil {
			return AgentReadPage{}, ErrNotFound
		}
		binding := sha256.Sum256(body)
		if q.Cursor != "" {
			filter.Cursor, err = l.api.modelCursors.lookup(q.Cursor, binding)
			if err != nil {
				return AgentReadPage{}, err
			}
		}
		page, err := l.reader.Search(ctx, snap, filter)
		if err != nil || page.SnapshotID != snap.ID || len(page.Events) > q.Limit {
			return AgentReadPage{}, ErrNotFound
		}
		if page.NextCursor != "" {
			if len(page.Events) == 0 || len(page.NextCursor) > analysis.MaxQueryCursor {
				return AgentReadPage{}, ErrNotFound
			}
			out.NextCursor = l.api.modelCursors.save(binding, page.Events[len(page.Events)-1].ID, page.NextCursor)
		}
		if page.NextCursor != "" || page.Coverage.Unknown || page.CoverageContext.Partial || page.CoverageContext.Incomplete {
			out.Coverage = "partial"
		}
		events = page.Events
	}
	for _, e := range events {
		if e.Validate() != nil || e.Ref.CaseID != p.CaseID || e.Ref.EvidenceID != p.Source {
			return AgentReadPage{}, ErrNotFound
		}
		t := e.Time
		if strconv.Itoa(int(e.ClassUID)) != q.Code || t.BestUTC == nil || t.EarliestUTC == nil || t.LatestUTC == nil ||
			t.EarliestUTC.Before(q.Start) || t.LatestUTC.After(q.End) || t.BestUTC.Before(*t.EarliestUTC) || t.BestUTC.After(*t.LatestUTC) {
			out.Coverage = "partial"
			continue
		}
		out.Facts = append(out.Facts, AgentFact{Kind: "event", ID: e.ID, EvidenceID: q.SourceID, SourceID: q.SourceID,
			At: t.BestUTC.UTC(), Earliest: t.EarliestUTC.UTC(), Latest: t.LatestUTC.UTC(), Family: "ocsf", Code: q.Code})
	}
	if q.Kind == "get_event_summary" && len(out.Facts) != 1 {
		return AgentReadPage{}, ErrNotFound
	}
	if err := l.api.RecheckQuerySnapshot(ctx, snap); err != nil {
		return AgentReadPage{}, err
	}
	return out, nil
}
