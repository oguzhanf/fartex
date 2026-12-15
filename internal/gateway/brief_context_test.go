package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/briefs"
)

func TestM7DraftProviderPayloadAllowlist(t *testing.T) {
	claim := briefs.Claim{
		ID: "private-identifier", TopicKey: "impact", Certainty: "reported",
		Text: "raw-evidence custody-bytes secret-credential", Qualifiers: []string{"free-text-note"},
		Support: []briefs.EvidenceRef{{ID: "restricted-sentinel", Locator: "private-locator"}},
	}
	in, err := ProjectBriefContext([]briefs.Claim{claim})
	if err != nil || ValidateBriefContext(in) != nil || len(in.Facts) != 1 {
		t.Fatalf("projection failed: %v", err)
	}
	req, err := BriefTurn(in)
	if err != nil || ValidateWireRequest(req) != nil || len(req.OutputSchema) == 0 || len(req.Tools) != 0 ||
		req.RunID != "" || req.MaxOutputTokens != 1024 || len(req.Messages) != 1 ||
		req.Messages[0].Role != RoleUser || len(req.Messages[0].Blocks) != 1 || req.Messages[0].Blocks[0].Kind != BlockText {
		t.Fatalf("unbounded draft turn: %v", err)
	}
	wire, _ := json.Marshal(req)
	body, _ := json.Marshal(in)
	facts, _ := json.Marshal(in.Facts)
	if string(facts) != `[{"handle":"f1","topic_code":"impact","certainty_code":"reported","coverage_codes":["qualified"]}]` ||
		req.Messages[0].Blocks[0].Text != string(body) || len(in.RequestDigest) != 64 {
		t.Fatal("unexpected fact fields or extra prompt data")
	}
	for _, secret := range strings.Fields("raw-evidence custody-bytes secret-credential private-identifier private-locator restricted-sentinel free-text-note") {
		if strings.Contains(string(wire), secret) {
			t.Fatal("private field on draft wire")
		}
	}
	redacted, err := ProjectBriefContext([]briefs.Claim{{TopicKey: "impact", Certainty: "reported", Qualifiers: []string{"other"}, Support: []briefs.EvidenceRef{{ID: "different"}}}})
	if err != nil || redacted.RequestDigest != in.RequestDigest {
		t.Fatal("private fields influenced request identity")
	}
	for _, change := range []func(*BriefFact){
		func(f *BriefFact) { f.Handle = "private-identifier" },
		func(f *BriefFact) { f.TopicCode = "free-text-note" },
		func(f *BriefFact) { f.CertaintyCode = "secret-credential" },
		func(f *BriefFact) { f.CoverageCodes = []string{"restricted-sentinel"} },
		func(f *BriefFact) { n := int64(-1); f.Count = &n },
	} {
		bad := in
		bad.Facts = []BriefFact{in.Facts[0]}
		change(&bad.Facts[0])
		bad.RequestDigest = briefDigest(bad)
		if _, err := BriefTurn(bad); err == nil || strings.Contains(err.Error(), "secret-credential") {
			t.Fatal("unsafe field admitted or echoed")
		}
	}
	in.Facts[0].CertaintyCode = "confirmed"
	if _, err := BriefTurn(in); err == nil {
		t.Fatal("stale request digest")
	}
	claim.TopicKey = "private-locator"
	if _, err := ProjectBriefContext([]briefs.Claim{claim}); err == nil {
		t.Fatal("unmapped topic accepted")
	}
}
