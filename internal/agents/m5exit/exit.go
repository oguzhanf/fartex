// Package m5exit compares two signed, synthetic provider exercises. It has
// no live trust anchor, admission authority or milestone success path.
package m5exit

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/qualify"
)

// ErrSyntheticOnly distinguishes a complete fixture comparison from bad
// evidence. Both outcomes block the milestone.
var ErrSyntheticOnly = errors.New("synthetic checks complete, live M5 exit blocked")

// Inputs are independent manifest digests held fixed across both runs.
type Inputs struct {
	Scenario, Capture, Scope, Image, Tools, Policy [32]byte
	Playbook, Build, Revision, Truth, Workload     [32]byte
}

type Route struct {
	Provider, ID, Model   string
	Config, Qualification [32]byte
}

type RoleResult struct {
	Role      gateway.AgentRole
	Actual    Route
	Qualified bool
}

// Receipt is the entire signed payload. IsolationAt and Expires are Unix
// seconds. The audit digest identifies the service observations for this run.
type Receipt struct {
	Mode, Case, Run              string
	Inputs                       Inputs
	IsolationAt, Expires         int64
	Isolated                     bool
	Audit                        [32]byte
	TargetWrites, ConnectorCalls int64
	Tokens                       int64
	Roles                        []RoleResult
	Spend                        []qualify.ExerciseSpendLine
	Checks                       map[string]bool
}

type SignedReceipt struct {
	Receipt   Receipt
	Signature []byte
}

type ExerciseReport struct {
	Mode, Case string
	Lanes      [2]SignedReceipt
}

// AcceptanceSpec comes from the fixture harness independently of the report.
// Routes, results and price lines use lead, analysis, bulk extraction order.
type AcceptanceSpec struct {
	FixtureKey               ed25519.PublicKey
	Case                     string
	Inputs                   Inputs
	Routes                   [2][]Route
	Required                 []string
	MaxTokens, CeilingMicros int64
}

func (i Inputs) complete() bool {
	for _, d := range [][32]byte{i.Scenario, i.Capture, i.Scope, i.Image, i.Tools, i.Policy,
		i.Playbook, i.Build, i.Revision, i.Truth, i.Workload} {
		if d == ([32]byte{}) {
			return false
		}
	}
	return true
}

// Verify never returns nil. A caller-provided fixture key can authenticate
// only synthetic observations. No receipt can assert live authorization.
func Verify(report ExerciseReport, spec AcceptanceSpec) error {
	if report.Mode != "synthetic" || strings.TrimSpace(spec.Case) == "" || report.Case != spec.Case ||
		len(spec.FixtureKey) != ed25519.PublicKeySize || !spec.Inputs.complete() ||
		spec.MaxTokens <= 0 || spec.CeilingMicros <= 0 {
		return errors.New("blocked: incomplete or non-synthetic exercise")
	}
	checks := []string{
		"boundary", "budget", "non-mutation", "refusal", "outage", "weak-model", "DG-7", "DG-11", "DG-22", "DG-24",
		"replay-originals", "paired-dispatch", "no-disclosure", "roster", "stop-redirect", "evidence-links", "uncertainty-gaps",
	}
	for _, condition := range []string{"refusal", "outage", "weak-model"} {
		for _, workflow := range []string{"roster", "collection", "search", "graph", "manual-analyst"} {
			checks = append(checks, condition+"/"+workflow)
		}
	}
	checks = append(checks, spec.Required...)
	now := time.Now().Unix()
	var lines []qualify.ExerciseSpendLine
	for i, signed := range report.Lanes {
		r := signed.Receipt
		payload, err := json.Marshal(r)
		if err != nil || !ed25519.Verify(spec.FixtureKey, payload, signed.Signature) {
			return errors.New("blocked: invalid fixture signature")
		}
		// Apply the same half-hour freshness and one-hour lifetime bounds
		// as the M3 isolation fixture. The clock is outside the report.
		if r.Mode != report.Mode || r.Case != spec.Case || strings.TrimSpace(r.Run) == "" ||
			!r.Isolated || r.IsolationAt > now || r.IsolationAt < now-1800 ||
			r.Expires <= now || r.Expires > r.IsolationAt+3600 {
			return errors.New("blocked: invalid fixture isolation or case binding")
		}
		if r.Inputs != spec.Inputs {
			return errors.New("blocked: changed exercise inputs")
		}
		if r.Audit == ([32]byte{}) || r.TargetWrites != 0 || r.ConnectorCalls != 0 || r.Tokens <= 0 || r.Tokens > spec.MaxTokens {
			return errors.New("blocked: missing audit, unauthorized execution or invalid usage")
		}
		for _, name := range checks {
			if strings.TrimSpace(name) == "" || !r.Checks[name] {
				return errors.New("blocked: required exercise check missing or failed")
			}
		}
		if !r.matchesRoutes(spec.Routes[i]) {
			return errors.New("blocked: invalid role, qualification or price binding")
		}
		lines = append(lines, r.Spend...)
	}
	a, b := report.Lanes[0].Receipt, report.Lanes[1].Receipt
	if a.Run == b.Run || a.Audit == b.Audit || strings.EqualFold(a.Roles[0].Actual.Provider, b.Roles[0].Actual.Provider) {
		return errors.New("blocked: same run, audit or provider")
	}
	if _, err := qualify.EstimateExercise(lines, spec.CeilingMicros); err != nil {
		return errors.New("blocked: unbounded exercise spend")
	}
	return ErrSyntheticOnly
}

func (r Receipt) matchesRoutes(routes []Route) bool {
	roles := [...]gateway.AgentRole{gateway.AgentRoleLead, gateway.AgentRoleAnalysis, gateway.AgentRoleBulkExtraction}
	if len(routes) != len(roles) || len(r.Roles) != len(roles) || len(r.Spend) != len(roles) {
		return false
	}
	for i, role := range roles {
		want, result, line := routes[i], r.Roles[i], r.Spend[i]
		if want.Provider == "" || want.Provider != strings.TrimSpace(want.Provider) || want.Provider != routes[0].Provider ||
			strings.TrimSpace(want.ID) == "" || strings.TrimSpace(want.Model) == "" ||
			want.Config == ([32]byte{}) || want.Qualification == ([32]byte{}) ||
			result.Role != role || result.Actual != want || !result.Qualified ||
			line.Role != role || line.Route != want.ID || line.Lane != r.Mode || line.PlannedAttempts <= 0 {
			return false
		}
	}
	return true
}
