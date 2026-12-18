package ledger

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// Node kinds of the case graph document.
const (
	NodeEndpoint   = "endpoint"
	NodeCollection = "collection"
	NodeEvidence   = "evidence"
	NodeFinding    = "finding"
	NodeEntity     = "entity"
)

// Edge kinds of provenance. The activity edges use the kinds of EdgeInput.
const (
	EdgeCollectedFrom = "collected_from" // endpoint -> collection
	EdgeProduced      = "produced"       // collection -> evidence
	EdgeSupports      = "supports"       // evidence -> finding
	EdgeInvolves      = "involves"       // finding -> entity
)

// GraphNode is one node of the case graph. Ids are "kind:uuid". Which fields are
// set depends on the kind.
type GraphNode struct {
	ID         string  `json:"id"`
	Kind       string  `json:"kind"`
	Label      string  `json:"label"`
	EntityKind string  `json:"entity_kind,omitempty"`
	Status     string  `json:"status,omitempty"`
	Severity   *string `json:"severity,omitempty"`
	Certainty  *string `json:"certainty,omitempty"`
	Ref        string  `json:"ref,omitempty"`
	Count      *int64  `json:"count,omitempty"`
	// HostMismatch is set on a finding whose host is not the endpoint of its evidence.
	HostMismatch bool `json:"host_mismatch,omitempty"`
	// Host is the host of a finding, as in a finding list. HostDisplay is the same
	// name as plain text (the field that Host replaced).
	Host        *EntityBrief `json:"host,omitempty"`
	HostDisplay string       `json:"host_display,omitempty"`
	// Progress is what a collection has stored so far. Connected says whether an
	// endpoint answered recently; the API sets it, because it depends on the clock
	// and on the heartbeat of the collection service.
	Progress  *CollectionStats `json:"progress,omitempty"`
	Connected *bool            `json:"connected,omitempty"`
	OS        string           `json:"os,omitempty"`
	SizeBytes *int64           `json:"size_bytes,omitempty"`
	SHA256    string           `json:"sha256,omitempty"`
	EventLog  *bool            `json:"event_log,omitempty"`
	Message   string           `json:"message,omitempty"`
	Links     *int             `json:"links,omitempty"`
	Attrs     json.RawMessage  `json:"attrs,omitempty"`
	At        *time.Time       `json:"at,omitempty"`
	FirstSeen *time.Time       `json:"first_seen,omitempty"`
	LastSeen  *time.Time       `json:"last_seen,omitempty"`
}

// GraphEdge joins two nodes of the document.
type GraphEdge struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind"`
	Label     string     `json:"label,omitempty"`
	Source    string     `json:"source"`
	Target    string     `json:"target"`
	Role      string     `json:"role,omitempty"`
	Certainty string     `json:"certainty,omitempty"`
	Count     *int64     `json:"count,omitempty"`
	FirstSeen *time.Time `json:"first_seen,omitempty"`
	LastSeen  *time.Time `json:"last_seen,omitempty"`
	// Count is the occurrence count. Independent assertions may cite the
	// same original, so support has its own distinct-family count.
	SupportCount int         `json:"support_count,omitempty"`
	AssertionIDs []string    `json:"assertion_ids,omitempty"`
	Review       ReviewState `json:"review,omitempty"`
}

// GraphDocument is the whole graph of a case at one version.
type GraphDocument struct {
	CaseID string `json:"case_id"`
	// Version is the id of the newest case event at the time of reading. It rises
	// with each change to the case.
	Version          int64       `json:"version"`
	Truncated        bool        `json:"truncated"`
	DroppedNodes     int         `json:"dropped_nodes"`
	EndpointsOutside int         `json:"endpoints_outside"`
	Nodes            []GraphNode `json:"nodes"`
	Edges            []GraphEdge `json:"edges"`
}

// GraphEdgeLimit bounds the edges of one document.
const GraphEdgeLimit = 50000

func nodeID(kind, id string) string { return kind + ":" + id }

// projectEdges adds only grounded activity. The old edges table aggregates
// events across evidence families and cannot establish visibility or review.
func (s *GraphSnapshot) projectEdges(aliases map[string]string) {
	canonical := func(id string) string {
		if root := aliases[id]; root != "" {
			return root
		}
		return id
	}
	visible := make(map[string]bool, len(s.Nodes))
	nodes := s.Nodes[:0]
	for _, n := range s.Nodes {
		visible[n.ID] = true
		if canonical(n.ID) == n.ID {
			nodes = append(nodes, n)
		}
	}
	s.Nodes = nodes
	for i := range s.Edges {
		edge := &s.Edges[i]
		edge.Source, edge.Target = canonical(edge.Source), canonical(edge.Target)
	}
	kept := s.Assertions[:0]
	type relationship struct {
		source, target, predicate string
		certainty                 Certainty
		review                    ReviewState
	}
	indices := make(map[relationship]int)
	type family struct {
		index             int
		evidence, locator string
	}
	seen := make(map[family]bool)
	for _, a := range s.Assertions {
		if !visible[a.SourceID] || !visible[a.TargetID] {
			continue
		}
		kept = append(kept, a)
		if a.Review == "rejected" || a.Review == "superseded" {
			continue
		}
		// Project a copy. Retained assertions always cite the physical entities.
		a.SourceID, a.TargetID = canonical(a.SourceID), canonical(a.TargetID)
		key := relationship{a.SourceID, a.TargetID, a.Predicate, a.Certainty, a.Review}
		i, ok := indices[key]
		if !ok {
			i = len(s.Edges)
			indices[key] = i
			id := "activity:" + a.SourceID + ">" + a.TargetID + ":" + a.Predicate + ":" + string(a.Certainty) + ":" + string(a.Review)
			s.Edges = append(s.Edges, GraphEdge{ID: id, Kind: a.Predicate, Source: a.SourceID,
				Target: a.TargetID, Certainty: string(a.Certainty), Review: a.Review})
		}
		edge := &s.Edges[i]
		edge.AssertionIDs = append(edge.AssertionIDs, a.ID)
		count := func(refs []SupportRef) {
			for _, ref := range refs {
				f := family{i, ref.EvidenceID, ref.Locator}
				if !seen[f] {
					seen[f] = true
					edge.SupportCount++
				}
			}
		}
		count(a.Evidence)
		if a.Reason != nil {
			count(a.Reason.Premises)
		}
	}
	s.Assertions = kept
}

// Keep the ETag and the document on the same public event watermark. Restricted
// containment invalidations belong to the separately authorized projection.
const graphVersionSQL = `SELECT COALESCE((SELECT max(id) FROM case_events
		WHERE case_id = $1 AND type NOT LIKE 'containment.%'), 0),
		(SELECT count(*) FROM endpoints WHERE id NOT IN (SELECT endpoint_id FROM collections WHERE case_id = $1))`

// GraphVersion returns the version and the number of endpoints in the fleet that
// this case does not use. The API makes its ETag from both.
func (db *DB) GraphVersion(ctx context.Context, caseID string) (version int64, outside int, err error) {
	if _, err := db.GetCase(ctx, caseID); err != nil {
		return 0, 0, err
	}
	err = db.QueryRow(ctx, graphVersionSQL, caseID).Scan(&version, &outside)
	return version, outside, err
}

// Graph reads the graph of a case in one snapshot. When there would be more than
// maxNodes nodes, the entities with the fewest links go first, and then the
// findings with the lowest severity; the count of dropped nodes is given.
func (db *DB) Graph(ctx context.Context, caseID string, maxNodes int) (GraphDocument, error) {
	doc := GraphDocument{CaseID: caseID, Nodes: []GraphNode{}, Edges: []GraphEdge{}}
	err := pgx.BeginTxFunc(ctx, db.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		doc = GraphDocument{CaseID: caseID, Nodes: []GraphNode{}, Edges: []GraphEdge{}}
		return readGraph(ctx, tx, caseID, maxNodes, &doc)
	})
	return doc, err
}

// LegacyGraphSnapshot reads scoped relationships and their live presentation
// data under the same access snapshot. A zero limit skips raw findings,
// entities and activity aggregates. Keep only authorized live rows.
func (db *DB) LegacyGraphSnapshot(ctx context.Context, caseID, actorID string) (GraphSnapshot, GraphDocument, string, error) {
	var snapshot GraphSnapshot
	var live GraphDocument
	var access string
	err := db.withGraphRead(ctx, caseID, actorID, func(tx pgx.Tx, fingerprint string) error {
		access = fingerprint
		if err := loadGraphAt(ctx, tx, caseID, actorID, 0, &snapshot); err != nil {
			return err
		}
		if err := readGraph(ctx, tx, caseID, 0, &live); err != nil {
			return err
		}
		nodes := make(map[string]bool, len(snapshot.Nodes))
		for _, n := range snapshot.Nodes {
			nodes[n.ID] = true
		}
		kept := live.Nodes[:0]
		for _, n := range live.Nodes {
			if nodes[n.ID] {
				kept = append(kept, n)
			} else if access == "" {
				access = "filtered"
			}
		}
		live.Nodes, live.Edges = kept, nil
		live.Truncated, live.DroppedNodes = false, 0
		if access != "" {
			live.Version, live.EndpointsOutside = 0, 0
		}
		return nil
	})
	if err != nil {
		return GraphSnapshot{}, GraphDocument{}, "", err
	}
	return snapshot, live, access, nil
}

func readGraph(ctx context.Context, tx pgx.Tx, caseID string, maxNodes int, doc *GraphDocument) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM cases WHERE id = $1)`, caseID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	if err := tx.QueryRow(ctx, graphVersionSQL, caseID).
		Scan(&doc.Version, &doc.EndpointsOutside); err != nil {
		return err
	}
	nodeSet := map[string]bool{}
	add := func(n GraphNode) {
		nodeSet[n.ID] = true
		doc.Nodes = append(doc.Nodes, n)
	}

	// Endpoints and collections.
	rows, err := tx.Query(ctx, `SELECT DISTINCT e.id::text, e.hostname, e.os, e.first_seen_at, e.last_seen_at FROM endpoints e JOIN collections c ON c.endpoint_id = e.id
		WHERE c.case_id = $1 ORDER BY e.hostname, e.id::text`, caseID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, hostname, os string
		var first, last time.Time
		if err := rows.Scan(&id, &hostname, &os, &first, &last); err != nil {
			rows.Close()
			return err
		}
		first, last = first.UTC(), last.UTC()
		add(GraphNode{ID: nodeID(NodeEndpoint, id), Kind: NodeEndpoint, Label: hostname, OS: os, FirstSeen: &first, LastSeen: &last})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	type pair struct{ src, dst string }
	var provenance []pair
	rows, err = tx.Query(ctx, `SELECT c.id::text, c.endpoint_id::text, c.profile, c.status, c.message, c.requested_at, c.stats
		FROM collections c WHERE c.case_id = $1 ORDER BY c.requested_at, c.id`, caseID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, endpointID, profile, status, message string
		var at time.Time
		var stats []byte
		if err := rows.Scan(&id, &endpointID, &profile, &status, &message, &at, &stats); err != nil {
			rows.Close()
			return err
		}
		at = at.UTC()
		var progress CollectionStats
		if len(stats) > 0 {
			_ = json.Unmarshal(stats, &progress)
		}
		add(GraphNode{ID: nodeID(NodeCollection, id), Kind: NodeCollection, Label: profile, Status: status, Message: message, At: &at, Progress: &progress})
		doc.Edges = append(doc.Edges, GraphEdge{ID: EdgeCollectedFrom + ":" + endpointID + ">" + id, Kind: EdgeCollectedFrom,
			Source: nodeID(NodeEndpoint, endpointID), Target: nodeID(NodeCollection, id)})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	// Evidence, with its analysis state and the collection that produced it.
	rows, err = tx.Query(ctx, `SELECT `+evidenceColumns+` FROM evidence WHERE case_id = $1 ORDER BY added_at, id`, caseID)
	if err != nil {
		return err
	}
	var items []EvidenceItem
	for rows.Next() {
		item, err := scanEvidence(rows)
		if err != nil {
			rows.Close()
			return err
		}
		items = append(items, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	analyses, err := evidenceAnalyses(ctx, tx, items)
	if err != nil {
		return err
	}
	for _, item := range items {
		size, eventLog := item.SizeBytes, item.EventLog
		at := item.AddedAt
		add(GraphNode{ID: nodeID(NodeEvidence, item.ID), Kind: NodeEvidence, Label: item.OriginalName, SizeBytes: &size, SHA256: item.SHA256,
			EventLog: &eventLog, Status: analyses[item.ID].Status, At: &at})
	}
	rows, err = tx.Query(ctx, `SELECT DISTINCT ON (cf.evidence_id) cf.collection_id::text, cf.evidence_id::text FROM collection_files cf
		JOIN collections c ON c.id = cf.collection_id WHERE c.case_id = $1 AND cf.evidence_id IS NOT NULL
		ORDER BY cf.evidence_id, cf.at, cf.collection_id`, caseID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var collectionID, evidenceID string
		if err := rows.Scan(&collectionID, &evidenceID); err != nil {
			rows.Close()
			return err
		}
		provenance = append(provenance, pair{collectionID, evidenceID})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range provenance {
		if nodeSet[nodeID(NodeEvidence, p.dst)] && nodeSet[nodeID(NodeCollection, p.src)] {
			doc.Edges = append(doc.Edges, GraphEdge{ID: EdgeProduced + ":" + p.src + ">" + p.dst, Kind: EdgeProduced,
				Source: nodeID(NodeCollection, p.src), Target: nodeID(NodeEvidence, p.dst)})
		}
	}

	// Findings: the most severe first when there are too many for the document.
	fixed := len(doc.Nodes)
	var totalFindings, totalEntities int
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM findings WHERE case_id = $1), (SELECT count(*) FROM entities WHERE case_id = $1)`, caseID).
		Scan(&totalFindings, &totalEntities); err != nil {
		return err
	}
	findingLimit := maxNodes - fixed
	if findingLimit < 0 {
		findingLimit = 0
	}
	rows, err = tx.Query(ctx, `SELECT `+findingViewColumns+findingViewFrom+` WHERE f.case_id = $1
		ORDER BY CASE f.severity WHEN 'critical' THEN 5 WHEN 'high' THEN 4 WHEN 'medium' THEN 3 WHEN 'low' THEN 2 WHEN 'info' THEN 1 ELSE 0 END DESC,
		         f.created_at DESC, f.id DESC LIMIT $2`, caseID, findingLimit)
	if err != nil {
		return err
	}
	var findings []FindingView
	for rows.Next() {
		v, err := scanFindingView(rows)
		if err != nil {
			rows.Close()
			return err
		}
		findings = append(findings, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// Findings read in a steady order: oldest first.
	sort.SliceStable(findings, func(i, j int) bool {
		if !findings[i].CreatedAt.Equal(findings[j].CreatedAt) {
			return findings[i].CreatedAt.Before(findings[j].CreatedAt)
		}
		return findings[i].ID < findings[j].ID
	})
	findingIDs := make([]string, 0, len(findings))
	for _, v := range findings {
		count := v.OccurrenceCount
		ref := ""
		if v.Ref != nil {
			ref = *v.Ref
		}
		hostDisplay := ""
		if v.Host != nil {
			hostDisplay = v.Host.Display
		}
		created := v.CreatedAt
		add(GraphNode{ID: nodeID(NodeFinding, v.ID), Kind: NodeFinding, Label: v.Title, Severity: v.Severity, Certainty: v.Certainty,
			Ref: ref, Count: &count, Host: v.Host, HostDisplay: hostDisplay, At: &created, FirstSeen: v.FirstSeen, LastSeen: v.LastSeen, HostMismatch: v.HostMismatch})
		findingIDs = append(findingIDs, v.ID)
	}
	doc.DroppedNodes += totalFindings - len(findings)
	if len(findingIDs) > 0 {
		rows, err = tx.Query(ctx, `SELECT finding_id::text, evidence_id::text FROM finding_evidence WHERE finding_id = ANY($1::uuid[]) ORDER BY finding_id, evidence_id`, findingIDs)
		if err != nil {
			return err
		}
		for rows.Next() {
			var findingID, evidenceID string
			if err := rows.Scan(&findingID, &evidenceID); err != nil {
				rows.Close()
				return err
			}
			if nodeSet[nodeID(NodeEvidence, evidenceID)] {
				doc.Edges = append(doc.Edges, GraphEdge{ID: EdgeSupports + ":" + evidenceID + ">" + findingID, Kind: EdgeSupports,
					Source: nodeID(NodeEvidence, evidenceID), Target: nodeID(NodeFinding, findingID)})
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}

	// Entities: those with the most links first, as many as the document has room for.
	entityLimit := maxNodes - len(doc.Nodes)
	if entityLimit < 0 {
		entityLimit = 0
	}
	rows, err = tx.Query(ctx, GraphEntitiesSQL, caseID, entityLimit)
	if err != nil {
		return err
	}
	var entityIDs []string
	var entityNodes []GraphNode
	for rows.Next() {
		var id, kind, display string
		var attrs []byte
		var first, last *time.Time
		var links int
		if err := rows.Scan(&id, &kind, &display, &attrs, &first, &last, &links); err != nil {
			rows.Close()
			return err
		}
		l := links
		entityNodes = append(entityNodes, GraphNode{ID: nodeID(NodeEntity, id), Kind: NodeEntity, EntityKind: kind, Label: display,
			Attrs: json.RawMessage(attrs), FirstSeen: utcPtr(first), LastSeen: utcPtr(last), Links: &l})
		entityIDs = append(entityIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// The entities of one kind read together, then by name.
	sort.SliceStable(entityNodes, func(i, j int) bool {
		a, b := entityNodes[i], entityNodes[j]
		if a.EntityKind != b.EntityKind {
			return a.EntityKind < b.EntityKind
		}
		if a.Label != b.Label {
			return a.Label < b.Label
		}
		return a.ID < b.ID
	})
	for _, n := range entityNodes {
		add(n)
	}
	doc.DroppedNodes += totalEntities - len(entityNodes)

	if len(entityIDs) > 0 && len(findingIDs) > 0 {
		rows, err = tx.Query(ctx, `SELECT fe.finding_id::text, fe.entity_id::text, fe.role FROM finding_entities fe
			WHERE fe.finding_id = ANY($1::uuid[]) AND fe.entity_id = ANY($2::uuid[]) ORDER BY fe.finding_id, fe.entity_id, fe.role LIMIT $3`,
			findingIDs, entityIDs, GraphEdgeLimit+1)
		if err != nil {
			return err
		}
		for rows.Next() {
			var findingID, entityID, role string
			if err := rows.Scan(&findingID, &entityID, &role); err != nil {
				rows.Close()
				return err
			}
			doc.Edges = append(doc.Edges, GraphEdge{ID: EdgeInvolves + ":" + findingID + ">" + entityID + ":" + role, Kind: EdgeInvolves,
				Source: nodeID(NodeFinding, findingID), Target: nodeID(NodeEntity, entityID), Role: role})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	if len(entityIDs) > 0 {
		rows, err = tx.Query(ctx, `SELECT id::text, src_entity_id::text, dst_entity_id::text, kind, certainty, count, first_seen, last_seen FROM edges
			WHERE case_id = $1 AND src_entity_id = ANY($2::uuid[]) AND dst_entity_id = ANY($2::uuid[]) ORDER BY src_entity_id, dst_entity_id, kind LIMIT $3`,
			caseID, entityIDs, GraphEdgeLimit+1)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, src, dst, kind, certainty string
			var count int64
			var first, last *time.Time
			if err := rows.Scan(&id, &src, &dst, &kind, &certainty, &count, &first, &last); err != nil {
				rows.Close()
				return err
			}
			c := count
			doc.Edges = append(doc.Edges, GraphEdge{ID: kind + ":" + src + ">" + dst, Kind: kind, Source: nodeID(NodeEntity, src),
				Target: nodeID(NodeEntity, dst), Certainty: certainty, Count: &c, FirstSeen: utcPtr(first), LastSeen: utcPtr(last)})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	if len(doc.Edges) > GraphEdgeLimit {
		doc.Edges = doc.Edges[:GraphEdgeLimit]
		doc.Truncated = true
	}
	if doc.DroppedNodes > 0 {
		doc.Truncated = true
	}
	if fixed > maxNodes {
		// Evidence, collections and endpoints are never dropped; say so.
		doc.Truncated = true
	}
	return nil
}

// GraphEntitiesSQL reads the entities of a case for the graph, in the order in
// which they stay when the document is cut: first the host of a high or critical
// finding, then an entity that a finding involves, then the most links, then the id.
// $1 is the case and $2 the number of entities.
//
// The links of every entity come from ONE grouped read of the edges (both ends) and
// of the finding links of the case: there is no query per entity. The text is a
// constant so that a test can run EXPLAIN on exactly what the graph runs.
const GraphEntitiesSQL = `
WITH ends AS (
    SELECT entity_id, count(*)::bigint AS links FROM (
        SELECT src_entity_id AS entity_id FROM edges WHERE case_id = $1
        UNION ALL
        SELECT dst_entity_id FROM edges WHERE case_id = $1
    ) u GROUP BY entity_id
), fl AS (
    SELECT fe.entity_id, count(*)::bigint AS finding_links FROM finding_entities fe JOIN findings f ON f.id = fe.finding_id WHERE f.case_id = $1 GROUP BY fe.entity_id
), hot AS (
    SELECT DISTINCT host_entity_id AS entity_id FROM findings WHERE case_id = $1 AND host_entity_id IS NOT NULL AND severity IN ('high', 'critical')
)
SELECT e.id::text, e.kind, e.display, e.attrs, e.first_seen, e.last_seen, (COALESCE(n.links, 0) + COALESCE(l.finding_links, 0))::int AS links
FROM entities e
LEFT JOIN ends n ON n.entity_id = e.id
LEFT JOIN fl l ON l.entity_id = e.id
LEFT JOIN hot h ON h.entity_id = e.id
WHERE e.case_id = $1
ORDER BY (h.entity_id IS NOT NULL) DESC, (COALESCE(l.finding_links, 0) > 0) DESC, (COALESCE(n.links, 0) + COALESCE(l.finding_links, 0)) DESC, e.id
LIMIT $2`

// GraphLive is the part of a graph document that changes without a case event: the
// progress of collections moves while files arrive, and an endpoint answers or
// falls silent with the clock. The API folds it into the ETag of the graph, so a
// reader that holds an older document gets the new one.
type GraphLive struct {
	// Collections is a digest of the status, progress and message of every
	// collection of the case.
	Collections string
	// Endpoints are the endpoints that the collections of the case use, with the
	// time each was last seen.
	Endpoints []EndpointSeen
}

// EndpointSeen is an endpoint and the time it was last seen.
type EndpointSeen struct {
	ID         string
	LastSeenAt time.Time
}

// ReadGraphLive reads the live part of the graph of a case.
func (db *DB) ReadGraphLive(ctx context.Context, caseID string) (GraphLive, error) {
	var live GraphLive
	err := db.QueryRow(ctx, `SELECT COALESCE(md5(string_agg(c.id::text || '|' || c.status || '|' || c.stats::text || '|' || c.message || '|' ||
		COALESCE(c.finished_at::text, ''), ';' ORDER BY c.id)), '') FROM collections c WHERE c.case_id = $1`, caseID).Scan(&live.Collections)
	if err != nil {
		return live, err
	}
	rows, err := db.Query(ctx, `SELECT DISTINCT e.id::text, e.last_seen_at FROM endpoints e JOIN collections c ON c.endpoint_id = e.id
		WHERE c.case_id = $1 ORDER BY 1`, caseID)
	if err != nil {
		return live, err
	}
	defer rows.Close()
	for rows.Next() {
		var seen EndpointSeen
		if err := rows.Scan(&seen.ID, &seen.LastSeenAt); err != nil {
			return live, err
		}
		live.Endpoints = append(live.Endpoints, seen)
	}
	return live, rows.Err()
}
