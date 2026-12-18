package api

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
)

const linkInvalidMessage = "This sign-in link is invalid, expired, or already used. Ask the kit owner to run fartex operator link <operator-id> for your operator. The original kit operator can also use fartex login-link."

func (s *Server) registerRoutes() {
	rt := &s.routes
	// Public routes. Only login also needs the request header.
	rt.add("GET", "/healthz", true, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	rt.add("GET", "/readyz", true, s.ready)
	rt.add("GET", "/api/v1/status", true, s.status)
	rt.add("POST", "/api/v1/session/login", true, s.login)

	// Everything else needs a session.
	s.registerBriefRoutes()
	s.registerContainmentRoutes()
	s.registerAttentionRoutes()
	rt.add("GET", "/api/v1/session", false, s.getSession)
	rt.add("POST", "/api/v1/session/logout", false, s.logout)

	rt.add("GET", "/api/v1/cases", false, s.listCases)
	rt.add("POST", "/api/v1/cases", false, s.createCase)
	rt.add("GET", "/api/v1/cases/{id}", false, s.getCase)
	rt.add("GET", "/api/v1/cases/{id}/evidence", false, s.listEvidence)
	rt.add("POST", "/api/v1/cases/{id}/evidence", false, s.uploadEvidence)
	rt.add("GET", "/api/v1/cases/{id}/findings", false, s.listFindings)
	rt.add("GET", "/api/v1/cases/{id}/events", false, s.streamEvents)
	rt.add("GET", "/api/v1/cases/{id}/event-records", false, s.searchEventRecords)
	rt.add("GET", "/api/v1/cases/{id}/event-records/{event}", false, s.getEventRecord)
	rt.add("GET", "/api/v1/cases/{id}/event-records.csv", false, s.exportEventRecords)
	rt.add("GET", "/api/v1/cases/{id}/analysis-progress", false, s.getAnalysisProgress)
	rt.add("GET", "/api/v1/cases/{id}/analysis-policy", false, s.analysisPolicy)
	rt.add("PUT", "/api/v1/cases/{id}/analysis-policy", false, s.analysisPolicy)
	rt.add("POST", "/api/v1/cases/{id}/analysis-policy/backfill", false, s.analysisPolicy)
	rt.add("GET", "/api/v1/cases/{id}/analysis-detections", false, s.getAnalysisDetections)
	rt.add("GET", "/api/v1/evidence/{id}", false, s.getEvidence)
	rt.add("GET", "/api/v1/evidence/{id}/custody", false, s.getCustody)
	rt.add("GET", "/api/v1/evidence/{id}/content", false, s.getEvidenceContent)
	rt.add("GET", "/api/v1/findings/{id}", false, s.getFinding)
	rt.add("GET", "/api/v1/findings/{id}/occurrences", false, s.listOccurrences)
	rt.add("GET", "/api/v1/entities/{id}", false, s.getEntity)
	rt.add("GET", "/api/v1/cases/{id}/timeline", false, s.getTimeline)
	rt.add("GET", "/api/v1/cases/{id}/graph", false, s.getGraph)
	rt.add("GET", "/api/v1/cases/{id}/graph/projection", false, s.graphRoute(s.getGraphProjection))
	rt.add("GET", "/api/v1/cases/{id}/graph/replay", false, s.graphRoute(s.getGraphReplay))
	rt.add("GET", "/api/v1/cases/{id}/graph/changes", false, s.graphRoute(s.getGraphChanges))
	rt.add("GET", "/api/v1/cases/{id}/graph/assertions/{assertion}", false, s.graphRoute(s.getGraphAssertion))
	rt.add("POST", "/api/v1/cases/{id}/graph/merges", false, s.graphRoute(s.mergeGraphEntities))
	rt.add("POST", "/api/v1/cases/{id}/graph/merges/{merge}/reverse", false, s.graphRoute(s.reverseGraphMerge))
	rt.add("GET", "/api/v1/cases/{id}/detection", false, s.getDetection)
	rt.add("POST", "/api/v1/evidence/{id}/analyse", false, s.analyseEvidence)
	rt.add("GET", "/api/v1/endpoints", false, s.listEndpoints)
	rt.add("GET", "/api/v1/collection-profiles", false, s.listProfiles)
	rt.add("GET", "/api/v1/cases/{id}/collections", false, s.listCollections)
	rt.add("POST", "/api/v1/cases/{id}/collections", false, s.createCollection)
	rt.add("POST", "/api/v1/collections/{id}/cancel", false, s.cancelCollection)
	rt.add("POST", "/api/v1/cases/{id}/collection-registration", false, s.registerReachCase)
	rt.add("GET", "/api/v1/cases/{id}/collection-targets", false, s.listReachTargets)
	rt.add("POST", "/api/v1/cases/{id}/collection-targets", false, s.registerReachTarget)
	rt.add("POST", "/api/v1/cases/{id}/collection-memberships", false, s.grantReachMembership)
	rt.add("GET", "/api/v1/cases/{id}/reach-requests", false, s.listReachRequests)
	rt.add("POST", "/api/v1/cases/{id}/reach-requests", false, s.createReachRequest)
	rt.add("POST", "/api/v1/cases/{id}/staged-imports", false, s.stageImport)
	rt.add("GET", "/api/v1/cases/{id}/brokered-evidence/{evidence}/content", false, s.getBrokeredContent)
	rt.add("POST", "/api/v1/cases/{id}/reach-requests/{request}/approve", false, s.decideReachRequest("approve"))
	rt.add("POST", "/api/v1/cases/{id}/reach-requests/{request}/deny", false, s.decideReachRequest("deny"))
	rt.add("POST", "/api/v1/cases/{id}/reach-requests/{request}/revoke", false, s.decideReachRequest("revoke"))
	rt.add("GET", "/api/v1/model", false, s.getModel)
	rt.add("POST", "/api/v1/cases/{id}/investigations", false, s.startInvestigation)
	rt.add("GET", "/api/v1/cases/{id}/investigations", false, s.listInvestigations)
	rt.add("GET", "/api/v1/cases/{id}/agent-roster", false, s.listAgentRoster)
	rt.add("GET", "/api/v1/investigations/{id}", false, s.getInvestigation)
	rt.add("POST", "/api/v1/investigations/{id}/stop", false, s.stopInvestigation)
	rt.add("POST", "/api/v1/investigations/{id}/redirect", false, s.redirectInvestigation)
	rt.add("GET", "/api/v1/cases/{id}/notes", false, s.listInvestigationNotes)
}

func (s *Server) sessionCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     auth.CookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	}
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.backend.Auth == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "Sign-in is not available yet. Try again shortly.")
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", `Send a JSON body like {"token": "<token from the sign-in link>"}.`)
		return
	}
	sessionToken, _, err := s.backend.Auth.Login(r.Context(), body.Token)
	switch {
	case errors.Is(err, auth.ErrLinkInvalid):
		writeError(w, http.StatusUnauthorized, "link_invalid", linkInvalidMessage)
		return
	case err != nil:
		log.Printf("sign-in failed: %v", err)
		writeError(w, http.StatusInternalServerError, "internal", "Sign-in failed. Check that the database is running and try again.")
		return
	}
	http.SetCookie(w, s.sessionCookie(sessionToken, int(auth.SessionTTL/time.Second)))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	session := sessionFrom(r.Context())
	operator := session.Operator
	writeJSON(w, http.StatusOK, map[string]any{
		"operator": map[string]any{
			"id": operator.ID, "name": operator.Name,
			"investigator": operator.Investigator, "approver": operator.Approver, "admin": operator.Admin,
		},
		"expires_at": session.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(auth.CookieName); err == nil {
		if err := s.backend.Auth.Logout(r.Context(), cookie.Value); err != nil {
			log.Printf("sign-out failed: %v", err)
			writeError(w, http.StatusInternalServerError, "internal", "Sign-out failed. Try again.")
			return
		}
	}
	http.SetCookie(w, s.sessionCookie("", -1))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
