// Package briefs defines versioned, release-safe communication projections.
package briefs

import "time"

type Product string // executive_briefing, scheduled_update, executive_outbrief, medium_outbrief, extreme_outbrief
type RecordKey struct {
	CaseID   string `json:"case_id"`
	Revision int64  `json:"revision,string"`
	Digest   string `json:"digest"`
}
type EvidenceRef struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Digest   string `json:"digest"`
	Revision int64  `json:"revision,string"`
	Locator  string `json:"locator"`
}
type TimeRange struct {
	Earliest       *time.Time `json:"earliest"`
	Latest         *time.Time `json:"latest"`
	Zone           string     `json:"zone"`
	OriginalOffset string     `json:"original_offset"`
	Precision      string     `json:"precision"`
}
type Claim struct {
	confirmation [32]byte

	ID          string        `json:"id"`
	TopicKey    string        `json:"topic_key"`
	Text        string        `json:"text"`
	Certainty   string        `json:"certainty"`
	JudgementID string        `json:"judgement_id"`
	Revision    int64         `json:"revision,string"`
	Qualifiers  []string      `json:"qualifiers"`
	Support     []EvidenceRef `json:"support"`
	Contrary    []EvidenceRef `json:"contrary"`
	When        *TimeRange    `json:"when"`
	Products    []Product     `json:"products"`
}
type Record struct {
	Key                   RecordKey `json:"key"`
	Cutoff                time.Time `json:"cutoff"`
	Claims                []Claim   `json:"claims"`
	SupportPolicyRevision int64     `json:"support_policy_revision,string"`
}
type JudgementInput struct {
	CaseID               string        `json:"case_id"`
	ClaimID              string        `json:"claim_id"`
	Rationale            string        `json:"rationale"`
	Certainty            string        `json:"certainty"`
	ExpectedWorkRevision int64         `json:"expected_work_revision,string"`
	ClaimRevision        int64         `json:"claim_revision,string"`
	Support              []EvidenceRef `json:"support"`
}
type SourceWindow struct {
	CaseID       string    `json:"case_id"`
	BaseRevision int64     `json:"base_revision,string"`
	Cutoff       time.Time `json:"cutoff"`
}
type CandidateSet struct {
	CaseID       string    `json:"case_id"`
	BaseRevision int64     `json:"base_revision,string"`
	Cutoff       time.Time `json:"cutoff"`
	Claims       []Claim   `json:"claims"`
}
type ReviewCommand struct {
	CaseID                string        `json:"case_id"`
	ClaimID               string        `json:"claim_id"`
	Action                string        `json:"action"`
	ReasonCode            string        `json:"reason_code"`
	ExpectedWorkRevision  int64         `json:"expected_work_revision,string"`
	ExpectedClaimRevision int64         `json:"expected_claim_revision,string"`
	CheckedSupport        []EvidenceRef `json:"checked_support"`
	Replacement           *Claim        `json:"replacement"`
}
type PromoteCommand struct {
	CaseID                 string `json:"case_id"`
	ExpectedWorkRevision   int64  `json:"expected_work_revision,string"`
	ExpectedRecordRevision int64  `json:"expected_record_revision,string"`
}
