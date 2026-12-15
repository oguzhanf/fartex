package briefs

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

type ArtifactRef struct {
	Format           string `json:"format"`
	ContentDigest    string `json:"content_digest"`
	ByteDigest       string `json:"byte_digest"`
	RendererRevision string `json:"renderer_revision"`
	Size             int64  `json:"size,string"`
}

type Artifact struct {
	Ref       ArtifactRef `json:"ref"`
	MediaType string      `json:"media_type"`
	Filename  string      `json:"filename"`
	Bytes     []byte      `json:"bytes"`
}

type Preview struct {
	ID             string        `json:"id"`
	ProposerID     string        `json:"proposer_id"`
	ApproverID     string        `json:"approver_id"`
	ProductDigest  string        `json:"product_digest"`
	BindingDigest  string        `json:"binding_digest"`
	KeyID          string        `json:"key_id"`
	Incarnation    string        `json:"incarnation"`
	SupersedesID   string        `json:"supersedes_id"`
	Version        int64         `json:"version,string"`
	PolicyRevision int64         `json:"policy_revision,string"`
	WorkRevision   int64         `json:"work_revision,string"`
	View           ProductView   `json:"view"`
	Artifacts      []ArtifactRef `json:"artifacts"`
	Slot           *IssueSlot    `json:"slot"`
	ExpiresAt      time.Time     `json:"expires_at"`
}

type ApproveCommand struct {
	CaseID                string `json:"case_id"`
	PreviewID             string `json:"preview_id"`
	ExpectedBindingDigest string `json:"expected_binding_digest"`
	ExpectedVersion       int64  `json:"expected_version,string"`
}

type ReleaseBinding struct {
	Preview    Preview `json:"preview"`
	ApproverID string  `json:"approver_id"`
	DecisionID string  `json:"decision_id"`
	ReleaseID  string  `json:"release_id"`
	KeyID      string  `json:"key_id"`
}

type StagePreviewCommand struct {
	View         ProductView `json:"view"`
	Artifacts    []Artifact  `json:"artifacts"`
	SupersedesID string      `json:"supersedes_id"`
	Slot         *IssueSlot  `json:"slot"`
}

type Release struct {
	ID            string        `json:"id"`
	DecisionID    string        `json:"decision_id"`
	ApproverID    string        `json:"approver_id"`
	ReleasedBy    string        `json:"released_by"`
	BindingDigest string        `json:"binding_digest"`
	SupersedesID  string        `json:"supersedes_id"`
	Version       int64         `json:"version,string"`
	View          ProductView   `json:"view"`
	Artifacts     []ArtifactRef `json:"artifacts"`
	Slot          *IssueSlot    `json:"slot"`
	IssuedAt      time.Time     `json:"issued_at"`
}

type DeliveryReceipt struct {
	ReleaseID      string       `json:"release_id"`
	RecipientID    string       `json:"recipient_id"`
	Channel        string       `json:"channel"`
	Status         string       `json:"status"`
	IdempotencyKey string       `json:"idempotency_key"`
	At             time.Time    `json:"at"`
	Basis          *EvidenceRef `json:"basis"`
}

func (p Preview) Digest() string {
	p.BindingDigest = ""
	raw, err := json.Marshal(p)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(append([]byte("fartex/brief-preview/v1:"), raw...))
	return hex.EncodeToString(sum[:])
}

func (b ReleaseBinding) Sign(key []byte) ([]byte, error) {
	p := b.Preview
	if len(key) < sha256.Size || !opaque.MatchString(b.KeyID) || !opaque.MatchString(b.ReleaseID) || !opaque.MatchString(b.DecisionID) ||
		!opaque.MatchString(p.ID) || p.ApproverID != b.ApproverID || !opaque.MatchString(b.ApproverID) || !opaque.MatchString(p.ProposerID) || p.ProposerID == b.ApproverID ||
		p.ExpiresAt.IsZero() || p.ExpiresAt != instant(p.ExpiresAt) || p.Version < 1 || p.WorkRevision < 1 || p.PolicyRevision < 1 || p.Incarnation == "" ||
		p.View.Audience.Channel != "portal" || len(p.Artifacts) != 1 || p.ProductDigest == "" || p.View.Digest != p.ProductDigest || viewDigest(p.View) != p.ProductDigest ||
		p.BindingDigest == "" || p.Digest() != p.BindingDigest {
		return nil, errProjection
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, errProjection
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("fartex/brief-release/v1:"))
	mac.Write(raw)
	return mac.Sum(nil), nil
}

func (b ReleaseBinding) Verify(key, tag []byte) error {
	want, err := b.Sign(key)
	if err != nil || !hmac.Equal(want, tag) {
		return errProjection
	}
	return nil
}
