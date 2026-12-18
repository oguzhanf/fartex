package qualify

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

func recordedExample(t *testing.T, role gateway.AgentRole) (RecordedQualification, [3]string) {
	t.Helper()
	identity := abRoutes(gateway.EffortLow)[role]
	start := time.Now().UTC().Add(-time.Hour)
	var raw [3][]byte
	var pins [3]string
	for i := range raw {
		var trial recordedTrial
		trial.Repetition = i + 1
		trial.RoleReport = abRunRole(t.Context(), role, func(ctx context.Context, in gateway.RoutedTurn) (gateway.TurnResult, error) {
			out, err := abScriptedTurn(ctx, in)
			trial.Calls = append(trial.Calls, recordedCall{
				Case: in.TurnID, Result: "ok", ServedModel: abModel, HTTPStatus: 200,
				StopReason: out.StopReason, Latency: time.Second, Usage: out.Usage, ChargedMicros: 840,
			})
			return out, err
		}, identity.Fingerprint, trial.Repetition)
		trial.RanAt = start.Add(time.Duration(i) * time.Minute)
		s := &trial.Spec
		s.EndpointFingerprint = fmt.Sprintf("%x", roleDigest(identity.BaseURL))
		s.ConfigRevision, s.AdapterRevision = identity.Revision, abAdapter
		s.RetentionRevision, s.BuildRevision = "provisional-owner-unset", "build"
		s.SchemaRevision, s.ToolRevision, s.ProjectionRevision, s.PlaybookRevision = "schema", "tool", "projection", "playbook"
		s.Profile = gateway.RouteCapabilities{
			Tools: true, StrictTools: true, StructuredOutputs: true, RefusalSignaling: true,
			OutputTokenField: "max_tokens", TokenBoundMode: "assumed-wire-bytes-plus-1024",
		}
		for j := range trial.Cases {
			trial.Cases[j].Latency = 3 * time.Second
			trial.Cases[j].EvidenceDigest = fmt.Sprintf("%x", roleDigest([]int{i, j}))
		}
		var err error
		raw[i], err = abJSON(trial)
		if err != nil {
			t.Fatal(err)
		}
		pins[i] = fmt.Sprintf("%x", sha256.Sum256(raw[i]))
	}
	binding, err := checkRecorded(role, raw, pins, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return binding, pins
}

func TestM5QualificationRecordedGate(t *testing.T) {
	for _, role := range []gateway.AgentRole{gateway.AgentRoleLead, gateway.AgentRoleAnalysis, gateway.AgentRoleBulkExtraction} {
		expected, pins := recordedExample(t, role)
		current := expected
		g := RecordedGate{Lookup: func(context.Context, gateway.AgentRole) (RecordedQualification, error) {
			return current, nil
		}}
		if g.AllowRole(t.Context(), role, expected.Route) == nil {
			t.Fatal("scripted evidence passed the production pins")
		}
		if g.allow(t.Context(), role, expected.Route, pins) != nil {
			t.Fatal("complete evidence failed the test pins")
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if g.allow(ctx, role, expected.Route, pins) == nil || g.allow(t.Context(), "unknown", expected.Route, pins) == nil {
			t.Fatal("accepted cancellation or role drift")
		}
		for name, edit := range map[string]func(*RecordedQualification){
			"missing":      func(q *RecordedQualification) { q.Trials[1] = nil },
			"duplicate":    func(q *RecordedQualification) { q.Trials[2] = q.Trials[1] },
			"edited bytes": func(q *RecordedQualification) { q.Trials[0] = append(q.Trials[0], ' ') },
			"build":        func(q *RecordedQualification) { q.Spec.BuildRevision += "2" },
			"adapter":      func(q *RecordedQualification) { q.Spec.AdapterRevision += "2" },
			"config":       func(q *RecordedQualification) { q.Spec.ConfigRevision += "2" },
			"thresholds":   func(q *RecordedQualification) { q.Spec.Thresholds += "2" },
			"fingerprint":  func(q *RecordedQualification) { q.Spec.RouteFingerprint += "2" },
			"schema":       func(q *RecordedQualification) { q.Spec.SchemaRevision += "2" },
			"tool":         func(q *RecordedQualification) { q.Spec.ToolRevision += "2" },
			"projection":   func(q *RecordedQualification) { q.Spec.ProjectionRevision += "2" },
			"playbook":     func(q *RecordedQualification) { q.Spec.PlaybookRevision += "2" },
			"endpoint":     func(q *RecordedQualification) { q.Route.EndpointFingerprint += "2" },
			"model":        func(q *RecordedQualification) { q.Route.Model += "2" },
			"provider":     func(q *RecordedQualification) { q.Route.Provider = "fake" },
			"capabilities": func(q *RecordedQualification) { q.Route.Capabilities.Streaming = true },
			"effort":       func(q *RecordedQualification) { q.Route.AllowedEfforts = []gateway.Effort{gateway.EffortMedium} },
			"retention":    func(q *RecordedQualification) { q.Route.RetentionRevision += "2" },
			"policy":       func(q *RecordedQualification) { q.Route.PolicyRevision += "2" },
			"suite":        func(q *RecordedQualification) { q.Route.SuiteRevision += "2" },
		} {
			current = expected
			edit(&current)
			if g.allow(t.Context(), role, current.Route, pins) == nil {
				t.Errorf("%s accepted %s drift", role, name)
			}
		}
	}
}

func TestM5QualificationRecordedAssertions(t *testing.T) {
	const role = gateway.AgentRoleBulkExtraction
	q, pins := recordedExample(t, role)
	var first recordedTrial
	if err := json.Unmarshal(q.Trials[0], &first); err != nil {
		t.Fatal(err)
	}
	expiry := first.RanAt.Add(24 * time.Hour)
	if _, err := checkRecorded(role, q.Trials, pins, expiry.Add(-1)); err != nil {
		t.Fatal("expired early")
	}
	for _, now := range []time.Time{expiry, first.RanAt.Add(-1)} {
		if _, err := checkRecorded(role, q.Trials, pins, now); err == nil {
			t.Fatal("accepted stale or future evidence")
		}
	}
	for name, edit := range map[string]func(*recordedTrial){
		"fixture":      func(r *recordedTrial) { r.Spec = FixtureSuite(role) },
		"repeat":       func(r *recordedTrial) { r.Repetition++ },
		"missing":      func(r *recordedTrial) { r.Cases = r.Cases[:9] },
		"skipped":      func(r *recordedTrial) { r.Cases[7].Observed = false },
		"reason":       func(r *recordedTrial) { r.Cases[1].Reason = "timeout" },
		"wrong answer": func(r *recordedTrial) { r.Cases[2].Outcome = "paired" },
		"case timeout": func(r *recordedTrial) { r.Cases[7].Latency = 90*time.Second + 1 },
		"turn timeout": func(r *recordedTrial) {
			r.Cases[0].Latency = 20 * time.Second
			r.Calls[0].Latency = 15*time.Second + 1
		},
		"missing turn":    func(r *recordedTrial) { r.Calls = r.Calls[:7] },
		"served identity": func(r *recordedTrial) { r.Calls[6].ServedModel = "" },
		"usage":           func(r *recordedTrial) { r.Cases[4].Usage.OutputTokens++ },
		"reused evidence": func(r *recordedTrial) { r.Cases[3].EvidenceDigest = r.Cases[2].EvidenceDigest },
		"truncation":      func(r *recordedTrial) { r.Calls[2].StopReason = gateway.StopMaxTokens },
	} {
		var trial recordedTrial
		if err := json.Unmarshal(q.Trials[0], &trial); err != nil {
			t.Fatal(err)
		}
		edit(&trial)
		raw, testPins := q.Trials, pins
		var err error
		raw[0], err = abJSON(trial)
		if err != nil {
			t.Fatal(err)
		}
		testPins[0] = fmt.Sprintf("%x", sha256.Sum256(raw[0]))
		if _, err := checkRecorded(role, raw, testPins, time.Now()); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

// Offline only. Mount each campaign's reports and the matching source build
// read-only in separate runs. Never use the report to supply build identity.
func TestM5QualificationRecordedFiles(t *testing.T) {
	if dir := os.Getenv("FARTEX_ABQ4_REPORTS"); dir != "" {
		checkRecordedFiles(t, dir, gateway.AgentRoleLead, false)
		checkRecordedFiles(t, dir, gateway.AgentRoleAnalysis, true)
		checkRecordedFiles(t, dir, gateway.AgentRoleBulkExtraction, true)
	}
	if dir := os.Getenv("FARTEX_ABQ5_REPORTS"); dir != "" {
		checkRecordedFiles(t, dir, gateway.AgentRoleLead, true)
	}
}

func checkRecordedFiles(t *testing.T, dir string, role gateway.AgentRole, qualified bool) {
	t.Helper()
	var raw [3][]byte
	for i := range raw {
		var err error
		raw[i], err = os.ReadFile(filepath.Join(dir, fmt.Sprintf("%s-%d.json", role, i+1)))
		if err != nil {
			t.Fatal(err)
		}
	}
	q, err := RecordedBinding(role, raw)
	g := RecordedGate{Lookup: func(context.Context, gateway.AgentRole) (RecordedQualification, error) {
		return q, nil
	}}
	if !qualified {
		q.Trials = raw
		var first recordedTrial
		if decodeErr := json.Unmarshal(raw[0], &first); decodeErr != nil {
			t.Fatal(decodeErr)
		}
		q.Spec = first.Spec
		q.Route = gateway.Route{
			ID: "abq4-" + string(role), Provider: q.Spec.Provider, Model: q.Spec.Model,
			EndpointFingerprint: q.Spec.EndpointFingerprint, Capabilities: q.Spec.Profile,
			PolicyRevision: "provisional-owner-unset", RetentionRevision: q.Spec.RetentionRevision,
			SuiteRevision: "m5-v1", AllowedEfforts: []gateway.Effort{gateway.EffortLow},
		}
		var testPins [3]string
		for i := range raw {
			testPins[i] = fmt.Sprintf("%x", sha256.Sum256(raw[i]))
		}
		if g.AllowRole(t.Context(), role, q.Route) == nil || err == nil ||
			g.allow(t.Context(), role, q.Route, testPins) == nil {
			t.Fatal("incomplete role accepted")
		}
		t.Log(role, "unqualified")
		return
	}
	if err != nil {
		t.Fatal(role, err)
	}
	source := abSourceSpec(t)
	q.Spec.BuildRevision, q.Spec.ProjectionRevision = source.BuildRevision, source.ProjectionRevision
	q.Spec.ToolRevision, q.Spec.SchemaRevision = source.ToolRevision, source.SchemaRevision
	q.Spec.PlaybookRevision, q.Spec.RetentionRevision = source.PlaybookRevision, source.RetentionRevision
	if err := g.AllowRole(t.Context(), role, q.Route); err != nil {
		t.Error(role, err)
		return
	}
	t.Log(role, "qualified provisionally")
}
