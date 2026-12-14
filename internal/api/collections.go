package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/oguzhanf/fartex/internal/collector"
	"github.com/oguzhanf/fartex/internal/ledger"
)

const (
	// collectorFresh is how old the collector's heartbeat may be for the
	// collection service to count as reachable. The collector writes it about
	// every ten seconds.
	collectorFresh = 90 * time.Second
	// endpointFresh is how recently an endpoint must have been seen to count as
	// connected. Velociraptor clients check in every few seconds to a minute.
	endpointFresh = 120 * time.Second
)

type endpointView struct {
	ID         string    `json:"id"`
	Hostname   string    `json:"hostname"`
	OS         string    `json:"os"`
	LastSeenAt time.Time `json:"last_seen_at"`
	Connected  bool      `json:"connected"`
}

func (s *Server) listEndpoints(w http.ResponseWriter, r *http.Request) {
	if !s.ledgerReady(w) {
		return
	}
	endpoints, err := s.backend.Ledger.ListEndpoints(r.Context())
	if err != nil {
		writeLedgerError(w, err, "endpoint")
		return
	}
	reachable, since, err := s.collectorReachable(r)
	if err != nil {
		writeLedgerError(w, err, "endpoint")
		return
	}
	now := time.Now()
	items := make([]endpointView, 0, len(endpoints))
	for _, e := range endpoints {
		items = append(items, endpointView{
			ID: e.ID, Hostname: showText(e.Hostname), OS: showText(e.OS), LastSeenAt: e.LastSeenAt,
			Connected: endpointConnected(reachable, e.LastSeenAt, now),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":     items,
		"collector": map[string]any{"reachable": reachable, "since": since},
	})
}

// collectorReachable says whether the collection service can reach Velociraptor.
// The collector's own heartbeat decides: a collector that stopped cannot know
// whether Velociraptor answers, so its last word is not used.
func (s *Server) collectorReachable(r *http.Request) (reachable bool, since *time.Time, err error) {
	state, err := s.backend.Ledger.GetCollectorState(r.Context())
	if err != nil {
		return false, nil, err
	}
	reachable = state.Reachable && state.Heartbeat != nil && time.Since(*state.Heartbeat) <= collectorFresh
	return reachable, state.Since, nil
}

// endpointConnected is true when the collection service reaches Velociraptor and
// the endpoint checked in recently.
func endpointConnected(reachable bool, lastSeen, now time.Time) bool {
	return reachable && now.Sub(lastSeen) <= endpointFresh
}

type profileView struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	OS          string `json:"os"`
	Limits      any    `json:"limits"`
}

func (s *Server) listProfiles(w http.ResponseWriter, r *http.Request) {
	items := make([]profileView, 0, len(s.backend.Profiles))
	for _, p := range s.backend.Profiles {
		items = append(items, profileView{ID: p.ID, Title: showText(p.Title), Description: showText(p.Description), OS: showText(p.OS), Limits: p.Limits})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) listCollections(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	list, err := s.backend.Ledger.ListCollections(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	for i := range list {
		list[i] = shownCollection(list[i])
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func shownCollection(c ledger.Collection) ledger.Collection {
	c.EndpointHostname = showText(c.EndpointHostname)
	c.Message = showText(c.Message)
	c.RequestedBy = showText(c.RequestedBy)
	c.Limits = shownJSON(c.Limits)
	return c
}

func (s *Server) createCollection(w http.ResponseWriter, r *http.Request) {
	caseID, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	var body struct {
		EndpointID string `json:"endpoint_id"`
		Profile    string `json:"profile"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || decoder.More() {
		writeError(w, http.StatusBadRequest, "bad_request", `Send a JSON body like {"endpoint_id": "...", "profile": "triage-linux"}.`)
		return
	}
	profile, found := collector.FindProfile(s.backend.Profiles, body.Profile)
	if !found {
		writeError(w, http.StatusBadRequest, "unknown_profile", "This collection profile does not exist. Choose one from the profile list.")
		return
	}
	if !ledger.ValidID(body.EndpointID) {
		writeError(w, http.StatusBadRequest, "unknown_endpoint", "This endpoint does not exist. Choose one from the endpoint list.")
		return
	}
	endpoint, err := s.backend.Ledger.GetEndpoint(r.Context(), body.EndpointID)
	if errors.Is(err, ledger.ErrNotFound) {
		writeError(w, http.StatusBadRequest, "unknown_endpoint", "This endpoint does not exist. Choose one from the endpoint list.")
		return
	}
	if err != nil {
		writeLedgerError(w, err, "endpoint")
		return
	}
	if endpoint.OS != profile.OS {
		writeError(w, http.StatusBadRequest, "profile_os_mismatch",
			"The profile "+profile.Title+" is for "+profile.OS+" endpoints, but this endpoint runs "+osName(endpoint.OS)+". Choose a profile that matches.")
		return
	}
	limits, _ := json.Marshal(profile.Limits)
	session := sessionFrom(r.Context())
	collection, created, err := s.backend.Ledger.CreateCollection(r.Context(), ledger.NewCollection{
		CaseID: caseID, EndpointID: endpoint.ID, Profile: profile.ID, Limits: limits, Actor: session.Operator.Name,
	})
	var elsewhere *ledger.ActiveElsewhereError
	if errors.As(err, &elsewhere) {
		writeError(w, http.StatusConflict, "collection_active_elsewhere",
			"This endpoint is already being collected with this profile for another case. Wait for that collection to finish, or ask the person who runs it to cancel it.")
		return
	}
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, shownCollection(collection))
}

func osName(os string) string {
	if os == "" {
		return "an unknown system"
	}
	return showText(os)
}

func (s *Server) cancelCollection(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "collection")
	if !ok || !s.ledgerReady(w) {
		return
	}
	owner, err := s.backend.Ledger.GetCollection(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "collection")
		return
	}
	if !s.caseExists(w, r, owner.CaseID, "collection") {
		return
	}
	session := sessionFrom(r.Context())
	collection, _, err := s.backend.Ledger.CancelCollection(r.Context(), id, session.Operator.Name)
	if err != nil {
		writeLedgerError(w, err, "collection")
		return
	}
	writeJSON(w, http.StatusOK, shownCollection(collection))
}
