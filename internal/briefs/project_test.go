package briefs

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func projectionFixture() (Record, Audience, []ClaimKey) {
	at := time.Date(2026, 4, 2, 12, 0, 0, 123000, time.UTC)
	hash := strings.Repeat("a", 64)
	r := Record{RecordKey{"case", 7, hash}, at, nil, 3}
	a := Audience{"team", "internal", "portal", 4, []string{"bob", "alice"}}
	var allow []ClaimKey
	for _, topic := range strings.Fields("impact posture decision next_update status blockers milestones residual_risk scope chronology improvement_owners provenance alternatives gaps") {
		c := Claim{ID: "id-" + topic, TopicKey: topic, Revision: 2, Text: "Reviewed " + topic, Certainty: "reported",
			Qualifiers: []string{"partial coverage", "only site A"},
			Support:    []EvidenceRef{{"observation", topic, hash, 1, "restricted_locator"}, {"audit", topic, hash, 1, "excerpt"}},
			Products:   []Product{"scheduled_update", "executive_briefing", "executive_outbrief", "medium_outbrief", "extreme_outbrief"}}
		r.Claims = append(r.Claims, c)
		allow = append(allow, ClaimKey{c.ID, c.Revision})
	}
	begin := at.Add(-time.Hour)
	r.Claims[0].When = &TimeRange{&begin, &at, "Pacific/Auckland", "+13:00", "minute"}
	r.Claims[0].Contrary = []EvidenceRef{{"observation", "conflict", hash, 2, "excerpt"}}
	r.Claims[13].Text = "Unknown pending field review"
	return r, a, allow
}

func projected(t *testing.T, r Record, p Product, a Audience, keys []ClaimKey, d *Delta) ProductView {
	t.Helper()
	v, err := Project(r, p, a, keys, d)
	if err != nil {
		t.Fatal(p, err)
	}
	return v
}

func plainDraft(t *testing.T, v ProductView) []byte {
	t.Helper()
	b, err := DraftPlain(v)
	if err != nil || !utf8.Valid(b) {
		t.Fatal(v.Kind, err)
	}
	return b
}

func TestM7ProjectionFiveProducts(t *testing.T) {
	for kind, want := range map[Product]string{
		"executive_briefing": "impact posture decision next_update",
		"scheduled_update":   "changes status blockers next_due",
		"executive_outbrief": "impact milestones residual_risk decision",
		"medium_outbrief":    "impact milestones residual_risk decision scope chronology improvement_owners",
		"extreme_outbrief":   "impact milestones residual_risk decision scope chronology improvement_owners provenance alternatives gaps",
	} {
		r, a, keys := projectionFixture()
		var d *Delta
		if kind == "scheduled_update" {
			d = &Delta{NextDue: r.Cutoff.Add(time.Hour)}
		}
		v := projected(t, r, kind, a, keys, d)
		b := plainDraft(t, v)
		if v.Record != r.Key || v.Cutoff != r.Cutoff || v.Kind != kind || v.DraftMode != "deterministic" || len(v.Digest) != 64 || v.TemplateRevision == "" || !strings.Contains(string(b), "Deterministic draft") {
			t.Fatalf("incorrect binding: %+v", v)
		}
		wire, err := json.Marshal(v)
		if err != nil || bytes.Contains(wire, []byte("restricted_locator")) || !bytes.Contains(wire, []byte(`"revision":"7"`)) {
			t.Fatalf("unsafe wire: %s", wire)
		}
		var codes []string
		for _, s := range v.Sections {
			codes = append(codes, s.Code)
			if s.Code == "changes" || s.Code == "next_due" {
				continue
			}
			if len(s.Claims) != 1 {
				t.Fatal(s.Code, s.Claims)
			}
			c := s.Claims[0]
			if c.ID != "id-"+s.Code || c.Revision != 2 || len(c.Support) != 2 || c.Support[1].ID != s.Code || c.Support[1].Revision != 1 || c.Support[1].Digest != r.Key.Digest || !strings.Contains(string(b), c.Text) || !strings.Contains(string(b), "partial coverage") {
				t.Fatal("claim/support changed", c)
			}
		}
		if strings.Join(codes, " ") != want {
			t.Fatal(kind, codes)
		}
		slices.Reverse(r.Claims)
		slices.Reverse(a.RecipientIDs)
		slices.Reverse(keys)
		for _, c := range r.Claims {
			slices.Reverse(c.Support)
			slices.Reverse(c.Products)
			slices.Reverse(c.Qualifiers)
		}
		time.Sleep(time.Millisecond)
		again := projected(t, r, kind, a, keys, d)
		if !reflect.DeepEqual(v, again) || !bytes.Equal(b, plainDraft(t, again)) {
			t.Fatal("order or clock affected draft", kind)
		}
		hidden := projected(t, r, kind, a, nil, d)
		if strings.Contains(string(plainDraft(t, hidden)), "Reviewed") || hidden.Digest == v.Digest {
			t.Fatal("empty audience allowlist disclosed content", kind)
		}
	}
	r, a, keys := projectionFixture()
	for _, bad := range []func(*Claim){
		func(c *Claim) { c.Products = []Product{"external"} },
		func(c *Claim) { c.Qualifiers = []string{"ok", "  "} },
		func(c *Claim) { c.Qualifiers = nil },
		func(c *Claim) { c.Support = nil },
		func(c *Claim) { c.Support[0].Digest = "" },
		func(c *Claim) { c.Certainty = "judgement" },
		func(c *Claim) { c.TopicKey = "unmapped" },
	} {
		rec, _, _ := projectionFixture()
		bad(&rec.Claims[0])
		if _, err := Project(rec, "executive_briefing", a, keys, nil); err == nil {
			t.Fatal("invalid claim accepted", rec.Claims[0])
		}
	}
	if _, err := Project(r, "external", a, keys, nil); err == nil {
		t.Fatal("invalid product")
	}
	keys[0].Revision++
	if _, err := Project(r, "executive_briefing", a, keys, nil); err == nil {
		t.Fatal("stale selector")
	}
}

func TestM7ProjectionOutbriefParity(t *testing.T) {
	r, a, keys := projectionFixture()
	makeViews := func() []ProductView {
		return []ProductView{
			projected(t, r, "executive_outbrief", a, keys, nil),
			projected(t, r, "medium_outbrief", a, keys, nil),
			projected(t, r, "extreme_outbrief", a, keys, nil),
		}
	}
	check := func(v []ProductView) error { return CompareOutbriefs(v[0], v[1], v[2]) }
	v := makeViews()
	if err := check(v); err != nil || !strings.Contains(string(plainDraft(t, v[2])), "Unknown pending field review") {
		t.Fatal("supported deeper sections", err)
	}
	for i := range v {
		for _, edit := range []func(*Claim){
			func(c *Claim) { c.Qualifiers = c.Qualifiers[:1] },
			func(c *Claim) { c.Certainty = "confirmed" },
			func(c *Claim) { c.Support[0].Revision++ },
			func(c *Claim) { c.Text = "Rephrased" },
		} {
			other, _, _ := projectionFixture()
			edit(&other.Claims[0])
			other.BindLedgerConfirmations()
			w := makeViews()
			w[i] = projected(t, other, w[i].Kind, a, keys, nil)
			if check(w) == nil {
				t.Fatal("accepted inconsistent shared claim", i)
			}
		}
		w := makeViews()
		w[i] = projected(t, r, w[i].Kind, a, nil, nil)
		if check(w) == nil || !strings.Contains(string(plainDraft(t, w[i])), "Gap") {
			t.Fatal("empty product qualified or hidden", i)
		}
	}
	v[1] = projected(t, r, v[1].Kind, a, slices.Delete(slices.Clone(keys), 8, 9), nil)
	if check(v) == nil {
		t.Fatal("medium/extreme scope omission")
	}
}

func TestM7ProjectionIsolation(t *testing.T) {
	r, a, keys := projectionFixture()
	r.Claims[0].Text = "Résumé\u202e<script>\nhttps://example.org WWW.EXAMPLE.ORG plain.test"
	r.Claims[0].Qualifiers = []string{"site\u200bA", "site[U+200B]A"}
	v := projected(t, r, "executive_briefing", a, keys[:1], nil)
	wire, _ := json.Marshal(v)
	b := plainDraft(t, v)
	for _, s := range []string{"<script>", "https://", "WWW.", "EXAMPLE.ORG", "plain.test", "\u202e", "\u200b", "restricted_locator", "Reviewed posture"} {
		if bytes.Contains(wire, []byte(s)) || bytes.Contains(b, []byte(s)) {
			t.Fatal("unsafe display", s)
		}
	}
	for _, s := range []string{"Résumé", "[U+202E]", "[U+000A]", "site[U+200B]A", "site[U+005B]U+200B]A", "Pacific/Auckland", "+13:00", "minute", "conflict"} {
		if !bytes.Contains(b, []byte(s)) {
			t.Fatal("missing provenance", s)
		}
	}
	r.Claims[0].Qualifiers = []string{"site\u200bA"}
	exec := projected(t, r, "executive_outbrief", a, keys, nil)
	medium := projected(t, r, "medium_outbrief", a, keys, nil)
	r.Claims[0].Qualifiers = []string{"site[U+200B]A"}
	if CompareOutbriefs(exec, medium, projected(t, r, "extreme_outbrief", a, keys, nil)) == nil {
		t.Fatal("literal escape looked like a control in outbrief parity")
	}
	a.RecipientIDs[0] = "other"
	r.Claims[0].Support[0].ID = "other"
	r.Claims[0].Contrary[0].ID = "other"
	*r.Claims[0].When.Earliest = time.Time{}
	if !bytes.Equal(b, plainDraft(t, v)) {
		t.Fatal("projection aliases input")
	}
	v.Sections[0].Claims[0].Text = "edited"
	if _, err := DraftPlain(v); err == nil {
		t.Fatal("edited view rendered")
	}
}

func TestM7ProjectionCandidates(t *testing.T) {
	r, _, _ := projectionFixture()
	src := CandidateSet{r.Key.CaseID, 1, r.Cutoff, r.Claims[:1]}
	pending, err := DraftCandidates(src)
	if err != nil || pending.BaseRevision != 1 || len(pending.Claims) != 1 || pending.Claims[0].Revision != 2 || pending.Claims[0].Support[1].Locator != "restricted_locator" {
		t.Fatal("lost pending stage bindings", pending, err)
	}
	src.Claims[0].Support[0].ID = "changed"
	if pending.Claims[0].Support[1].ID == "changed" {
		t.Fatal("aliased fixture source")
	}
	src.Claims[0].Revision++
	if _, err := DraftCandidates(src); err == nil {
		t.Fatal("wrong work revision")
	}
}

func TestM7ProjectionDelta(t *testing.T) {
	r, a, keys := projectionFixture()
	before := ClaimKey{"revoked_private", 1}
	old := ClaimKey{keys[4].ID, 1}
	d := Delta{"prior", []DeltaEntry{
		{"withdrawn", &before, nil, &keys[5]},
		{"corrected", &old, &keys[4], &keys[5]},
	}, r.Cutoff.Add(time.Hour)}
	v := projected(t, r, "scheduled_update", a, keys, &d)
	b := plainDraft(t, v)
	wire, _ := json.Marshal(v)
	if bytes.Contains(wire, []byte(before.ID)) || bytes.Contains(b, []byte(before.ID)) || !bytes.Contains(b, []byte("prior")) || !bytes.Contains(b, []byte("Reviewed blockers")) || !bytes.Contains(b, []byte(d.NextDue.Format(time.RFC3339Nano))) {
		t.Fatal(string(b))
	}
	slices.Reverse(d.Entries)
	if !reflect.DeepEqual(v, projected(t, r, "scheduled_update", a, keys, &d)) {
		t.Fatal("delta order changed output")
	}
	if _, err := Project(r, "scheduled_update", a, keys[:5], &d); err == nil {
		t.Fatal("unauthorized reason")
	}
	d.Entries[0].Reason = nil
	if _, err := Project(r, "scheduled_update", a, keys, &d); err == nil {
		t.Fatal("missing reason")
	}
	d.Entries = nil
	if !strings.Contains(string(plainDraft(t, projected(t, r, "scheduled_update", a, keys, &d))), "No material change") {
		t.Fatal("missing explicit no-change state")
	}
}
