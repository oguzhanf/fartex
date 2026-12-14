package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
)

// maxGraphNodes bounds one graph document. Above it, the entities with the fewest
// links are left out first, and the document says so.
var maxGraphNodes = 5000

// etagOf names one state of a graph document. The version follows the events of
// the case; live follows what changes without one (the progress of collections and
// whether each endpoint and the collection service answer).
func etagOf(version int64, outside int, live string) string {
	return fmt.Sprintf(`"g%d-%d-%s"`, version, outside, live)
}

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

// liveTag is a short digest of the live part of the document: the digest of the
// collections, and for each endpoint of the case whether it counts as connected.
func liveTag(live ledger.GraphLive, reachable bool, now time.Time) string {
	sum := sha256.New()
	fmt.Fprintf(sum, "%s|%t", live.Collections, reachable)
	for _, e := range live.Endpoints {
		fmt.Fprintf(sum, "|%s=%t", e.ID, endpointConnected(reachable, e.LastSeenAt, now))
	}
	return hex.EncodeToString(sum.Sum(nil))[:12]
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

// getGraph sends the whole graph of a case in one document. The ETag follows the
// version, so a reader that holds the current version gets 304 and no body.
func (s *Server) getGraph(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	version, outside, err := s.backend.Ledger.GraphVersion(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	live, err := s.backend.Ledger.ReadGraphLive(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	reachable, since, err := s.collectorReachable(r)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	now := time.Now()
	header := w.Header()
	header.Set("Cache-Control", "private, no-cache")
	// The tag is made from what was read before the document, so a change that
	// lands in between only costs the reader one more download.
	tag := etagOf(version, outside, liveTag(live, reachable, now))
	if matchesETag(r.Header.Get("If-None-Match"), tag) {
		header.Set("ETag", tag)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	doc, err := s.backend.Ledger.Graph(r.Context(), id, maxGraphNodes)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	// Names from events and rules are shown with their control and direction
	// characters written out.
	for i := range doc.Nodes {
		doc.Nodes[i].Label = showText(doc.Nodes[i].Label)
		doc.Nodes[i].HostDisplay = showText(doc.Nodes[i].HostDisplay)
		if doc.Nodes[i].Host != nil {
			doc.Nodes[i].Host.Display = showText(doc.Nodes[i].Host.Display)
		}
		doc.Nodes[i].Message = showText(doc.Nodes[i].Message)
		doc.Nodes[i].OS = showText(doc.Nodes[i].OS)
		doc.Nodes[i].Attrs = shownJSON(doc.Nodes[i].Attrs)
		if doc.Nodes[i].Kind == ledger.NodeEndpoint && doc.Nodes[i].LastSeen != nil {
			connected := endpointConnected(reachable, *doc.Nodes[i].LastSeen, now)
			doc.Nodes[i].Connected = &connected
		}
	}
	for i := range doc.Edges {
		doc.Edges[i].Role = showText(doc.Edges[i].Role)
	}
	header.Set("ETag", tag)
	header.Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(graphResponse{GraphDocument: doc, Collector: graphCollector{Reachable: reachable, Since: since}})
}
