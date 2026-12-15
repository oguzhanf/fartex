package gateway

import (
	"strings"
	"testing"
)

func TestM5RoleConfigContract(t *testing.T) {
	if err := (RoleConfig{}).Validate(); err != nil {
		t.Fatalf("offline configuration: %v", err)
	}
	primary := Route{
		ID: "fixture", Provider: "fixture", Model: "fixture",
		EndpointFingerprint: strings.Repeat("a", 64),
		PolicyRevision:      "fixture-v1", RetentionRevision: "fixture-v1", SuiteRevision: "suite-v1",
		Capabilities:   RouteCapabilities{Tools: true, StructuredOutputs: true, TokenBoundMode: "fixture", OutputTokenField: "max_tokens"},
		AllowedEfforts: []Effort{EffortMedium, EffortXHigh},
	}
	second := primary
	second.ID, second.Provider, second.EndpointFingerprint = "fixture-b", "provider-b", strings.Repeat("b", 64)
	roles := map[AgentRole]RoleRoutes{AgentRoleLead: {Primary: primary, Second: &second}}
	if (RoleConfig{Roles: roles}).Validate() == nil {
		t.Fatal("accepted live mapping without owner decisions")
	}
	cfg, err := NewFixtureRoleConfig(roles)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []AgentRole{AgentRoleLead, AgentRoleAnalysis, AgentRoleBulkExtraction} {
		if _, err := NewFixtureRoleConfig(map[AgentRole]RoleRoutes{role: {Primary: primary}}); err != nil {
			t.Errorf("valid role %q: %v", role, err)
		}
	}
	if _, err := NewFixtureRoleConfig(map[AgentRole]RoleRoutes{"user": {Primary: primary}}); err == nil {
		t.Error("accepted unknown role")
	}
	shared := map[AgentRole]RoleRoutes{
		AgentRoleLead:     {Primary: primary, Second: &second},
		AgentRoleAnalysis: {Primary: second},
	}
	if _, err := NewFixtureRoleConfig(shared); err != nil {
		t.Fatalf("identical route reused by another role: %v", err)
	}
	changed := second
	changed.AllowedEfforts = []Effort{EffortMedium}
	shared[AgentRoleAnalysis] = RoleRoutes{Primary: changed}
	if _, err := NewFixtureRoleConfig(shared); err == nil {
		t.Error("accepted conflicting route metadata for the same ID across roles")
	}
	for name, mutate := range map[string]func(*Route){
		"missing route ID":      func(r *Route) { r.ID = "" },
		"missing provider":      func(r *Route) { r.Provider = "" },
		"missing model":         func(r *Route) { r.Model = "" },
		"missing fingerprint":   func(r *Route) { r.EndpointFingerprint = "" },
		"missing suite":         func(r *Route) { r.SuiteRevision = "" },
		"same provider":         func(r *Route) { r.Provider = primary.Provider },
		"same provider folded":  func(r *Route) { r.Provider = "Fixture" },
		"unknown policy":        func(r *Route) { r.PolicyRevision = "fixture-v2" },
		"unknown retention":     func(r *Route) { r.RetentionRevision = "fixture-v2" },
		"unknown effort":        func(r *Route) { r.AllowedEfforts = []Effort{"maximum"} },
		"provider URL":          func(r *Route) { r.Provider = "https://example.invalid" },
		"credential in fixture": func(r *Route) { r.CredentialRef = "config-ref" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := second
			mutate(&bad)
			if _, err := NewFixtureRoleConfig(map[AgentRole]RoleRoutes{
				AgentRoleLead: {Primary: primary, Second: &bad},
			}); err == nil {
				t.Fatal("accepted invalid fallback")
			}
		})
	}
	req := exampleTurn()
	req.Effort = EffortXHigh
	req.OutputSchema = []byte(`{"type":"object"}`)
	if req.Validate() == nil || primary.ValidateRequest(req) != nil {
		t.Fatal("extended request must require a capable route")
	}
	req.Effort = EffortMax
	if primary.ValidateRequest(req) == nil {
		t.Fatal("accepted effort outside route")
	}
	run := RunReference{ActorID: "actor", RunID: "run", CaseID: "case", LeaseGeneration: 1}
	turn, err := cfg.FixtureTurn(run, AgentRoleLead, []byte(`{"turn_id":"turn-1","projection":{"revision":1}}`))
	if err != nil || turn.Run != run || turn.TurnID != "turn-1" {
		t.Fatalf("fixture lost server identity: %+v %v", turn, err)
	}
	for _, extra := range []string{
		`"provider_url":"https://example.invalid"`, `"tool":"arbitrary_tool"`,
		`"actor_id":"other"`, `"run_id":"other"`, `"case_id":"other"`,
	} {
		body := `{"turn_id":"turn-1","projection":{"revision":1},` + extra + `}`
		if _, err := cfg.FixtureTurn(run, AgentRoleLead, []byte(body)); err == nil {
			t.Errorf("accepted fixture field %s", extra)
		}
	}
	result := TurnResult{UsageKnown: true, StructuredOutput: []byte(`{}`), RawStopCode: "end_turn",
		Usage: Usage{InputTokens: 10, UncachedInputTokens: 1, CacheReadInputTokens: 2,
			CacheWrite5mInputTokens: 3, CacheWrite1hInputTokens: 4}}
	if err := result.ValidateMetadata(); err != nil {
		t.Fatal(err)
	}
	rates := InputRates{Uncached: 2, CacheRead: 1, CacheWrite5m: 4, CacheWrite1h: 5}
	if charge, err := result.Usage.InputCharge(rates); err != nil || charge != 36 {
		t.Fatalf("bucket charge = %d, %v", charge, err)
	}
	result.Usage.InputTokens++
	if result.ValidateMetadata() == nil {
		t.Fatal("accepted inconsistent input total")
	}
	result.Usage = Usage{InputTokens: 10}
	if charge, err := result.Usage.InputCharge(rates); err != nil || charge != 50 {
		t.Fatalf("total-only charge = %d, %v", charge, err)
	}
	if err := result.ValidateMetadata(); err != nil {
		t.Fatal(err)
	}
	result.RawStopCode = strings.Repeat("a", 65)
	if result.ValidateMetadata() == nil {
		t.Fatal("accepted oversized stop code")
	}
}
