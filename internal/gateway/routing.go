package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net"
	"reflect"
	"slices"
	"sync"
	"time"
)

type RouteBinding struct {
	Run             RunReference
	Role            AgentRole
	RouteID         string
	Page            ContextPage
	Deadline        time.Time
	RemainingOutput int64
}

type RouteAttempt struct {
	Binding                   RouteBinding
	TurnID, Operation         string
	Attempt                   int64
	Digest                    [32]byte
	InputTokens, OutputTokens int64
	Deadline                  time.Time
}

type RoutePermit struct {
	ID, RouteID                                        string
	Generation, InputTokens, OutputTokens, SpendMicros int64
	Deadline                                           time.Time
}

type RouteReceipt struct {
	Disposition, Provider, Model, Reason string
	InputTokens, OutputTokens            int64
}

// Resolve reprojects from the trusted selector, returning the remaining
// output after allowing for the supplied conservative input bound.
type RouteLedger interface {
	Resolve(context.Context, RunReference, string, int64) (RouteBinding, error)
	Reserve(context.Context, RouteAttempt) (RoutePermit, error)
	Consume(context.Context, string, [32]byte) error
	Settle(context.Context, string, RouteReceipt) error
	Pause(context.Context, RunReference, string) error
	Fallback(context.Context, RunReference, string) (RunReference, error)
}

type RouteOptions struct {
	RPM, ITPM, OTPM int64
	Count           bool
	Secrets         []string
}

type RouteFailure struct{ Reason string }

func (f RouteFailure) Error() string { return "Fixture turn failed: " + f.Reason }

// FixtureSend closes over immutable adapter bytes. There is no live profile,
// arbitrary endpoint, continuation or tool-call transcript in this lane.
type FixtureSend func(context.Context, bool) (TurnResult, error)

type routeAdapter interface {
	Provider
	PrepareFixture(TurnRequest) ([]byte, FixtureSend, error)
}

type Router struct {
	ledger    RouteLedger
	gate      QualificationGate
	opts      RouteOptions
	main, alt *fixtureRoute
	replay    recordedProvider
}

type fixtureRoute struct {
	route    Route
	provider routeAdapter
	mu       sync.Mutex
	recent   []routeDebit
}
type routeDebit struct {
	at            time.Time
	input, output int64
}

// Fail fast instead of queueing a reservation. Each route independently
// retains the preceding minute of worst-case charges, even after a refund.
func (f *fixtureRoute) admit(opts RouteOptions, input, output int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	for len(f.recent) > 0 && now.Sub(f.recent[0].at) >= time.Minute {
		f.recent = f.recent[1:]
	}
	if int64(len(f.recent)) >= opts.RPM {
		return false
	}
	leftIn, leftOut := opts.ITPM, opts.OTPM
	for _, d := range f.recent {
		leftIn -= d.input
		leftOut -= d.output
	}
	if input > leftIn || output > leftOut {
		return false
	}
	f.recent = append(f.recent, routeDebit{now, input, output})
	return true
}

func bindFixture(p Provider, id, family, model string) (*fixtureRoute, error) {
	a, ok := p.(routeAdapter)
	if !ok {
		return nil, ErrBadRequest{}
	}
	identity, ok := IdentityOf(p)
	base, err := ValidateBaseURL(identity.BaseURL, false)
	if !ok || err != nil || !net.ParseIP(base.Hostname()).IsLoopback() || base.Port() == "" ||
		identity.Family != family || identity.Model != model || len(ProviderSecrets(p)) != 0 {
		return nil, ErrBadRequest{}
	}
	route := Route{ID: id, Provider: family, Model: model, EndpointFingerprint: identity.Fingerprint,
		PolicyRevision: "fixture-v1", RetentionRevision: "fixture-v1", SuiteRevision: "fixture-v1", AllowedEfforts: []Effort{EffortMedium},
		Capabilities: RouteCapabilities{StructuredOutputs: true, Streaming: id == "fixture-alt", RefusalSignaling: true, OutputTokenField: "max_tokens", TokenBoundMode: "fixture"}}
	if err := route.validateFixture(); err != nil {
		return nil, err
	}
	return &fixtureRoute{provider: a, route: route}, nil
}

func NewFixtureRouter(db RouteLedger, gate QualificationGate, primary, second Provider, opts RouteOptions) (*Router, error) {
	if db == nil || gate == nil || min(opts.RPM, opts.ITPM, opts.OTPM) <= 0 {
		return nil, ErrBadRequest{}
	}
	main, err := bindFixture(primary, "fixture", "openai_compatible", "fixture")
	if err != nil {
		return nil, err
	}
	opts.Secrets = slices.Clone(opts.Secrets)
	r := &Router{ledger: db, gate: gate, opts: opts, main: main}
	if second != nil {
		r.alt, err = bindFixture(second, "fixture-alt", "anthropic", "claude-haiku-5-5")
		if err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Only an explicit synthetic pre-generation rejection can be retried.
// A transport failure, timeout or broken stream has ambiguous delivery.
type fixtureRejection struct {
	error
	delay time.Duration
}

func (e fixtureRejection) Unwrap() error { return e.error }
func FixtureStatus(status int, delay time.Duration) error {
	err := ErrorForStatus(status, delay, "", nil)
	if status == 429 || status == 500 || status == 502 || status == 503 || status == 529 {
		return fixtureRejection{err, delay}
	}
	return err
}

// FixtureCount validates an estimate. It never replaces a hard local bound.
func FixtureCount(raw []byte) (TurnResult, error) {
	var obj map[string]int
	if len(raw) > 1024 || ValidateUniqueJSON(raw) != nil || json.Unmarshal(raw, &obj) != nil || len(obj) != 1 || obj["input_tokens"] < 1 {
		return TurnResult{}, ErrBadResponse{}
	}
	return TurnResult{UsageKnown: true, Usage: Usage{InputTokens: obj["input_tokens"]}}, nil
}

const routeSchema = `{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}`

// Compare the final serialized body with an independently constructed closed
// shape. In particular a second message, private state or new provider option
// cannot silently become part of a scoped request.
func approvedBody(raw []byte, req TurnRequest, route Route, secrets []string) bool {
	got, err := decodeWireJSON(raw)
	if err != nil || !safeJSON(raw, secrets) || containsSecret(string(raw), secrets) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return false
		}
		if s, ok := tok.(string); ok && Redact(s) != s {
			return false
		}
	}
	type obj = map[string]any
	content := req.Messages[0].Blocks[0].Text
	format := obj{"type": "json_schema", "schema": req.OutputSchema}
	want := obj{"model": route.Model, "max_tokens": req.MaxOutputTokens}
	if route.ID == "fixture" {
		want["messages"] = []obj{{"role": "system", "content": req.System}, {"role": "user", "content": content}}
		want["stream"] = false
		want["store"] = false
		want["response_format"] = obj{"type": "json_schema", "json_schema": obj{"name": "result", "strict": true, "schema": req.OutputSchema}}
	} else {
		want["messages"] = []obj{{"role": "user", "content": []obj{{"type": "text", "text": content}}}}
		want["system"] = []obj{{"type": "text", "text": req.System}}
		want["stream"] = true
		want["thinking"] = obj{"type": "disabled"}
		want["output_config"] = obj{"effort": EffortMedium, "format": format}
	}
	shape, _ := json.Marshal(want)
	expected, err := decodeWireJSON(shape)
	return err == nil && reflect.DeepEqual(got, expected)
}

func sameBinding(a, b RouteBinding) bool {
	return a.Run == b.Run && a.Role == b.Role && a.RouteID == b.RouteID && a.Deadline.Equal(b.Deadline) && reflect.DeepEqual(a.Page, b.Page)
}

const minDispatchTime = 50 * time.Millisecond

func (r *Router) settle(ctx context.Context, id string, receipt RouteReceipt) error {
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return r.ledger.Settle(finish, id, receipt)
}

type routeOutcome struct {
	result   TurnResult
	reason   string
	retry    time.Duration
	fallback bool
	sent     bool
}

func classifyRoute(ctx context.Context, out TurnResult, err error, count bool) string {
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return "cancelled"
	case ctx.Err() != nil || errors.Is(err, ErrTimeout{}):
		return "timeout"
	case errors.Is(err, ErrAuth{}):
		return "authentication"
	case errors.Is(err, ErrBadRequest{}):
		return "unsupported"
	case errors.Is(err, ErrRateLimited{}):
		return "throttled"
	case errors.Is(err, ErrUnavailable{}):
		return "unavailable"
	case err != nil || !out.UsageKnown || out.ValidateMetadata() != nil:
		return "malformed"
	case count:
		return "success"
	case out.StopReason == StopRefused:
		return "refusal"
	case out.StopReason == StopFiltered:
		return "policy"
	case out.StopReason != StopEnd || len(out.Blocks) != 0 || ValidateStrictObject(json.RawMessage(routeSchema), out.StructuredOutput) != nil:
		return "malformed"
	default:
		var ack struct {
			OK bool `json:"ok"`
		}
		if json.Unmarshal(out.StructuredOutput, &ack) != nil || !ack.OK {
			return "malformed"
		}
		return "success"
	}
}

func (r *Router) dispatch(ctx context.Context, f *fixtureRoute, a RouteAttempt, send FixtureSend) routeOutcome {
	p, err := r.ledger.Reserve(ctx, a)
	if err != nil {
		return routeOutcome{reason: "budget"}
	}
	if !runIDPattern.MatchString(p.ID) || p.Generation != a.Binding.Run.LeaseGeneration || p.RouteID != f.route.ID ||
		p.InputTokens != a.InputTokens || p.OutputTokens != a.OutputTokens || p.SpendMicros != a.InputTokens+a.OutputTokens || !p.Deadline.Equal(a.Deadline) {
		// A forged permit must never be consumed or used to cancel another reservation.
		return routeOutcome{reason: "policy"}
	}
	fresh, err := r.ledger.Resolve(ctx, a.Binding.Run, a.TurnID, 0)
	if err != nil || !sameBinding(fresh, a.Binding) || r.gate.AllowRole(ctx, a.Binding.Role, f.route) != nil ||
		ctx.Err() != nil || time.Until(p.Deadline) < minDispatchTime || r.ledger.Consume(ctx, p.ID, a.Digest) != nil {
		_ = r.settle(ctx, p.ID, RouteReceipt{Disposition: "cancelled", Reason: "cancelled"})
		return routeOutcome{reason: "policy"}
	}
	count := a.Operation == "count"
	out, err := send(ctx, count)
	usage, known := out.Usage, out.UsageKnown
	if err != nil {
		usage, known = UsageOf(err)
	}
	// A generation must account for both prompt and completion, including
	// usage attached to a stream error. Counts and explicit pre-generation
	// rejections have no completion.
	if a.Operation == "generate" && (usage.InputTokens <= 0 || usage.OutputTokens <= 0) {
		known, out.UsageKnown = false, false
	}
	reason := classifyRoute(ctx, out, err, count)
	receipt := RouteReceipt{Provider: f.route.Provider, Model: f.route.Model, Disposition: "unknown", Reason: reason}
	var rejected fixtureRejection
	transient := errors.As(err, &rejected) && !isNotRetryable(err) && ctx.Err() == nil
	if transient || (!isNotRetryable(err) && (errors.Is(err, ErrAuth{}) || errors.Is(err, ErrBadRequest{}))) {
		known = true
	}
	if known && usage.valid() {
		receipt.Disposition = "settled"
		receipt.InputTokens, receipt.OutputTokens = int64(usage.InputTokens), int64(usage.OutputTokens)
	}
	if r.settle(ctx, p.ID, receipt) != nil || receipt.InputTokens > a.InputTokens || receipt.OutputTokens > a.OutputTokens {
		return routeOutcome{reason: "budget"}
	}
	if transient {
		return routeOutcome{reason: reason, retry: max(initialBackoff, rejected.delay), fallback: reason == "unavailable"}
	}
	if reason != "success" {
		return routeOutcome{reason: reason, fallback: reason == "refusal" && known, sent: true}
	}
	if !count {
		out.StructuredOutput = json.RawMessage(`{"ok":true}`)
	}
	out.ModelID, out.ModelFamily, out.ModelFingerprint = f.route.Model, f.route.Provider, f.route.EndpointFingerprint
	out.ProviderRequestID = ""
	return routeOutcome{result: out, reason: reason}
}

func (r *Router) attempt(ctx context.Context, f *fixtureRoute, b RouteBinding, turn string, seq int64, count bool) routeOutcome {
	req, err := ProjectedTurn(b.Run.RunID, b.Page)
	if err != nil || r.gate.AllowRole(ctx, b.Role, f.route) != nil {
		return routeOutcome{reason: "policy"}
	}
	if r.replay != nil {
		return r.recordedAttempt(ctx, b, turn, req)
	}
	// Task 2 read selectors are local. This lane asks for only a closed
	// terminal answer, never exposing optional selectors as strict schemas.
	req.Tools = nil
	req.OutputSchema = json.RawMessage(routeSchema)
	if f == r.alt {
		req.Effort = EffortMedium
	}
	preview, _, err := f.provider.PrepareFixture(req)
	if err != nil || len(preview) > MaxRequestBytes {
		return routeOutcome{reason: "unsupported"}
	}
	// Synthetic bound: at most one token per serialized byte and 256
	// additional framing tokens. The maximum output width is counted first.
	input := int64(len(preview)) + 256
	current, err := r.ledger.Resolve(ctx, b.Run, turn, input)
	if err != nil || !sameBinding(current, b) {
		return routeOutcome{reason: "policy"}
	}
	if current.RemainingOutput < 1 {
		return routeOutcome{reason: "budget"}
	}
	req.MaxOutputTokens = int(min(int64(req.MaxOutputTokens), current.RemainingOutput))
	body, send, err := f.provider.PrepareFixture(req)
	if err != nil || send == nil || len(body) > len(preview) || !approvedBody(body, req, f.route, r.opts.Secrets) {
		return routeOutcome{reason: "policy"}
	}
	deadline, _ := ctx.Deadline()
	a := RouteAttempt{Binding: current, TurnID: turn, Attempt: seq, Operation: "generate", Digest: sha256.Sum256(body), InputTokens: input, OutputTokens: int64(req.MaxOutputTokens), Deadline: deadline.UTC().Truncate(time.Microsecond)}
	if count {
		a.Operation = "count"
		a.OutputTokens = 1
	}
	if !f.admit(r.opts, a.InputTokens, a.OutputTokens) {
		return routeOutcome{reason: "throttled"}
	}
	return r.dispatch(ctx, f, a, send)
}

func (r *Router) segment(ctx context.Context, f *fixtureRoute, b RouteBinding, turn string) routeOutcome {
	seq := int64(1)
	if r.opts.Count {
		check := r.attempt(ctx, f, b, turn, seq, true)
		if check.reason != "success" {
			check.fallback = false
			return check
		}
		seq++
	}
	out := r.attempt(ctx, f, b, turn, seq, false)
	deadline, _ := ctx.Deadline()
	if out.retry > 0 && out.retry <= maxRetryDelay && time.Until(deadline) > out.retry+minDispatchTime {
		if sleepContext(ctx, out.retry) != nil {
			return routeOutcome{reason: "cancelled", sent: true}
		}
		out = r.attempt(ctx, f, b, turn, seq+1, false)
	}
	return out
}

func (r *Router) GenerateTurn(ctx context.Context, in RoutedTurn) (TurnResult, error) {
	return r.generateTurn(ctx, in, false)
}

func (r *Router) generateTurn(ctx context.Context, in RoutedTurn, scoped bool) (TurnResult, error) {
	if ctx.Err() != nil {
		return TurnResult{}, RouteFailure{"cancelled"}
	}
	if !runIDPattern.MatchString(in.TurnID) || !in.Role.valid() || in.Role != in.Projection.Role || in.Projection.Validate() != nil ||
		!runIDPattern.MatchString(in.Run.RunID) || !runIDPattern.MatchString(in.Run.ActorID) || !runIDPattern.MatchString(in.Run.CaseID) || in.Run.LeaseGeneration <= 0 {
		return TurnResult{}, RouteFailure{"policy"}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	b, err := r.ledger.Resolve(ctx, in.Run, in.TurnID, 0)
	if err != nil || b.Run != in.Run || b.Role != in.Role || b.RouteID != r.main.route.ID || !reflect.DeepEqual(in.Projection, b.Page) {
		return TurnResult{}, RouteFailure{"policy"}
	}
	ctx, stop := context.WithDeadline(ctx, b.Deadline)
	defer stop()
	if d, _ := ctx.Deadline(); time.Until(d) < minDispatchTime {
		return TurnResult{}, RouteFailure{"timeout"}
	}
	out := r.segment(ctx, r.main, b, in.TurnID)
	run := in.Run
	if out.fallback && r.alt != nil && ctx.Err() == nil && r.gate.AllowRole(ctx, b.Role, r.alt.route) == nil {
		next, err := r.ledger.Fallback(ctx, run, r.alt.route.ID)
		if err == nil && next.RunID != run.RunID && next.ActorID == run.ActorID && next.CaseID == run.CaseID && next.LeaseGeneration == 1 {
			run = next
			fresh, err := r.ledger.Resolve(ctx, next, in.TurnID, 0)
			if err != nil || fresh.Run != next || fresh.RouteID != r.alt.route.ID || fresh.Role != b.Role || fresh.Page.Role != b.Role ||
				fresh.Page.Read != b.Page.Read || fresh.Deadline.After(b.Deadline) {
				out = routeOutcome{reason: "policy"}
			} else {
				nextCtx, done := context.WithDeadline(ctx, fresh.Deadline)
				defer done()
				out = r.segment(nextCtx, r.alt, fresh, in.TurnID)
			}
		}
	}
	// The scoped caller owns only the predecessor lease. Its worker must
	// never publish a successor's answer as a step of the retired run.
	transferred := run != in.Run
	if out.reason == "success" && scoped && transferred {
		out.reason = "fallback_complete"
	}
	if out.reason == "success" {
		return out.result, nil
	}
	// Never pause a worker on the strength of an unauthorised input. A
	// terminal policy response or cancellation after dispatch needs a handoff.
	if transferred || out.sent || (out.reason != "cancelled" && out.reason != "policy") {
		finish, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer done()
		if r.ledger.Pause(finish, run, out.reason) != nil {
			return TurnResult{}, RouteFailure{"unknown"}
		}
	}
	return TurnResult{}, RouteFailure{out.reason}
}
