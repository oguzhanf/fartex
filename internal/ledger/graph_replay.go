package ledger

import (
	"context"
	"crypto/hmac"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/oguzhanf/fartex/internal/analysis"
)

type ReplayQuery struct {
	Mode, Cursor  string
	KnownAt       GraphRevision
	From, Through *time.Time
	Limit         int
}

type ReplayPage struct {
	Projection  GraphProjection
	UnknownTime []Assertion
	NextCursor  string
}

func (q ReplayQuery) filterKey() (string, error) {
	if q.KnownAt <= 0 {
		return "", ErrGraphQuery
	}
	switch q.Mode {
	case "revision":
		if q.From == nil && q.Through == nil {
			return "revision", nil
		}
	case "incident":
		if q.From != nil && q.Through != nil && !q.From.After(*q.Through) && q.From.UTC().Year() >= 1 && q.Through.UTC().Year() <= 9999 {
			return "incident/" + q.From.UTC().Format(time.RFC3339Nano) + "/" + q.Through.UTC().Format(time.RFC3339Nano), nil
		}
	}
	return "", ErrGraphQuery
}

// Keep ID order for paging. A range touching either boundary intersects the
// horizon. A point estimate alone can select a row but cannot prove order.
func incidentProjection(p *GraphProjection, q ReplayQuery) {
	// Intersect the requested window with the retained checkpoints. Keep
	// the original request in the cursor binding even when clipped.
	if q.From.Before(p.KnownFrom) {
		q.From = &p.KnownFrom
	}
	if q.Through.After(p.RecordedAt) {
		q.Through = &p.RecordedAt
	}
	empty := q.From.After(*q.Through)
	horizon := analysis.EventTime{EarliestUTC: q.From, LatestUTC: q.Through}
	keep := map[string]bool{}
	// A citation can refer to a third node. Retain only evidence IDs in the
	// authorized snapshot, never an object ID or a locator interpreted as one.
	keepEvidence := func(refs []SupportRef) {
		for _, ref := range refs {
			if ref.EvidenceID != "" {
				keep[nodeID(NodeEvidence, ref.EvidenceID)] = true
			}
		}
	}
	edges := p.Edges[:0]
	for _, e := range p.Edges {
		t := e.EventTime
		if t.BestUTC != nil {
			if empty {
				continue
			}
			if t.EarliestUTC != nil && t.LatestUTC != nil && !t.LatestUTC.Before(*t.EarliestUTC) {
				if analysis.ProvenBefore(t, horizon) || analysis.ProvenBefore(horizon, t) {
					continue
				}
			} else if t.BestUTC.Before(*q.From) || t.BestUTC.After(*q.Through) {
				continue
			}
		}
		edges = append(edges, e)
		keep[e.SourceID], keep[e.TargetID] = true, true
		keepEvidence(e.Evidence)
		if e.Reason != nil {
			keepEvidence(e.Reason.Premises)
		}
	}
	p.Edges = edges
	nodes := p.Nodes[:0]
	for _, n := range p.Nodes {
		if keep[n.ID] {
			nodes = append(nodes, n)
		}
	}
	p.Nodes = nodes
}

func (db *DB) ReadGraphReplay(ctx context.Context, caseID, actorID string, q ReplayQuery) (ReplayPage, error) {
	var result ReplayPage
	err := db.withGraphRead(ctx, caseID, actorID, func(tx pgx.Tx, fingerprint string) error {
		key, err := q.filterKey()
		if err != nil {
			return err
		}
		limit, err := graphLimit(q.Limit)
		if err != nil {
			return err
		}
		p, err := graphView(ctx, tx, caseID, actorID, fingerprint, q.KnownAt)
		if errors.Is(err, ErrNotFound) && q.Cursor != "" {
			return ErrGraphReset
		}
		if err != nil {
			return err
		}
		p.KnownFrom = p.RecordedAt
		if p.Revision != 1 {
			err = tx.QueryRow(ctx, `SELECT recorded_at FROM graph_history($1,$2,1)`, caseID, actorID).Scan(&p.KnownFrom)
			if errors.Is(err, pgx.ErrNoRows) {
				if q.Cursor != "" {
					return ErrGraphReset
				}
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			p.KnownFrom = p.KnownFrom.UTC()
		}
		// Domain-separate replay cursors from live pages. graphView already
		// binds actor, case, membership and evidence visibility at the cutoff.
		p.Scope = "replay-v1/" + key + "/" + p.Scope
		pageQuery := GraphQuery{Whole: true, Limit: limit}
		offset := 0
		if q.Cursor != "" {
			if len(q.Cursor) != 64 {
				return ErrGraphReset
			}
			buf, err := base64.RawURLEncoding.DecodeString(q.Cursor)
			if err != nil || len(buf) != 48 {
				return ErrGraphReset
			}
			offset = int(binary.BigEndian.Uint64(buf[8:]))
			if offset <= 0 || !hmac.Equal([]byte(q.Cursor), []byte(graphCursor(pageQuery, p, offset))) {
				return ErrGraphReset
			}
		}
		if q.Mode == "incident" {
			incidentProjection(&p, q)
		}
		p, err = graphPage(p, pageQuery, offset)
		if err != nil {
			return err
		}
		// Split after paging so both groups share one budget and carry endpoints.
		if q.Mode == "incident" {
			known := p.Edges[:0]
			for _, e := range p.Edges {
				if e.EventTime.BestUTC == nil {
					result.UnknownTime = append(result.UnknownTime, e)
				} else {
					known = append(known, e)
				}
			}
			p.Edges = known
		}
		result.NextCursor = p.NextCursor
		p.NextCursor, p.Scope = "", ""
		result.Projection = p
		return nil
	})
	if err != nil {
		return ReplayPage{}, err
	}
	return result, nil
}
