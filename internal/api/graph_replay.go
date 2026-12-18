package api

import (
	"net/http"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/ledger"
)

type graphReplayView struct {
	Projection  graphProjectionView  `json:"projection"`
	UnknownTime []graphAssertionView `json:"unknownTime"`
	NextCursor  *string              `json:"nextCursor"`
}

func (s *Server) getGraphReplay(_ http.ResponseWriter, r *http.Request, req graphRequest) (any, error) {
	q, ok := graphParams(r, "mode", "knownAt", "from", "through", "cursor", "limit")
	limit, valid := graphLimit(q)
	at, positive := positiveRevision(q.Get("knownAt"))
	if !ok || !valid || !positive {
		return nil, ledger.ErrGraphQuery
	}
	query := ledger.ReplayQuery{Mode: q.Get("mode"), KnownAt: at, Cursor: q.Get("cursor"), Limit: limit}
	if q.Has("from") || q.Has("through") {
		// Reuse the strict incident-clock parser. An absent zone, unknown
		// offset or malformed fraction cannot identify a replay boundary.
		query.From = analysis.ResolveTime(analysis.TimeInput{Claimed: q.Get("from"), Basis: "replay"}).BestUTC
		query.Through = analysis.ResolveTime(analysis.TimeInput{Claimed: q.Get("through"), Basis: "replay"}).BestUTC
		if query.From == nil || query.Through == nil {
			return nil, ledger.ErrGraphQuery
		}
	}
	page, err := s.backend.Ledger.ReadGraphReplay(r.Context(), req.caseID, req.actorID, query)
	if err != nil {
		return nil, err
	}
	p := page.Projection
	return graphReplayView{
		Projection: graphProjectionView{
			Revision: graphRevisionText(p.Revision), Nodes: graphNodes(p.Nodes), Edges: graphAssertions(p.Edges),
			Coverage: graphCoverage(p.Coverage), CaseStatus: p.CaseStatus,
			KnownFrom: p.KnownFrom, RecordedAt: p.RecordedAt,
		},
		UnknownTime: graphAssertions(page.UnknownTime), NextCursor: graphOptional(page.NextCursor),
	}, nil
}
