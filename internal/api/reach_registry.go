package api

import (
	"errors"
	"net/http"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

func (s *Server) registerReachCase(w http.ResponseWriter, r *http.Request) {
	caseID, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	if _, ok := decodeReachBody[struct{}](w, r, true); !ok {
		badRequest(w, "Send an empty body or an empty JSON object.")
		return
	}
	actor := sessionFrom(r.Context()).Operator.ID
	writeReachRegistryResult(w, s.backend.Ledger.RegisterReachCase(r.Context(), caseID, actor))
}

type reachTargetRegistration struct {
	Authority          *reach.Authority `json:"authority"`
	EnrolledEndpointID string           `json:"enrolled_endpoint_id"`
}

func (s *Server) registerReachTarget(w http.ResponseWriter, r *http.Request) {
	caseID, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	body, ok := decodeReachBody[reachTargetRegistration](w, r, false)
	if !ok || body.Authority == nil || (body.EnrolledEndpointID != "" && !ledger.ValidID(body.EnrolledEndpointID)) {
		badRequest(w, "Send the authority record and an enrolled endpoint UUID if the target maps to an enrolled endpoint.")
		return
	}
	scope := body.Authority.Scope
	if !reachUTCTime(scope.WindowStart) || !reachUTCTime(scope.WindowEnd) || !reachUTCTime(scope.ExpiresAt) {
		badRequest(w, "Use UTC timestamps with up to six fractional digits for the authority window and expiry.")
		return
	}
	actor := sessionFrom(r.Context()).Operator.ID
	writeReachRegistryResult(w, s.backend.Ledger.RegisterReachTarget(r.Context(), caseID, actor, *body.Authority, body.EnrolledEndpointID))
}

type reachMembershipGrant struct {
	OperatorID string `json:"operator_id"`
	TargetID   string `json:"target_id"`
	ProfileID  string `json:"profile_id"`
	Right      string `json:"right"`
}

func (s *Server) grantReachMembership(w http.ResponseWriter, r *http.Request) {
	caseID, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	body, ok := decodeReachBody[reachMembershipGrant](w, r, false)
	if !ok || !ledger.ValidID(body.OperatorID) || body.TargetID == "" || body.ProfileID == "" ||
		(body.Right != "request" && body.Right != "approve") {
		badRequest(w, "Send an operator UUID, a target ID, a profile ID, and a right of request or approve.")
		return
	}
	actor := sessionFrom(r.Context()).Operator.ID
	writeReachRegistryResult(w, s.backend.Ledger.GrantReachMembership(r.Context(), caseID, actor, body.OperatorID, body.TargetID, body.ProfileID, body.Right))
}

func writeReachRegistryResult(w http.ResponseWriter, err error) {
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, ledger.ErrReachAdminRequired), errors.Is(err, reach.ErrDenied):
		writeError(w, http.StatusForbidden, "reach_admin_required", "This change requires a collection admin. Ask the kit owner or another collection admin.")
	case errors.Is(err, ledger.ErrReachCaseUnregistered):
		writeError(w, http.StatusConflict, "reach_case_unregistered", "Register this case for collection before registering targets or granting memberships.")
	case errors.Is(err, ledger.ErrReachAuthorityInvalid):
		badRequest(w, "Send a verified authority record for the case with a source, profile, operation, owner, proof, credential binding, UTC window, expiry, retention and limits.")
	case errors.Is(err, ledger.ErrReachTargetUnregistered):
		writeError(w, http.StatusNotFound, "reach_target_unregistered", "Register this target and profile in the same case before granting membership.")
	case errors.Is(err, ledger.ErrReachOperatorIneligible):
		writeError(w, http.StatusForbidden, "reach_operator_ineligible", "Choose an active operator with the investigator role for request membership or the approver role for approve membership.")
	case errors.Is(err, ledger.ErrReachSelfGrant):
		writeError(w, http.StatusForbidden, "reach_self_grant", "A different collection admin must grant the second right on this target. You can grant approve membership to a separate approver.")
	case errors.Is(err, ledger.ErrReachCaseClosed):
		writeError(w, http.StatusConflict, "reach_case_closed", "This case is closed. Collection registration requires an open case.")
	case errors.Is(err, ledger.ErrReachRegistryConflict):
		writeError(w, http.StatusConflict, "reach_registry_conflict", "This collection registration conflicts with an existing registration.")
	case errors.Is(err, ledger.ErrReachAuthorityExpired):
		writeError(w, http.StatusBadRequest, "reach_authority_expired", "This collection authority has expired. Use a current authority record with a future expiry.")
	case errors.Is(err, ledger.ErrNotFound):
		writeNotFound(w, "case or enrolled endpoint")
	default:
		writeError(w, http.StatusInternalServerError, "internal", "Fartex could not update the collection registry. Try again shortly.")
	}
}
