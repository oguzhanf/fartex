package agents

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

// Outcome is how a run ended.
type Outcome struct {
	Status  string // done, stopped or failed
	Reason  string // one of the Reason constants
	Message string // plain words for the analyst
}

// Runner runs investigations. It talks to the model only through the Gateway, and
// to the ledger only through the Store.
type Runner struct {
	// FixtureTree is injected by the offline harness only. A bound runner
	// cannot fall through to the legacy prompt or investigator tools.
	FixtureTree *FixtureTree
	Store       Store
	Gateway     Gateway
	Limits      Limits
	Tools       []Tool
	Effort      gateway.Effort
	// Now, Sleep and Backoff can be replaced in a test. Zero values mean the
	// real clock, a real sleep, and 2, 4, 8 seconds.
	Now      func() time.Time
	Sleep    func(ctx context.Context, d time.Duration) error
	Backoff  func(attempt int) time.Duration
	StopPoll time.Duration
	// ToolTimeout is the longest one tool may run. Zero means MaxToolTime.
	ToolTimeout time.Duration
	Log         func(format string, args ...any)
	// BeforeTurn is called before each turn. A test uses it to stop the process
	// between two turns.
	BeforeTurn func(turn int)
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) logf(format string, args ...any) {
	if r.Log != nil {
		r.Log(format, args...)
	}
}

func (r *Runner) sleep(ctx context.Context, d time.Duration) error {
	if r.Sleep != nil {
		return r.Sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (r *Runner) backoff(attempt int) time.Duration {
	if r.Backoff != nil {
		return r.Backoff(attempt)
	}
	return time.Duration(1<<attempt) * time.Second
}

func (r *Runner) toolTimeout() time.Duration {
	if r.ToolTimeout > 0 {
		return r.ToolTimeout
	}
	return MaxToolTime
}

func (r *Runner) limits() Limits {
	if r.Limits == (Limits{}) {
		return DefaultLimits()
	}
	return r.Limits
}

func (r *Runner) tools() []Tool {
	if r.Tools != nil {
		return r.Tools
	}
	return Tools()
}

// Run runs the investigation with this run id to its end. It returns the outcome.
// An error means the run was not brought to an end (the process is stopping, or the
// ledger could not be reached): the caller leaves the job to be tried again, and a
// run that was left running is ended as interrupted when its job is claimed again.
func (r *Runner) Run(ctx context.Context, runID string) (Outcome, error) {
	if r.FixtureTree != nil {
		return r.runTree(ctx, runID)
	}
	run, err := r.Store.GetAgentRun(ctx, runID)
	if err != nil {
		return Outcome{}, err
	}
	switch run.Status {
	case ledger.AgentDone, ledger.AgentStopped, ledger.AgentFailed:
		return Outcome{Status: run.Status, Reason: run.StopReason, Message: run.Message}, nil
	case ledger.AgentRunning:
		// The job was claimed again while the run is running: the process that began it
		// stopped without ending it. The run is ended cleanly. Every note it wrote is
		// whole, because a note is written in one transaction.
		return r.finish(ctx, run.ID, ledger.AgentFailed, ReasonInterrupted, msgInterrupted)
	}
	// Pin the first claim before starting the run. A delayed runner cannot borrow
	// a replacement worker's lease when it later sees an eligible target.
	actor, _ := r.Store.AgentReachLease(ctx, run.ID)
	begun, started, err := r.Store.BeginAgentRun(ctx, runID)
	if err != nil {
		return Outcome{}, err
	}
	if !started {
		switch begun.Status {
		case ledger.AgentDone, ledger.AgentStopped, ledger.AgentFailed:
			// An operator cancelled the run (or the service was swept) before it began.
			return Outcome{Status: begun.Status, Reason: begun.StopReason, Message: begun.Message}, nil
		}
		return r.finish(ctx, begun.ID, ledger.AgentFailed, ReasonInterrupted, msgInterrupted)
	}
	run, model := r.recordModel(ctx, begun)
	return r.investigate(ctx, run, model, actor)
}

// recordModel asks the gateway which model answers and writes it to the run, once,
// before the first turn. A note then carries the model of its run, and the portal
// shows that and never the name of the model that is connected later. It is
// best effort: a gateway that cannot be asked, that has no model, that names none,
// or a ledger that refuses leaves the run without a model, and the run goes on as
// it always did. The fingerprint stays in memory for comparisons during the run.
func (r *Runner) recordModel(ctx context.Context, run ledger.AgentRun) (ledger.AgentRun, modelRef) {
	reader, ok := r.Gateway.(StatusReader)
	if !ok {
		return run, modelRef{}
	}
	sctx, cancel := context.WithTimeout(ctx, StatusTimeout)
	status, err := reader.Status(sctx)
	cancel()
	if err != nil {
		r.logf("run %s: the model could not be read from the gateway, so the run records none", run.ID)
		return run, modelRef{}
	}
	model := status.modelRef()
	if model.family == "" {
		return run, model
	}
	updated, err := r.Store.SetAgentRunModel(ctx, run.ID, model.family, model.id)
	if err != nil {
		r.logf("run %s: the model could not be recorded: %v", run.ID, err)
		return run, model
	}
	return updated, model
}

// modelRef holds the display names and the private gateway fingerprint for the run.
type modelRef struct{ family, id, fingerprint string }

func (s GatewayStatus) modelRef() modelRef {
	model := modelRef{fingerprint: s.modelFingerprint}
	if s.Configured && ledger.ValidModel(s.Family, s.Model) {
		model.family, model.id = s.Family, s.Model
	}
	return model
}

func (r *Runner) finish(ctx context.Context, runID, status, reason, message string) (Outcome, error) {
	// A run is ended even when the process is stopping.
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	_, err := r.Store.FinishAgentRun(fctx, runID, status, reason, message)
	if err != nil && !errors.Is(err, ledger.ErrAgentRunNotActive) {
		return Outcome{}, err
	}
	return Outcome{Status: status, Reason: reason, Message: message}, nil
}

func (r *Runner) investigate(ctx context.Context, run ledger.AgentRun, held modelRef, actor reach.Actor) (Outcome, error) {
	limits := r.limits()
	tools := r.tools()
	ctx = ledger.WithLegacyRun(ctx, run.ID)
	summary, err := r.Store.AgentCaseSummary(ctx, run.CaseID)
	if err != nil {
		r.logf("run %s: the case could not be read", run.ID)
		return r.finish(ctx, run.ID, ledger.AgentFailed, ReasonInternal, msgInternal)
	}
	if r.Tools == nil && !summary.ModelRestricted {
		tools = legacyTools()
	}
	graphRead := int64(0)
	if run.GraphVersionRead != nil {
		graphRead = *run.GraphVersionRead
	}
	env := &Env{Store: r.Store, CaseID: run.CaseID, RunID: run.ID, Limits: limits, GraphRead: graphRead, modelRestricted: summary.ModelRestricted}
	changed := func(ctx context.Context) (bool, error) {
		c, _, err := r.Store.AgentCaseChanged(ctx, run.CaseID, graphRead)
		return c, err
	}
	system := SystemPrompt(limits)
	opening := FirstMessage(summary.Ref, run.ID, graphRead)
	if summary.ModelRestricted {
		if actor.RunID == run.ID && actor.LeaseGeneration == 1 {
			env.reachActor = actor
			env.reachKey = make([]byte, 32)
			if _, err := rand.Read(env.reachKey); err != nil {
				return r.finish(ctx, run.ID, ledger.AgentFailed, ReasonInternal, msgInternal)
			}
			if db, ok := r.Store.(*ledger.DB); ok {
				env.reachRequests = ledger.NewReach(db, reach.GoPolicy{Revision: 1}, nil)
			}
		}
		system = reachSystemPrompt(system)
		opening = fmt.Sprintf("Investigate case %s. This is investigation run %s. Start with case_summary and write your notes with record_note.", summary.Ref, run.ID)
	}
	definitions := ToolDefinitions(tools)
	messages := []gateway.Message{{Role: gateway.RoleUser, Blocks: []gateway.Block{
		{Kind: gateway.BlockText, Text: opening},
	}}}
	usedIDs := map[string]bool{}
	var replayChoices json.RawMessage
	checkProjection := func(ctx context.Context) *Outcome {
		epoch, err := r.Store.AgentProjectionEpoch(ctx, run.CaseID)
		if err != nil {
			return &Outcome{ledger.AgentFailed, ReasonInternal, msgInternal}
		}
		if epoch != summary.ProjectionEpoch {
			return &Outcome{ledger.AgentStopped, "projection_changed", "The case's model access changed. Start a new investigation to read the current view."}
		}
		if replayChoices != nil {
			current := RunTool(ctx, tools, env, listReachTargets, nil, nil)
			if !current.OK || string(replayChoices) != string(current.JSON) {
				return &Outcome{ledger.AgentStopped, "projection_changed", "Collection access changed. Start a new investigation to read the current view."}
			}
		}
		return nil
	}
	if run.ModelFamily != nil && run.ModelID != nil {
		if held.family != *run.ModelFamily || held.id != *run.ModelID {
			// A recorded model takes precedence over a different status model.
			held = modelRef{family: *run.ModelFamily, id: *run.ModelID}
		}
	}
	heldKnown := held != (modelRef{})
	startedAt := r.now()
	if run.StartedAt != nil {
		startedAt = *run.StartedAt
	}
	deadline := startedAt.Add(limits.Duration)

	// The operator's stop is read while a turn is waiting too.
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var stopFlag atomic.Bool
	go r.watchStop(runCtx, run.ID, &stopFlag, cancel)

	end := func(status, reason, message string) (Outcome, error) {
		return r.finish(ctx, run.ID, status, reason, message)
	}
	// interrupted answers a cancelled context: the operator's stop, or the process stopping.
	interrupted := func() (Outcome, error) {
		if errors.Is(context.Cause(ctx), ledger.ErrLeaseLost) {
			return Outcome{}, ledger.ErrLeaseLost
		}
		if ctx.Err() != nil {
			return end(ledger.AgentFailed, ReasonInterrupted, msgInterrupted)
		}
		return end(ledger.AgentStopped, ReasonOperatorStop, msgOperatorStop)
	}
	ended := func(err error) (Outcome, bool) {
		// The run was ended by someone else (a poison job, or an operator through the ledger).
		return Outcome{}, errors.Is(err, ledger.ErrAgentRunNotActive)
	}

	for turn := 0; ; turn++ {
		if r.BeforeTurn != nil {
			r.BeforeTurn(turn)
		}
		if current, gerr := r.Store.GetAgentRun(ctx, run.ID); gerr == nil && current.StopRequestedAt != nil {
			stopFlag.Store(true)
		}
		if runCtx.Err() != nil || stopFlag.Load() {
			return interrupted()
		}
		if reason, message := r.limitReached(run, limits, deadline); reason != "" {
			return end(ledger.AgentStopped, reason, message)
		}
		request := gateway.TurnRequest{
			System:          system,
			Messages:        nil,
			Tools:           definitions,
			MaxOutputTokens: int(min(int64(limits.TurnOutput), limits.OutputTokens-run.TokensOut, int64(gateway.MaxOutputTokens))),
			Effort:          r.Effort,
			RunID:           run.ID,
		}
		// One request must fit what is left of the input budget, and the context cap.
		// The estimate is cautious (BytesPerToken), so a request that passes is not
		// larger than the budget. Old tool results are taken out to make room; when
		// that is not enough the run ends here, before the model is called.
		remaining := limits.InputTokens - run.TokensIn
		overhead := int64(requestOverheadBytes(request))
		budgetBytes := min(int64(limits.ContextBytes), max(remaining*BytesPerToken-overhead, 0))
		compacted, fits := compactMessages(messages, int(budgetBytes))
		if !fits {
			if remaining*BytesPerToken-overhead < int64(limits.ContextBytes) {
				return end(ledger.AgentStopped, ReasonInputTokenLimit, msgInputTokenLimit)
			}
			return end(ledger.AgentStopped, ReasonContextLimit, msgContextLimit)
		}
		request.Messages = compacted
		estimateIn := EstimateRequestTokens(request)
		if run.TokensIn+estimateIn > limits.InputTokens {
			return end(ledger.AgentStopped, ReasonInputTokenLimit, msgInputTokenLimit)
		}

		bill := func(u gateway.Usage, code string) (string, string, error) {
			updated, _, err := r.Store.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{
				Kind: ledger.StepError, Summary: "The model gateway answered " + CleanText(code, 40) + " for a turn that the provider billed.",
				Payload: map[string]any{"code": CleanText(code, 40)}, TokensIn: u.InputTokens, TokensOut: u.OutputTokens})
			if err != nil {
				return "", "", err
			}
			run = updated
			reason, message := r.limitReached(run, limits, deadline)
			return reason, message, nil
		}
		result, outcome, err := r.takeTurn(runCtx, request, deadline, held, bill, checkProjection)
		if runCtx.Err() != nil {
			return interrupted()
		}
		if err != nil {
			if o, ok := ended(err); ok {
				return o, nil
			}
			return Outcome{}, err
		}
		if outcome != nil {
			return end(outcome.Status, outcome.Reason, outcome.Message)
		}

		// Every turn result names the model that answered it. A run holds one model: the
		// one recorded when it began, or, when none was recorded, the one that answered
		// its first turn. A gateway that was restarted with another provider or model
		// would otherwise let later notes carry the model of the first turns. The answer
		// of the other model is not used, and none of its tool calls runs. The provider
		// billed the turn, so its tokens are written.
		answered := modelRef{family: result.ModelFamily, id: result.ModelID, fingerprint: result.ModelFingerprint}
		if !heldKnown {
			held, heldKnown = answered, true
		}
		if answered.family != held.family || answered.id != held.id || (held.fingerprint != "" && answered.fingerprint != held.fingerprint) {
			updated, _, serr := r.Store.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{
				Kind: ledger.StepError, Summary: "The model that answers changed during the run, so the answer of this turn was not used.",
				Payload: map[string]any{"code": ReasonModelChanged}, TokensIn: max(result.Usage.InputTokens, 0), TokensOut: max(result.Usage.OutputTokens, 0)})
			if serr != nil {
				if o, ok := ended(serr); ok {
					return o, nil
				}
				return Outcome{}, serr
			}
			run = updated
			r.logf("run %s: the model that answers changed during the run, so the run stops", run.ID)
			return end(ledger.AgentStopped, ReasonModelChanged, msgModelChanged)
		}
		if held.fingerprint == "" {
			held.fingerprint = answered.fingerprint
		}

		blocks, _ := uniqueCallIDs(result.Blocks, usedIDs, turn)
		if env.modelRestricted {
			// A provider ID can carry arbitrary text. Use one internal ID for
			// dispatch, notes, the trace and both sides of the replay link.
			callNumber := 0
			for i := range blocks {
				if blocks[i].Kind == gateway.BlockToolUse {
					callNumber++
					blocks[i].ID = fmt.Sprintf("call_%d_%d", turn+1, callNumber)
				}
			}
		}
		calls := toolCalls(blocks)
		replay := replayBlocks(blocks, tools, env.modelRestricted)
		traceCalls := toolCalls(replay)
		// The provider's own count is used when it gave one. A provider that reports
		// no usage (a server that leaves it out) is counted by estimate, so the caps
		// of the run still work.
		tokensIn, tokensOut := max(result.Usage.InputTokens, 0), max(result.Usage.OutputTokens, 0)
		estimated := ""
		if tokensIn == 0 {
			tokensIn, estimated = int(estimateIn), " (estimated)"
		}
		if tokensOut == 0 {
			tokensOut, estimated = int(estimateBlocksTokens(result.Blocks)), " (estimated)"
		}
		if changed := checkProjection(runCtx); changed != nil {
			if runCtx.Err() != nil {
				return interrupted()
			}
			if _, _, err := r.Store.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{
				Kind: ledger.StepModelTurn, Summary: "The case projection changed while the model was answering.",
				Payload: map[string]any{"code": changed.Reason}, TokensIn: tokensIn, TokensOut: tokensOut, Turn: true,
			}); err != nil {
				if o, ok := ended(err); ok {
					return o, nil
				}
				return Outcome{}, err
			}
			return end(changed.Status, changed.Reason, changed.Message)
		}
		var stepErr error
		run, _, stepErr = r.Store.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{
			Kind: ledger.StepModelTurn, Summary: fmt.Sprintf("Model turn %d: %d tool calls, %d input and %d output tokens%s.", turn+1, len(calls), tokensIn, tokensOut, estimated),
			Payload: turnPayload(replay, result.StopReason), TokensIn: tokensIn, TokensOut: tokensOut, Turn: true,
		})
		if stepErr != nil {
			if o, ok := ended(stepErr); ok {
				return o, nil
			}
			return Outcome{}, stepErr
		}
		switch result.StopReason {
		case gateway.StopRefused:
			return end(ledger.AgentStopped, ReasonRefused, msgRefused)
		case gateway.StopFiltered:
			return end(ledger.AgentStopped, ReasonFiltered, msgFiltered)
		}
		messages = append(messages, gateway.Message{Role: gateway.RoleAssistant, Blocks: replay})

		if len(calls) == 0 {
			switch result.StopReason {
			case gateway.StopMaxTokens:
				messages = append(messages, gateway.Message{Role: gateway.RoleUser, Blocks: []gateway.Block{
					{Kind: gateway.BlockText, Text: "Your last turn was cut off by the output limit. Continue with shorter output, or finish with a short summary."}}})
				continue
			case gateway.StopToolUse:
				return end(ledger.AgentFailed, ReasonBadResponse, msgBadResponse)
			}
			if env.Notes == 0 {
				return end(ledger.AgentDone, ReasonFinished, msgFinishedNoNotes)
			}
			return end(ledger.AgentDone, ReasonFinished, msgFinished)
		}

		results := make([]gateway.Block, 0, len(calls))
		for i, call := range calls {
			if runCtx.Err() != nil || stopFlag.Load() {
				return interrupted()
			}
			var out rendered
			if i >= limits.ToolCalls {
				out = errorResult(fmt.Sprintf("Too many tool calls in one turn. Only the first %d run. Make fewer calls per turn.", limits.ToolCalls), "refused: too many calls")
			} else {
				if _, _, err := r.Store.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{
					Kind: ledger.StepToolCall, Summary: "Call: " + CleanText(traceCalls[i].Name, 64), Payload: callPayload(traceCalls[i])}); err != nil {
					if o, ok := ended(err); ok {
						return o, nil
					}
					return Outcome{}, err
				}
				callEnv := *env
				callEnv.CallID = call.ID
				// A tool is never waited for past its own time, or past the deadline of the run.
				toolCtx, cancelTool := context.WithTimeout(runCtx, max(min(r.toolTimeout(), deadline.Sub(r.now())), 0))
				out = RunTool(toolCtx, tools, &callEnv, call.Name, call.Arguments, changed)
				cancelTool()
				env.Notes = callEnv.Notes
				if call.Name == listReachTargets && out.OK {
					replayChoices = out.JSON
				}
			}
			if runCtx.Err() != nil {
				return interrupted()
			}
			payload := map[string]any{"call_id": CleanText(call.ID, 200), "ok": out.OK}
			if !env.modelRestricted {
				payload["result"] = cleanJSON(out.JSON)
			}
			if _, _, err := r.Store.AddAgentStep(ctx, run.ID, ledger.AgentStepInput{
				Kind: ledger.StepToolResult, Summary: out.Summary, Payload: payload}); err != nil {
				if o, ok := ended(err); ok {
					return o, nil
				}
				return Outcome{}, err
			}
			results = append(results, gateway.Block{Kind: gateway.BlockToolResult, ToolUseID: call.ID, Result: out.JSON})
		}
		messages = append(messages, gateway.Message{Role: gateway.RoleTool, Blocks: results})
	}
}

func reachSystemPrompt(system string) string {
	return strings.NewReplacer(
		"You can only read.", "You can read the case and propose a bounded collection.",
		"The only tool that writes is record_note. It stores one note of your account. You have no other way to change anything.",
		"Use list_collection_targets to see the eligible opaque choices and request_collection_scope to create a pending proposal. Only an operator can make a collection decision. Use record_note to store one cited note.",
		"The case can change while you read it. Each tool result says graph_version_read (the version of the case when you started) and case_changed_since_start. If the case changed, say so in your summary.",
		"Tools show a bounded view of case items that may be read by the investigator. Use only the IDs and summaries they return.",
	).Replace(system)
}

// replayBlocks keeps tool call IDs paired with their results. A restricted case
// replays only the tool names and projected results: assistant prose, opaque
// provider state and argument content have no approved projection. Outside that
// boundary, an invalid call still cannot echo unchecked arguments back.
func replayBlocks(blocks []gateway.Block, tools []Tool, restricted bool) []gateway.Block {
	out := make([]gateway.Block, 0, len(blocks))
	removeState := restricted
	for _, block := range blocks {
		if block.Kind == gateway.BlockToolUse {
			valid := false
			for _, tool := range tools {
				if block.Name == tool.Name {
					_, err := tool.Validate(block.Arguments)
					valid = err == nil
					break
				}
			}
			if restricted || !valid {
				block.Arguments = json.RawMessage(`{}`)
				removeState = true
			}
		} else if restricted && block.Kind == gateway.BlockText {
			continue
		}
		out = append(out, block)
	}
	if removeState {
		kept := out[:0]
		for _, block := range out {
			if block.Kind != gateway.BlockProviderState {
				kept = append(kept, block)
			}
		}
		out = kept
	}
	if restricted && len(out) == 0 {
		out = append(out, gateway.Block{Kind: gateway.BlockText, Text: "Investigator turn ended without a tool call."})
	}
	return out
}

// watchStop polls the run for an operator's stop request and cancels the context of
// the run, so a turn that is waiting for the model ends within seconds.
func (r *Runner) watchStop(ctx context.Context, runID string, flag *atomic.Bool, cancel context.CancelFunc) {
	poll := r.StopPoll
	if poll <= 0 {
		poll = 2 * time.Second
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run, err := r.Store.GetAgentRun(ctx, runID)
			if err == nil && (run.StopRequestedAt != nil || run.Status != ledger.AgentRunning) {
				flag.Store(true)
				cancel()
				return
			}
		}
	}
}

// limitReached checks the limits of the run against the totals that the ledger
// holds. The model plays no part in it.
func (r *Runner) limitReached(run ledger.AgentRun, l Limits, deadline time.Time) (string, string) {
	switch {
	case run.Turns >= l.Turns:
		return ReasonTurnLimit, msgTurnLimit
	case run.TokensIn >= l.InputTokens:
		return ReasonInputTokenLimit, msgInputTokenLimit
	case run.TokensOut >= l.OutputTokens:
		return ReasonOutputTokenLimit, msgOutputTokenLimit
	case !r.now().Before(deadline):
		return ReasonTimeLimit, msgTimeLimit
	}
	return "", ""
}

// takeTurn asks the gateway for one turn. It tries again, a bounded number of times,
// when the gateway or the provider is not available, and it turns every other
// failure into the outcome of the run.
func (r *Runner) takeTurn(ctx context.Context, request gateway.TurnRequest, deadline time.Time, held modelRef, bill func(gateway.Usage, string) (string, string, error), checkProjection func(context.Context) *Outcome) (gateway.TurnResult, *Outcome, error) {
	for attempt := 1; ; attempt++ {
		remaining := deadline.Sub(r.now())
		if remaining <= 0 {
			return gateway.TurnResult{}, &Outcome{ledger.AgentStopped, ReasonTimeLimit, msgTimeLimit}, nil
		}
		if changed := checkProjection(ctx); changed != nil {
			return gateway.TurnResult{}, changed, nil
		}
		timeout := min(remaining, MaxTurnTimeout)
		callCtx, cancel := context.WithTimeout(ctx, remaining)
		result, err := r.Gateway.Turn(callCtx, request, timeout)
		cancel()
		if err == nil {
			return result, nil, nil
		}
		if ctx.Err() != nil {
			return gateway.TurnResult{}, nil, ctx.Err()
		}
		var gerr *GatewayError
		if !errors.As(err, &gerr) {
			gerr = &GatewayError{Code: "gateway_down"}
		}
		// The error identifies the provider selected for this request, even if the
		// gateway refused the provider state before calling it. A later status read
		// could describe a different provider after another configuration change.
		comparable := held.fingerprint != "" && gerr.modelFingerprint != ""
		changed := comparable && gerr.modelFingerprint != held.fingerprint
		if !r.now().Before(deadline) && !changed {
			return gateway.TurnResult{}, &Outcome{ledger.AgentStopped, ReasonTimeLimit, msgTimeLimit}, nil
		}
		if !comparable && gerr.Code == "bad_request" && held != (modelRef{}) && carriesProviderState(request.Messages) {
			changed = r.modelDiffersFrom(ctx, held)
		}
		if u := gerr.Usage; u != nil && (u.InputTokens > 0 || u.OutputTokens > 0) {
			code := gerr.Code
			if changed {
				code = ReasonModelChanged
			}
			over, overMessage, berr := bill(*u, code)
			if berr != nil {
				return gateway.TurnResult{}, nil, berr
			}
			if over != "" && !changed {
				return gateway.TurnResult{}, &Outcome{ledger.AgentStopped, over, overMessage}, nil
			}
		}
		if changed {
			r.logf("run %s: the model that answers changed during the run, so the run stops", request.RunID)
			return gateway.TurnResult{}, &Outcome{ledger.AgentStopped, ReasonModelChanged, msgModelChanged}, nil
		}
		reason, message, retry := classify(gerr)
		if !retry {
			status := ledger.AgentFailed
			if reason == ReasonRefused {
				status = ledger.AgentStopped
			}
			return gateway.TurnResult{}, &Outcome{status, reason, message}, nil
		}
		if attempt >= MaxGatewayAttempts {
			return gateway.TurnResult{}, &Outcome{ledger.AgentFailed, reason, message}, nil
		}
		wait := min(max(r.backoff(attempt), gerr.RetryAfter), MaxRetryWait)
		if r.now().Add(wait).After(deadline) {
			return gateway.TurnResult{}, &Outcome{ledger.AgentStopped, ReasonTimeLimit, msgTimeLimit}, nil
		}
		r.logf("the model gateway answered %s, trying again in %s (attempt %d of %d)", gerr.Code, wait, attempt, MaxGatewayAttempts)
		if err := r.sleep(ctx, wait); err != nil {
			return gateway.TurnResult{}, nil, err
		}
	}
}

// classify maps an answer of the gateway to a stop reason, a plain message, and
// whether a new attempt may help.
func classify(e *GatewayError) (reason, message string, retry bool) {
	switch e.Code {
	case "refused":
		return ReasonRefused, msgRefused, false
	case "not_configured":
		return ReasonNoModel, msgNoModel, false
	case "auth", "unauthorized":
		return ReasonAuth, msgAuth, false
	case "bad_request", "body_too_large", "unsupported_media_type", "method_not_allowed", "not_found":
		return ReasonBadRequest, msgBadRequest, false
	case "rate_limited":
		return ReasonRateLimited, msgRateLimited, true
	case "unavailable":
		return ReasonUnavailable, msgUnavailable, true
	case "timeout":
		return ReasonTimeout, msgTimeout, true
	case "gateway_down":
		return ReasonGatewayDown, msgGatewayDown, true
	}
	return ReasonProviderError, msgProviderError, true
}

// ---- the conversation ------------------------------------------------------

func toolCalls(blocks []gateway.Block) []gateway.Block {
	var calls []gateway.Block
	for _, b := range blocks {
		if b.Kind == gateway.BlockToolUse {
			calls = append(calls, b)
		}
	}
	return calls
}

// uniqueCallIDs keeps every tool call id in the run different. The gateway refuses
// a turn that holds an id twice, and a model that loops may repeat one. A call that
// has to be renamed also loses the provider state of its turn, which names the
// original ids.
func uniqueCallIDs(blocks []gateway.Block, used map[string]bool, turn int) ([]gateway.Block, bool) {
	out := make([]gateway.Block, 0, len(blocks))
	rewrote := false
	for _, b := range blocks {
		if b.Kind == gateway.BlockToolUse && (b.ID == "" || used[b.ID]) {
			base := b.ID
			if len(base) > 200 {
				base = base[:200]
			}
			for n := 1; ; n++ {
				candidate := fmt.Sprintf("%s~%d.%d", base, turn, n)
				if !used[candidate] {
					b.ID = candidate
					break
				}
			}
			rewrote = true
		}
		if b.Kind == gateway.BlockToolUse {
			used[b.ID] = true
		}
		out = append(out, b)
	}
	if rewrote {
		kept := out[:0]
		for _, b := range out {
			if b.Kind != gateway.BlockProviderState {
				kept = append(kept, b)
			}
		}
		out = kept
	}
	return out, rewrote
}

// elided replaces an old tool result that was taken out to make room.
var elided = json.RawMessage(`{"ok":true,"elided":true,"note":"This result was removed to keep the conversation small. Call the tool again if you need it."}`)

// compactMessages keeps the messages of a request below budget bytes. It takes out
// the oldest tool results first. It reports false when the messages do not fit even
// then. The messages that are passed in are not changed.
func compactMessages(messages []gateway.Message, budget int) ([]gateway.Message, bool) {
	data, err := encodeJSON(messages)
	if err != nil {
		return messages, false
	}
	size := len(data)
	if size <= budget {
		return messages, true
	}
	out := make([]gateway.Message, len(messages))
	copy(out, messages)
	for i := range out {
		if out[i].Role != gateway.RoleTool {
			continue
		}
		blocks := make([]gateway.Block, len(out[i].Blocks))
		copy(blocks, out[i].Blocks)
		for j := range blocks {
			if size <= budget {
				break
			}
			if blocks[j].Kind == gateway.BlockToolResult && len(blocks[j].Result) > len(elided) {
				size -= len(blocks[j].Result) - len(elided)
				blocks[j].Result = elided
			}
		}
		out[i].Blocks = blocks
		if size <= budget {
			return out, true
		}
	}
	return out, size <= budget
}

// ---- the trace -------------------------------------------------------------

// turnPayload is what the trace keeps of a model turn: its text and its tool calls,
// bounded and cleaned. Provider state is not kept, only its size.
func turnPayload(blocks []gateway.Block, stop gateway.StopReason) map[string]any {
	var out []any
	for _, b := range blocks {
		switch b.Kind {
		case gateway.BlockText:
			out = append(out, map[string]any{"kind": "text", "text": CleanText(b.Text, 4000)})
		case gateway.BlockToolUse:
			out = append(out, callPayload(b))
		case gateway.BlockProviderState:
			out = append(out, map[string]any{"kind": "provider_state", "bytes": len(b.State)})
		}
	}
	return map[string]any{"stop_reason": string(stop), "blocks": out}
}

func callPayload(b gateway.Block) map[string]any {
	p := map[string]any{"kind": "tool_use", "id": CleanText(b.ID, 200), "name": CleanText(b.Name, 64)}
	if len(b.Arguments) <= 8192 {
		p["arguments"] = cleanJSON(b.Arguments)
	} else {
		p["arguments_bytes"] = len(b.Arguments)
	}
	return p
}

// cleanJSON returns raw JSON as a value whose text is cleaned and bounded, for the
// trace. What a model sends can hold a NUL character (the database refuses it in a
// JSON column) or text built to fool a reader of the trace, so it is never stored
// as it came. Text that is not valid JSON gives its size only.
func cleanJSON(raw []byte) any {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return map[string]any{"bytes": len(raw)}
	}
	return cleanValue(v, 0)
}

func cleanValue(v any, depth int) any {
	if depth > 8 {
		return "[too deep]"
	}
	switch x := v.(type) {
	case string:
		return CleanText(x, 2000)
	case []any:
		out := make([]any, 0, min(len(x), 50))
		for i, e := range x {
			if i == 50 {
				out = append(out, "[more items cut]")
				break
			}
			out = append(out, cleanValue(e, depth+1))
		}
		return out
	case map[string]any:
		out := make(map[string]any, min(len(x), 50))
		for k, e := range x {
			if len(out) == 50 {
				out["[more]"] = "[more fields cut]"
				break
			}
			out[CleanText(k, 100)] = cleanValue(e, depth+1)
		}
		return out
	}
	return v
}

// requestOverheadBytes is the size of a request without its messages: the system
// text, the tool definitions and the settings.
func requestOverheadBytes(request gateway.TurnRequest) int {
	request.Messages = nil
	data, err := encodeJSON(request)
	if err != nil {
		return 1 << 30
	}
	return len(data)
}

// carriesProviderState reports whether a conversation holds provider state.
func carriesProviderState(messages []gateway.Message) bool {
	for _, m := range messages {
		for _, b := range m.Blocks {
			if b.Kind == gateway.BlockProviderState {
				return true
			}
		}
	}
	return false
}

// modelDiffersFrom provides the status-based fallback when an older gateway
// rejects provider state without sending its fingerprint.
func (r *Runner) modelDiffersFrom(ctx context.Context, held modelRef) bool {
	reader, ok := r.Gateway.(StatusReader)
	if !ok {
		return false
	}
	sctx, cancel := context.WithTimeout(ctx, StatusTimeout)
	status, err := reader.Status(sctx)
	cancel()
	if err != nil {
		return false
	}
	now := status.modelRef()
	return now.family != held.family || now.id != held.id || (now.fingerprint != "" && held.fingerprint != "" && now.fingerprint != held.fingerprint)
}
