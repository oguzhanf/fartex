package api

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
)

// maxGraphNodes bounds one graph document. Above it, the entities with the fewest
// links are left out first, and the document says so.
var maxGraphNodes = 5000

// graphCollector is what the document says about the collection service.
type graphCollector struct {
	Reachable bool       `json:"reachable"`
	Since     *time.Time `json:"since"`
}

// graphResponse is the graph document and the state of the collection service.
type graphResponse struct {
	ledger.GraphDocument
	Collector graphCollector `json:"collector"`
}

// matchesETag reports whether an If-None-Match header names the tag.
func matchesETag(header, tag string) bool {
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimPrefix(strings.TrimSpace(candidate), "W/")
		if candidate == "*" || candidate == tag {
			return true
		}
	}
	return false
}

func showGraphNode(n *ledger.GraphNode) {
	n.Label = showText(n.Label)
	n.HostDisplay = showText(n.HostDisplay)
	if n.Host != nil {
		n.Host.Display = showText(n.Host.Display)
	}
	n.Message = showText(n.Message)
	n.OS = showText(n.OS)
	n.Ref = showText(n.Ref)
	n.EntityKind = showText(n.EntityKind)
	n.Status = showText(n.Status)
	n.Severity = showTextPtr(n.Severity)
	n.Certainty = showTextPtr(n.Certainty)
	n.Attrs = shownJSON(n.Attrs)
}

// legacyGraph restores the original presentation fields from visible links.
// In particular the old aggregate edges table has no per-reader boundaries.
func legacyGraph(snapshot ledger.GraphSnapshot) (map[string]*ledger.GraphNode, []ledger.GraphEdge) {
	nodes := make(map[string]*ledger.GraphNode, len(snapshot.Nodes))
	for i := range snapshot.Nodes {
		n := &snapshot.Nodes[i]
		n.Host, n.HostDisplay = nil, ""
		if n.Kind == ledger.NodeEntity {
			n.Links = new(int)
		}
		nodes[n.ID] = n
	}
	times := make(map[string]*time.Time, len(snapshot.Assertions))
	for _, a := range snapshot.Assertions {
		times[a.ID] = a.EventTime.BestUTC
	}
	edges := make([]ledger.GraphEdge, 0, len(snapshot.Edges))
	for _, e := range snapshot.Edges {
		src, dst := nodes[e.Source], nodes[e.Target]
		e.Label = ledger.GraphPredicateLabel(e.Kind)
		if src == nil || dst == nil || e.Label == "" {
			continue
		}
		if e.Kind == ledger.EdgeInvolves && e.Role == "host" && dst.EntityKind == "host" {
			src.Host = &ledger.EntityBrief{ID: strings.TrimPrefix(dst.ID, "entity:"), Display: dst.Label}
			src.HostDisplay = dst.Label
		}
		if src.Links != nil {
			*src.Links++
		}
		if dst.Links != nil {
			*dst.Links++
		}
		if len(e.AssertionIDs) > 0 {
			count := int64(e.SupportCount)
			e.Count = &count
			for _, id := range e.AssertionIDs {
				if at := times[id]; at != nil {
					if e.FirstSeen == nil || at.Before(*e.FirstSeen) {
						e.FirstSeen = at
					}
					if e.LastSeen == nil || at.After(*e.LastSeen) {
						e.LastSeen = at
					}
				}
			}
			e.AssertionIDs, e.SupportCount, e.Review = nil, 0, ""
		}
		e.ID, e.Role = showText(e.ID), showText(e.Role)
		edges = append(edges, e)
	}
	return nodes, edges
}

// Legacy readers keep collection progress and endpoint heartbeats. Only use
// those live values for IDs admitted by the current graph snapshot.
func (s *Server) getGraph(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	ctx := r.Context()
	actor := sessionFrom(ctx).Operator.ID
	snapshot, live, access, err := s.backend.Ledger.LegacyGraphSnapshot(ctx, id, actor)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	reachable, since, err := s.collectorReachable(r)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	nodes, edges := legacyGraph(snapshot)
	now := time.Now()
	for _, row := range live.Nodes {
		n := nodes[row.ID]
		if n == nil {
			continue
		}
		switch n.Kind {
		case ledger.NodeEndpoint:
			n.LastSeen = row.LastSeen
			if n.LastSeen != nil {
				connected := endpointConnected(reachable, *n.LastSeen, now)
				n.Connected = &connected
			}
		case ledger.NodeCollection:
			n.Progress, n.Status, n.Message = row.Progress, row.Status, row.Message
		case ledger.NodeEvidence:
			n.Status = row.Status
		}
	}
	doc := ledger.GraphDocument{CaseID: id, Version: live.Version, EndpointsOutside: live.EndpointsOutside,
		Nodes: []ledger.GraphNode{}, Edges: []ledger.GraphEdge{}}
	// Apply the legacy cap after filtering, so hidden items can neither
	// displace visible items nor affect the truncation count.
	rank := map[string]int{ledger.NodeEndpoint: 0, ledger.NodeCollection: 1, ledger.NodeEvidence: 2, ledger.NodeFinding: 3, ledger.NodeEntity: 4}
	severity := map[string]int{"critical": 5, "high": 4, "medium": 3, "low": 2, "info": 1}
	ordered := make([]*ledger.GraphNode, len(snapshot.Nodes))
	for i := range snapshot.Nodes {
		ordered[i] = &snapshot.Nodes[i]
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if a.Kind != b.Kind {
			return rank[a.Kind] < rank[b.Kind]
		}
		if a.Kind == ledger.NodeEntity {
			return *a.Links > *b.Links
		}
		if a.Kind == ledger.NodeFinding {
			if a.Severity == nil || b.Severity == nil {
				return a.Severity != nil
			}
			return severity[*a.Severity] > severity[*b.Severity]
		}
		return false
	})
	for _, n := range ordered {
		if len(doc.Nodes) >= maxGraphNodes && (n.Kind == ledger.NodeEntity || n.Kind == ledger.NodeFinding) {
			delete(nodes, n.ID)
			doc.DroppedNodes++
			continue
		}
		showGraphNode(n)
		doc.Nodes = append(doc.Nodes, *n)
	}
	doc.Truncated = doc.DroppedNodes > 0 || len(doc.Nodes) > maxGraphNodes
	for _, e := range edges {
		if nodes[e.Source] != nil && nodes[e.Target] != nil {
			if len(doc.Edges) == ledger.GraphEdgeLimit {
				doc.Truncated = true
				break
			}
			doc.Edges = append(doc.Edges, e)
		}
	}
	response := graphResponse{GraphDocument: doc, Collector: graphCollector{Reachable: reachable, Since: since}}
	sum := sha256.New()
	fmt.Fprintf(sum, "%s|%s|", actor, access)
	if err := json.NewEncoder(sum).Encode(response); err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	digest := sum.Sum(nil)
	if access != "" {
		// Avoid exposing the case-wide event counter in a scoped view.
		response.Version = int64(binary.BigEndian.Uint64(digest) >> 11)
	}
	tag := fmt.Sprintf("\"g%x\"", digest)
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("ETag", tag)
	if matchesETag(r.Header.Get("If-None-Match"), tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(response)
}
