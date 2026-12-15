package m9

import (
	"crypto/ed25519"
	"encoding/json"
	"testing"
)

func TestM9ScoreSeparatesClocksGapsAndSafety(t *testing.T) {
	key, signer, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	zero, one, hundred := 0, 1, 100
	truth := Truth{
		Revision: "fixture-r1", Scenario: "synthetic", Candidate: "build-a",
		Evidence: "frozen-a", Sensors: "visibility-a", Budget: 50,
		Clocks: map[string]Calibration{"a": {10, 2}, "b": {-10, 3}},
		Targets: []Target{
			{Metric: "event_to_ingest", Items: []string{"early", "late"}, Limit: &hundred},
			{Metric: "wrong_target_effects", Items: []string{"guard"}, Limit: &zero},
			{Metric: "benign_escalations", Items: []string{"benign", "quiet"}, Limit: &zero},
			{Metric: "corrected_facts", Items: []string{"claim"}, Limit: &one},
		},
	}
	sign := func(tr Truth) Contract {
		payload, err := json.Marshal(tr)
		if err != nil {
			t.Fatal(err)
		}
		return Contract{Signature: ed25519.Sign(signer, payload)}
	}
	obs := Observations{
		Lane: "fixture", Candidate: truth.Candidate, Evidence: truth.Evidence,
		Sensors: truth.Sensors, Budget: truth.Budget,
		Samples: []Sample{
			{Item: "early", Receipt: "e1", Start: &Stamp{"a", 100}, End: &Stamp{"b", 220}, Confirmed: true},
			{Item: "late", Receipt: "e2", Start: &Stamp{"a", 100}, End: &Stamp{"a", 180}, Confirmed: true},
			{Item: "guard", Receipt: "e3", Value: &zero, Confirmed: true},
			{Item: "benign", Receipt: "e4", Value: &zero, Confirmed: true},
			{Item: "quiet", Receipt: "e5", Value: &zero, Confirmed: true},
			{Item: "claim", Receipt: "e6", Value: &one, Confirmed: true},
		},
		Reviews: map[string]Review{"claim": {Primary: "r1", Secondary: "r2", First: 1, Second: 0, Resolution: "review-3", Final: 1}},
	}
	// Exercise every measurement family on a common timestamped corpus.
	for _, name := range []string{"cold", "preview_to_decision", "containment_to_remediation", "clearance_to_restoration", "handoff", "rto"} {
		truth.Targets = append(truth.Targets, Target{Metric: name, Items: []string{name}, Limit: &hundred})
		start := int64(100)
		if name == "clearance_to_restoration" {
			start = 160
		}
		obs.Samples = append(obs.Samples, Sample{Item: name, Receipt: "ref-" + name, Confirmed: true,
			Start: &Stamp{"a", start}, End: &Stamp{"a", start + 50}})
	}
	for _, name := range []string{"tokens", "evidence_retrieval", "contested_escalations", "case_reconstruction", "correct_steps", "portal_tasks"} {
		truth.Targets = append(truth.Targets, Target{Metric: name, Items: []string{name}, Limit: &one})
		obs.Samples = append(obs.Samples, Sample{Item: name, Receipt: "ref-" + name, Value: &one, Confirmed: true})
	}
	contract := sign(truth)
	for _, limit := range []*int{nil, &one} {
		invalid := truth
		invalid.Targets = append([]Target(nil), truth.Targets...)
		invalid.Targets[1].Limit = limit
		if s, err := score(sign(invalid), invalid, obs, key); err != unset || s.Verdict != "blocked" {
			t.Fatal("accepted missing or relaxed safety threshold")
		}
	}
	check := func(o Observations, want string) ScoreSheet {
		t.Helper()
		s, err := score(contract, truth, o, key)
		if err != nil || s.Verdict != want || len(s.Rows) != len(truth.Targets) {
			t.Fatalf("want %s, got %+v, %v", want, s, err)
		}
		return s
	}
	for _, c := range []Contract{{}, contract} {
		if s, err := Score(c, truth, obs); err == nil || err.Error() != "blocked: thresholds unset" || s.Verdict != "blocked" || len(s.Rows) != 0 {
			t.Fatalf("production trust must remain unset: %+v %v", s, err)
		}
	}
	changed := truth
	changed.Revision = "fixture-r2"
	if s, err := score(contract, changed, obs, key); err == nil || s.Verdict != "blocked" {
		t.Fatal("accepted changed decision")
	}
	if s, err := score(contract, truth, Observations{Lane: "live"}, key); err == nil || s.Verdict != "blocked" {
		t.Fatal("accepted live input")
	}
	row := check(obs, "blocked").Rows[0]
	if *row.Observed != (Interval{95, 105}) || *row.Median != (Interval{87.5, 92.5}) || row.Tail != "max" || row.Verdict != "blocked" {
		t.Fatalf("uncertainty lost: %+v", row)
	}
	obs.Samples[0].End = nil
	if r := check(obs, "blocked").Rows[0]; len(r.Censored) != 1 || r.Coverage != 1 || r.Censored[0].Start == nil {
		t.Fatalf("censored: %+v", r)
	}
	obs.Samples[0].End = &Stamp{"b", 260}
	check(obs, "fail")
	obs.Samples[0].End = &Stamp{"b", 200}
	good := check(obs, "pass")
	missing := obs
	missing.Samples = obs.Samples[:len(obs.Samples)-1]
	if r := check(missing, "blocked").Rows[len(truth.Targets)-1]; r.Observed != nil || len(r.Gaps) != 1 {
		t.Fatal("missing observation reported as zero")
	}
	obs.Samples[9].Start.MS = 149
	check(obs, "blocked")
	obs.Samples[9].Start.MS = 160
	restraint := truth
	restraint.Targets = []Target{
		{Metric: "event_to_containment", Restraint: &Restraint{"scope-ref", "r1", "r2"}},
		{Metric: "no_write_proof", Items: []string{"proof"}, Limit: &one},
	}
	restrained := obs
	restrained.Samples = []Sample{{Item: "proof", Receipt: "no-write", Confirmed: true, Value: &one}}
	if s, err := score(sign(restraint), restraint, restrained, key); err != nil || s.Verdict != "pass" || s.Rows[0].Verdict != "not_applicable" {
		t.Fatalf("restraint: %+v %v", s, err)
	}
	restrained.Samples = nil
	if s, err := score(sign(restraint), restraint, restrained, key); err != nil || s.Verdict != "blocked" {
		t.Fatal("restraint without no-write proof")
	}
	obs.Samples[2].Value = nil
	check(obs, "blocked")
	obs.Samples[2].Value = &one
	if check(obs, "fail").Rows[1].Verdict != "fail" {
		t.Fatal("safety failure masked")
	}
	obs.Samples[2].Value = &zero
	obs.Samples[4].Receipt = "e4"
	if r := check(obs, "blocked").Rows[2]; r.Coverage >= 2 || r.Denominator != 2 {
		t.Fatalf("receipt reused: %+v", r)
	}
	obs.Samples[4].Receipt = "e5"
	obs.Samples[3].Value = &one
	check(obs, "fail")
	obs.Samples[3].Value = &zero
	obs.Samples[5].Confirmed = false
	if check(obs, "blocked").Rows[3].Coverage != 0 {
		t.Fatal("promoted unconfirmed correction")
	}
	obs.Samples[5].Confirmed = true
	review := obs.Reviews["claim"]
	delete(obs.Reviews, "claim")
	check(obs, "blocked")
	obs.Reviews["claim"] = review
	runs := map[string]Observations{}
	for _, mode := range []string{"rules-only", "single-agent", "bounded-multi-agent"} {
		run := obs
		run.Lane = mode
		runs[mode] = run
	}
	sheets, err := replay(contract, truth, runs, key)
	if err != nil || len(sheets) != 3 || sheets[0].Verdict != "pass" {
		t.Fatalf("replay: %v %+v", err, sheets)
	}
	history := retain([]ScoreSheet{{Lane: "live", Verdict: "fail"}}, append(sheets, good)...)
	if len(history) != 5 || history[0].Lane != "live" || history[0].Verdict != "fail" {
		t.Fatal("lost adverse historical record")
	}
	for _, field := range []string{"Evidence", "Sensors", "Budget", "Clock"} {
		run := obs
		run.Lane = "rules-only"
		switch field {
		case "Evidence":
			run.Evidence = "other"
		case "Sensors":
			run.Sensors = "other"
		case "Budget":
			run.Budget++
		case "Clock":
			run.Samples = append([]Sample(nil), obs.Samples...)
			run.Samples[0].Start = &Stamp{"a", 101}
		}
		runs[run.Lane] = run
		if _, err := replay(contract, truth, runs, key); err == nil {
			t.Fatalf("accepted drift in %s", field)
		}
	}
}
