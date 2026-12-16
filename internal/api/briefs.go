package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/oguzhanf/fartex/internal/briefs"
	"github.com/oguzhanf/fartex/internal/ledger"
)

func (s *Server) registerBriefRoutes() {
	const root = "/api/v1/cases/{id}/briefs"
	add := func(method, path, action string, h http.HandlerFunc) {
		s.routes.add(method, root+path, false, func(w http.ResponseWriter, r *http.Request) {
			c, actor := briefScope(r)
			if s.backend.Ledger == nil || s.backend.BriefLane == nil || !ledger.ValidID(c) || s.backend.Ledger.AuthorizeBrief(r.Context(), c, actor, action) != nil {
				briefUnavailable(w)
				return
			}
			// Snapshot and history are bounded by the ledger. No arbitrary cursor,
			// page size or actor overrides are part of this command contract.
			if (path != "/citations/{kind}/{ref}" && r.URL.RawQuery != "") || r.Method == http.MethodHead || r.Method == http.MethodGet && r.ContentLength != 0 {
				briefInvalid(w)
				return
			}
			h(w, r.WithContext(ledger.WithBriefAuthorization(r.Context())))
		})
	}
	add("GET", "", "read", s.listBriefs)
	add("GET", "/citations/{kind}/{ref}", "read", s.briefCitation)
	add("POST", "/reviews", "review", s.reviewBriefClaim)
	add("POST", "/judgements", "review", s.recordBriefJudgement)
	add("POST", "/records", "review", s.promoteBriefRecord)
	add("POST", "/previews", "review", s.stageBriefPreview)
	add("POST", "/releases", "approve", s.approveBriefRelease)
	add("GET", "/releases/{release}/files/{format}", "download", s.downloadBrief)
	add("PUT", "/schedules/{schedule}", "review", s.configureBriefSchedule)
	add("POST", "/triggers", "review", s.recordBriefTrigger)
	add("POST", "/deadlines", "review", s.setBriefDeadline)
	add("POST", "/releases/{release}/receipts", "approve", s.recordBriefDelivery)
}

func briefScope(r *http.Request) (string, string) {
	return r.PathValue("id"), sessionFrom(r.Context()).Operator.ID
}
func briefInvalid(w http.ResponseWriter) {
	badRequest(w, "Check the brief request fields and revisions. Only TXT previews are available.")
}
func briefUnavailable(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "not_found", "This brief or revision is unavailable. Reload the case and check your access.")
}

func (s *Server) listBriefs(w http.ResponseWriter, r *http.Request) {
	c, actor := briefScope(r)
	snapshot, err := s.backend.BriefLane.BriefSnapshot(r.Context(), c, actor)
	if err != nil {
		briefUnavailable(w)
		return
	}
	out := briefsView{WorkRevision: snapshot.WorkRevision, Record: snapshot.Record, Claims: []briefClaimView{}, Products: []briefProductView{}, Audiences: []briefAudienceView{}, Previews: []briefPreviewView{}, Releases: []briefReleaseView{}, Schedules: []briefScheduleView{}, Deadlines: []briefDeadlineView{}}
	for _, row := range snapshot.Claims {
		out.Claims = append(out.Claims, showBriefClaim(row.Claim, row.State, snapshot.CanReview, false))
	}
	for _, v := range snapshot.Products {
		out.Products = append(out.Products, showBriefProduct(v))
	}
	for _, a := range snapshot.Audiences {
		out.Audiences = append(out.Audiences, showBriefAudience(a))
	}
	for _, p := range snapshot.Previews {
		out.Previews = append(out.Previews, showBriefPreview(p, actor))
	}
	for _, v := range snapshot.Releases {
		out.Releases = append(out.Releases, showBriefRelease(v, snapshot.Delivery[v.ID]))
	}
	for _, row := range snapshot.Schedules {
		out.Schedules = append(out.Schedules, showBriefSchedule(row))
	}
	if snapshot.CanReview {
		// A failed clock read must not hide independently authorized products.
		if deadlines, err := s.backend.Ledger.ListBriefDeadlines(r.Context(), c, actor); err == nil {
			for _, d := range deadlines[:min(len(deadlines), 256)] {
				out.Deadlines = append(out.Deadlines, showBriefDeadline(d))
			}
		}
	}
	writeJSON(w, 200, out)
}

func (s *Server) briefCitation(w http.ResponseWriter, r *http.Request) {
	c, actor := briefScope(r)
	q, err := url.ParseQuery(r.URL.RawQuery)
	rev, ok := briefRevision(q.Get("revision"))
	ref := briefs.EvidenceRef{Kind: r.PathValue("kind"), ID: r.PathValue("ref"), Revision: rev, Digest: q.Get("digest")}
	if err != nil || len(q) != 2 || len(q["revision"]) != 1 || len(q["digest"]) != 1 || !ok || rev < 1 || !briefOpaque.MatchString(ref.Kind) || !briefOpaque.MatchString(ref.ID) || !briefDigest.MatchString(ref.Digest) {
		briefInvalid(w)
		return
	}
	text, err := s.backend.BriefLane.BriefCitation(r.Context(), c, actor, ref)
	if err != nil {
		briefUnavailable(w)
		return
	}
	writeJSON(w, 200, map[string]string{"text": briefs.DisplayText(text)})
}

// Restore private locators by scoped identity, never from a command body.
func (s *Server) resolveBriefRefs(r *http.Request, refs []briefs.EvidenceRef) bool {
	c, actor := briefScope(r)
	for i, ref := range refs {
		resolved, err := s.backend.BriefLane.ResolveBriefRef(r.Context(), c, actor, ref)
		if err != nil {
			return false
		}
		refs[i] = resolved
	}
	return true
}

func (s *Server) reviewBriefClaim(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ClaimID     string               `json:"claim_id"`
		Work        int64                `json:"expected_work_revision,string"`
		Revision    int64                `json:"expected_claim_revision,string"`
		Action      string               `json:"action"`
		Reason      string               `json:"reason_code"`
		Checked     []briefs.EvidenceRef `json:"checked_support"`
		Replacement *briefDraft          `json:"replacement,omitempty"`
	}
	if !briefBody(w, r, &in) || !ledger.ValidID(in.ClaimID) || (in.Action != "accept" && in.Action != "reject" && in.Action != "edit") || (in.Action == "edit") != (in.Replacement != nil) {
		briefInvalid(w)
		return
	}
	c, actor := briefScope(r)
	cmd := briefs.ReviewCommand{CaseID: c, ClaimID: in.ClaimID, Action: in.Action, ReasonCode: in.Reason, ExpectedWorkRevision: in.Work, ExpectedClaimRevision: in.Revision, CheckedSupport: in.Checked}
	if !s.resolveBriefRefs(r, in.Checked) {
		briefUnavailable(w)
		return
	}
	if d := in.Replacement; d != nil {
		if d.JudgementID != "" || len(d.Support) == 0 || len(d.Support) > 32 || len(d.Contrary) > 32 || len(d.Qualifiers) > 32 {
			briefInvalid(w)
			return
		}
		snapshot, err := s.backend.BriefLane.BriefSnapshot(r.Context(), c, actor)
		if err != nil || !snapshot.CanReview || snapshot.WorkRevision != in.Work || !s.resolveBriefRefs(r, d.Support) || !s.resolveBriefRefs(r, d.Contrary) {
			briefUnavailable(w)
			return
		}
		for _, row := range snapshot.Claims {
			claim := row.Claim
			if claim.ID == in.ClaimID && claim.Revision == in.Revision {
				claim.Text, claim.Certainty, claim.Qualifiers = d.Text, d.Certainty, d.Qualifiers
				claim.Support, claim.Contrary, claim.JudgementID = d.Support, d.Contrary, ""
				cmd.Replacement = &claim
				break
			}
		}
		if cmd.Replacement == nil {
			briefUnavailable(w)
			return
		}
	}
	rev, err := s.backend.Ledger.ReviewBriefClaim(r.Context(), actor, cmd)
	if errors.Is(err, ledger.ErrBriefCertainty) {
		badRequest(w, "The cited support does not justify this certainty. Choose a lower level or add stronger support.")
		return
	}
	if err != nil {
		briefUnavailable(w)
		return
	}
	writeJSON(w, 200, map[string]string{"work_revision": strconv.FormatInt(rev, 10)})
}

func (s *Server) recordBriefJudgement(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ClaimID   string               `json:"claim_id"`
		Work      int64                `json:"expected_work_revision,string"`
		Revision  int64                `json:"claim_revision,string"`
		Rationale string               `json:"rationale"`
		Certainty string               `json:"certainty"`
		Support   []briefs.EvidenceRef `json:"support"`
	}
	if !briefBody(w, r, &in) || !ledger.ValidID(in.ClaimID) || in.Certainty != "judgement" || len(in.Support) == 0 || len(in.Support) > 32 {
		briefInvalid(w)
		return
	}
	c, actor := briefScope(r)
	if !s.resolveBriefRefs(r, in.Support) {
		briefUnavailable(w)
		return
	}
	ref, err := s.backend.Ledger.RecordBriefJudgement(r.Context(), actor, briefs.JudgementInput{CaseID: c, ClaimID: in.ClaimID, ExpectedWorkRevision: in.Work, ClaimRevision: in.Revision, Rationale: in.Rationale, Certainty: in.Certainty, Support: in.Support})
	if err != nil {
		briefUnavailable(w)
		return
	}
	ref.Locator = ""
	writeJSON(w, 200, ref)
}

func (s *Server) promoteBriefRecord(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Work   int64 `json:"expected_work_revision,string"`
		Record int64 `json:"expected_record_revision,string"`
	}
	if !briefBody(w, r, &in) {
		briefInvalid(w)
		return
	}
	c, actor := briefScope(r)
	record, err := s.backend.Ledger.PromoteBriefRecord(r.Context(), actor, briefs.PromoteCommand{CaseID: c, ExpectedWorkRevision: in.Work, ExpectedRecordRevision: in.Record})
	if err != nil {
		briefUnavailable(w)
		return
	}
	writeJSON(w, 200, map[string]briefs.RecordKey{"key": record.Key})
}

func (s *Server) stageBriefPreview(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Record   briefs.RecordKey `json:"record"`
		Kind     briefs.Product   `json:"kind"`
		Audience string           `json:"audience_id"`
		Formats  []string         `json:"formats"`
	}
	c, actor := briefScope(r)
	if !briefBody(w, r, &in) || in.Record.CaseID != c || len(in.Formats) != 1 || in.Formats[0] != "txt" {
		briefInvalid(w)
		return
	}
	switch in.Kind {
	case "executive_briefing", "scheduled_update", "executive_outbrief", "medium_outbrief", "extreme_outbrief":
	default:
		briefInvalid(w)
		return
	}
	p, err := s.backend.BriefLane.StageCaseBrief(r.Context(), actor, in.Record, in.Kind, in.Audience)
	if err != nil {
		briefUnavailable(w)
		return
	}
	writeJSON(w, 200, showBriefPreview(p, actor))
}

func (s *Server) approveBriefRelease(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID      string `json:"preview_id"`
		Version int64  `json:"expected_version,string"`
		Binding string `json:"expected_binding_digest"`
	}
	if !briefBody(w, r, &in) || !ledger.ValidID(in.ID) {
		briefInvalid(w)
		return
	}
	c, actor := briefScope(r)
	issued, err := s.backend.BriefLane.ApproveBriefRelease(r.Context(), actor, briefs.ApproveCommand{CaseID: c, PreviewID: in.ID, ExpectedVersion: in.Version, ExpectedBindingDigest: in.Binding}, s.backend.BriefKey)
	if err != nil {
		briefUnavailable(w)
		return
	}
	snapshot, err := s.backend.BriefLane.BriefSnapshot(r.Context(), c, actor)
	if err != nil {
		briefUnavailable(w)
		return
	}
	// Access can change between commit and response, including on retry.
	// Only return the matching release as visible in the fresh snapshot.
	for _, visible := range snapshot.Releases {
		if visible.ID == issued.ID && visible.Version == issued.Version && visible.BindingDigest == issued.BindingDigest &&
			visible.Version == in.Version && visible.BindingDigest == in.Binding && visible.ApproverID == actor {
			writeJSON(w, 200, showBriefRelease(visible, snapshot.Delivery[visible.ID]))
			return
		}
	}
	briefUnavailable(w)
}
func (s *Server) downloadBrief(w http.ResponseWriter, r *http.Request) {
	c, actor := briefScope(r)
	id, format := r.PathValue("release"), r.PathValue("format")
	if !ledger.ValidID(id) || format != "txt" {
		briefUnavailable(w)
		return
	}
	file, version, err := s.backend.BriefLane.DownloadBrief(r.Context(), c, id, actor, format)
	if err != nil || !file.Intact() || version < 1 {
		briefUnavailable(w)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="brief-%d.txt"`, version))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Brief-Version", strconv.FormatInt(version, 10))
	h.Set("X-Content-Digest", file.Ref.ContentDigest)
	h.Set("X-Byte-Digest", file.Ref.ByteDigest)
	h.Set("Content-Length", strconv.Itoa(len(file.Bytes)))
	_, _ = w.Write(file.Bytes)
}

func (s *Server) configureBriefSchedule(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Revision         int64     `json:"expected_revision,string"`
		Audience         string    `json:"audience_id"`
		AudienceRevision int64     `json:"audience_revision,string"`
		StartsAt         time.Time `json:"starts_at"`
		First            int64     `json:"first_after_seconds"`
		Every            int64     `json:"every_seconds"`
		Enabled          bool      `json:"enabled"`
	}
	id := r.PathValue("schedule")
	const maxSeconds = int64((1<<63 - 1) / time.Second)
	if !briefBody(w, r, &in) || !ledger.ValidID(id) || in.First <= 0 || in.Every <= 0 || in.First > maxSeconds || in.Every > maxSeconds {
		briefInvalid(w)
		return
	}
	c, actor := briefScope(r)
	snapshot, err := s.backend.BriefLane.BriefSnapshot(r.Context(), c, actor)
	if err != nil || !snapshot.CanReview {
		briefUnavailable(w)
		return
	}
	cfg := briefs.Schedule{ID: id, CaseID: c, AudienceID: in.Audience, AudienceRevision: in.AudienceRevision, Revision: in.Revision, StartsAt: in.StartsAt.UTC(), FirstAfter: time.Duration(in.First) * time.Second, Every: time.Duration(in.Every) * time.Second, Enabled: in.Enabled}
	for _, a := range snapshot.Audiences {
		if a.ID == cfg.AudienceID && a.Revision == cfg.AudienceRevision {
			cfg.RecipientIDs = a.RecipientIDs
		}
	}
	if len(cfg.RecipientIDs) == 0 {
		briefUnavailable(w)
		return
	}
	saved, err := s.backend.BriefLane.ConfigureBriefSchedule(r.Context(), actor, cfg)
	if err != nil {
		briefUnavailable(w)
		return
	}
	row := ledger.BriefSchedule{Schedule: saved}
	if saved.Enabled {
		due := saved.StartsAt.Add(saved.FirstAfter)
		row.NextDue = &due
	}
	writeJSON(w, 200, showBriefSchedule(row))
}

func (s *Server) recordBriefTrigger(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind       string             `json:"kind"`
		At         briefs.TimeRange   `json:"at"`
		Basis      briefs.EvidenceRef `json:"basis"`
		Supersedes string             `json:"supersedes_id,omitempty"`
	}
	if !briefBody(w, r, &in) || in.Supersedes != "" && !ledger.ValidID(in.Supersedes) {
		briefInvalid(w)
		return
	}
	c, actor := briefScope(r)
	basis, err := s.backend.BriefLane.ResolveBriefRef(r.Context(), c, actor, in.Basis)
	if err != nil {
		briefUnavailable(w)
		return
	}
	trigger, err := s.backend.Ledger.RecordBriefTrigger(r.Context(), c, actor, briefs.Trigger{Kind: in.Kind, At: in.At, Basis: basis, SupersedesID: in.Supersedes})
	if err != nil {
		briefUnavailable(w)
		return
	}
	trigger.Basis.Locator = ""
	trigger.At = briefTimeRange(trigger.At)
	writeJSON(w, 200, trigger)
}

func (s *Server) setBriefDeadline(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Decision      string         `json:"decision_id"`
		Applicability string         `json:"applicability"`
		Exception     string         `json:"exception_code,omitempty"`
		Rule          briefs.RuleRef `json:"rule"`
		Trigger       string         `json:"trigger_id,omitempty"`
		Supersedes    string         `json:"supersedes_id,omitempty"`
	}
	if !briefBody(w, r, &in) || in.Trigger != "" && !ledger.ValidID(in.Trigger) || in.Supersedes != "" && !ledger.ValidID(in.Supersedes) || in.Applicability != "pending" && in.Applicability != "applies" && in.Applicability != "does_not_apply" {
		briefInvalid(w)
		return
	}
	c, actor := briefScope(r)
	d, err := s.backend.Ledger.SetBriefDeadline(r.Context(), actor, briefs.DeadlineInput{CaseID: c, DecisionID: in.Decision, Applicability: in.Applicability, ExceptionCode: in.Exception, Rule: in.Rule, TriggerID: in.Trigger, SupersedesID: in.Supersedes})
	if err != nil {
		briefUnavailable(w)
		return
	}
	writeJSON(w, 200, showBriefDeadline(d))
}

func (s *Server) recordBriefDelivery(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Recipient string              `json:"recipient_id"`
		Channel   string              `json:"channel"`
		Status    string              `json:"status"`
		Key       string              `json:"idempotency_key"`
		At        time.Time           `json:"at"`
		Basis     *briefs.EvidenceRef `json:"basis,omitempty"`
	}
	id := r.PathValue("release")
	// This fixture can record ambiguity or failure. It has no verified
	// external receipt service and cannot attest confirmed delivery.
	if !briefBody(w, r, &in) || !ledger.ValidID(id) || !ledger.ValidID(in.Recipient) || in.Channel != "portal" || in.Basis != nil || in.Status != "unknown" && in.Status != "failed" || len(in.Key) == 0 || len(in.Key) > 128 {
		briefInvalid(w)
		return
	}
	c, actor := briefScope(r)
	err := s.backend.BriefLane.RecordCaseBriefDelivery(r.Context(), c, actor, briefs.DeliveryReceipt{ReleaseID: id, RecipientID: in.Recipient, Channel: in.Channel, Status: in.Status, IdempotencyKey: in.Key, At: in.At.UTC()})
	if err != nil {
		briefUnavailable(w)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
