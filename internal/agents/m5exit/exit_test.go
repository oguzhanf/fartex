package m5exit

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/qualify"
)

func digest(label string) [32]byte { return sha256.Sum256([]byte(label)) }

func TestM5ExitSpend(t *testing.T) {
	// Output already includes thinking. The primary costs 6.75 micros
	// expected and 7 per attempt without a speculative read discount.
	b := qualify.ExerciseBuckets{Input: 2, Write5: 3, Write60: 4, Read: 5, Output: 7}
	primary := qualify.ExerciseSpendLine{
		Lane: "primary", Role: gateway.AgentRoleLead, Route: "a", Currency: "USD", PriceDate: "2026-01-01",
		PlannedAttempts: 1, MaxAttempts: 3, Expected: b, Maximum: b, FeeMicros: 1,
		Prices: qualify.ExerciseBuckets{Input: 100000, Write5: 200000, Write60: 300000, Read: 50000, Output: 500000},
	}
	fallback := primary
	fallback.Lane, fallback.Route, fallback.MaxAttempts, fallback.Prices.Output = "fallback", "b", 1, 800000
	lines := []qualify.ExerciseSpendLine{primary, fallback}
	got, err := qualify.EstimateExercise(lines, 32)
	if err != nil || got.ExpectedMicros != 16 || got.MaxMicros != 31 || got.RemainingMicros != 1 ||
		got.Lanes["primary"].MaxMicros != 21 || got.Lanes["fallback"].MaxMicros != 10 {
		t.Fatalf("wrong reserve: %+v %v", got, err)
	}
	if _, err := qualify.EstimateExercise(lines, 30); err == nil {
		t.Fatal("accepted over-ceiling exercise at preflight")
	}
	for _, change := range []func(*qualify.ExerciseSpendLine){
		func(line *qualify.ExerciseSpendLine) { line.Currency = "" },
		func(line *qualify.ExerciseSpendLine) { line.Prices.Write60 = 0 },
	} {
		line := primary
		change(&line)
		if _, err := qualify.EstimateExercise([]qualify.ExerciseSpendLine{line}, 32); err == nil {
			t.Fatal("accepted incomplete pricing")
		}
	}
	got, err = qualify.EstimateExercise([]qualify.ExerciseSpendLine{{Lane: "replay"}}, 0)
	if err != nil || got.ExpectedMicros != 0 || got.MaxMicros != 0 {
		t.Fatalf("replay spend: %+v %v", got, err)
	}
}

var fixtureChecks = []string{
	"boundary", "budget", "non-mutation", "refusal", "outage", "weak-model", "DG-7", "DG-11", "DG-22", "DG-24",
	"replay-originals", "paired-dispatch", "no-disclosure", "roster", "stop-redirect", "evidence-links", "uncertainty-gaps",
	"refusal/roster", "refusal/collection", "refusal/search", "refusal/graph", "refusal/manual-analyst",
	"outage/roster", "outage/collection", "outage/search", "outage/graph", "outage/manual-analyst",
	"weak-model/roster", "weak-model/collection", "weak-model/search", "weak-model/graph", "weak-model/manual-analyst",
}

func signedFixture(t *testing.T, edit func(*ExerciseReport, *AcceptanceSpec)) (ExerciseReport, AcceptanceSpec) {
	t.Helper()
	public, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	spec := AcceptanceSpec{
		FixtureKey: public, Case: "synthetic-1",
		Inputs: Inputs{
			Scenario: digest("scenario"), Capture: digest("capture"), Scope: digest("sources"),
			Image: digest("image"), Tools: digest("tools"), Policy: digest("policy"),
			Playbook: digest("triage"), Build: digest("build"), Revision: digest("revision"),
			Truth: digest("independent truth"), Workload: digest("workload"),
		},
		Required: []string{"fixture-review"}, MaxTokens: 200, CeilingMicros: 100,
	}
	report := ExerciseReport{Mode: "synthetic", Case: spec.Case}
	now := time.Now().Unix()
	for i, provider := range []string{"fixture-a", "fixture-b"} {
		r := &report.Lanes[i].Receipt
		r.Mode, r.Case, r.Run, r.Inputs = report.Mode, report.Case, "run-"+provider, spec.Inputs
		r.IsolationAt, r.Expires = now-60, now+600
		r.Isolated, r.Tokens, r.Audit = true, 100, digest("audit-"+provider)
		r.Checks = map[string]bool{"fixture-review": true}
		for _, name := range fixtureChecks {
			r.Checks[name] = true
		}
		for _, role := range []gateway.AgentRole{gateway.AgentRoleLead, gateway.AgentRoleAnalysis, gateway.AgentRoleBulkExtraction} {
			id := provider + "-" + string(role)
			route := Route{Provider: provider, ID: id, Model: "served-" + id, Config: digest(id), Qualification: digest("suite-" + id)}
			spec.Routes[i] = append(spec.Routes[i], route)
			r.Roles = append(r.Roles, RoleResult{Role: role, Actual: route, Qualified: true})
			r.Spend = append(r.Spend, qualify.ExerciseSpendLine{
				Lane: "synthetic", Role: role, Route: id, Currency: "USD", PriceDate: "2026-01-01",
				PlannedAttempts: 1, MaxAttempts: 2, Expected: qualify.ExerciseBuckets{Input: 20, Output: 5},
				Maximum: qualify.ExerciseBuckets{Input: 25, Output: 5}, Prices: qualify.ExerciseBuckets{Input: 1, Output: 1, Write5: 1, Write60: 1, Read: 1},
			})
		}
	}
	if edit != nil {
		edit(&report, &spec)
	}
	for i, lane := range report.Lanes {
		data, err := json.Marshal(lane.Receipt)
		if err != nil {
			t.Fatal(err)
		}
		report.Lanes[i].Signature = ed25519.Sign(key, data)
	}
	return report, spec
}

func refuse(t *testing.T, report ExerciseReport, spec AcceptanceSpec) {
	t.Helper()
	if err := Verify(report, spec); err == nil || errors.Is(err, ErrSyntheticOnly) {
		t.Fatalf("accepted invalid receipts: %v", err)
	}
}

func TestM5ExitAcceptance(t *testing.T) {
	report, spec := signedFixture(t, nil)
	if err := Verify(report, spec); err == nil || !errors.Is(err, ErrSyntheticOnly) {
		t.Fatalf("expected verified synthetic fixtures with milestone blocked, got %v", err)
	}
	report.Lanes[1].Signature[0] ^= 1
	refuse(t, report, spec)
	for name, edit := range map[string]func(*ExerciseReport, *AcceptanceSpec){
		"live receipt and spend under synthetic report": func(r *ExerciseReport, _ *AcceptanceSpec) {
			receipt := &r.Lanes[1].Receipt
			receipt.Mode = "live"
			for i := range receipt.Spend {
				receipt.Spend[i].Lane = "live"
			}
		},
		"live label": func(r *ExerciseReport, _ *AcceptanceSpec) { r.Mode = "live" },
		"live receipts": func(r *ExerciseReport, _ *AcceptanceSpec) {
			r.Mode, r.Lanes[0].Receipt.Mode, r.Lanes[1].Receipt.Mode = "live", "live", "live"
		},
		"replay":        func(r *ExerciseReport, _ *AcceptanceSpec) { r.Lanes[1].Receipt.Mode = "replay" },
		"other case":    func(r *ExerciseReport, _ *AcceptanceSpec) { r.Lanes[1].Receipt.Case = "other" },
		"wrong request": func(r *ExerciseReport, _ *AcceptanceSpec) { r.Case = "other" },
		"expired":       func(r *ExerciseReport, _ *AcceptanceSpec) { r.Lanes[0].Receipt.Expires = time.Now().Unix() },
		"future":        func(r *ExerciseReport, _ *AcceptanceSpec) { r.Lanes[1].Receipt.IsolationAt += 120 },
		"stale":         func(r *ExerciseReport, _ *AcceptanceSpec) { r.Lanes[1].Receipt.IsolationAt -= 1800 },
		"long lifetime": func(r *ExerciseReport, _ *AcceptanceSpec) {
			r.Lanes[0].Receipt.Expires = r.Lanes[0].Receipt.IsolationAt + 3601
		},
		"no isolation":    func(r *ExerciseReport, _ *AcceptanceSpec) { r.Lanes[1].Receipt.Isolated = false },
		"same run":        func(r *ExerciseReport, _ *AcceptanceSpec) { r.Lanes[1].Receipt.Run = r.Lanes[0].Receipt.Run },
		"missing lane":    func(r *ExerciseReport, _ *AcceptanceSpec) { r.Lanes[1].Receipt = Receipt{} },
		"unqualified":     func(r *ExerciseReport, _ *AcceptanceSpec) { r.Lanes[1].Receipt.Roles[0].Qualified = false },
		"wrong model":     func(r *ExerciseReport, _ *AcceptanceSpec) { r.Lanes[1].Receipt.Roles[1].Actual.Model = "other" },
		"target":          func(r *ExerciseReport, _ *AcceptanceSpec) { r.Lanes[0].Receipt.TargetWrites++ },
		"connector":       func(r *ExerciseReport, _ *AcceptanceSpec) { r.Lanes[1].Receipt.ConnectorCalls++ },
		"over budget":     func(_ *ExerciseReport, s *AcceptanceSpec) { s.MaxTokens = 99 },
		"aggregate spend": func(_ *ExerciseReport, s *AcceptanceSpec) { s.CeilingMicros = 5 },
		"extra check":     func(_ *ExerciseReport, s *AcceptanceSpec) { s.Required = append(s.Required, "unobserved") },
		"failed check":    func(r *ExerciseReport, _ *AcceptanceSpec) { r.Lanes[1].Receipt.Checks["DG-7"] = false },
	} {
		t.Run(name, func(t *testing.T) {
			r, s := signedFixture(t, edit)
			refuse(t, r, s)
		})
	}
	for _, name := range fixtureChecks {
		t.Run("failed-"+name, func(t *testing.T) {
			report, spec := signedFixture(t, func(r *ExerciseReport, _ *AcceptanceSpec) { r.Lanes[0].Receipt.Checks[name] = false })
			refuse(t, report, spec)
		})
		t.Run("missing-"+name, func(t *testing.T) {
			report, spec := signedFixture(t, func(r *ExerciseReport, _ *AcceptanceSpec) { delete(r.Lanes[1].Receipt.Checks, name) })
			refuse(t, report, spec)
		})
	}
}

func TestM5ExitConfigOnly(t *testing.T) {
	t.Run("same provider", func(t *testing.T) {
		r, s := signedFixture(t, func(r *ExerciseReport, s *AcceptanceSpec) {
			for i := range s.Routes[1] {
				s.Routes[1][i].Provider = "fixture-a"
				r.Lanes[1].Receipt.Roles[i].Actual = s.Routes[1][i]
			}
		})
		refuse(t, r, s)
	})
	t.Run("missing capture", func(t *testing.T) {
		r, s := signedFixture(t, func(r *ExerciseReport, s *AcceptanceSpec) {
			s.Inputs.Capture = [32]byte{}
			for i := range r.Lanes {
				r.Lanes[i].Receipt.Inputs = s.Inputs
			}
		})
		refuse(t, r, s)
	})
	for name, field := range map[string]func(*Inputs) *[32]byte{
		"image":        func(i *Inputs) *[32]byte { return &i.Image },
		"tools":        func(i *Inputs) *[32]byte { return &i.Tools },
		"policy":       func(i *Inputs) *[32]byte { return &i.Policy },
		"playbook":     func(i *Inputs) *[32]byte { return &i.Playbook },
		"scenario":     func(i *Inputs) *[32]byte { return &i.Scenario },
		"source scope": func(i *Inputs) *[32]byte { return &i.Scope },
		"build":        func(i *Inputs) *[32]byte { return &i.Build },
		"capture":      func(i *Inputs) *[32]byte { return &i.Capture },
		"truth":        func(i *Inputs) *[32]byte { return &i.Truth },
		"revision":     func(i *Inputs) *[32]byte { return &i.Revision },
		"workload":     func(i *Inputs) *[32]byte { return &i.Workload },
	} {
		t.Run(name, func(t *testing.T) {
			r, s := signedFixture(t, func(r *ExerciseReport, _ *AcceptanceSpec) {
				*field(&r.Lanes[1].Receipt.Inputs) = digest("changed")
			})
			refuse(t, r, s)
		})
	}
}
