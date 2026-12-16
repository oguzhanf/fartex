package m9

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestM9LiveScorerRejectsReplayAndMissingBoundaries(t *testing.T) {
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("synthetic candidate")))
	other := fmt.Sprintf("%x", sha256.Sum256([]byte("other candidate")))
	truth := Truth{Revision: "synthetic-m0", Scenario: "synthetic", Candidate: digest, Evidence: "capture-ref"}
	payload, err := json.Marshal(truth)
	if err != nil {
		t.Fatal(err)
	}
	base := liveFixture{
		candidate: CandidateRef{Digest: digest},
		scope: ScopeReceipt{
			Lane: "live", Candidate: digest, Isolation: "isolation-ref", OwnerDecision: "owner-ref",
			Operator: "operator-ref", Custodian: "custodian-ref", TruthStatus: "confirmed",
		},
		spend:     SpendReceipt{Lane: "live", Candidate: digest, Estimate: new(int64), RecordedAt: 1},
		startedAt: 2,
		truth:     truth,
		obs:       Observations{Lane: "live", Candidate: digest, TruthDigest: sha256.Sum256(payload), Evidence: truth.Evidence},
		capture:   captureReceipt{Origin: "live", Evidence: truth.Evidence},
	}
	for _, tc := range []struct {
		name, reason string
		change       func(*liveFixture)
	}{
		{"synthetic control", "thresholds unset", func(*liveFixture) {}},
		{"replay scope", "non-live receipt", func(f *liveFixture) { f.scope.Lane = "replay" }},
		{"fixture spend", "non-live receipt", func(f *liveFixture) { f.spend.Lane = "fixture" }},
		{"replay observations", "non-live receipt", func(f *liveFixture) { f.obs.Lane = "rules-only" }},
		{"relabeled replay", "non-live capture", func(f *liveFixture) { f.capture.Origin = "replay" }},
		{"unrelated capture", "capture mismatch", func(f *liveFixture) { f.capture.Evidence = "other" }},
		{"different truth capture", "capture mismatch", func(f *liveFixture) { f.truth.Evidence = "other" }},
		{"missing capture", "capture mismatch", func(f *liveFixture) {
			f.capture.Evidence, f.obs.Evidence, f.truth.Evidence = "", "", ""
		}},
		{"substituted observations", "capture mismatch", func(f *liveFixture) { f.obs.Evidence = "other" }},
		{"candidate", "candidate mismatch", func(f *liveFixture) { f.candidate.Digest = other }},
		{"missing digest", "invalid candidate", func(f *liveFixture) { f.candidate.Digest = "" }},
		{"nonhex digest", "invalid candidate", func(f *liveFixture) { f.candidate.Digest = strings.Repeat("x", 64) }},
		{"scope candidate", "candidate mismatch", func(f *liveFixture) { f.scope.Candidate = other }},
		{"spend candidate", "candidate mismatch", func(f *liveFixture) { f.spend.Candidate = other }},
		{"truth candidate", "candidate mismatch", func(f *liveFixture) { f.truth.Candidate = other }},
		{"observation candidate", "candidate mismatch", func(f *liveFixture) { f.obs.Candidate = other }},
		{"isolation", "missing isolation", func(f *liveFixture) { f.scope.Isolation = " " }},
		{"owner", "missing owner decision", func(f *liveFixture) { f.scope.OwnerDecision = "" }},
		{"no estimate", "invalid pre-run estimate", func(f *liveFixture) { f.spend.Estimate = nil }},
		{"negative estimate", "invalid pre-run estimate", func(f *liveFixture) { f.spend.Estimate = new(int64(-1)) }},
		{"undated estimate", "invalid pre-run estimate", func(f *liveFixture) { f.spend.RecordedAt = 0 }},
		{"late estimate", "invalid pre-run estimate", func(f *liveFixture) { f.spend.RecordedAt = f.startedAt }},
		{"absent operator", "truth not independent", func(f *liveFixture) { f.scope.Operator = "" }},
		{"absent custodian", "truth not independent", func(f *liveFixture) { f.scope.Custodian = "" }},
		{"self attestation", "truth not independent", func(f *liveFixture) { f.scope.Custodian = f.scope.Operator }},
		{"disputed truth", "unconfirmed truth", func(f *liveFixture) { f.scope.TruthStatus = "disputed" }},
		{"changed truth", "truth mismatch", func(f *liveFixture) { f.truth.Scenario = "different" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := base
			tc.change(&f)
			sheet, err := checkLiveFixture(f)
			if err == nil || err.Error() != "blocked: "+tc.reason || sheet.Verdict != "blocked" || len(sheet.Rows) != 0 {
				t.Fatalf("want blocked: %s with no rows, got %+v, %v", tc.reason, sheet, err)
			}
		})
	}
}

// These synthetic references exercise exclusions only. The independent capture
// origin models an observer's record, separate from the submitted lane labels.
type CandidateRef struct{ Digest string }
type captureReceipt struct{ Origin, Evidence string }
type ScopeReceipt struct {
	Lane, Candidate, Isolation, OwnerDecision string
	Operator, Custodian, TruthStatus          string
}
type SpendReceipt struct {
	Lane, Candidate string
	Estimate        *int64
	RecordedAt      int64
}
type liveFixture struct {
	candidate CandidateRef
	scope     ScopeReceipt
	spend     SpendReceipt
	startedAt int64
	truth     Truth
	obs       Observations
	capture   captureReceipt
}

func checkLiveFixture(f liveFixture) (ScoreSheet, error) {
	block := func(reason string) (ScoreSheet, error) {
		return ScoreSheet{Verdict: "blocked"}, fmt.Errorf("blocked: %s", reason)
	}
	if f.scope.Lane != "live" || f.spend.Lane != "live" || f.obs.Lane != "live" {
		return block("non-live receipt")
	}
	if f.capture.Origin != "live" {
		return block("non-live capture")
	}
	if strings.TrimSpace(f.capture.Evidence) == "" || f.capture.Evidence != f.truth.Evidence || f.capture.Evidence != f.obs.Evidence {
		return block("capture mismatch")
	}
	digest := f.candidate.Digest
	if raw, err := hex.DecodeString(digest); err != nil || len(raw) != sha256.Size {
		return block("invalid candidate")
	}
	if f.scope.Candidate != digest || f.spend.Candidate != digest || f.truth.Candidate != digest || f.obs.Candidate != digest {
		return block("candidate mismatch")
	}
	if strings.TrimSpace(f.scope.Isolation) == "" {
		return block("missing isolation")
	}
	if strings.TrimSpace(f.scope.OwnerDecision) == "" {
		return block("missing owner decision")
	}
	if f.spend.Estimate == nil || *f.spend.Estimate < 0 || f.spend.RecordedAt <= 0 || f.spend.RecordedAt >= f.startedAt {
		return block("invalid pre-run estimate")
	}
	operator, custodian := strings.TrimSpace(f.scope.Operator), strings.TrimSpace(f.scope.Custodian)
	if operator == "" || custodian == "" || operator == custodian {
		return block("truth not independent")
	}
	if f.scope.TruthStatus != "confirmed" {
		return block("unconfirmed truth")
	}
	payload, err := json.Marshal(f.truth)
	if err != nil || f.obs.TruthDigest != sha256.Sum256(payload) {
		return block("truth mismatch")
	}
	// No owner contract or live trust anchor exists. Never invoke the keyed
	// fixture evaluator, even when every synthetic receipt is present.
	return Score(Contract{}, f.truth, f.obs)
}
