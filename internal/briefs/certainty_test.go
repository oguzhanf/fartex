package briefs

import "testing"

func TestM7ClaimCertaintyGuard(t *testing.T) {
	r, _, _ := projectionFixture()
	for _, tc := range []struct {
		kind, level string
		ok          bool
	}{
		{"third_party_statement", "confirmed", false},
		{"third_party_statement", "reported", true},
		{"third_party_statement", "uncertain", true},
		{"third_party_statement", "judgement", false},
		{"observation", "unbounded", false},
		{"unknown", "reported", false},
		{"unknown", "uncertain", true},
		{"evidence", "confirmed", false},
		{"finding", "confirmed", false},
	} {
		c := r.Claims[0]
		c.Certainty = tc.level
		c.Support = []EvidenceRef{c.Support[0]}
		c.Support[0].Kind = tc.kind
		for _, pending := range []bool{false, true} {
			if _, err := copyClaim(c, pending); (err == nil) != tc.ok {
				t.Errorf("pending %v %s with %s: %v, want allowed %v", pending, tc.level, tc.kind, err, tc.ok)
			}
		}
	}
}

func TestM7ClaimCertaintyConfirmedProjection(t *testing.T) {
	r, a, keys := projectionFixture()
	r.Claims[0].Certainty = "confirmed"
	r.BindLedgerConfirmations()
	projected(t, r, "executive_briefing", a, keys, nil)
	r.Claims[0].Support[0].ID = "other"
	if _, err := Project(r, "executive_briefing", a, keys, nil); err == nil {
		t.Fatal("confirmation survived a changed citation")
	}
	r.Claims[0].Support[0].Kind = "third_party_statement"
	r.BindLedgerConfirmations()
	if _, err := Project(r, "executive_briefing", a, keys, nil); err == nil {
		t.Fatal("third-party statement bound as verified evidence")
	}
}

func TestM7ClaimCertaintyJudgement(t *testing.T) {
	r, _, _ := projectionFixture()
	c := r.Claims[0]
	c.Certainty, c.JudgementID = "judgement", "decision"
	if _, err := copyClaim(c, false); err == nil {
		t.Fatal("judgement without a recorded reference")
	}
	c.Support[1].Kind, c.Support[1].ID = "judgement", c.JudgementID
	if _, err := copyClaim(c, false); err != nil {
		t.Fatalf("judgement with basis and reference: %v", err)
	}
	c.Support = c.Support[1:]
	if _, err := copyClaim(c, false); err == nil {
		t.Fatal("judgement without its source basis")
	}
}
