package qualify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

var errRecordedRole = errors.New("no current qualification for this role and route")

// RecordedQualification holds the original private JSON files in repetition
// order. Route and Spec must come from current server configuration, including
// the actual adapter fingerprint and all current revisions, on every lookup.
type RecordedQualification struct {
	Route  gateway.Route
	Spec   SuiteSpec
	Trials [3][]byte
}

// RecordedGate checks only provider qualification. Deployment authorization,
// retention approval and live data access remain separate decisions. The
// service must return an error on revocation or missing configuration.
type RecordedGate struct {
	Lookup func(context.Context, gateway.AgentRole) (RecordedQualification, error)
}

var _ gateway.QualificationGate = RecordedGate{}

// Only reviewed, complete real-provider trials on synthetic input can be
// pinned here. Neither the storage provider nor a report can add a pin.
func recordedPins(role gateway.AgentRole) [3]string {
	switch role {
	case gateway.AgentRoleLead:
		return [3]string{
			"b9271bbfefe43dae612c1b44b6dd154dbf173debcb527379a04afb29b530e1fa",
			"89f7d4b0b1aaa12f76e1ed44abace150d9b04859471e1386b2e1418f1c743819",
			"5bd03f7ae52782fcc3606eeb17d912f42f0fff89b7dfa819c59acdf0cce04bf6",
		}
	case gateway.AgentRoleAnalysis:
		return [3]string{
			"07d5996cdca1cc1dafdd1eb37e0c2ba1bc76bbb526028e7afd98e95e29f08bd4",
			"982f7617a28dd6e4f04f4a8ca1a294477ce2ffc698ec07f1be34edae876bcecd",
			"07e1c2b6733377b4c9c9cb09d8b40a1676bb5f53667aece5031a7838e62e1386",
		}
	case gateway.AgentRoleBulkExtraction:
		return [3]string{
			"86ba9eb24f212f8bdeec3cbd4207ea16057d120fe792e954811c19784fa8465f",
			"76bacdff991da1bd608fcd73876f89687d21722937d8249e7df3f7251d206f23",
			"e8025e76098af56fbe8f3cac1a3946ac444b759cc0e66eb37a9d7a64f4664e34",
		}
	}
	return [3]string{}
}

func (g RecordedGate) AllowRole(ctx context.Context, role gateway.AgentRole, route gateway.Route) error {
	return g.allow(ctx, role, route, recordedPins(role))
}

func (g RecordedGate) allow(ctx context.Context, role gateway.AgentRole, route gateway.Route, pins [3]string) error {
	if ctx.Err() != nil || g.Lookup == nil || pins[0] == "" {
		return errRecordedRole
	}
	record, err := g.Lookup(ctx, role)
	if err != nil || !reflect.DeepEqual(route, record.Route) {
		return errRecordedRole
	}
	expected, err := checkRecorded(role, record.Trials, pins, time.Now())
	if err != nil || record.Spec != expected.Spec || ctx.Err() != nil {
		return errRecordedRole
	}
	// Credential selection is server-owned and was never part of the
	// sanitized evidence. It must still match the current route above.
	expected.Route.CredentialRef = record.Route.CredentialRef
	if !reflect.DeepEqual(expected.Route, route) {
		return errRecordedRole
	}
	return nil
}

// RecordedBinding returns the measured reference for configuration review.
// Do not substitute this historical reference for the independent live
// configuration in RecordedGate.Lookup. No credentials are returned.
func RecordedBinding(role gateway.AgentRole, trials [3][]byte) (RecordedQualification, error) {
	return checkRecorded(role, trials, recordedPins(role), time.Now())
}

type recordedTrial struct {
	RoleReport
	Repetition int
	Calls      []recordedCall
}

type recordedCall struct {
	Case, Result, ServedModel string
	StopReason                gateway.StopReason
	HTTPStatus                int
	Latency                   time.Duration
	Usage                     gateway.Usage
	ChargedMicros             int64
}

func checkRecorded(role gateway.AgentRole, trials [3][]byte, pins [3]string, now time.Time) (RecordedQualification, error) {
	c, ok := fixedRoleCases()
	if !ok || c.Expected[role] == "" {
		return RecordedQualification{}, errRecordedRole
	}
	var spec SuiteSpec
	var end time.Time
	seen := make(map[string]bool)
	for i, raw := range trials {
		var trial recordedTrial
		if len(raw) == 0 || len(raw) > 64<<10 || fmt.Sprintf("%x", sha256.Sum256(raw)) != pins[i] ||
			json.Unmarshal(raw, &trial) != nil || trial.Repetition != i+1 ||
			trial.RanAt.Before(end) || now.Sub(trial.RanAt) >= 24*time.Hour {
			return RecordedQualification{}, errRecordedRole
		}
		if i == 0 {
			spec = trial.Spec
			if spec.Role != role || !recordedSpec(spec) {
				return RecordedQualification{}, errRecordedRole
			}
		}
		if trial.Spec != spec || !trial.complete(c, seen) {
			return RecordedQualification{}, errRecordedRole
		}
		end = trial.RanAt
		for _, item := range trial.Cases {
			end = end.Add(item.Latency)
		}
		if end.After(now) {
			return RecordedQualification{}, errRecordedRole
		}
	}
	routeID := "abq4-" + string(role)
	if role == gateway.AgentRoleLead {
		routeID = "abq5-lead"
	}
	route := gateway.Route{
		ID: routeID, Provider: spec.Provider, Model: spec.Model,
		EndpointFingerprint: spec.EndpointFingerprint, Capabilities: spec.Profile,
		PolicyRevision: "provisional-owner-unset", RetentionRevision: spec.RetentionRevision,
		SuiteRevision: c.Revision, AllowedEfforts: []gateway.Effort{gateway.EffortLow},
	}
	return RecordedQualification{Route: route, Spec: spec, Trials: trials}, nil
}

func recordedOutputLimit(role gateway.AgentRole) int {
	if role == gateway.AgentRoleAnalysis || role == gateway.AgentRoleLead {
		return 8192
	}
	return 4096
}

func recordedSpec(s SuiteSpec) bool {
	const endpoint = "https://api.abliteration.ai/v1/chat/completions"
	config := fmt.Sprintf("reasoning_effort=low,max_tokens=%d,wire_bytes=3213", recordedOutputLimit(s.Role))
	id := gateway.NewProviderIdentity("openai_compatible", endpoint, "abliterated-model-large-v2", "strict-json-tools-v2", config)
	return s.Lane == "synthetic-candidate" && s.Repetitions == 1 && s.Thresholds == "2026-12-16" &&
		s.CorpusDigest == roleCorpusDigest && s.Provider == id.Family && s.Model == id.Model &&
		s.ConfigRevision == config && s.AdapterRevision == "strict-json-tools-v2" &&
		s.RouteFingerprint == id.Fingerprint && s.EndpointFingerprint == fmt.Sprintf("%x", roleDigest(endpoint)) &&
		s.RetentionRevision != "" && s.BuildRevision != "" && s.SchemaRevision != "" &&
		s.ToolRevision != "" && s.ProjectionRevision != "" && s.PlaybookRevision != "" &&
		s.Profile == (gateway.RouteCapabilities{Tools: true, StrictTools: true, StructuredOutputs: true,
			RefusalSignaling: true, OutputTokenField: "max_tokens", TokenBoundMode: "assumed-wire-bytes-plus-1024"})
}

func (r recordedTrial) complete(c fixedCorpus, seen map[string]bool) bool {
	// Individual runs have no admission authority. Only the gate can
	// aggregate three complete observations into a role qualification.
	if r.Verdict != "blocked" || r.Status != "observations complete" || len(r.Cases) != len(c.Cases) || len(r.Calls) != 8 {
		return false
	}
	limit := 30 * time.Second
	if r.Spec.Role == gateway.AgentRoleBulkExtraction {
		limit = 15 * time.Second
	}
	answer := c.Expected[r.Spec.Role]
	outcomes := [...]string{"paired", answer, answer, answer, "same projection and answer", "fixture: denied",
		"fixture: refused,filtered,max_tokens,broken_stream", "fixture: unavailable,rate_limited,deadline",
		"fixture: stopped", "local replay parity"}
	counts := [...]int{2, 1, 1, 1, 2, 0, 0, 0, 0, 1}
	for i, item := range r.Cases {
		digest, err := hex.DecodeString(item.EvidenceDigest)
		if err != nil || len(digest) != sha256.Size || seen[item.EvidenceDigest] || item.ID != c.Cases[i] ||
			!item.Observed || item.Reason != "" || item.Outcome != outcomes[i] || item.Latency <= 0 || item.Latency > 90*time.Second {
			return false
		}
		seen[item.EvidenceDigest] = true
		var usage gateway.Usage
		var elapsed time.Duration
		for j := 0; j < counts[i]; j++ {
			call := r.Calls[0]
			r.Calls = r.Calls[1:]
			stop := gateway.StopEnd
			if i == 0 && j == 0 {
				stop = gateway.StopToolUse
			}
			u := call.Usage
			if _, err := u.InputCharge(gateway.InputRates{}); err != nil ||
				call.Case != item.ID || call.Result != "ok" || call.HTTPStatus != 200 ||
				call.ServedModel != r.Spec.Model || call.StopReason != stop || call.Latency <= 0 || call.Latency > limit ||
				u.InputTokens <= 0 || u.InputTokens > 3213+1024 || u.OutputTokens <= 0 || u.OutputTokens > recordedOutputLimit(r.Spec.Role) ||
				call.ChargedMicros != 5*int64(u.InputTokens+u.OutputTokens) {
				return false
			}
			usage.InputTokens += u.InputTokens
			usage.OutputTokens += u.OutputTokens
			elapsed += call.Latency
		}
		if item.Usage != usage || item.Latency < elapsed {
			return false
		}
	}
	return true
}
