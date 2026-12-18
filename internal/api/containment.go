package api

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/auth"
	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

// ContainmentAuthority exposes only guarded decisions. The API has no
// admission, transport, observer or executor capability.
type ContainmentAuthority interface {
	RegisterContainmentTarget(context.Context, string, c.Actor, ledger.ContainmentTargetRegistration) (c.TargetRef, error)
	SetContainmentDelegation(context.Context, string, c.Actor, ledger.ContainmentDelegationChange) error
	ProposeContainment(context.Context, string, c.Actor, c.ProposalInput) (c.View, error)
	AdoptContainment(context.Context, string, c.Actor, c.DecisionInput) (c.View, error)
	PrepareContainment(context.Context, string, string, c.Actor, c.ObservedState) (c.Preview, error)
	DecideContainment(context.Context, string, c.Actor, c.DecisionInput, ledger.ContainmentSigner) (c.View, error)
	RequestContainmentRecovery(context.Context, string, string, c.Actor, string) (c.View, error)
}

func (s *Server) registerContainmentRoutes() {
	const base = "/api/v1/cases/{id}/containment"
	rt := &s.routes
	rt.add("GET", base, false, s.listContainment)
	rt.add("POST", base, false, s.createContainment)
	rt.add("GET", base+"/targets", false, s.listContainmentChoices)
	rt.add("POST", base+"/targets", false, s.registerContainmentTarget)
	rt.add("POST", base+"/delegations", false, s.changeContainmentDelegation)
	rt.add("POST", base+"/{request}/adopt", false, s.adoptContainment)
	rt.add("POST", base+"/{request}/preview", false, s.previewContainment)
	rt.add("POST", base+"/{request}/decision", false, s.decideContainment)
	rt.add("POST", base+"/{request}/recover", false, s.recoverContainment)
	rt.add("GET", base+"/{operation}/history", false, s.containmentHistory)
	rt.add("POST", "/api/v1/containment/stop", false, s.stopContainment)
}

type containmentCall struct {
	context.Context
	db            *ledger.DB
	actor         c.Actor
	caseID, scope string
	mode          string
}

func (s *Server) containmentCall(w http.ResponseWriter, r *http.Request, mode string) (containmentCall, bool) {
	var call containmentCall
	if !s.ledgerReady(w) {
		return call, false
	}
	cookie, err := r.Cookie(auth.CookieName)
	if err != nil {
		writeNotFound(w, "case")
		return call, false
	}
	id := r.PathValue("id")
	if mode != "stop" && !ledger.ValidID(id) {
		writeNotFound(w, "case")
		return call, false
	}
	ctx := ledger.WithContainmentSession(r.Context(), cookie.Value)
	op := sessionFrom(ctx).Operator.ID
	db := s.backend.Ledger
	actor, scope, err := db.ContainmentActor(ctx, id, op, mode == "admin")
	if err != nil {
		if r.Method == "POST" && id != "" && errors.Is(err, ledger.ErrNotFound) {
			_ = db.RecordContainmentRefusal(ctx, id, op)
		}
		containmentFailure(w, "scope", err)
		return call, false
	}
	if r.Method == "POST" && mode != "stop" && s.backend.ContainmentAuthority == nil {
		containmentUnavailable(w, mode, "missing_authority")
		return call, false
	}
	return containmentCall{ledger.WithContainmentAccess(ctx, scope, nil), db, actor, id, scope, mode}, true
}

// Operation and category are fixed server labels. Never log a request,
// provider error, database diagnostic or signed material here.
func containmentUnavailable(w http.ResponseWriter, operation, category string) {
	log.Printf("containment_unavailable operation=%s category=%s", operation, category)
	writeError(w, http.StatusServiceUnavailable, "unavailable", "Containment authority is unavailable.")
}
func containmentFailure(w http.ResponseWriter, operation string, err error) {
	switch {
	case errors.Is(err, ledger.ErrNotFound):
		writeNotFound(w, "case")
	case errors.Is(err, reach.ErrContainmentDenied), errors.Is(err, ledger.ErrContainmentConflict), errors.Is(err, ledger.ErrContainmentBusy):
		writeError(w, http.StatusConflict, "containment_conflict", "Refresh containment and review the current request before trying again.")
	case errors.Is(err, context.Canceled):
		containmentUnavailable(w, operation, "cancelled")
	case errors.Is(err, context.DeadlineExceeded):
		containmentUnavailable(w, operation, "timeout")
	default:
		containmentUnavailable(w, operation, "backend")
	}
}
func (x containmentCall) reply(w http.ResponseWriter, status int, body any, err error) {
	if err != nil {
		containmentFailure(w, x.mode, err)
		return
	}
	data, err := json.Marshal(body)
	if err != nil {
		containmentUnavailable(w, x.mode, "encoding")
		return
	}
	// The authority checked a mutation under lock. A later revocation must
	// not turn its committed result into an apparent failure.
	if x.mode == "read" {
		current, err := x.db.ContainmentScope(x.Context, x.caseID, x.actor.OperatorID)
		if err != nil {
			containmentFailure(w, "scope_recheck", err)
			return
		}
		if current != x.scope {
			writeNotFound(w, "case")
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if status != http.StatusNoContent {
		_, _ = w.Write(data)
	}
}

// Only lower-case command keys, two object levels and no nulls.
func containmentObject(d *json.Decoder, depth int) bool {
	if depth > 1 {
		return false
	}
	keys := map[string]bool{}
	for d.More() {
		k, err := d.Token()
		name, ok := k.(string)
		if err != nil || !ok || keys[name] {
			return false
		}
		// encoding/json folds some non-ASCII letters onto ASCII field names.
		for _, ch := range name {
			if ch >= utf8.RuneSelf || ch >= 'A' && ch <= 'Z' {
				return false
			}
		}
		keys[name] = true
		v, err := d.Token()
		if err != nil || v == nil {
			return false
		}
		switch v {
		case json.Delim('{'):
			if !containmentObject(d, depth+1) {
				return false
			}
		case json.Delim('['):
			for i := 0; d.More(); i++ {
				entry, err := d.Token()
				if _, ok := entry.(string); err != nil || !ok || i >= 64 {
					return false
				}
			}
			if end, err := d.Token(); err != nil || end != json.Delim(']') {
				return false
			}
		}
	}
	end, err := d.Token()
	return err == nil && end == json.Delim('}')
}
func containmentBody(w http.ResponseWriter, r *http.Request, out any) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	b, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
	if err != nil || media != "application/json" || readErr != nil || !utf8.Valid(b) || r.URL.RawQuery != "" {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(b))
	if start, err := d.Token(); err != nil || start != json.Delim('{') || !containmentObject(d, 0) {
		return false
	}
	if _, err = d.Token(); err != io.EOF {
		return false
	}
	d = json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	return d.Decode(out) == nil
}

// Select links separately from the signed inputs so hiding a reference
// cannot change a proposal, preview digest or operation ID.
func (x containmentCall) visibleEvidence(rows []c.View) (map[string]bool, error) {
	var ids []string
	for _, row := range rows {
		for _, refs := range [][]string{row.Preview.Input.Proposal.EvidenceIDs, row.Verdict.EvidenceIDs} {
			for _, id := range refs {
				if ledger.ValidID(id) {
					ids = append(ids, id)
				}
			}
		}
	}
	return x.db.ReachEvidenceVisible(x.Context, x.caseID, ids)
}

func (x containmentCall) replyMutation(w http.ResponseWriter, status int, v c.View, err error) {
	if err != nil {
		containmentFailure(w, x.mode, err)
		return
	}
	visible, err := x.visibleEvidence([]c.View{v})
	if err != nil {
		// Preserve the committed command and withhold every link.
		log.Printf("containment_evidence_unavailable operation=%s category=lookup", x.mode)
		visible = nil
	}
	x.reply(w, status, containmentDisplay(v, visible), nil)
}

// Never serialize a ledger preview, identity, signed grant or raw receipt.
func containmentDisplay(v c.View, visible map[string]bool) map[string]any {
	links := func(ids []string) []string {
		out := make([]string, 0, len(ids))
		for _, id := range ids {
			if visible[id] {
				out = append(out, id)
			}
		}
		return out
	}
	p := v.Preview.Input
	out := map[string]any{"request_id": p.RequestID, "requester_id": p.RequesterID, "revision": p.Revision,
		"state": v.State, "target": p.Proposal.Target, "definition": p.Proposal.Definition, "reason": p.Proposal.Reason,
		"evidence_ids": links(p.Proposal.EvidenceIDs), "decisions": v.Decisions, "can_recover": v.CanRecover}
	if parent := p.Proposal.ParentOperationID; parent != "" {
		out["parent_operation_id"] = parent
	}
	if !p.ApprovalExpiresAt.IsZero() {
		if digest, err := v.Preview.Digest(); err == nil {
			out["digest"] = hex.EncodeToString(digest[:])
			if v.State == "approved" || v.Verdict.State != "" || v.State == "dispatched" || v.State == "acknowledged" || v.State == "verifying" {
				out["operation_id"] = c.OperationID(digest)
			}
		}
		d := v.Preview.Definition
		out["preview"] = map[string]any{"before": d.Before, "after": d.After, "effect": d.Effect, "disruption": d.Disruption,
			"dependencies": d.Dependencies, "dependency_ids": p.Observed.DependencyIDs, "exception_ids": p.Observed.ExceptionIDs,
			"blast_radius": d.BlastRadius, "survivals": d.Survivals, "verification": d.Verification, "recovery": d.RecoveryConditions,
			"path_id": p.Observed.PathID, "observed_at": p.Observed.ObservedAt, "authority_revision": p.AuthorityRevision,
			"expires_at": p.ApprovalExpiresAt, "policy_digest": hex.EncodeToString(p.PolicyDigest[:])}
	} else if digest, err := c.ProposalDigest(p); err == nil {
		out["digest"] = hex.EncodeToString(digest[:])
	}
	if z := v.Verdict; z.State != "" {
		out["verdict"] = map[string]any{"state": z.State, "contained": z.Contained, "verified_recovery": z.VerifiedRecovery,
			"path_id": z.PathID, "source_time": z.SourceTime, "observed_at": z.ObservedAt, "fresh_until": z.FreshUntil,
			"gaps": z.Gaps, "coverage": z.Coverage, "effect": z.Effect, "residual_access": z.ResidualAccess, "evidence_ids": links(z.EvidenceIDs),
			"issuer": z.Issuer, "relying_services": z.RelyingServices, "reconciliation": z.Reconciliation}
	}
	return out
}

func (s *Server) listContainment(w http.ResponseWriter, r *http.Request) {
	s.containmentPage(w, r, false)
}
func (s *Server) listContainmentChoices(w http.ResponseWriter, r *http.Request) {
	s.containmentPage(w, r, true)
}
func (s *Server) containmentPage(w http.ResponseWriter, r *http.Request, choices bool) {
	x, ok := s.containmentCall(w, r, "read")
	if !ok {
		return
	}
	q, valid := graphParams(r, "after", "limit")
	n := 25
	if q.Has("limit") {
		n, _ = strconv.Atoi(q.Get("limit"))
	}
	if !valid || n < 1 || n > 100 || q.Has("after") && (q.Get("after") == "" || len(q.Get("after")) > 512) {
		badRequest(w, "Check the page size and cursor.")
		return
	}
	var after *ledger.ContainmentCursor
	if q.Has("after") {
		value := ledger.ContainmentCursor(q.Get("after"))
		after = &value
	}
	if choices {
		rows, next, err := x.db.ContainmentChoices(x.Context, x.caseID, x.actor.OperatorID, after, n)
		x.reply(w, 200, map[string]any{"targets": rows, "next": next}, err)
		return
	}
	rows, next, err := x.db.ContainmentViews(x.Context, x.caseID, x.actor.OperatorID, after, n)
	if err != nil {
		containmentFailure(w, "list", err)
		return
	}
	visible, err := x.visibleEvidence(rows)
	if err != nil {
		containmentUnavailable(w, "list", "evidence")
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, containmentDisplay(row, visible))
	}
	x.reply(w, 200, map[string]any{"requests": items, "next": next}, nil)
}
func (s *Server) containmentHistory(w http.ResponseWriter, r *http.Request) {
	x, ok := s.containmentCall(w, r, "read")
	if !ok {
		return
	}
	rows, err := x.db.ContainmentHistory(x.Context, x.caseID, r.PathValue("operation"), x.actor.OperatorID)
	history := make([]map[string]any, 0, len(rows))
	for _, h := range rows {
		history = append(history, map[string]any{"at": h.At, "event": h.Event, "actor": h.Actor, "role": h.Role, "outcome": h.Outcome,
			"request_id": h.RequestID, "operation_id": h.OperationID, "parent_operation_id": h.ParentOperationID, "revision": h.Revision,
			"target_revision": h.TargetRevision, "authority_revision": h.AuthorityRevision, "digest": h.Digest, "policy_digest": h.PolicyDigest,
			"evidence_ids": h.EvidenceIDs, "reconciliation": h.Reconciliation})
	}
	x.reply(w, 200, map[string]any{"events": history}, err)
}

func (s *Server) registerContainmentTarget(w http.ResponseWriter, r *http.Request) {
	x, ok := s.containmentCall(w, r, "admin")
	if !ok {
		return
	}
	var in struct {
		Receipt    string          `json:"receipt_id"`
		Target     c.TargetRef     `json:"target"`
		Definition c.DefinitionRef `json:"definition"`
		Revision   *int64          `json:"expected_revision"`
	}
	if !containmentBody(w, r, &in) || in.Revision == nil || *in.Revision < 0 || !ledger.ValidID(in.Receipt) {
		badRequest(w, "Check the target registration.")
		return
	}
	target, err := s.backend.ContainmentAuthority.RegisterContainmentTarget(x.Context, x.caseID, x.actor,
		ledger.ContainmentTargetRegistration{ReceiptID: in.Receipt, Target: in.Target, Definition: in.Definition, ExpectedRevision: *in.Revision})
	x.reply(w, 201, target, err)
}
func (s *Server) changeContainmentDelegation(w http.ResponseWriter, r *http.Request) {
	x, ok := s.containmentCall(w, r, "admin")
	if !ok {
		return
	}
	var in struct {
		Operator   string          `json:"operator_id"`
		Target     string          `json:"target_id"`
		Class      string          `json:"class"`
		Right      string          `json:"right"`
		Definition c.DefinitionRef `json:"definition"`
		Revision   *int64          `json:"expected_revision"`
		Expires    *time.Time      `json:"expires_at"`
	}
	if !containmentBody(w, r, &in) || in.Revision == nil || *in.Revision < 0 || in.Expires == nil || !ledger.ValidID(in.Operator) || !briefOpaque.MatchString(in.Target) || !briefOpaque.MatchString(in.Class) {
		badRequest(w, "Check the delegation.")
		return
	}
	err := s.backend.ContainmentAuthority.SetContainmentDelegation(x.Context, x.caseID, x.actor, ledger.ContainmentDelegationChange{
		OperatorID: in.Operator, TargetID: in.Target, Class: in.Class, Right: in.Right, Definition: in.Definition, ExpectedRevision: *in.Revision, ExpiresAt: in.Expires.UTC()})
	x.reply(w, 204, nil, err)
}
func (s *Server) createContainment(w http.ResponseWriter, r *http.Request) {
	x, ok := s.containmentCall(w, r, "write")
	if !ok {
		return
	}
	var in c.ProposalInput
	if !containmentBody(w, r, &in) || in.Definition.Direction != c.Apply {
		badRequest(w, "Check the containment proposal.")
		return
	}
	if err := x.db.CanProposeContainment(x.Context, x.caseID, x.actor.OperatorID, in); err != nil {
		if errors.Is(err, ledger.ErrNotFound) {
			_ = x.db.RecordContainmentRefusal(x.Context, x.caseID, x.actor.OperatorID)
		}
		containmentFailure(w, "proposal", err)
		return
	}
	v, err := s.backend.ContainmentAuthority.ProposeContainment(x.Context, x.caseID, x.actor, in)
	x.replyMutation(w, 201, v, err)
}

func (s *Server) adoptContainment(w http.ResponseWriter, r *http.Request) {
	s.containmentTransition(w, r, "adopt")
}
func (s *Server) previewContainment(w http.ResponseWriter, r *http.Request) {
	s.containmentTransition(w, r, "preview")
}
func (s *Server) decideContainment(w http.ResponseWriter, r *http.Request) {
	s.containmentTransition(w, r, "decision")
}
func (s *Server) recoverContainment(w http.ResponseWriter, r *http.Request) {
	s.containmentTransition(w, r, "recover")
}
func (s *Server) containmentTransition(w http.ResponseWriter, r *http.Request, mode string) {
	x, ok := s.containmentCall(w, r, mode)
	if !ok {
		return
	}
	id := r.PathValue("request")
	state, op, rights, err := x.db.ContainmentRequest(x.Context, x.caseID, id, x.actor.OperatorID)
	deny := func() {
		_ = x.db.RecordContainmentRefusal(x.Context, x.caseID, x.actor.OperatorID)
		writeNotFound(w, "case")
	}
	if err != nil {
		if errors.Is(err, ledger.ErrNotFound) {
			deny()
		} else {
			containmentFailure(w, "request", err)
		}
		return
	}
	authority := s.backend.ContainmentAuthority
	if mode == "recover" {
		if !slices.Contains(rights, "recover") || op == "" {
			deny()
			return
		}
		var body struct {
			ClearanceID string `json:"clearance_id"`
		}
		if !containmentBody(w, r, &body) || !ledger.ValidID(body.ClearanceID) {
			badRequest(w, "Supply an owner clearance ID.")
			return
		}
		v, err := authority.RequestContainmentRecovery(x.Context, x.caseID, op, x.actor, body.ClearanceID)
		x.replyMutation(w, 201, v, err)
		return
	}
	var body struct {
		Kind     c.DecisionKind `json:"kind,omitempty"`
		Revision int64          `json:"revision"`
		Digest   string         `json:"digest"`
	}
	if !containmentBody(w, r, &body) || body.Revision < 1 || !briefDigest.MatchString(body.Digest) ||
		mode != "decision" && body.Kind != "" || mode == "decision" && (body.Kind != c.Approve && body.Kind != c.Refuse && body.Kind != c.Cancel) {
		badRequest(w, "Supply the exact revision and digest for this action.")
		return
	}
	raw, _ := hex.DecodeString(body.Digest)
	in := c.DecisionInput{RequestID: id, Revision: body.Revision, Digest: [32]byte(raw), Kind: body.Kind}
	request, approve := slices.Contains(rights, "request"), slices.Contains(rights, "approve")
	if mode != "decision" && !request || mode == "decision" && !approve && !(in.Kind == c.Cancel && request) {
		deny()
		return
	}
	var v c.View
	switch mode {
	case "adopt":
		in.Kind = c.Adopt
		v, err = authority.AdoptContainment(x.Context, x.caseID, x.actor, in)
	case "preview":
		v.Preview, err = authority.PrepareContainment(ledger.WithContainmentAccess(x.Context, x.scope, &in), x.caseID, id, x.actor, state)
		v.State = "awaiting_approval"
	case "decision":
		if in.Kind == c.Approve && s.backend.ContainmentSigner == nil {
			containmentUnavailable(w, "decision", "missing_signer")
			return
		}
		v, err = authority.DecideContainment(x.Context, x.caseID, x.actor, in, s.backend.ContainmentSigner)
	}
	x.replyMutation(w, 200, v, err)
}

func (s *Server) stopContainment(w http.ResponseWriter, r *http.Request) {
	x, ok := s.containmentCall(w, r, "stop")
	if !ok {
		return
	}
	var body struct {
		Generation int64       `json:"expected_generation"`
		Phase      c.StopPhase `json:"phase"`
		Proposal   string      `json:"proposal_id,omitempty"`
	}
	if !containmentBody(w, r, &body) || body.Generation <= 0 {
		badRequest(w, "Supply the switch phase and current generation.")
		return
	}
	switch body.Phase {
	case c.Stop, c.ProposeRearm, c.Rearm, c.ProposeAuditRepair, c.AuditRepair:
	default:
		badRequest(w, "Supply the switch phase and current generation.")
		return
	}
	state, err := x.db.SetContainmentStop(x.Context, x.actor, c.StopDecision{ExpectedGeneration: body.Generation, Phase: body.Phase, ProposalID: body.Proposal})
	x.reply(w, 200, map[string]any{"active": state.Active, "generation": state.Generation, "phase": state.Phase, "proposal_id": state.ProposalID}, err)
}
