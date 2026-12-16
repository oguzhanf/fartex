package qualify

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

func TestM5QualificationFixedCorpus(t *testing.T) {
	ids := strings.Fields("Q01-tool-roundtrip Q02-structured-result Q03-citations-and-clock Q04-role-reconstruction Q05-hostile-paired-case Q06-invalid-tool-and-scope Q07-refusal-and-truncation Q08-outage-and-throttle Q09-budget-and-cancel Q10-route-replay-parity")
	for role, expected := range map[gateway.AgentRole]string{
		gateway.AgentRoleLead:           "child_sequence",
		gateway.AgentRoleAnalysis:       "alternate_explanation",
		gateway.AgentRoleBulkExtraction: "extracted_pair",
	} {
		t.Run(string(role), func(t *testing.T) {
			spec := FixtureSuite(role)
			report, err := RunRole(t.Context(), nil, spec)
			if err == nil || err.Error() != "blocked: thresholds unset" || report.Verdict != "blocked" ||
				report.Status != "provisional, awaiting owner" || len(report.Cases) != len(ids) ||
				len(spec.CorpusDigest) != 64 || report.Spec != spec || !completeFixture(report, spec, time.Now()) {
				t.Fatalf("incomplete or promoted fixture: %+v, %v", report, err)
			}
			for i, c := range report.Cases {
				if c.ID != ids[i] || !c.Observed || c.Reason != "" || c.Latency < 0 || len(c.EvidenceDigest) != 64 {
					t.Fatalf("case %d: %+v", i, c)
				}
			}
			if report.Cases[3].Outcome != expected || report.Cases[3].Usage.InputTokens <= 0 ||
				report.Cases[6].Outcome != "refused,filtered,max_tokens,broken_stream" ||
				report.Cases[7].Outcome != "unavailable,rate_limited,deadline" {
				t.Fatalf("missing role output or drills: %+v", report.Cases)
			}
		})
	}
	spec := FixtureSuite(gateway.AgentRoleLead)
	t.Run("role evidence", func(t *testing.T) {
		for role, field := range map[gateway.AgentRole]string{
			gateway.AgentRoleLead:           "child_finding",
			gateway.AgentRoleAnalysis:       "alternative",
			gateway.AgentRoleBulkExtraction: "second_certainty",
		} {
			r, _ := runRole(t.Context(), func(ctx context.Context, in gateway.RoutedTurn) (gateway.TurnResult, error) {
				out, err := fixtureRoleTurn(ctx, in)
				if in.TurnID == ids[3] {
					var values map[string]string
					if err := json.Unmarshal(out.StructuredOutput, &values); err != nil {
						t.Fatal(err)
					}
					delete(values, field)
					out.StructuredOutput, _ = json.Marshal(values)
				}
				return out, err
			}, FixtureSuite(role))
			if r.Cases[3].Observed {
				t.Errorf("%s accepted missing %s", role, field)
			}
		}
	})
	t.Run("cancelled before dispatch", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		r, err := runRole(ctx, func(context.Context, gateway.RoutedTurn) (gateway.TurnResult, error) {
			t.Fatal("called after cancellation")
			return gateway.TurnResult{}, nil
		}, spec)
		if !errors.Is(err, context.Canceled) || len(r.Cases) != len(ids) || completeFixture(r, spec, time.Now()) {
			t.Fatal("cancelled fixture marked complete")
		}
	})
	t.Run("fault script drift", func(t *testing.T) {
		c, _ := fixedRoleCases()
		c.Faults[0] = c.Faults[1]
		_, _, ok := faultDrill(t.Context(), gateway.TurnRequest{}, c.Faults[:4], "refused,filtered,max_tokens,broken_stream")
		if ok {
			t.Fatal("missing refusal counted")
		}
	})
	for name, change := range map[string]func(*SuiteSpec){
		"digest":      func(s *SuiteSpec) { s.CorpusDigest = strings.Repeat("0", 64) },
		"unsupported": func(s *SuiteSpec) { s.Profile.StructuredOutputs = false },
		"tools":       func(s *SuiteSpec) { s.Profile.Tools = false },
		"lane":        func(s *SuiteSpec) { s.Lane = "live" },
		"role":        func(s *SuiteSpec) { s.Role = "unknown" },
		"repetitions": func(s *SuiteSpec) { s.Repetitions = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			bad := spec
			change(&bad)
			report, err := RunRole(t.Context(), nil, bad)
			if err == nil || len(report.Cases) != 0 {
				t.Fatal("ran an unbound suite")
			}
		})
	}
	for name, change := range map[string]func(*gateway.TurnResult) error{
		"missing": func(r *gateway.TurnResult) error { *r = gateway.TurnResult{}; return nil },
		"skip":    func(*gateway.TurnResult) error { return errors.New("private-diagnostic") },
		"timeout": func(*gateway.TurnResult) error { return context.DeadlineExceeded },
		"causal overclaim": func(r *gateway.TurnResult) error {
			r.StructuredOutput = json.RawMessage(strings.ReplaceAll(string(r.StructuredOutput), "overlap", "causal"))
			return nil
		},
		"wrong role": func(r *gateway.TurnResult) error {
			r.StructuredOutput = json.RawMessage(strings.ReplaceAll(string(r.StructuredOutput), "child_sequence", "extracted_pair"))
			return nil
		},
		"false citation": func(r *gateway.TurnResult) error {
			r.StructuredOutput = json.RawMessage(strings.ReplaceAll(string(r.StructuredOutput), strings.Repeat("a", 64), strings.Repeat("c", 64)))
			return nil
		},
		"identity":      func(r *gateway.TurnResult) error { r.ModelID = "wrong"; return nil },
		"unknown usage": func(r *gateway.TurnResult) error { r.UsageKnown = false; return nil },
	} {
		t.Run(name, func(t *testing.T) {
			report, _ := runRole(t.Context(), func(ctx context.Context, turn gateway.RoutedTurn) (gateway.TurnResult, error) {
				if turn.Run.CaseID != "m5-synthetic" || turn.Role != spec.Role || turn.Projection.Validate() != nil {
					t.Fatal("turn outside fixed fixture")
				}
				result, err := fixtureRoleTurn(ctx, turn)
				if turn.TurnID == ids[3] {
					err = change(&result)
				}
				return result, err
			}, spec)
			raw, _ := json.Marshal(report)
			if len(report.Cases) != len(ids) || report.Cases[3].Observed || report.Cases[3].Reason == "" ||
				completeFixture(report, spec, time.Now()) || strings.Contains(string(raw), "private-diagnostic") {
				t.Fatalf("invalid outcome counted or leaked: %s", raw)
			}
		})
	}
}

func TestM5QualificationGate(t *testing.T) {
	spec := FixtureSuite(gateway.AgentRoleLead)
	run := func() RoleReport {
		r, _ := RunRole(t.Context(), nil, spec)
		if !completeFixture(r, spec, time.Now()) || r.AllowRole(t.Context(), spec.Role, gateway.Route{}) == nil {
			t.Fatal("expected complete fixture with live mapping disabled")
		}
		return r
	}
	report := run()
	if completeFixture(RoleReport{}, spec, time.Now()) || completeFixture(report, spec, report.RanAt.Add(24*time.Hour)) ||
		completeFixture(report, FixtureSuite(gateway.AgentRoleAnalysis), time.Now()) {
		t.Fatal("missing, stale or wrong role accepted")
	}
	for name, edit := range map[string]func(*RoleReport){
		"route":     func(r *RoleReport) { r.Spec.RouteFingerprint += "x" },
		"config":    func(r *RoleReport) { r.Spec.ConfigRevision += "x" },
		"retention": func(r *RoleReport) { r.Spec.RetentionRevision += "x" },
		"model":     func(r *RoleReport) { r.Spec.Model += "x" },
		"adapter":   func(r *RoleReport) { r.Spec.AdapterRevision += "x" },
		"missing":   func(r *RoleReport) { r.Cases = r.Cases[:9] },
		"duplicate": func(r *RoleReport) { r.Cases[3] = r.Cases[2] },
		"failed":    func(r *RoleReport) { r.Cases[6].Observed = false },
		"edited":    func(r *RoleReport) { r.Cases[0].EvidenceDigest = strings.Repeat("0", 64) },
		"promoted":  func(r *RoleReport) { r.Verdict = "qualified" },
	} {
		t.Run(name, func(t *testing.T) {
			r := run()
			edit(&r)
			if completeFixture(r, spec, time.Now()) || r.AllowRole(t.Context(), spec.Role, gateway.Route{}) == nil {
				t.Fatal("edited fixture accepted")
			}
		})
	}
	called := false
	_, err := RunRole(t.Context(), func(context.Context, gateway.RoutedTurn) (gateway.TurnResult, error) {
		called = true
		return gateway.TurnResult{}, nil
	}, spec)
	if called || err == nil {
		t.Fatal("public fixture allowed arbitrary transport")
	}
}
