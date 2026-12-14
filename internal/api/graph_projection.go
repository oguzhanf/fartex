package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/oguzhanf/fartex/internal/ledger"
)

type graphEvidenceLink struct {
	Kind       string  `json:"kind"`
	ObjectID   string  `json:"objectId"`
	EvidenceID *string `json:"evidenceId"`
	Locator    *string `json:"locator"`
}

type graphReasonView struct {
	RuleID      string              `json:"ruleId"`
	Version     string              `json:"version"`
	Explanation string              `json:"explanation"`
	Premises    []graphEvidenceLink `json:"premises"`
}

type graphTimeView struct {
	Claimed     string     `json:"claimed"`
	Zone        string     `json:"zone"`
	Basis       string     `json:"basis"`
	BestUTC     *time.Time `json:"bestUtc"`
	EarliestUTC *time.Time `json:"earliestUtc"`
	LatestUTC   *time.Time `json:"latestUtc"`
	ObservedAt  time.Time  `json:"observedAt"`
	IngestedAt  time.Time  `json:"ingestedAt"`
	PrecisionNS string     `json:"precisionNs"`
}

// All three read routes marshal assertions through this type. A missing
// catalogue entry fails the whole response before any bytes are sent.
type graphAssertionView struct{ assertion ledger.Assertion }

func (v graphAssertionView) MarshalJSON() ([]byte, error) {
	a := v.assertion
	label := ledger.GraphPredicateLabel(a.Predicate)
	if strings.TrimSpace(label) == "" {
		return nil, errors.New("unknown graph predicate")
	}
	var reason *graphReasonView
	if r := a.Reason; r != nil {
		reason = &graphReasonView{
			RuleID: showText(r.RuleID), Version: showText(r.Version),
			Explanation: showText(r.Explanation), Premises: graphLinks(r.Premises),
		}
	}
	t := a.EventTime
	return json.Marshal(struct {
		ID         string              `json:"id"`
		SourceID   string              `json:"sourceId"`
		TargetID   string              `json:"targetId"`
		Predicate  string              `json:"predicate"`
		Label      string              `json:"label"`
		Certainty  ledger.Certainty    `json:"certainty"`
		Review     ledger.ReviewState  `json:"review"`
		Revision   string              `json:"revision"`
		RecordedAt time.Time           `json:"recordedAt"`
		Time       graphTimeView       `json:"time"`
		Evidence   []graphEvidenceLink `json:"evidence"`
		Reason     *graphReasonView    `json:"reason"`
	}{
		ID: a.ID, SourceID: a.SourceID, TargetID: a.TargetID, Predicate: a.Predicate, Label: label,
		Certainty: a.Certainty, Review: a.Review, Revision: graphRevisionText(a.Revision), RecordedAt: a.RecordedAt,
		Time: graphTimeView{
			Claimed: showText(t.Claimed), Zone: showText(t.Zone), Basis: showText(t.Basis),
			BestUTC: t.BestUTC, EarliestUTC: t.EarliestUTC, LatestUTC: t.LatestUTC,
			ObservedAt: t.ObservedAt, IngestedAt: t.IngestedAt, PrecisionNS: strconv.FormatInt(int64(t.Precision), 10),
		},
		Evidence: graphLinks(a.Evidence), Reason: reason,
	})
}

type graphCoverageView struct {
	SourceID   string              `json:"sourceId"`
	State      string              `json:"state"`
	ReasonCode string              `json:"reasonCode"`
	Evidence   []graphEvidenceLink `json:"evidence"`
}

type graphProjectionView struct {
	Revision   string               `json:"revision"`
	Scope      string               `json:"scope"`
	Nodes      []ledger.GraphNode   `json:"nodes"`
	Edges      []graphAssertionView `json:"edges"`
	Coverage   []graphCoverageView  `json:"coverage"`
	CaseStatus string               `json:"caseStatus"`
	NextCursor *string              `json:"nextCursor"`
	KnownFrom  time.Time            `json:"knownFrom"`
	RecordedAt time.Time            `json:"recordedAt"`
}

type graphChangesView struct {
	After         string               `json:"after"`
	Through       string               `json:"through"`
	Scope         string               `json:"scope"`
	Reset         bool                 `json:"reset"`
	UpsertNodes   []ledger.GraphNode   `json:"upsertNodes"`
	UpsertEdges   []graphAssertionView `json:"upsertEdges"`
	RemoveNodeIDs []string             `json:"removeNodeIds"`
	RemoveEdgeIDs []string             `json:"removeEdgeIds"`
	Coverage      []graphCoverageView  `json:"coverage"`
	CaseStatus    string               `json:"caseStatus"`
}

func graphOptional(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func graphLinks(refs []ledger.SupportRef) []graphEvidenceLink {
	links := make([]graphEvidenceLink, len(refs))
	for i, ref := range refs {
		// Match references embed the detector's rule text in the object ID.
		links[i] = graphEvidenceLink{Kind: ref.Kind, ObjectID: showText(ref.ObjectID),
			EvidenceID: graphOptional(ref.EvidenceID), Locator: graphOptional(showText(ref.Locator))}
	}
	return links
}

func graphCoverage(rows []ledger.GraphCoverage) []graphCoverageView {
	out := make([]graphCoverageView, len(rows))
	for i, row := range rows {
		out[i] = graphCoverageView{SourceID: showText(row.SourceID), State: showText(row.State),
			ReasonCode: showText(row.ReasonCode), Evidence: graphLinks(row.Evidence)}
	}
	return out
}

func graphAssertions(rows []ledger.Assertion) []graphAssertionView {
	out := make([]graphAssertionView, len(rows))
	for i, row := range rows {
		out[i] = graphAssertionView{assertion: row}
	}
	return out
}

// GraphDocNode retains the existing portal's snake-case fields.
func graphNodes(rows []ledger.GraphNode) []ledger.GraphNode {
	for i := range rows {
		showGraphNode(&rows[i])
	}
	if rows == nil {
		return []ledger.GraphNode{}
	}
	return rows
}

func graphRevisionText(rev ledger.GraphRevision) string {
	return strconv.FormatInt(int64(rev), 10)
}

func positiveRevision(value string) (ledger.GraphRevision, bool) {
	n, err := strconv.ParseInt(value, 10, 64)
	return ledger.GraphRevision(n), err == nil && n > 0 && strconv.FormatInt(n, 10) == value
}

type graphRequest struct {
	caseID, actorID string
}

type graphHandler func(http.ResponseWriter, *http.Request, graphRequest) (any, error)

// Authorize before parsing case-specific inputs. The ledger checks evidence
// inside its read transaction. Recheck session and membership after encoding.
func (s *Server) graphRoute(handler graphHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := idParam(w, r, "case")
		if !ok || !s.ledgerReady(w) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), eventReadTimeout)
		defer cancel()
		r = r.WithContext(ctx)
		req := graphRequest{id, sessionFrom(ctx).Operator.ID}
		scope, err := s.backend.Ledger.GraphAccessScope(ctx, id, req.actorID)
		if err != nil {
			writeGraphError(w, err)
			return
		}
		body, err := handler(w, r, req)
		if err != nil {
			writeGraphError(w, err)
			return
		}
		data, err := json.Marshal(body)
		if err != nil {
			writeLedgerError(w, err, "graph")
			return
		}
		if len(data) > 16<<20 {
			writeError(w, http.StatusRequestEntityTooLarge, "graph_limit", "Request a smaller graph page.")
			return
		}
		session, ok := s.authenticate(w, r)
		if !ok {
			return
		}
		current, err := s.backend.Ledger.GraphAccessScope(ctx, id, req.actorID)
		if err != nil || session.Operator.ID != req.actorID || current != scope {
			writeNotFound(w, "case")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	}
}

func writeGraphError(w http.ResponseWriter, err error) {
	var pg *pgconn.PgError
	switch {
	case errors.Is(err, ledger.ErrGraphReset):
		writeError(w, http.StatusConflict, "graph_reset", "Reload the graph and start from the first page.")
	case errors.Is(err, ledger.ErrGraphQuery):
		badRequest(w, "Check the graph filters, revision and page size.")
	case errors.As(err, &pg) && pg.Code == "42501":
		writeNotFound(w, "case")
	case errors.As(err, &pg) && pg.Code == "P0001":
		switch pg.Message {
		case "identity decision outside review scope", "identity review no longer visible":
			writeNotFound(w, "case")
		default:
			writeError(w, http.StatusConflict, "graph_conflict", "Reload the graph and review the decision again.")
		}
	default:
		writeLedgerError(w, err, "case")
	}
}

func graphParams(r *http.Request, allowed ...string) (url.Values, bool) {
	if len(r.URL.RawQuery) > 16<<10 {
		return nil, false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, false
	}
	for key, entries := range q {
		if !slices.Contains(allowed, key) || len(entries) != 1 || entries[0] == "" {
			return nil, false
		}
	}
	return q, true
}

func graphLimit(q url.Values) (int, bool) {
	if !q.Has("limit") {
		return 0, true
	}
	n, ok := positiveRevision(q.Get("limit"))
	return int(n), ok && n <= 5000
}

func (s *Server) getGraphProjection(_ http.ResponseWriter, r *http.Request, req graphRequest) (any, error) {
	q, ok := graphParams(r, "at", "focusId", "cursor", "whole", "limit")
	limit, valid := graphLimit(q)
	if !ok || !valid || (q.Has("whole") && q.Get("whole") != "true" && q.Get("whole") != "false") {
		return nil, ledger.ErrGraphQuery
	}
	query := ledger.GraphQuery{FocusID: q.Get("focusId"), Cursor: q.Get("cursor"), Whole: q.Get("whole") == "true", Limit: limit}
	if q.Has("at") {
		query.At, ok = positiveRevision(q.Get("at"))
		if !ok {
			return nil, ledger.ErrGraphQuery
		}
	}
	p, err := s.backend.Ledger.ReadGraphProjection(r.Context(), req.caseID, req.actorID, query)
	if err != nil {
		return nil, err
	}
	return graphProjectionView{
		Revision: graphRevisionText(p.Revision), Scope: p.Scope, Nodes: graphNodes(p.Nodes), Edges: graphAssertions(p.Edges),
		Coverage: graphCoverage(p.Coverage), CaseStatus: p.CaseStatus, NextCursor: graphOptional(p.NextCursor),
		KnownFrom: p.KnownFrom, RecordedAt: p.RecordedAt,
	}, nil
}

func (s *Server) getGraphChanges(_ http.ResponseWriter, r *http.Request, req graphRequest) (any, error) {
	q, ok := graphParams(r, "after", "scope", "limit")
	after, valid := positiveRevision(q.Get("after"))
	limit, bounded := graphLimit(q)
	if !ok || !valid || !bounded {
		return nil, ledger.ErrGraphQuery
	}
	// A cached receipt may belong to another tab. An omitted scope must
	// trigger an authorized reset even when the process has seen this revision.
	d, err := s.backend.Ledger.ReadScopedGraphChanges(r.Context(), req.caseID, req.actorID, after, limit, q.Get("scope"))
	if err != nil {
		return nil, err
	}
	return graphChangesView{
		After: graphRevisionText(d.After), Through: graphRevisionText(d.Through), Scope: d.Scope, Reset: d.Reset,
		UpsertNodes: graphNodes(d.UpsertNodes), UpsertEdges: graphAssertions(d.UpsertEdges),
		RemoveNodeIDs: append([]string{}, d.RemoveNodeIDs...), RemoveEdgeIDs: append([]string{}, d.RemoveEdgeIDs...),
		Coverage: graphCoverage(d.Coverage), CaseStatus: d.CaseStatus,
	}, nil
}

func (s *Server) getGraphAssertion(_ http.ResponseWriter, r *http.Request, req graphRequest) (any, error) {
	q, ok := graphParams(r, "at")
	at, valid := positiveRevision(q.Get("at"))
	if !ok || !valid {
		return nil, ledger.ErrGraphQuery
	}
	a, err := s.backend.Ledger.ReadGraphAssertion(r.Context(), req.caseID, req.actorID, r.PathValue("assertion"), at)
	return graphAssertionView{assertion: a}, err
}

type graphMergeInput struct {
	LeftID         string              `json:"leftId"`
	RightID        string              `json:"rightId"`
	Reason         string              `json:"reason"`
	IdempotencyKey string              `json:"idempotencyKey"`
	Expected       string              `json:"expected"`
	Evidence       []graphEvidenceLink `json:"evidence"`
}

type graphMergeRecord struct {
	ID          string          `json:"id"`
	CanonicalID string          `json:"canonicalId"`
	Input       graphMergeInput `json:"input"`
	Revision    string          `json:"revision"`
	ReversedAt  *string         `json:"reversedAt"`
}

func graphReview(m ledger.MergeRecord, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	v := graphMergeRecord{
		ID: m.ID, CanonicalID: m.CanonicalID, Revision: graphRevisionText(m.Revision),
		Input: graphMergeInput{
			LeftID: m.Input.LeftID, RightID: m.Input.RightID, Reason: showText(m.Input.Reason),
			IdempotencyKey: showText(m.Input.IdempotencyKey), Expected: graphRevisionText(m.Input.Expected),
			Evidence: graphLinks(m.Input.Evidence),
		},
	}
	if m.ReversedAt != nil {
		v.ReversedAt = graphOptional(graphRevisionText(*m.ReversedAt))
	}
	return v, nil
}

func (s *Server) mergeGraphEntities(w http.ResponseWriter, r *http.Request, req graphRequest) (any, error) {
	body, ok := decodeReachBody[graphMergeInput](w, r, false)
	if !ok || r.URL.RawQuery != "" || strings.TrimSpace(body.Reason) == "" ||
		strings.TrimSpace(body.IdempotencyKey) == "" || len(body.Evidence) == 0 {
		return nil, ledger.ErrGraphQuery
	}
	expected, valid := positiveRevision(body.Expected)
	if !valid {
		return nil, ledger.ErrGraphQuery
	}
	input := ledger.MergeInput{
		LeftID: body.LeftID, RightID: body.RightID, Reason: body.Reason,
		Expected: expected, IdempotencyKey: body.IdempotencyKey,
	}
	for _, link := range body.Evidence {
		ref := ledger.SupportRef{Kind: link.Kind, ObjectID: link.ObjectID}
		if link.EvidenceID != nil {
			ref.EvidenceID = *link.EvidenceID
		}
		if link.Locator != nil {
			ref.Locator = *link.Locator
		}
		input.Evidence = append(input.Evidence, ref)
	}
	return graphReview(s.backend.Ledger.MergeEntities(r.Context(), req.caseID, req.actorID, input))
}

func (s *Server) reverseGraphMerge(w http.ResponseWriter, r *http.Request, req graphRequest) (any, error) {
	id := r.PathValue("merge")
	if !ledger.ValidID(id) {
		return nil, ledger.ErrNotFound
	}
	body, ok := decodeReachBody[struct {
		Reason   string `json:"reason"`
		Expected string `json:"expected"`
	}](w, r, false)
	if !ok || r.URL.RawQuery != "" || strings.TrimSpace(body.Reason) == "" {
		return nil, ledger.ErrGraphQuery
	}
	expected, valid := positiveRevision(body.Expected)
	if !valid {
		return nil, ledger.ErrGraphQuery
	}
	return graphReview(s.backend.Ledger.ReverseEntityMerge(r.Context(), req.caseID, req.actorID, id, expected, body.Reason))
}
