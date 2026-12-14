package ledger

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

type GraphQuery struct {
	At              GraphRevision
	FocusID, Cursor string
	Whole           bool
	Limit           int
}

type GraphProjection struct {
	Revision               GraphRevision
	Nodes                  []GraphNode
	Edges                  []Assertion
	Coverage               []GraphCoverage
	CaseStatus, NextCursor string
	KnownFrom, RecordedAt  time.Time
	Scope                  string
}

type GraphChanges struct {
	After, Through               GraphRevision
	Reset                        bool
	UpsertNodes                  []GraphNode
	UpsertEdges                  []Assertion
	RemoveNodeIDs, RemoveEdgeIDs []string
	Coverage                     []GraphCoverage
	CaseStatus, Scope            string
}

var (
	ErrGraphReset = errors.New("graph page no longer available")
	ErrGraphQuery = errors.New("invalid graph query")
)

// Captions always read from source to target. Roles and other evidence strings
// are deliberately absent from this vocabulary.
var graphCaptions = map[string]string{
	"possible_alias": "may be the same as", "logged_on_to": "logged on to",
	"ran_on": "ran on", "started": "started", "ran_as": "ran as", "runs_as": "runs as",
	"wrote": "wrote", "connected_to": "connected to", "connects_to": "connects to",
	"connected_from": "was source of connection to", "is_member_of": "is a member of",
	EdgeCollectedFrom: "is source for", EdgeProduced: "produced",
	EdgeSupports: "supports", EdgeInvolves: "involves",
	"holds": "holds", "records": "records", "group": "groups", "groups": "groups",
	"grouped_with": "is grouped with",
}

func GraphPredicateLabel(predicate string) string { return graphCaptions[predicate] }

type graphQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Use the same membership fingerprint as ReachCaseAccess. Unregistered
// cases additionally require the investigator to be their creator.
func graphAccess(ctx context.Context, q graphQuerier, caseID, actorID string) (string, error) {
	if !ValidID(caseID) || !ValidID(actorID) {
		return "", ErrNotFound
	}
	var fingerprint string
	err := q.QueryRow(ctx, `SELECT fingerprint FROM reach_case_access($1,$2)
		WHERE graph_visible($1,$2,NULL) AND (NOT registered OR fingerprint<>'')`, caseID, actorID).Scan(&fingerprint)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return fingerprint, err
}

func (db *DB) GraphAccessScope(ctx context.Context, caseID, actorID string) (string, error) {
	return graphAccess(ctx, db.Pool, caseID, actorID)
}

func (db *DB) withGraphRead(ctx context.Context, caseID, actorID string, read func(pgx.Tx, string) error) error {
	return pgx.BeginTxFunc(ctx, db.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		fingerprint, err := graphAccess(ctx, tx, caseID, actorID)
		if err != nil {
			return err
		}
		return read(tx, fingerprint)
	})
}

// Project a provenance join as a typed citation to its original ledger
// record. Its revision is the snapshot that witnesses the join. The original
// join key can contain a free-text role, so never send that key to a client.
func provenanceAssertion(g *GraphSnapshot, e GraphEdge, nodes map[string]GraphNode, supports map[string][]SupportRef) (Assertion, bool) {
	var refs []SupportRef
	switch e.Kind {
	case EdgeCollectedFrom:
		refs = []SupportRef{{Kind: NodeCollection, ObjectID: strings.TrimPrefix(e.Target, "collection:")}}
	case EdgeProduced, EdgeSupports:
		n := nodes[e.Source]
		if e.Kind == EdgeProduced {
			n = nodes[e.Target]
		}
		id := strings.TrimPrefix(n.ID, "evidence:")
		ref := SupportRef{Kind: NodeEvidence, ObjectID: id}
		if n.SHA256 != "" {
			ref.EvidenceID, ref.Locator = id, "sha256:"+n.SHA256
		} else {
			ref.Kind = "brokered_object"
		}
		refs = []SupportRef{ref}
	case EdgeInvolves:
		refs = supports[e.Source]
		if len(refs) == 0 {
			return Assertion{}, false
		}
	default:
		return Assertion{}, false
	}
	count := len(refs)
	// The individual supports joins are independently paged. For a large
	// finding, cite that finding instead of multiplying every original
	// evidence link by the number of entities in the finding.
	if e.Kind == EdgeInvolves && count > 32 {
		refs = []SupportRef{{Kind: NodeFinding, ObjectID: strings.TrimPrefix(e.Source, "finding:")}}
	}
	hash := sha256.Sum256([]byte(g.CaseID + "\x00" + e.ID))
	hash[6], hash[8] = hash[6]&15|128, hash[8]&63|128
	id := fmt.Sprintf("%x-%x-%x-%x-%x", hash[:4], hash[4:6], hash[6:8], hash[8:10], hash[10:16])
	return Assertion{AssertionInput: AssertionInput{ID: id, SourceID: e.Source, TargetID: e.Target,
		Predicate: e.Kind, Certainty: "observed", Review: "unreviewed", Evidence: refs},
		CaseID: g.CaseID, Revision: g.Revision, RecordedAt: g.RecordedAt, SupportCount: count}, true
}

func projectGraph(g *GraphSnapshot) GraphProjection {
	p := GraphProjection{Revision: g.Revision, CaseStatus: g.CaseStatus, RecordedAt: g.RecordedAt, Nodes: g.Nodes, Coverage: g.Coverage}
	nodes := make(map[string]GraphNode, len(g.Nodes))
	covered := make(map[string]bool)
	for _, c := range g.Coverage {
		covered[c.SourceID] = true
		for _, ref := range c.Evidence {
			covered["evidence:"+ref.EvidenceID] = true
		}
	}
	for _, n := range g.Nodes {
		nodes[n.ID] = n
		if n.Kind == NodeEvidence && n.Status == "" && !covered[n.ID] {
			p.Coverage = append(p.Coverage, GraphCoverage{SourceID: n.ID, State: "unknown", ReasonCode: "unavailable"})
		}
	}
	byID := make(map[string]Assertion, len(g.Assertions))
	for _, a := range g.Assertions {
		byID[a.ID] = a
	}
	supports := make(map[string][]SupportRef)
	for _, e := range g.Edges {
		if e.Kind == EdgeSupports && len(e.AssertionIDs) == 0 && nodes[e.Source].ID != "" && nodes[e.Target].ID != "" {
			a, _ := provenanceAssertion(g, e, nodes, nil)
			supports[e.Target] = append(supports[e.Target], a.Evidence...)
		}
	}
	for _, e := range g.Edges {
		if nodes[e.Source].ID == "" || nodes[e.Target].ID == "" || GraphPredicateLabel(e.Kind) == "" {
			continue
		}
		if len(e.AssertionIDs) == 0 {
			if a, ok := provenanceAssertion(g, e, nodes, supports); ok {
				p.Edges = append(p.Edges, a)
			}
			continue
		}
		// projectEdges resolved merges and excluded rejected and superseded
		// relationships. Copy each citation without mutating physical history.
		for _, id := range e.AssertionIDs {
			if a, ok := byID[id]; ok {
				a.SourceID, a.TargetID = e.Source, e.Target
				p.Edges = append(p.Edges, a)
			}
		}
	}
	sort.Slice(p.Edges, func(i, j int) bool { return p.Edges[i].ID < p.Edges[j].ID })
	return p
}

// Restarting the process invalidates prior receipts and page handles. A caller
// can always resume by taking a new authorized snapshot.
var graphKey = func() []byte {
	key := make([]byte, 32)
	rand.Read(key)
	return key
}()

func graphView(ctx context.Context, tx pgx.Tx, caseID, actorID, fingerprint string, at GraphRevision) (GraphProjection, error) {
	var g GraphSnapshot
	if err := loadGraphAt(ctx, tx, caseID, actorID, at, &g); err != nil {
		return GraphProjection{}, err
	}
	p := projectGraph(&g)
	// Re-reading this revision under today's grants must reproduce this
	// receipt. The membership fingerprint alone misses evidence withdrawals.
	mac := hmac.New(sha256.New, graphKey)
	err := json.NewEncoder(mac).Encode([]any{"graph-view-v1", caseID, actorID, fingerprint, p})
	if err != nil {
		return GraphProjection{}, err
	}
	p.Scope = base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return p, nil
}

func graphLimit(n int) (int, error) {
	if n == 0 {
		return 500, nil
	}
	if n < 1 || n > 5000 {
		return 0, ErrGraphQuery
	}
	return n, nil
}

// Page order is nodes by ID, assertions by ID, then coverage by source.
// The revision and position have no authority without the scoped MAC.
func graphCursor(q GraphQuery, p GraphProjection, offset int) string {
	body := binary.BigEndian.AppendUint64(nil, uint64(p.Revision))
	body = binary.BigEndian.AppendUint64(body, uint64(offset))
	mac := hmac.New(sha256.New, graphKey)
	fmt.Fprintf(mac, "page-v1/%s/%t/%d/%s\x00", p.Scope, q.Whole, q.Limit, q.FocusID)
	mac.Write(body)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(body))
}

func graphPage(p GraphProjection, q GraphQuery, offset int) (GraphProjection, error) {
	nodes := make(map[string]GraphNode, len(p.Nodes))
	for _, n := range p.Nodes {
		nodes[n.ID] = n
	}
	if q.FocusID != "" {
		if _, ok := nodes[q.FocusID]; !ok {
			return GraphProjection{}, ErrNotFound
		}
		if !q.Whole {
			p.Nodes = []GraphNode{nodes[q.FocusID]}
			edges := p.Edges[:0]
			for _, e := range p.Edges {
				if e.SourceID == q.FocusID || e.TargetID == q.FocusID {
					edges = append(edges, e)
				}
			}
			p.Edges = edges
		}
	}
	n, m := len(p.Nodes), len(p.Edges)
	total := n + m + len(p.Coverage)
	if offset < 0 || (offset > 0 && offset >= total) {
		return GraphProjection{}, ErrGraphReset
	}
	end := min(offset+q.Limit, total)
	if end < total {
		p.NextCursor = graphCursor(q, p, end)
	}
	p.Nodes = p.Nodes[min(offset, n):min(end, n):min(end, n)]
	p.Edges = p.Edges[min(max(offset-n, 0), m):min(max(end-n, 0), m)]
	p.Coverage = p.Coverage[max(offset-n-m, 0):max(end-n-m, 0)]
	// Count primary rows only. Include both endpoints of every page edge.
	seen := make(map[string]bool)
	for _, n := range p.Nodes {
		seen[n.ID] = true
	}
	for _, e := range p.Edges {
		for _, id := range []string{e.SourceID, e.TargetID} {
			if !seen[id] {
				p.Nodes = append(p.Nodes, nodes[id])
				seen[id] = true
			}
		}
	}
	return p, nil
}

func (db *DB) ReadGraphProjection(ctx context.Context, caseID, actorID string, query GraphQuery) (GraphProjection, error) {
	var result GraphProjection
	err := db.withGraphRead(ctx, caseID, actorID, func(tx pgx.Tx, fingerprint string) error {
		limit, err := graphLimit(query.Limit)
		if err != nil || query.At < 0 || len(query.FocusID) > 128 {
			return ErrGraphQuery
		}
		query.Limit = limit
		offset := 0
		if query.Cursor != "" {
			if len(query.Cursor) != 64 {
				return ErrGraphReset
			}
			buf, err := base64.RawURLEncoding.DecodeString(query.Cursor)
			if err != nil || len(buf) != 48 {
				return ErrGraphReset
			}
			at := GraphRevision(binary.BigEndian.Uint64(buf))
			offset = int(binary.BigEndian.Uint64(buf[8:]))
			if at <= 0 || offset <= 0 || (query.At != 0 && query.At != at) {
				return ErrGraphReset
			}
			query.At = at
		}
		p, err := graphView(ctx, tx, caseID, actorID, fingerprint, query.At)
		if query.Cursor != "" && errors.Is(err, ErrNotFound) {
			return ErrGraphReset
		}
		if err != nil {
			return err
		}
		if query.Cursor != "" && !hmac.Equal([]byte(query.Cursor), []byte(graphCursor(query, p, offset))) {
			return ErrGraphReset
		}
		p.KnownFrom = p.RecordedAt
		if p.Revision != 1 {
			if err := tx.QueryRow(ctx, `SELECT recorded_at FROM graph_history($1,$2,1)`, caseID, actorID).Scan(&p.KnownFrom); err != nil {
				return err
			}
			p.KnownFrom = p.KnownFrom.UTC()
		}
		result, err = graphPage(p, query, offset)
		return err
	})
	if err != nil {
		return GraphProjection{}, err
	}
	if query.FocusID == "" && result.NextCursor == "" {
		db.graphReads.remember(caseID, actorID, result.Revision, result.Scope)
	} else {
		// The cursor already binds the scoped revision. Only a completed,
		// unfiltered snapshot can serve as the base for whole-graph deltas.
		result.Scope = ""
	}
	return result, nil
}

func (db *DB) ReadGraphAssertion(ctx context.Context, caseID, actorID, id string, at GraphRevision) (Assertion, error) {
	var result Assertion
	err := db.withGraphRead(ctx, caseID, actorID, func(tx pgx.Tx, fingerprint string) error {
		p, err := graphView(ctx, tx, caseID, actorID, fingerprint, at)
		if err != nil {
			return err
		}
		for _, a := range p.Edges {
			if a.ID == id {
				result = a
				return nil
			}
		}
		return ErrNotFound
	})
	if err != nil {
		return Assertion{}, err
	}
	return result, nil
}

type graphReadKey struct {
	caseID, actorID string
	revision        GraphRevision
}

// For callers that only have a revision number, accept an unambiguous prior
// receipt on this DB. Never cache graph data. Forgetting receipts forces a
// reset, as does observing two different scopes at the same revision.
type graphReadReceipts struct {
	mu     sync.Mutex
	byRead map[graphReadKey]string
}

func (r *graphReadReceipts) remember(caseID, actorID string, rev GraphRevision, scope string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := graphReadKey{caseID, actorID, rev}
	if prior, ok := r.byRead[key]; ok {
		if prior != scope {
			r.byRead[key] = ""
		}
		return
	}
	if r.byRead == nil || len(r.byRead) >= 1024 {
		r.byRead = make(map[graphReadKey]string)
	}
	r.byRead[key] = scope
}

func (db *DB) ReadGraphChanges(ctx context.Context, caseID, actorID string, after GraphRevision, limit int) (GraphChanges, error) {
	r := &db.graphReads
	r.mu.Lock()
	scope := r.byRead[graphReadKey{caseID, actorID, after}]
	r.mu.Unlock()
	return db.ReadScopedGraphChanges(ctx, caseID, actorID, after, limit, scope)
}

func graphDiff[T any](before, after []T, id func(T) string) (upsert []T, remove []string) {
	old := make(map[string]T, len(before))
	for _, row := range before {
		old[id(row)] = row
	}
	for _, row := range after {
		key := id(row)
		if prior, ok := old[key]; !ok || !reflect.DeepEqual(prior, row) {
			upsert = append(upsert, row)
		}
		delete(old, key)
	}
	for key := range old {
		remove = append(remove, key)
	}
	sort.Strings(remove)
	return upsert, remove
}

// Compare two complete authorized views under one MVCC snapshot. Case event
// IDs need not be contiguous and are never used as graph revisions.
func (db *DB) ReadScopedGraphChanges(ctx context.Context, caseID, actorID string, after GraphRevision, limit int, scope string) (GraphChanges, error) {
	result := GraphChanges{After: after, Reset: true}
	err := db.withGraphRead(ctx, caseID, actorID, func(tx pgx.Tx, fingerprint string) error {
		maxRows, err := graphLimit(limit)
		if err != nil {
			return err
		}
		head, err := graphHead(ctx, tx, caseID)
		if err != nil {
			return err
		}
		result.Through = head
		if after <= 0 || after > head || scope == "" {
			return nil
		}
		before, err := graphView(ctx, tx, caseID, actorID, fingerprint, after)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if !hmac.Equal([]byte(scope), []byte(before.Scope)) {
			return nil
		}
		live := before
		if head != after {
			live, err = graphView(ctx, tx, caseID, actorID, fingerprint, head)
			if err != nil {
				return err
			}
		}
		nodes, removedNodes := graphDiff(before.Nodes, live.Nodes, func(n GraphNode) string { return n.ID })
		edges, removedEdges := graphDiff(before.Edges, live.Edges, func(a Assertion) string { return a.ID })
		if len(nodes)+len(edges)+len(removedNodes)+len(removedEdges)+len(live.Coverage) > maxRows {
			return nil
		}
		result = GraphChanges{After: after, Through: head, Scope: live.Scope, CaseStatus: live.CaseStatus,
			Coverage: live.Coverage, UpsertNodes: nodes, UpsertEdges: edges, RemoveNodeIDs: removedNodes, RemoveEdgeIDs: removedEdges}
		return nil
	})
	if err != nil {
		return GraphChanges{}, err
	}
	if !result.Reset {
		db.graphReads.remember(caseID, actorID, result.Through, result.Scope)
	}
	return result, nil
}
