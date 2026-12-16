package analysis

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	DefaultQueryRows = 100
	MaxQueryRows     = 200
	MaxQuerySegments = 256
	MaxQueryWindow   = 31 * 24 * time.Hour
	MaxQueryScan     = 768 << 20
	MaxQueryResponse = 8 << 20
	MaxQueryCursor   = 128
)

var (
	ErrInvalidQuery     = errors.New("invalid_query")
	ErrQueryLimit       = errors.New("query_limit")
	ErrQueryUnavailable = errors.New("query_unavailable")
)

const CoverageSegmentRefused CoverageReason = "segment_refused"
const CoverageQueryCapacity CoverageReason = "query_capacity"

// Query searches the interval overlapping the supplied bounds. IncludeUnknown
// appends events without justified bounds after the time-ordered group.
type Query struct {
	From, To                         *time.Time
	IncludeUnknown                   bool
	EqualField, EqualValue, Contains string
	Limit                            int
	Cursor                           string
	// SnapshotToken restarts an authorized search at its first row.
	SnapshotToken string
	// The API supplies the progress state for a search before first publication.
	// This display hint is local to the broker and never part of the filter.
	EmptyCoverageState string `json:"-"`
}

func (q Query) Validate() error {
	if q.Cursor != "" && q.SnapshotToken != "" {
		return ErrInvalidQuery
	}
	switch q.EqualField {
	case "", "source_id", "event_id", "evidence_id", "source_format", "mapping_version", "parser_version", "schema_version":
	default:
		return ErrInvalidQuery
	}
	if q.EqualField == "" && q.EqualValue != "" {
		return ErrInvalidQuery
	}
	for _, filter := range []string{q.EqualValue, q.Contains} {
		if !utf8.ValidString(filter) || strings.ContainsRune(filter, '\x00') {
			return ErrInvalidQuery
		}
		if len(filter) > 4096 {
			return ErrQueryLimit
		}
	}
	for _, bound := range []*time.Time{q.From, q.To} {
		if bound != nil && !validUTCYear(*bound) {
			return ErrInvalidQuery
		}
	}
	if q.From != nil && q.To != nil && q.To.Before(*q.From) || q.Limit < 0 {
		return ErrInvalidQuery
	}
	if q.Limit > MaxQueryRows || q.From != nil && q.To != nil && q.To.Sub(*q.From) > MaxQueryWindow {
		return ErrQueryLimit
	}
	return nil
}

type QueryPage struct {
	Events        []Event
	NextCursor    string
	Coverage      Coverage
	SnapshotID    string
	SnapshotToken string
	TotalMatches  uint64
	// CoverageContext comes from the original search, even on replay.
	CoverageContext QueryCoverageContext `json:"-"`
}

type QueryCoverageContext struct {
	Incomplete bool
	Partial    bool
	EmptyState string
}

// QueryGeneration pins an active generation, including generations with
// coverage and zero published segments.
type QueryGeneration struct {
	EvidenceID, ID, Status string
	Coverage               Coverage
}

// Snapshot is a ledger-issued view of the actor's visible active manifests.
// Callers treat its contents as immutable.
type Snapshot struct {
	ID, ActorID, CaseID, ScopeRevision string
	Generations                        []QueryGeneration
	Segments                           []Segment
	Coverage                           Coverage
	Incomplete                         bool
}

func (s Snapshot) CoverageContext(emptyState string) QueryCoverageContext {
	c := QueryCoverageContext{Incomplete: s.Incomplete}
	if len(s.Generations) == 0 {
		c.EmptyState = emptyState
		if c.EmptyState == "" || c.EmptyState == "complete" {
			c.EmptyState = "pending"
		}
	}
	for _, g := range s.Generations {
		if g.Status == "partial" {
			c.Partial = true
			break
		}
	}
	return c
}
