package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/oguzhanf/fartex/internal/collector/brokered/importexport"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/procsec"
	"github.com/oguzhanf/fartex/internal/reach"
)

const (
	reachApprovalKeyFile = "FARTEX_REACH_APPROVAL_KEY_FILE"
	reachPolicyRevision  = 1
)

// loadReachApprovalKey uses the same protected-file convention as the API's
// database password. Missing or unreadable material disables approval alone.
func loadReachApprovalKey() []byte {
	path := os.Getenv(reachApprovalKeyFile)
	if path == "" {
		return nil
	}
	secret, err := procsec.LoadSecret(path)
	if err != nil || len(secret) < sha256.Size {
		return nil
	}
	return []byte(secret)
}

type reachTargetView struct {
	TargetID        string       `json:"target_id"`
	TargetRevision  int64        `json:"target_revision"`
	ProfileID       string       `json:"profile_id"`
	ProfileRevision int64        `json:"profile_revision"`
	PolicyRevision  int64        `json:"policy_revision"`
	Operation       string       `json:"operation"`
	Purpose         string       `json:"purpose"`
	Source          string       `json:"source"`
	Boundary        string       `json:"boundary"`
	WindowStart     time.Time    `json:"window_start"`
	WindowEnd       time.Time    `json:"window_end"`
	ExpiresAt       time.Time    `json:"expires_at"`
	Limits          reach.Limits `json:"limits"`
}

func showReachTarget(scope reach.Scope) reachTargetView {
	t := scope.Target
	return reachTargetView{
		TargetID: t.ID, TargetRevision: t.Revision,
		ProfileID: t.ProfileID, ProfileRevision: t.ProfileRevision, PolicyRevision: scope.PolicyRevision,
		Operation: showText(t.Operation), Purpose: showText(t.Purpose), Source: showText(t.Source), Boundary: showText(t.Boundary),
		WindowStart: scope.WindowStart.UTC(), WindowEnd: scope.WindowEnd.UTC(), ExpiresAt: scope.ExpiresAt.UTC(), Limits: scope.Limits,
	}
}

type reachChoiceView struct {
	reachTargetView
	SourceOwner      string `json:"source_owner"`
	ExpectedCoverage string `json:"expected_coverage"`
	RetentionNS      int64  `json:"retention_ns"`
	CanRequest       bool   `json:"can_request"`
	CanApprove       bool   `json:"can_approve"`
}

type reachRequestView struct {
	ID           string                        `json:"id"`
	Revision     int64                         `json:"revision"`
	CaseID       string                        `json:"case_id"`
	RequesterID  string                        `json:"requester_id"`
	RunID        *string                       `json:"run_id"`
	CollectionID *string                       `json:"collection_id"`
	State        string                        `json:"state"`
	At           time.Time                     `json:"at"`
	Scope        reachTargetView               `json:"scope"`
	SourceOwner  string                        `json:"source_owner"`
	Reason       string                        `json:"reason"`
	CanApprove   bool                          `json:"can_approve"`
	CanDeny      bool                          `json:"can_deny"`
	CanRevoke    bool                          `json:"can_revoke"`
	Impact       string                        `json:"impact"`
	StopBehavior string                        `json:"stop_behavior"`
	JobStatus    *string                       `json:"job_status"`
	Outcome      *string                       `json:"outcome"`
	Coverage     *ledger.ReachCoverageView     `json:"coverage"`
	Evidence     []ledger.ReachEvidenceReceipt `json:"evidence"`

	CancellationReason string `json:"cancellation_reason,omitempty"`
}

func showReachRequest(row ledger.ReachRequestView, viewer string) reachRequestView {
	isRequester := viewer == row.Requester.ID
	evidence := row.Evidence
	if evidence == nil {
		evidence = []ledger.ReachEvidenceReceipt{}
	}
	view := reachRequestView{
		ID: row.ID, Revision: row.Revision, CaseID: row.Scope.CaseID, RequesterID: row.Requester.ID,
		RunID: reachString(row.Requester.RunID), CollectionID: reachString(row.CollectionID), State: row.State, At: row.At.UTC(),
		Scope: showReachTarget(row.Scope), SourceOwner: showText(row.SourceOwner), Reason: showText(row.Reason),
		CanApprove: row.CanApprove && !isRequester && row.State == "pending", CanDeny: row.CanApprove && row.State == "pending",
		CanRevoke:    (row.CanApprove || row.CanRequest && isRequester) && row.State == "approved",
		Impact:       "Collection can add source audit entries or load.",
		StopBehavior: "Stopping blocks further reads. An admitted read can still have effects. Preserved evidence remains.",
		JobStatus:    reachString(row.JobStatus), Outcome: reachString(row.OutcomeStatus), Coverage: row.Coverage, Evidence: evidence,
	}
	if row.State == "cancelled" {
		view.CancellationReason = "Cancelled after restore — request again"
	}
	return view
}

func reachString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// checkReachCase leaves existing Kit access in place for cases outside the
// reach registry. Once registered, the operator needs current delegation.
func (s *Server) checkReachCase(w http.ResponseWriter, r *http.Request, caseID, what string) (bool, bool) {
	registered, access, err := s.backend.Ledger.ReachCaseAccess(r.Context(), caseID, sessionFrom(r.Context()).Operator.ID)
	if err != nil {
		writeReachError(w, err)
		return false, false
	}
	if registered && access == "" {
		writeNotFound(w, what)
		return true, false
	}
	return registered, true
}

func (s *Server) reachCase(w http.ResponseWriter, r *http.Request) (string, reach.Actor, bool) {
	caseID, ok := idParam(w, r, "collection case")
	if !ok || !s.ledgerReady(w) {
		return "", reach.Actor{}, false
	}
	if _, ok := s.checkReachCase(w, r, caseID, "collection case"); !ok || !s.caseExists(w, r, caseID, "collection case") {
		return "", reach.Actor{}, false
	}
	return caseID, reach.Actor{ID: sessionFrom(r.Context()).Operator.ID}, true
}

func (s *Server) listReachTargets(w http.ResponseWriter, r *http.Request) {
	caseID, actor, ok := s.reachCase(w, r)
	if !ok {
		return
	}
	choices, err := s.backend.Ledger.ReachTargets(r.Context(), caseID, actor)
	if err != nil {
		writeReachError(w, err)
		return
	}
	items := make([]reachChoiceView, 0, len(choices))
	for _, choice := range choices {
		items = append(items, reachChoiceView{
			reachTargetView: showReachTarget(choice.Authority.Scope), SourceOwner: showText(choice.Authority.Owner),
			ExpectedCoverage: showText(choice.Authority.ExpectedCoverage), RetentionNS: int64(choice.Authority.Retention),
			CanRequest: choice.CanRequest, CanApprove: choice.CanApprove,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) listReachRequests(w http.ResponseWriter, r *http.Request) {
	caseID, actor, ok := s.reachCase(w, r)
	if !ok {
		return
	}
	rows, err := s.backend.Ledger.ReachRequests(r.Context(), caseID, actor.ID)
	if err != nil {
		writeReachError(w, err)
		return
	}
	items := make([]reachRequestView, len(rows))
	for i, row := range rows {
		items[i] = showReachRequest(row, actor.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type reachProposalBody struct {
	TargetID    string    `json:"target_id"`
	ProfileID   string    `json:"profile_id"`
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
	Reason      string    `json:"reason"`
}

func (s *Server) createReachRequest(w http.ResponseWriter, r *http.Request) {
	caseID, actor, ok := s.reachCase(w, r)
	if !ok {
		return
	}
	raw, ok := decodeReachBody[json.RawMessage](w, r, false)
	var keys map[string]json.RawMessage
	if !ok || json.Unmarshal(*raw, &keys) != nil || keys == nil {
		badRequest(w, "Send a collection proposal object.")
		return
	}
	if _, hasStagedID := keys["staged_id"]; hasStagedID {
		decoder := json.NewDecoder(bytes.NewReader(*raw))
		_, _ = decoder.Token()
		key, keyErr := decoder.Token()
		var id *string
		decodeErr := decoder.Decode(&id)
		end, endErr := decoder.Token()
		if keyErr != nil || key != "staged_id" || decodeErr != nil || id == nil || endErr != nil || end != json.Delim('}') {
			badRequest(w, "Send only the staged import ID for a native export.")
			return
		}
		s.proposeStagedImport(w, r, caseID, actor, *id)
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(*raw))
	decoder.DisallowUnknownFields()
	var body reachProposalBody
	if decoder.Decode(&body) != nil || body.TargetID == "" || body.ProfileID == "" || !reachUTCTime(body.WindowStart) ||
		!reachUTCTime(body.WindowEnd) || !body.WindowStart.Before(body.WindowEnd) {
		badRequest(w, "Send a target, profile and ordered UTC window with up to six fractional digits. The reason is optional.")
		return
	}
	if body.ProfileID == importexport.ProfileID {
		writeReachError(w, reach.ErrDenied)
		return
	}
	ctx := r.Context()
	choices, err := s.backend.Ledger.ReachTargets(ctx, caseID, actor)
	if err != nil {
		writeReachError(w, err)
		return
	}
	for _, choice := range choices {
		scope := choice.Authority.Scope
		if !choice.CanRequest || scope.Target.ID != body.TargetID || scope.Target.ProfileID != body.ProfileID {
			continue
		}
		scope.WindowStart, scope.WindowEnd = body.WindowStart.UTC(), body.WindowEnd.UTC()
		request, err := s.reachService().RequestReach(ctx, scope, actor, body.Reason)
		if err != nil {
			writeReachError(w, err)
			return
		}
		response, err := s.backend.Ledger.ReachRequest(ctx, caseID, request.ID, actor.ID)
		if err != nil {
			writeReachError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, showReachRequest(response, actor.ID))
		return
	}
	writeError(w, http.StatusForbidden, "reach_denied", "Requesting collection requires a registered target and request membership for its profile in this case.")
}

func (s *Server) proposeStagedImport(w http.ResponseWriter, r *http.Request, caseID string, actor reach.Actor, id string) {
	if !evidence.ValidHash(id) {
		writeNotFound(w, "staged import")
		return
	}
	ctx := r.Context()
	scope, err := s.backend.Ledger.ResolveImport(ctx, caseID, actor.ID, id)
	if errors.Is(err, ledger.ErrNotFound) {
		if s.backend.ImportStaging != nil && s.backend.Ledger.ImportIsExpired(ctx, caseID, actor.ID, id) {
			_ = s.backend.ImportStaging.remove(id)
		}
		writeNotFound(w, "staged import")
		return
	}
	if err != nil {
		writeReachError(w, err)
		return
	}
	if scope.CaseID != caseID || scope.Target.ID != id || scope.Target.ProfileID != importexport.ProfileID ||
		!s.backend.ImportStaging.contains(id) {
		writeNotFound(w, "staged import")
		return
	}
	request, err := s.reachService().RequestReach(ctx, scope, actor, "")
	if err != nil {
		writeReachError(w, err)
		return
	}
	response, err := s.backend.Ledger.ReachRequest(ctx, caseID, request.ID, actor.ID)
	if err != nil {
		writeReachError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, showReachRequest(response, actor.ID))
}

func reachUTCTime(t time.Time) bool {
	_, offset := t.Zone()
	return !t.IsZero() && offset == 0 && t.Nanosecond()%1000 == 0
}

func decodeReachBody[T any](w http.ResponseWriter, r *http.Request, emptyAllowed bool) (*T, bool) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	var body *T
	if err := decoder.Decode(&body); err != nil {
		if emptyAllowed && errors.Is(err, io.EOF) {
			return new(T), true
		}
		return nil, false
	}
	return body, body != nil && decoder.Decode(new(json.RawMessage)) == io.EOF
}

func (s *Server) decideReachRequest(decision string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caseID, actor, ok := s.reachCase(w, r)
		if !ok {
			return
		}
		requestID := r.PathValue("request")
		if !ledger.ValidID(requestID) {
			writeNotFound(w, "collection request")
			return
		}
		ctx := r.Context()
		preview, err := s.backend.Ledger.ReachRequest(ctx, caseID, requestID, actor.ID)
		if err != nil {
			writeReachError(w, err)
			return
		}
		view := showReachRequest(preview, actor.ID)
		switch decision {
		case "approve":
			body, ok := decodeReachBody[struct {
				Revision int64 `json:"revision"`
			}](w, r, false)
			if !ok || body.Revision <= 0 {
				badRequest(w, "Send the positive revision from the server's collection preview.")
				return
			}
			if body.Revision != preview.Revision || preview.State != "pending" {
				writeStaleReachPreview(w)
				return
			}
			if preview.Requester.ID == actor.ID {
				writeError(w, http.StatusForbidden, "reach_denied", "This collection needs a second person to approve it. Add one with fartex operator add --approver and grant them approve membership for this target.")
				return
			}
			if !view.CanApprove {
				writeError(w, http.StatusForbidden, "reach_denied", "Approving collection requires approve membership for this target and profile. Ask a collection admin to grant it.")
				return
			}
			if len(s.reachApprovalKey) == 0 {
				writeError(w, http.StatusServiceUnavailable, "reach_approval_unavailable", "The collection approval key is unavailable. Ask the kit owner to configure it.")
				return
			}
			if _, err = s.reachService().ApproveReach(ctx, caseID, requestID, body.Revision, actor); errors.Is(err, reach.ErrDenied) {
				writeStaleReachPreview(w)
				return
			}
		case "deny", "revoke":
			if _, ok := decodeReachBody[struct{}](w, r, true); !ok {
				badRequest(w, "Send an empty body or an empty JSON object.")
				return
			}
			err = s.endReachRequest(ctx, caseID, preview, actor, decision)
		}
		if err != nil {
			writeReachError(w, err)
			return
		}
		response, err := s.backend.Ledger.ReachRequest(ctx, caseID, requestID, actor.ID)
		if err != nil {
			writeReachError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, showReachRequest(response, actor.ID))
	}
}

func (s *Server) reachService() *ledger.ReachLedger {
	return ledger.NewReach(s.backend.Ledger, reach.GoPolicy{Revision: reachPolicyRevision}, s.reachApprovalKey)
}

func (s *Server) endReachRequest(ctx context.Context, caseID string, request ledger.ReachRequestView, actor reach.Actor, decision string) error {
	if decision == "deny" {
		return s.reachService().DenyReach(ctx, caseID, request.ID, request.Revision, actor)
	}
	return s.reachService().RevokeReach(ctx, caseID, request.ID, request.Revision, actor)
}

func writeStaleReachPreview(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, "stale_preview", "The collection preview changed, expired, or is no longer pending. Reload the request before deciding.")
}

func writeReachError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, reach.ErrDenied):
		writeError(w, http.StatusForbidden, "reach_denied", "Current collection authority does not allow this action.")
	case errors.Is(err, ledger.ErrNotFound):
		writeNotFound(w, "collection request")
	default:
		writeError(w, http.StatusInternalServerError, "internal", "Fartex could not check the collection ledger. Try again shortly.")
	}
}
