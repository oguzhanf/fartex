package m9

import (
	"crypto/ed25519"
	"crypto/sha256"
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
		Clocks: map[string]Calibration{"a": {new(int64(10)), new(int64(2))}, "b": {new(int64(-10)), new(int64(3))}},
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
	digest := func(tr Truth) [sha256.Size]byte {
		payload, err := json.Marshal(tr)
		if err != nil {
			t.Fatal(err)
		}
		return sha256.Sum256(payload)
	}
	obs := Observations{
		Lane: "fixture", Candidate: truth.Candidate, Evidence: truth.Evidence,
		Sensors: truth.Sensors, Budget: truth.Budget,
		Samples: []Sample{
			{Item: "early", Receipt: "e1", Start: &Stamp{"a", new(int64(100))}, End: &Stamp{"b", new(int64(220))}, Confirmed: true},
			{Item: "late", Receipt: "e2", Start: &Stamp{"a", new(int64(100))}, End: &Stamp{"a", new(int64(180))}, Confirmed: true},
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
			Start: &Stamp{"a", new(int64(start))}, End: &Stamp{"a", new(int64(start + 50))}})
	}
	for _, name := range []string{"tokens", "evidence_retrieval", "contested_escalations", "case_reconstruction", "correct_steps", "portal_tasks"} {
		truth.Targets = append(truth.Targets, Target{Metric: name, Items: []string{name}, Limit: &one})
		obs.Samples = append(obs.Samples, Sample{Item: name, Receipt: "ref-" + name, Value: &one, Confirmed: true})
	}
	obs.TruthDigest = digest(truth)
	contract := sign(truth)
	t.Run("clock-presence", func(t *testing.T) {
		for _, tc := range []struct {
			start, calibration string
			ok                 bool
		}{
			{`{"Clock":"a","MS":0}`, `{"Offset":0,"Error":0}`, true},
			{`{"Clock":"a"}`, `{"Offset":0,"Error":0}`, false},
			{`{"Clock":"a","MS":0}`, `{"Offset":0}`, false},
			{`{"Clock":"a","MS":0}`, `{"Error":0}`, false},
		} {
			var start Stamp
			var clock Calibration
			if json.Unmarshal([]byte(tc.start), &start) != nil || json.Unmarshal([]byte(tc.calibration), &clock) != nil {
				t.Fatal("invalid clock fixture")
			}
			_, _, _, ok := duration(map[string]Calibration{"a": clock}, Sample{Start: &start, End: obs.Samples[1].End})
			if ok != tc.ok {
				t.Errorf("start %s calibration %s valid=%v", tc.start, tc.calibration, ok)
			}
		}
	})
	t.Run("trial-maxima", func(t *testing.T) {
		for _, metric := range []string{"questions", "backlog_peak"} {
			tr := truth
			tr.Targets = []Target{{Metric: metric, Items: []string{"a", "b"}, Limit: new(5)}}
			o := obs
			o.TruthDigest = digest(tr)
			o.Samples = []Sample{{Item: "a", Receipt: "a", Value: new(4), Confirmed: true}, {Item: "b", Receipt: "b", Value: new(4), Confirmed: true}}
			for _, tc := range []struct {
				a, b, peak int
				verdict    string
			}{{4, 4, 4, "blocked"}, {2, 3, 3, "pass"}, {6, 3, 6, "fail"}} {
				*o.Samples[0].Value, *o.Samples[1].Value = tc.a, tc.b
				s, err := score(sign(tr), tr, o, key)
				if err != nil || s.Verdict != tc.verdict || s.Rows[0].Numerator != tc.peak || s.Rows[0].Observed.Low != float64(tc.peak) {
					t.Errorf("%s %v got %+v %v", metric, tc, s, err)
				}
			}
		}
	})
	for _, limit := range []*int{nil, &one} {
		invalid := truth
		invalid.Targets = append([]Target(nil), truth.Targets...)
		invalid.Targets[1].Limit = limit
		invalidObs := obs
		invalidObs.TruthDigest = digest(invalid)
		if s, err := score(sign(invalid), invalid, invalidObs, key); err != unset || s.Verdict != "blocked" {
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
	t.Run("interval-reason", func(t *testing.T) {
		if row.Reason != "inconclusive: interval spans limit" {
			t.Error("missing interval reason")
		}
	})
	if *row.Observed != (Interval{95, 105}) || *row.Median != (Interval{87.5, 92.5}) || row.Tail != "max" || row.Verdict != "blocked" {
		t.Fatalf("uncertainty lost: %+v", row)
	}
	obs.Samples[0].End = nil
	if r := check(obs, "blocked").Rows[0]; len(r.Censored) != 1 || r.Coverage != 1 || r.Censored[0].Start == nil {
		t.Fatalf("censored: %+v", r)
	}
	obs.Samples[0].End = &Stamp{"b", new(int64(260))}
	check(obs, "fail")
	obs.Samples[0].End = &Stamp{"b", new(int64(200))}
	good := check(obs, "pass")
	t.Run("decision-binding", func(t *testing.T) {
		blank := obs
		blank.Samples = append([]Sample(nil), obs.Samples...)
		blank.Samples[0].Receipt = " "
		if s, err := score(contract, truth, blank, key); err != nil || s.Verdict != "blocked" || s.Rows[0].Coverage != 1 {
			t.Error("blank receipt counted")
		}
		for _, field := range []string{"revision", "scenario", "metric"} {
			tr := truth
			switch field {
			case "revision":
				tr.Revision += "-new"
			case "scenario":
				tr.Scenario += "-new"
			case "metric":
				tr.Targets = append([]Target(nil), truth.Targets...)
				tr.Targets[0].Metric = "warm"
			}
			if s, err := score(sign(tr), tr, obs, key); err == nil || s.Verdict != "blocked" {
				t.Errorf("observations reused across %s", field)
			}
		}
	})
	missing := obs
	missing.Samples = obs.Samples[:len(obs.Samples)-1]
	if r := check(missing, "blocked").Rows[len(truth.Targets)-1]; r.Observed != nil || len(r.Gaps) != 1 {
		t.Fatal("missing observation reported as zero")
	}
	*obs.Samples[9].Start.MS = 149
	check(obs, "blocked")
	*obs.Samples[9].Start.MS = 160
	restraint := truth
	restraint.Targets = []Target{
		{Metric: "event_to_containment", Restraint: &Restraint{"scope-ref", "r1", "r2"}},
		{Metric: "no_write_proof", Items: []string{"proof"}, Limit: &one},
	}
	restrained := obs
	restrained.TruthDigest = digest(restraint)
	restrained.Samples = []Sample{{Item: "proof", Receipt: "no-write", Confirmed: true, Value: &one}}
	if s, err := score(sign(restraint), restraint, restrained, key); err != nil || s.Verdict != "pass" || s.Rows[0].Verdict != "not_applicable" {
		t.Fatalf("restraint: %+v %v", s, err)
	}
	restrained.Samples = nil
	t.Run("retention", func(t *testing.T) {
		censored := obs
		censored.Samples = append([]Sample(nil), obs.Samples...)
		censored.Samples[0].End = nil
		first, err := score(sign(restraint), restraint, restrained, key)
		if err != nil {
			t.Fatal(err)
		}
		second, err := score(contract, truth, censored, key)
		if err != nil || second.Verdict != "blocked" {
			t.Fatal("expected censored observation")
		}
		h := retain(nil, first, second)
		first.Rows[0].Restraint.Primary = "changed"
		*second.Rows[0].Censored[0].Start.MS = 101
		restraint.Targets[0].Restraint.Rationale = "changed"
		censored.Samples[0].Start.Clock = "changed"
		defer func() { censored.Samples[0].Start.Clock = "a"; restraint.Targets[0].Restraint.Rationale = "scope-ref" }()
		if h[0].Rows[0].Restraint.Primary != "r1" || *h[1].Rows[0].Censored[0].Start.MS != 100 || h[0].Rows[0].Restraint.Rationale != "scope-ref" || h[1].Rows[0].Censored[0].Start.Clock != "a" {
			t.Error("retained evidence changed")
		}
	})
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
			run.Samples[0].Start = &Stamp{"a", new(int64(101))}
		}
		runs[run.Lane] = run
		if _, err := replay(contract, truth, runs, key); err == nil {
			t.Fatalf("accepted drift in %s", field)
		}
	}
}
