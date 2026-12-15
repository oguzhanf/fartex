package api

import (
	"time"

	"github.com/oguzhanf/fartex/internal/briefs"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// Only these fields cross the portal boundary. In particular the private
// ledger structs carry evidence locators, signing state and artifact bytes.
type briefDraft struct {
	Text        string               `json:"text"`
	Qualifiers  []string             `json:"qualifiers"`
	Certainty   string               `json:"certainty"`
	Support     []briefs.EvidenceRef `json:"support"`
	Contrary    []briefs.EvidenceRef `json:"contrary"`
	JudgementID string               `json:"judgement_id,omitempty"`
}
type briefClaimView struct {
	briefDraft
	ID       string   `json:"id"`
	Revision int64    `json:"revision,string"`
	State    string   `json:"state"`
	Actions  []string `json:"allowed_actions"`
}
type briefSectionView struct {
	Code   string           `json:"code"`
	Claims []briefClaimView `json:"claims"`
}
type briefProductView struct {
	Record           briefs.RecordKey   `json:"record"`
	Kind             briefs.Product     `json:"kind"`
	Cutoff           time.Time          `json:"cutoff"`
	Digest           string             `json:"digest"`
	TemplateRevision string             `json:"template_revision"`
	DraftMode        string             `json:"draft_mode"`
	Sections         []briefSectionView `json:"sections"`
	Update           *briefs.Delta      `json:"update,omitempty"`
}
type briefRecipientView struct {
	ID      string `json:"id"`
	Display string `json:"display"`
}
type briefAudienceView struct {
	ID         string               `json:"id"`
	Revision   int64                `json:"revision,string"`
	Handling   string               `json:"handling"`
	Channel    string               `json:"channel"`
	Recipients []briefRecipientView `json:"recipients"`
}
type briefArtifactView struct {
	Format           string `json:"format"`
	ContentDigest    string `json:"content_digest"`
	ByteDigest       string `json:"byte_digest"`
	RendererRevision string `json:"renderer_revision"`
	Size             int64  `json:"size"`
}
type briefPreviewView struct {
	ID            string              `json:"id"`
	Version       int64               `json:"version,string"`
	BindingDigest string              `json:"binding_digest"`
	ExpiresAt     time.Time           `json:"expires_at"`
	View          briefProductView    `json:"view"`
	Audience      briefAudienceView   `json:"audience"`
	Artifacts     []briefArtifactView `json:"artifacts"`
	CanApprove    bool                `json:"can_approve"`
}
type briefDeliveryView struct {
	RecipientID string `json:"recipient_id"`
	State       string `json:"state"`
}
type briefReleaseView struct {
	ID            string              `json:"id"`
	Version       int64               `json:"version,string"`
	View          briefProductView    `json:"view"`
	Artifacts     []briefArtifactView `json:"artifacts"`
	IssuedAt      time.Time           `json:"issued_at"`
	DecisionID    string              `json:"decision_id"`
	ApproverID    string              `json:"approver_id"`
	ReleasedBy    string              `json:"released_by"`
	BindingDigest string              `json:"binding_digest"`
	Audience      briefAudienceView   `json:"audience"`
	SupersedesID  string              `json:"supersedes_id,omitempty"`
	Delivery      []briefDeliveryView `json:"delivery"`
}
type briefScheduleView struct {
	ID               string     `json:"id"`
	Revision         int64      `json:"revision,string"`
	AudienceID       string     `json:"audience_id"`
	AudienceRevision int64      `json:"audience_revision,string"`
	StartsAt         time.Time  `json:"starts_at"`
	FirstAfter       int64      `json:"first_after_seconds"`
	Every            int64      `json:"every_seconds"`
	Enabled          bool       `json:"enabled"`
	NextDue          *time.Time `json:"next_due_at,omitempty"`
	Missed           int64      `json:"missed_slots"`
}
type briefDeadlineView struct {
	ID               string           `json:"id"`
	Rule             briefs.RuleRef   `json:"rule"`
	TriggerID        string           `json:"trigger_id,omitempty"`
	DecisionID       string           `json:"decision_id"`
	State            string           `json:"state"`
	Reason           string           `json:"reason_code"`
	SupersedesID     string           `json:"supersedes_id,omitempty"`
	Due              briefs.TimeRange `json:"due"`
	DueDate          string           `json:"due_date,omitempty"`
	LatestDueDate    string           `json:"latest_due_date,omitempty"`
	CalendarRevision string           `json:"calendar_revision"`
	TZRevision       string           `json:"tz_revision"`
}
type briefsView struct {
	WorkRevision int64               `json:"work_revision,string"`
	Record       *briefs.RecordKey   `json:"record,omitempty"`
	Claims       []briefClaimView    `json:"claims"`
	Products     []briefProductView  `json:"products"`
	Audiences    []briefAudienceView `json:"audiences"`
	Previews     []briefPreviewView  `json:"previews"`
	Releases     []briefReleaseView  `json:"releases"`
	Schedules    []briefScheduleView `json:"schedules"`
	Deadlines    []briefDeadlineView `json:"deadlines"`
}

func briefRefs(in []briefs.EvidenceRef) []briefs.EvidenceRef {
	refs := make([]briefs.EvidenceRef, len(in))
	for i, ref := range in {
		ref.Locator = ""
		refs[i] = ref
	}
	return refs
}

func showBriefClaim(c briefs.Claim, state string, reviewable, projected bool) briefClaimView {
	// Product text has already passed through the display projector. A
	// second pass would change literal escape markers in the signed view.
	display := func(text string) string {
		if projected {
			return text
		}
		return briefs.DisplayText(text)
	}
	d := briefDraft{Text: display(c.Text), Certainty: display(c.Certainty), JudgementID: c.JudgementID, Support: briefRefs(c.Support), Contrary: briefRefs(c.Contrary), Qualifiers: []string{}}
	for _, q := range c.Qualifiers {
		d.Qualifiers = append(d.Qualifiers, display(q))
	}
	actions := []string{}
	if reviewable {
		actions = []string{"accept", "edit", "reject"}
	}
	return briefClaimView{d, c.ID, c.Revision, state, actions}
}

func showBriefProduct(p briefs.ProductView) briefProductView {
	v := briefProductView{p.Record, p.Kind, p.Cutoff, p.Digest, p.TemplateRevision, "plain", []briefSectionView{}, p.Update}
	for _, s := range p.Sections {
		section := briefSectionView{s.Code, []briefClaimView{}}
		for _, c := range s.Claims {
			section.Claims = append(section.Claims, showBriefClaim(c, "accepted", false, true))
		}
		v.Sections = append(v.Sections, section)
	}
	return v
}
func showBriefAudience(a briefs.Audience) briefAudienceView {
	v := briefAudienceView{a.ID, a.Revision, a.Handling, a.Channel, []briefRecipientView{}}
	for _, id := range a.RecipientIDs {
		v.Recipients = append(v.Recipients, briefRecipientView{id, "Operator " + id})
	}
	return v
}
func showBriefArtifacts(refs []briefs.ArtifactRef) []briefArtifactView {
	artifacts := make([]briefArtifactView, len(refs))
	for i, r := range refs {
		artifacts[i] = briefArtifactView{r.Format, r.ContentDigest, r.ByteDigest, r.RendererRevision, r.Size}
	}
	return artifacts
}
func showBriefPreview(p briefs.Preview, actor string) briefPreviewView {
	return briefPreviewView{p.ID, p.Version, p.BindingDigest, p.ExpiresAt, showBriefProduct(p.View), showBriefAudience(p.View.Audience), showBriefArtifacts(p.Artifacts), p.ApproverID == actor && p.ProposerID != actor}
}
func showBriefRelease(r briefs.Release, status map[string]string) briefReleaseView {
	v := briefReleaseView{r.ID, r.Version, showBriefProduct(r.View), showBriefArtifacts(r.Artifacts), r.IssuedAt, r.DecisionID, r.ApproverID, r.ReleasedBy, r.BindingDigest, showBriefAudience(r.View.Audience), r.SupersedesID, []briefDeliveryView{}}
	for _, id := range r.View.Audience.RecipientIDs {
		if state, ok := status[id]; ok {
			v.Delivery = append(v.Delivery, briefDeliveryView{id, state})
		}
	}
	return v
}
func showBriefSchedule(row ledger.BriefSchedule) briefScheduleView {
	s := row.Schedule
	return briefScheduleView{s.ID, s.Revision, s.AudienceID, s.AudienceRevision, s.StartsAt, int64(s.FirstAfter / time.Second), int64(s.Every / time.Second), s.Enabled, row.NextDue, row.MissedSlots}
}
func briefTimeRange(r briefs.TimeRange) briefs.TimeRange {
	r.Zone = briefs.DisplayText(r.Zone)
	r.Precision = briefs.DisplayText(r.Precision)
	r.OriginalOffset = briefs.DisplayText(r.OriginalOffset)
	return r
}
func showBriefDeadline(d briefs.Deadline) briefDeadlineView {
	return briefDeadlineView{d.ID, d.Rule, d.TriggerID, d.DecisionID, d.State, briefs.DisplayText(d.ReasonCode), d.SupersedesID, briefTimeRange(d.Due), d.DueDate, d.LatestDueDate, briefs.DisplayText(d.CalendarRevision), briefs.DisplayText(d.TZRevision)}
}
