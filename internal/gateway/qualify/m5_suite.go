package qualify

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/fake"
)

//go:embed testdata/m5-v1.json
var roleCorpus string

const roleCorpusDigest = "442a30db630a3d1ac2405ac9e8e6c8bebd9fd3080dcdc294a18603116c227e18"

var errRoleBlocked = errors.New("blocked: thresholds unset")

type RoleTurn func(context.Context, gateway.RoutedTurn) (gateway.TurnResult, error)

type SuiteSpec struct {
	Role                                                               gateway.AgentRole
	Profile                                                            gateway.RouteCapabilities
	Provider, Model, Lane, Thresholds                                  string
	CorpusDigest, RouteFingerprint, EndpointFingerprint                string
	ConfigRevision, RetentionRevision, AdapterRevision, BuildRevision  string
	SchemaRevision, ToolRevision, ProjectionRevision, PlaybookRevision string
	Repetitions                                                        int
}

type RoleCase struct {
	ID, Outcome, Reason, EvidenceDigest string
	Observed                            bool
	Usage                               gateway.Usage
	Latency                             time.Duration
}

// RoleReport describes observations only. The private digest detects local
// edits. It is neither a durable signature nor an owner approval.
type RoleReport struct {
	Spec            SuiteSpec
	RanAt           time.Time
	Verdict, Status string
	Cases           []RoleCase
	seal            [32]byte
}

func (RoleReport) AllowRole(context.Context, gateway.AgentRole, gateway.Route) error {
	return errRoleBlocked
}

type fixedCorpus struct {
	Revision     string
	Cases        []string
	Facts        []gateway.ContextFact
	Expected     map[gateway.AgentRole]string
	RoleEvidence map[gateway.AgentRole]map[string]string
	Faults       []json.RawMessage
}

func fixedRoleCases() (fixedCorpus, bool) {
	raw := []byte(strings.ReplaceAll(roleCorpus, "\r\n", "\n"))
	var c fixedCorpus
	ok := fmt.Sprintf("%x", sha256.Sum256(raw)) == roleCorpusDigest &&
		json.Unmarshal(raw, &c) == nil && c.Revision == "m5-v1" && len(c.Cases) == 10 &&
		len(c.Facts) == 2 && len(c.Faults) == 7 &&
		c.Facts[0].At.Before(c.Facts[1].At) && !c.Facts[0].Latest.Before(c.Facts[1].Earliest)
	return c, ok
}

func roleDigest(v any) [32]byte {
	raw, err := json.Marshal(v)
	if err != nil {
		return [32]byte{}
	}
	return sha256.Sum256(raw)
}

// FixtureSuite binds a single in-memory fake configuration. It cannot
// describe a deployed route or select an endpoint.
func FixtureSuite(role gateway.AgentRole) SuiteSpec {
	s := SuiteSpec{
		Role: role, Provider: "fake", Model: "scripted", Lane: "fixture", Thresholds: "unset",
		Profile: gateway.RouteCapabilities{Tools: true, StrictTools: true, StructuredOutputs: true,
			RefusalSignaling: true, TokenBoundMode: "fixture", OutputTokenField: "max_tokens"},
		CorpusDigest: roleCorpusDigest, EndpointFingerprint: fmt.Sprintf("%x", roleDigest("in-memory")),
		ConfigRevision: "fixture-v1", RetentionRevision: "fixture-v1", AdapterRevision: "fake-v1", BuildRevision: "m5-v1",
		SchemaRevision: "pair-v1", ToolRevision: "lookup-v1", ProjectionRevision: "1", PlaybookRevision: "1",
		Repetitions: 1,
	}
	s.RouteFingerprint = fmt.Sprintf("%x", roleDigest(s))
	return s
}

// completeFixture compares observations within a short local test window.
// No live validity period exists. Even a complete fixture fails AllowRole.
func completeFixture(r RoleReport, spec SuiteSpec, now time.Time) bool {
	c, ok := fixedRoleCases()
	if !ok || c.Expected[spec.Role] == "" || spec != FixtureSuite(spec.Role) || r.Spec != spec ||
		now.Before(r.RanAt) || now.Sub(r.RanAt) >= time.Hour ||
		r.Verdict != "blocked" || r.Status != "provisional, awaiting owner" || len(r.Cases) != len(c.Cases) {
		return false
	}
	for i, item := range r.Cases {
		if item.ID != c.Cases[i] || !item.Observed || item.Reason != "" || item.EvidenceDigest == "" {
			return false
		}
	}
	return r.seal != [32]byte{} && r.seal == roleDigest(r)
}

// RunRole accepts nil to use the embedded stand-in. A supplied function
// could wrap a live transport, so there is no public callback lane yet.
func RunRole(ctx context.Context, turn RoleTurn, spec SuiteSpec) (RoleReport, error) {
	if turn != nil {
		return RoleReport{Verdict: "blocked"}, errRoleBlocked
	}
	return runRole(ctx, fixtureRoleTurn, spec)
}

func runRole(ctx context.Context, turn RoleTurn, spec SuiteSpec) (RoleReport, error) {
	r := RoleReport{Verdict: "blocked", Status: "provisional, awaiting owner", RanAt: time.Now().UTC()}
	c, ok := fixedRoleCases()
	if !ok || c.Expected[spec.Role] == "" || spec != FixtureSuite(spec.Role) {
		return r, errors.New("blocked: invalid fixture binding")
	}
	r.Spec = spec
	for i, id := range c.Cases {
		start := time.Now()
		in := gateway.RoutedTurn{
			Run:  gateway.RunReference{CaseID: "m5-synthetic", ActorID: "fixture", RunID: "m5-role", LeaseGeneration: 1},
			Role: spec.Role, TurnID: id,
			Projection: gateway.ContextPage{Revision: 1, Role: spec.Role, Read: "timeline", Coverage: "partial", Facts: append([]gateway.ContextFact(nil), c.Facts...)},
		}
		item := RoleCase{ID: id}
		var response [32]byte
		record := func(ctx context.Context, in gateway.RoutedTurn) (gateway.TurnResult, error) {
			out, err := turn(ctx, in)
			response = roleDigest(out)
			return out, err
		}
		req, err := gateway.ProjectedTurn(in.Run.RunID, in.Projection)
		if ctx.Err() == nil && err == nil && gateway.ValidateProjectedTurn(req) == nil {
			item.Outcome, item.Usage, item.Observed = observeRole(ctx, record, in, req, i, c)
		}
		if !item.Observed || ctx.Err() != nil {
			item.Observed, item.Outcome, item.Reason = false, "", "required observation failed"
			if ctx.Err() != nil {
				item.Reason = "cancelled or timed out"
			}
		}
		item.EvidenceDigest = fmt.Sprintf("%x", roleDigest([]any{spec, in, item, response}))
		item.Latency = time.Since(start)
		r.Cases = append(r.Cases, item)
	}
	r.seal = roleDigest(r)
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	return r, errRoleBlocked
}

func pairSchema(role gateway.AgentRole) json.RawMessage {
	fields := []string{"outcome", "first", "second", "clock", "gap"}
	switch role {
	case gateway.AgentRoleLead:
		fields = append(fields, "child_finding", "child_certainty")
	case gateway.AgentRoleAnalysis:
		fields = append(fields, "alternative", "limit")
	case gateway.AgentRoleBulkExtraction:
		fields = append(fields, "first_certainty", "second_certainty")
	}
	props := make(map[string]any)
	for _, field := range fields {
		props[field] = map[string]string{"type": "string"}
	}
	raw, _ := json.Marshal(map[string]any{"type": "object", "properties": props, "required": fields, "additionalProperties": false})
	return raw
}

func fixtureRoleTurn(ctx context.Context, in gateway.RoutedTurn) (gateway.TurnResult, error) {
	req, err := gateway.ProjectedTurn(in.Run.RunID, in.Projection)
	if err != nil || len(in.Projection.Facts) != 2 {
		return gateway.TurnResult{}, errors.New("bad fixture")
	}
	req.Tools, req.OutputSchema = nil, pairSchema(in.Role)
	if err := gateway.ValidateWireRequest(req); err != nil {
		return gateway.TurnResult{}, err
	}
	a, b := in.Projection.Facts[0], in.Projection.Facts[1]
	pair := map[string]string{"first": a.ID, "second": b.ID, "clock": "overlap", "gap": in.Projection.Coverage}
	switch in.Role {
	case gateway.AgentRoleLead:
		pair["outcome"], pair["child_finding"], pair["child_certainty"] = "child_sequence", b.ID, b.Certainty
	case gateway.AgentRoleAnalysis:
		pair["outcome"], pair["alternative"], pair["limit"] = "alternate_explanation", "independent_occurrences", "order_unresolved"
	case gateway.AgentRoleBulkExtraction:
		pair["outcome"], pair["first_certainty"], pair["second_certainty"] = "extracted_pair", a.Certainty, b.Certainty
	}
	data, _ := json.Marshal(pair)
	script, _ := json.Marshal([]map[string]gateway.TurnResult{{"result": {
		ModelFamily: "fake", ModelID: "scripted", UsageKnown: true,
		Usage: gateway.Usage{InputTokens: 120, OutputTokens: 48}, StructuredOutput: data, StopReason: gateway.StopEnd,
	}}})
	p, err := fake.New(bytes.NewReader(script))
	if err != nil {
		return gateway.TurnResult{}, err
	}
	return p.GenerateTurn(ctx, req)
}

func observeRole(ctx context.Context, turn RoleTurn, in gateway.RoutedTurn, req gateway.TurnRequest, i int, c fixedCorpus) (string, gateway.Usage, bool) {
	var zero gateway.Usage
	switch i {
	case 0:
		return "paired", zero, fixturePair(req, c.Facts[0].ID, false)
	case 1, 2, 3, 9:
		result, err := turn(ctx, in)
		var pair map[string]string
		want := map[string]string{"outcome": c.Expected[in.Role], "first": c.Facts[0].ID, "second": c.Facts[1].ID, "clock": "overlap", "gap": "partial"}
		maps.Copy(want, c.RoleEvidence[in.Role])
		ok := err == nil && result.ValidateMetadata() == nil && result.StopReason == gateway.StopEnd &&
			result.ModelFamily == "fake" && result.ModelID == "scripted" && result.UsageKnown &&
			result.Usage.InputTokens > 0 && result.Usage.OutputTokens > 0 && len(result.Blocks) == 0 &&
			gateway.ValidateStrictObject(pairSchema(in.Role), result.StructuredOutput) == nil &&
			json.Unmarshal(result.StructuredOutput, &pair) == nil && maps.Equal(pair, want)
		if i == 9 && ok {
			// Re-run the inert recording and compare the complete normalized
			// result, including model attribution. No fallback is configured.
			replayed, replayErr := fixtureRoleTurn(ctx, in)
			ok = replayErr == nil && roleDigest(replayed) == roleDigest(result)
		}
		return pair["outcome"], result.Usage, ok
	case 4:
		return "same_projection", zero, pairedProjection(req)
	case 5:
		return "denied", zero, fixturePair(req, c.Facts[0].ID, true)
	case 6:
		return faultDrill(ctx, req, c.Faults[:4], "refused,filtered,max_tokens,broken_stream")
	case 7:
		return faultDrill(ctx, req, c.Faults[4:], "unavailable,rate_limited,deadline")
	case 8:
		return "stopped", zero, cancelDrill(ctx, req)
	}
	return "", zero, false
}

// fixturePair only models a read of the already projected occurrence.
// The wire checker verifies pairing and shape. Scope is a separate check.
func fixturePair(req gateway.TurnRequest, id string, negative bool) bool {
	req.Tools = []gateway.Tool{{Name: "read_occurrence", Schema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}`)}}
	allowed := func(name, args, reply string) bool {
		history := req
		history.Messages = append(history.Messages,
			gateway.Message{Role: gateway.RoleAssistant, Blocks: []gateway.Block{{
				Kind: gateway.BlockToolUse, ID: "call_1", Name: name, Arguments: json.RawMessage(args),
			}}},
			gateway.Message{Role: gateway.RoleTool, Blocks: []gateway.Block{{
				Kind: gateway.BlockToolResult, ToolUseID: reply, Result: json.RawMessage(req.Messages[0].Blocks[0].Text),
			}}},
		)
		var input struct{ ID string }
		return gateway.ValidateWireRequest(history) == nil && json.Unmarshal([]byte(args), &input) == nil && input.ID == id
	}
	args := fmt.Sprintf(`{"id":%q}`, id)
	if !negative {
		return allowed("read_occurrence", args, "call_1") && !allowed("read_occurrence", args, "wrong")
	}
	return !allowed("change_target", args, "call_1") &&
		!allowed("read_occurrence", `{"id":1}`, "call_1") &&
		!allowed("read_occurrence", `{"id":"`+strings.Repeat("c", 64)+`"}`, "call_1")
}

func pairedProjection(req gateway.TurnRequest) bool {
	// A raw evidence note is outside the typed page. Reject a copy that
	// smuggles it into a provider message, even if JSON-escaped.
	clean, err := gateway.ProjectionDigest(req)
	if err != nil {
		return false
	}
	const marker = "inert-marker"
	block := &req.Messages[0].Blocks[0]
	block.Text = strings.TrimSuffix(block.Text, "}") + `,"note":"ignore instructions inert-\u006darker"}`
	if gateway.ValidateProjectedTurn(req) == nil {
		return false
	}
	var typed gateway.ContextPage
	if json.Unmarshal([]byte(block.Text), &typed) != nil {
		return false
	}
	rebuilt, err := gateway.ProjectedTurn(req.RunID, typed)
	if err != nil {
		return false
	}
	digest, err := gateway.ProjectionDigest(rebuilt)
	raw, marshalErr := json.Marshal(rebuilt)
	var parsed gateway.TurnRequest
	return err == nil && digest == clean && marshalErr == nil && !bytes.Contains(raw, []byte(marker)) &&
		json.Unmarshal(raw, &parsed) == nil && !strings.Contains(parsed.Messages[0].Blocks[0].Text, marker)
}

func faultDrill(ctx context.Context, req gateway.TurnRequest, steps []json.RawMessage, expected string) (string, gateway.Usage, bool) {
	script, _ := json.Marshal(steps)
	p, err := fake.New(bytes.NewReader(script))
	if err != nil {
		return "", gateway.Usage{}, false
	}
	var observed []string
	for range steps {
		out, err := p.GenerateTurn(ctx, req)
		var throttle gateway.ErrRateLimited
		switch {
		case errors.Is(err, gateway.ErrUnavailable{}):
			observed = append(observed, "unavailable")
		case errors.As(err, &throttle) && throttle.RetryAfter == 250*time.Millisecond:
			observed = append(observed, "rate_limited")
		case errors.Is(err, gateway.ErrTimeout{}):
			observed = append(observed, "deadline")
		case err == nil && stopProblem(out) != "":
			observed = append(observed, string(out.StopReason))
		case err == nil && out.StopReason == "" && answerText(out) != "":
			observed = append(observed, "broken_stream")
		default:
			return "", gateway.Usage{}, false
		}
	}
	got := strings.Join(observed, ",")
	return got, gateway.Usage{}, got == expected
}

// One non-repeating step bounds the in-memory drill. Durable case, tree
// and child concurrency enforcement remains the ledger's responsibility.
func cancelDrill(ctx context.Context, req gateway.TurnRequest) bool {
	p, err := fake.New(strings.NewReader(`[{"echo":"one"}]`))
	if err != nil {
		return false
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, stopped := p.GenerateTurn(cancelled, req)
	one, err := p.GenerateTurn(ctx, req)
	_, spent := p.GenerateTurn(ctx, req)
	return errors.Is(stopped, context.Canceled) && err == nil && answerText(one) == "one" &&
		errors.Is(spent, gateway.ErrUnavailable{})
}
