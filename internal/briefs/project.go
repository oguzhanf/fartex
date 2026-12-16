package briefs

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/safetext"
)

// Provisional, awaiting owner. These views grant no delivery authority.
type Audience struct {
	ID           string   `json:"id"`
	Handling     string   `json:"handling"`
	Channel      string   `json:"channel"`
	Revision     int64    `json:"revision,string"`
	RecipientIDs []string `json:"recipient_ids"`
}

type ClaimKey struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision,string"`
}

type DeltaEntry struct {
	Kind   string    `json:"kind"`
	Before *ClaimKey `json:"before,omitempty"`
	After  *ClaimKey `json:"after,omitempty"`
	Reason *ClaimKey `json:"reason,omitempty"`
}

type Delta struct {
	PreviousReleaseID string       `json:"previous_release_id"`
	Entries           []DeltaEntry `json:"entries"`
	NextDue           time.Time    `json:"next_due"`
}

type IssueSlot struct {
	ScheduleID        string    `json:"schedule_id"`
	PreviousReleaseID string    `json:"previous_release_id"`
	ScheduleRevision  int64     `json:"schedule_revision,string"`
	DueAt             time.Time `json:"due_at"`
}

type Section struct {
	Code   string  `json:"code"`
	Claims []Claim `json:"claims"`
}

type ProductView struct {
	Record           RecordKey `json:"record"`
	Kind             Product   `json:"kind"`
	Audience         Audience  `json:"audience"`
	Cutoff           time.Time `json:"cutoff"`
	TemplateRevision string    `json:"template_revision"`
	DraftMode        string    `json:"draft_mode"`
	Digest           string    `json:"digest"`
	Sections         []Section `json:"sections"`
	Update           *Delta    `json:"update,omitempty"`
	// Only in-process projections can render. Reproject persisted or received data.
	seal string
}

type IssuedBaseline struct {
	ID   string      `json:"id"`
	View ProductView `json:"view"`
}

var (
	errProjection = errors.New("invalid brief projection")
	opaque        = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	refKind       = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	hashPattern   = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func instant(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

func viewDigest(v ProductView) string {
	v.Digest = ""
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	h := sha256.Sum256(append([]byte("brief-view-v1:"), b...))
	return hex.EncodeToString(h[:])
}

func canonical(v ProductView) bool {
	return v.seal != "" && v.seal == v.Digest && v.Digest == viewDigest(v)
}

// The evidence is plain display data. Defang link and markup delimiters in
// both outputs, and reject truncation rather than lose part of a qualifier.
var (
	inert = strings.NewReplacer("[", "[U+005B]", "<", "[U+003C]", ">", "[U+003E]",
		"@", "[U+0040]", "](", "][U+0028]")
	linkToken = regexp.MustCompile(`(?i)://|(?:javascript|data|mailto|file|tel|vbscript):|[\pL\pN_-]+(?:[.。．｡][\pL\pN_-]+)*[.。．｡](?:\pL{2,}|xn--[a-z0-9-]+)|[0-9]+(?:\.[0-9]+){3}`)
	linkBreak = strings.NewReplacer(".", "[U+002E]", "。", "[U+3002]", "．", "[U+FF0E]", "｡", "[U+FF61]", ":", "[U+003A]")
)

// DisplayText applies the same inert rendering to pending work and citations
// as to reviewed claims. Oversized or invalid input yields an empty string.
func DisplayText(s string) string { return display(s) }

func display(s string) string {
	p, err := safetext.Project(s, 4096, 4096*10)
	if err != nil || p.Truncated {
		return ""
	}
	var out strings.Builder
	for _, part := range p.Parts {
		if part.Esc != "" {
			fmt.Fprintf(&out, "[%s]", part.Esc)
			continue
		}
		// Escape literal opening brackets before introducing generated
		// tokens so source text can never impersonate a display escape.
		out.WriteString(linkToken.ReplaceAllStringFunc(inert.Replace(part.Text), linkBreak.Replace))
	}
	return out.String()
}

func compareRef(a, b EvidenceRef) int {
	return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID), cmp.Compare(a.Revision, b.Revision))
}

// BindLedgerConfirmations is for records returned by the validating ledger
// functions only. It binds confirmation to the original claim in memory.
// Request JSON cannot supply this binding, and editing a citation breaks it.
func (r *Record) BindLedgerConfirmations() {
	for i, c := range r.Claims {
		if c.Certainty == "confirmed" && slices.ContainsFunc(c.Support, func(ref EvidenceRef) bool {
			return ref.Kind == "finding" || ref.Kind == "evidence" || ref.Kind == "observation" || ref.Kind == "effect"
		}) {
			r.Claims[i].confirmation = confirmationDigest(c)
		}
	}
}

func confirmationDigest(c Claim) [32]byte {
	data, err := json.Marshal(c)
	if err != nil {
		return [32]byte{}
	}
	return sha256.Sum256(data)
}

// Pending work must retain exact source text and ledger locators. Only the
// reviewed display path may discard locators or project untrusted prose.
func copyClaim(c Claim, pending bool) (Claim, error) {
	if !opaque.MatchString(c.ID) || !opaque.MatchString(c.TopicKey) || c.Revision < 1 ||
		len(c.Products) == 0 || len(c.Products) > 5 || len(c.Support) == 0 || len(c.Support) > 32 ||
		len(c.Contrary) > 32 || len(c.Qualifiers) > 32 || len(c.Contrary) > 0 && len(c.Qualifiers) == 0 ||
		(c.Certainty == "judgement") != (c.JudgementID != "") {
		return Claim{}, errProjection
	}
	switch c.Certainty {
	case "uncertain", "judgement":
	case "reported":
		if !slices.ContainsFunc(c.Support, func(r EvidenceRef) bool {
			switch r.Kind {
			case "third_party_statement", "observation", "finding", "evidence", "effect", "deadline", "event_awareness", "event_submission":
				return true
			}
			return false
		}) {
			return Claim{}, errProjection
		}
	case "confirmed":
		if c.confirmation == [32]byte{} || c.confirmation != confirmationDigest(c) {
			return Claim{}, errProjection
		}
		c.confirmation = [32]byte{}
	default:
		return Claim{}, errProjection
	}
	c.Products = slices.Clone(c.Products)
	slices.Sort(c.Products)
	for i, p := range c.Products {
		if layouts[p] == nil || i > 0 && p == c.Products[i-1] {
			return Claim{}, errProjection
		}
	}
	c.Qualifiers = slices.Clone(c.Qualifiers)
	fields := []*string{&c.Text, &c.Certainty}
	for i := range c.Qualifiers {
		fields = append(fields, &c.Qualifiers[i])
	}
	if c.When != nil {
		w := *c.When
		if w.Earliest == nil && w.Latest == nil || w.Earliest != nil && w.Latest != nil && w.Earliest.After(*w.Latest) {
			return Claim{}, errProjection
		}
		for _, bound := range []**time.Time{&w.Earliest, &w.Latest} {
			if *bound != nil {
				t := instant(**bound)
				*bound = &t
			}
		}
		fields = append(fields, &w.Zone, &w.Precision)
		if w.OriginalOffset != "" {
			fields = append(fields, &w.OriginalOffset)
		}
		c.When = &w
	}
	for _, field := range fields {
		if strings.TrimSpace(*field) == "" || !utf8.ValidString(*field) || utf8.RuneCountInString(*field) > 4096 {
			return Claim{}, errProjection
		}
		if !pending {
			*field = display(*field)
			if *field == "" {
				return Claim{}, errProjection
			}
		}
	}
	slices.Sort(c.Qualifiers)
	c.Support = slices.Clone(c.Support)
	c.Contrary = slices.Clone(c.Contrary)
	judged := false
	for group, refs := range [][]EvidenceRef{c.Support, c.Contrary} {
		slices.SortFunc(refs, compareRef)
		for i, r := range refs {
			if !opaque.MatchString(r.ID) || !refKind.MatchString(r.Kind) || !hashPattern.MatchString(r.Digest) ||
				!opaque.MatchString(r.Locator) || r.Revision < 1 || i > 0 && compareRef(r, refs[i-1]) == 0 {
				return Claim{}, errProjection
			}
			if r.Kind == "judgement" {
				if group != 0 || r.ID != c.JudgementID || judged {
					return Claim{}, errProjection
				}
				judged = true
			}
			if !pending {
				refs[i].Locator = ""
			}
		}
	}
	if judged != (c.JudgementID != "") || judged && len(c.Support) == 1 {
		return Claim{}, errProjection
	}
	return c, nil
}

func Project(rec Record, kind Product, audience Audience, allowed []ClaimKey, update *Delta) (ProductView, error) {
	layout := layouts[kind]
	if layout == nil || rec.Cutoff.IsZero() || rec.Key.Revision < 1 || rec.SupportPolicyRevision < 1 ||
		!opaque.MatchString(rec.Key.CaseID) || !hashPattern.MatchString(rec.Key.Digest) ||
		!opaque.MatchString(audience.ID) || !opaque.MatchString(audience.Channel) || !opaque.MatchString(audience.Handling) ||
		audience.Revision < 1 || len(audience.RecipientIDs) == 0 || (kind == "scheduled_update") != (update != nil) {
		return ProductView{}, errProjection
	}
	audience.RecipientIDs = slices.Clone(audience.RecipientIDs)
	slices.Sort(audience.RecipientIDs)
	for i, id := range audience.RecipientIDs {
		if !opaque.MatchString(id) || i > 0 && audience.RecipientIDs[i-1] == id {
			return ProductView{}, errProjection
		}
	}
	v := ProductView{Record: rec.Key, Cutoff: instant(rec.Cutoff), Kind: kind, Audience: audience,
		TemplateRevision: "brief-v1", DraftMode: "deterministic"}
	byID := make(map[string]Claim)
	for _, c := range rec.Claims {
		if _, duplicate := byID[c.ID]; duplicate {
			return ProductView{}, errProjection
		}
		byID[c.ID] = c
	}
	visible := make(map[ClaimKey]Claim)
	topics := make(map[string]Claim)
	for _, key := range allowed {
		src, ok := byID[key.ID]
		if !ok || key.Revision != src.Revision || topics[src.TopicKey].ID != "" || labels[src.TopicKey] == "" {
			return ProductView{}, errProjection
		}
		c, err := copyClaim(src, false)
		if err != nil {
			return ProductView{}, err
		}
		topics[c.TopicKey] = c
		if slices.Contains(c.Products, kind) {
			visible[key] = c
		}
	}
	for _, code := range layout {
		s := Section{Code: code, Claims: []Claim{}}
		if c := topics[code]; slices.Contains(c.Products, kind) {
			s.Claims = append(s.Claims, c)
		}
		v.Sections = append(v.Sections, s)
	}
	if update != nil {
		d, err := projectDelta(*update, visible, &v.Sections[0])
		if err != nil {
			return ProductView{}, err
		}
		v.Update = &d
	}
	v.Digest = viewDigest(v)
	if v.Digest == "" {
		return ProductView{}, errProjection
	}
	v.seal = v.Digest
	return v, nil
}

// DraftCandidates assembles pending work from a ledger-projected fixture
// window. StageBriefCandidates still checks current entitlement and support.
func DraftCandidates(in CandidateSet) (CandidateSet, error) {
	if !opaque.MatchString(in.CaseID) || in.BaseRevision < 0 || in.Cutoff.IsZero() || len(in.Claims) < 1 || len(in.Claims) > 128 {
		return CandidateSet{}, errProjection
	}
	in.Cutoff = instant(in.Cutoff)
	in.Claims = slices.Clone(in.Claims)
	slices.SortFunc(in.Claims, func(a, b Claim) int { return cmp.Compare(a.ID, b.ID) })
	for i, c := range in.Claims {
		if c.Revision != in.BaseRevision+1 || c.JudgementID != "" || i > 0 && in.Claims[i-1].ID == c.ID {
			return CandidateSet{}, errProjection
		}
		draft, err := copyClaim(c, true)
		if err != nil {
			return CandidateSet{}, err
		}
		in.Claims[i] = draft
	}
	return in, nil
}

func CompareOutbriefs(executive, medium, extreme ProductView) error {
	views := []ProductView{executive, medium, extreme}
	for i, kind := range []Product{"executive_outbrief", "medium_outbrief", "extreme_outbrief"} {
		v := views[i]
		if v.Kind != kind || !canonical(v) || v.Record != executive.Record || v.Cutoff != executive.Cutoff {
			return errProjection
		}
		count := 0
		for _, section := range v.Sections {
			count += len(section.Claims)
		}
		if count == 0 {
			return errProjection
		}
		// Each deeper template extends the full prefix of the shallower one.
		for _, earlier := range views[:i] {
			if !reflect.DeepEqual(earlier.Sections, v.Sections[:len(earlier.Sections)]) {
				return errProjection
			}
		}
	}
	return nil
}
