package agents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/oguzhanf/fartex/internal/agents/playbook"
	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// FixtureTree is provisioned in-process by the offline exercise. Ledger
// uses the scoped worker login. Runner.Store reads projections as the gateway.
// Turn binds the server-side FixtureProjection for this exact read.
type FixtureTree struct {
	Ledger *ledger.DB
	Lead   ledger.AgentRunLease
	Turn   func(context.Context, ledger.AgentRunLease, ledger.AgentReadQuery, gateway.TurnRequest) (gateway.TurnResult, error)

	mu      sync.Mutex
	started time.Time
	steps   map[string]*fixtureUsage
	usage   fixtureUsage
}

type fixtureUsage struct {
	started       time.Time
	pages, turns  int
	input, output int64
}

// Local counters survive retries within the exercise. Never refund an
// interrupted attempt. Across process loss, durable reservation and lease
// checks in the ledger remain authoritative.
func (f *FixtureTree) beginStep(step playbook.Step, l Limits) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	if f.steps == nil {
		f.started = now
		f.steps = make(map[string]*fixtureUsage)
	}
	if f.steps[step.ID] == nil {
		f.steps[step.ID] = &fixtureUsage{started: now}
	}
	end := f.steps[step.ID].started.Add(time.Duration(step.Limits.Seconds) * time.Second)
	if rootEnd := f.started.Add(l.Duration); rootEnd.Before(end) {
		return rootEnd
	}
	return end
}

func (f *FixtureTree) takePage(step playbook.Step) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.steps[step.ID]
	if u.pages >= step.Limits.Pages {
		return false
	}
	u.pages++
	return true
}

func (f *FixtureTree) reserve(step playbook.Step, l Limits, input, output int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.steps[step.ID]
	if u.turns >= step.Limits.Turns || f.usage.turns >= l.Turns ||
		input > l.InputTokens-f.usage.input || output > l.OutputTokens-f.usage.output {
		return false
	}
	u.turns++
	f.usage.turns++
	f.usage.input += input
	f.usage.output += output
	return true
}

func (f *FixtureTree) canSchedule(l Limits, completed, needed int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	// ProjectedTurn fixes a 512-token output reservation per page.
	return needed <= l.Turns-max(completed, f.usage.turns) &&
		int64(needed)*512 <= l.OutputTokens-f.usage.output && l.TurnOutput >= 512 && f.usage.input < l.InputTokens
}

var errTree = errors.New("fixture investigation unavailable")

type leaseReader interface {
	AgentLease(context.Context, string, int64) (ledger.AgentRunLease, ledger.AgentScope, error)
}

func (r *Runner) release(root string) (playbook.Definition, error) {
	if r.FixtureTree == nil || r.FixtureTree.Ledger == nil || r.FixtureTree.Turn == nil ||
		r.FixtureTree.Lead.RunID != root || !ledger.ValidID(root) || r.Gateway != nil {
		return playbook.Definition{}, errTree
	}
	l := r.limits()
	cat, err := playbook.NewCatalog(playbook.Limits{Pages: l.ToolCalls, Turns: l.Turns, Seconds: int(l.Duration / time.Second)})
	if err != nil {
		return playbook.Definition{}, err
	}
	return cat.Pin(root)
}

func (r *Runner) runTree(ctx context.Context, id string) (Outcome, error) {
	def, err := r.release(id)
	if err != nil {
		return Outcome{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, r.limits().Duration)
	defer cancel()
	var result Outcome
	for next := def.EntryStep; next != ""; {
		step, ok := def.Step(next)
		if !ok || len(step.NextSteps) > 1 {
			return Outcome{}, errTree
		}
		result, err = r.ExecutePlaybookStep(ctx, r.FixtureTree.Lead, def, next)
		if err != nil {
			return Outcome{}, err
		}
		if len(step.NextSteps) == 0 {
			break
		}
		next = step.NextSteps[0]
	}
	return result, nil
}

// ExecutePlaybookStep accepts only the embedded release, including the
// local ceilings. A copied digest cannot authorize modified step data.
func (r *Runner) ExecutePlaybookStep(ctx context.Context, lease ledger.AgentRunLease, def playbook.Definition, stepID string) (Outcome, error) {
	release, err := r.release(lease.RootID)
	if err != nil || !reflect.DeepEqual(release, def) {
		return Outcome{}, errTree
	}
	step, ok := release.Step(stepID)
	reader, canRead := r.Store.(leaseReader)
	if !ok || !canRead || string(step.Role) != lease.Role || (lease.ParentID == "" && lease != r.FixtureTree.Lead) ||
		(lease.ParentID != "" && lease.ParentID != lease.RootID) {
		return Outcome{}, errTree
	}
	ctx, cancel := context.WithDeadline(ctx, lease.Deadline)
	defer cancel()
	ctx, timeout := context.WithDeadline(ctx, r.FixtureTree.beginStep(step, r.limits()))
	defer timeout()
	current, scope, err := reader.AgentLease(ctx, lease.RunID, lease.Generation)
	if err != nil || current != lease || scope.Purpose != "fixture" || scope.Retention != "offline" || scope.Residency != "local" || scope.TenantID != "fixture" {
		return Outcome{}, errTree
	}
	db := r.FixtureTree.Ledger
	if err := db.PinAgentPlaybook(ctx, lease, release.Digest); err != nil {
		return Outcome{}, err
	}
	done, err := db.AgentTreeSteps(ctx, r.FixtureTree.Lead)
	if err != nil {
		return Outcome{}, err
	}
	prior := map[string]ledger.AgentStepResult{}
	for _, result := range done {
		prior[result.Step] = result
	}
	if saved, ok := prior[stepID]; ok {
		if saved.RunID != lease.RunID {
			return Outcome{}, errTree
		}
		return stepOutcome(step, saved), nil
	}
	if lease.ParentID == "" && stepID != def.EntryStep {
		ready := false
		for _, prev := range release.Steps {
			if slices.Contains(prev.NextSteps, stepID) && prior[prev.ID].RunID == lease.RunID {
				ready = true
			}
		}
		if !ready {
			return Outcome{}, errTree
		}
	}
	needed := 1
	for _, slot := range step.ChildSteps {
		if _, saved := prior[slot]; !saved {
			needed++
		}
	}
	if !r.FixtureTree.canSchedule(r.limits(), len(done), needed) {
		return Outcome{}, errTree
	}
	stop := r.watchTree(ctx, reader, lease, cancel)
	defer stop()
	for _, slot := range step.ChildSteps {
		if _, ok := prior[slot]; ok {
			continue
		}
		child, ok := release.Step(slot)
		if !ok || lease.ParentID != "" {
			return Outcome{}, errTree
		}
		if err := r.runChild(ctx, lease, scope, release, child); err != nil {
			return Outcome{}, err
		}
	}
	if len(step.ChildSteps) > 0 {
		done, err = db.AgentTreeSteps(ctx, lease)
		if err != nil {
			return Outcome{}, err
		}
		for _, result := range done {
			prior[result.Step] = result
		}
		if len(done) >= r.limits().Turns {
			return Outcome{}, errTree
		}
	}
	result, err := r.observeStep(ctx, lease, scope, step, prior)
	if err != nil {
		return Outcome{}, err
	}
	if err := db.SaveAgentStep(ctx, lease, result); err != nil {
		return Outcome{}, err
	}
	return stepOutcome(step, result), nil
}

func stepOutcome(step playbook.Step, result ledger.AgentStepResult) Outcome {
	message := step.Objective.Label()
	if result.Code == string(step.Handoff) {
		message = step.Handoff.Label()
	}
	return Outcome{Status: ledger.AgentDone, Reason: result.Code, Message: message}
}

func (r *Runner) runChild(ctx context.Context, parent ledger.AgentRunLease, scope ledger.AgentScope, def playbook.Definition, step playbook.Step) error {
	allowed := scope.Tools
	scope.Tools = nil
	for _, tool := range step.ReadTools {
		if slices.Contains(allowed, tool) {
			scope.Tools = append(scope.Tools, tool)
		}
	}
	if !slices.Contains(scope.Tools, "list_evidence") {
		return errTree
	}
	input, output := min(r.limits().InputTokens, fixtureChildInput), min(r.limits().OutputTokens, fixtureChildOutput)
	run, _, err := r.FixtureTree.Ledger.SpawnAgentRun(ctx, parent, ledger.AgentSpawn{
		Slot: step.ID, PlaybookStep: step.ID, Role: string(step.Role), Scope: scope, Attempts: int64(step.Limits.Turns),
		InputTokens: input, OutputTokens: output, SpendMicros: input + output, Deadline: parent.Deadline,
	})
	if err != nil {
		return err
	}
	worker := Worker{Runner: r}
	return worker.runTreeJob(ctx, parent, run.ID, def, step.ID)
}

func addGap(result *ledger.AgentStepResult, gap string) {
	if !slices.Contains(result.Gaps, gap) {
		result.Gaps = append(result.Gaps, gap)
	}
}

// No free-form synthesis. Each step has one model acknowledgement of
// projected facts. Missing evidence produces an explicit analyst handoff.
func (r *Runner) observeStep(ctx context.Context, lease ledger.AgentRunLease, scope ledger.AgentScope, step playbook.Step, prior map[string]ledger.AgentStepResult) (ledger.AgentStepResult, error) {
	out := ledger.AgentStepResult{RunID: lease.RunID, Step: step.ID, Code: string(step.Completion)}
	reads := []string{"list_evidence"}
	switch step.ID {
	case "intake":
		reads = []string{"case_summary"}
	case "preserve":
		reads = append(reads, "list_collections")
	// This fixture has neither a frozen graph revision for identity
	// nor a broker event selector for chronology. Never guess them from
	// a model reply or infer event order from an occurrence timestamp.
	case "chronology":
		reads = append(reads, "timeline")
	case "findings", "recommend", "handoff":
		reads = append(reads, "list_findings")
	}
	var q ledger.AgentReadQuery
	var page gateway.ContextPage
	kinds := map[string]bool{}
	for i, name := range reads {
		if !slices.Contains(scope.Tools, name) || !slices.Contains(step.ReadTools, name) || !r.FixtureTree.takePage(step) {
			addGap(&out, "source_gap")
			break
		}
		query := ledger.AgentReadQuery{Kind: ledger.AgentReadKind(name), Start: scope.Start, End: scope.End, Limit: fixturePageSize}
		p, err := r.ReadModelPage(ctx, lease, query)
		if err != nil {
			return out, err
		}
		if i == 0 || name == "timeline" {
			q, page = query, p
		}
		if p.Coverage != "complete" || p.NextCursor != "" || (name == "list_evidence" && len(p.Facts) < len(scope.Sources)) {
			addGap(&out, "source_gap")
		}
		for _, f := range p.Facts {
			kinds[f.Kind] = true
			if f.Kind == "evidence" {
				out.Citations = append(out.Citations, ledger.Citation{Kind: ledger.CiteEvidence, ID: f.ID})
			}
			if f.Kind == "occurrence" && (f.Earliest.IsZero() || !f.Earliest.Equal(f.Latest)) {
				addGap(&out, "clock_uncertain")
			}
		}
	}
	if page.Read == "" {
		return out, errTree
	}
	for _, kind := range step.RequiredEvidence {
		if !kinds[kind] {
			out.Code = string(step.Handoff)
			addGap(&out, out.Code)
		}
	}
	if lease.ParentID == "" {
		for _, prev := range prior {
			if prev.RunID == lease.RunID {
				for _, gap := range prev.Gaps {
					addGap(&out, gap)
				}
			}
		}
	}
	if len(step.ChildSteps) > 0 {
		if err := joinReviews(&out, scope, step.ChildSteps, prior); err != nil {
			return out, err
		}
	} else if review, ok := prior["review"]; ok && lease.ParentID == "" {
		// Forward only previously joined citations still present in this page.
		out.Citations = slices.DeleteFunc(out.Citations, func(c ledger.Citation) bool { return !slices.Contains(review.Citations, c) })
	}
	slices.Sort(out.Gaps)
	req, err := gateway.ProjectedTurn(lease.RunID, page)
	if err != nil {
		return out, err
	}
	raw, err := json.Marshal(req)
	l := r.limits()
	if err != nil || len(raw) > l.ContextBytes || len(req.Messages[0].Blocks[0].Text) > l.ToolResultBytes ||
		req.MaxOutputTokens > l.TurnOutput || !r.FixtureTree.reserve(step, l, int64(len(raw)), int64(req.MaxOutputTokens)) {
		return out, errTree
	}
	reply, err := r.FixtureTree.Turn(ctx, lease, q, req)
	if err != nil {
		return out, err
	}
	if reply.StopReason != gateway.StopEnd || len(reply.Blocks) != 1 || reply.Blocks[0].Kind != gateway.BlockText ||
		reply.Blocks[0].Text != fixtureAcknowledgement || len(reply.StructuredOutput) != 0 || reply.ValidateMetadata() != nil {
		return out, errTree
	}
	return out, nil
}

// References in migration 0029 are scoped to a single run. Translate
// through the frozen source set and intersect with the fresh lead page.
func joinReviews(out *ledger.AgentStepResult, scope ledger.AgentScope, slots []string, prior map[string]ledger.AgentStepResult) error {
	visible := out.Citations
	out.Citations = nil
	for _, slot := range slots {
		child, ok := prior[slot]
		if !ok || child.RunID == out.RunID || slices.Contains(out.Children, child.RunID) {
			return errTree
		}
		out.Children = append(out.Children, child.RunID)
		for _, gap := range child.Gaps {
			addGap(out, gap)
		}
		for _, ref := range child.Citations {
			found := false
			for _, source := range scope.Sources {
				if ref != evidenceRef(child.RunID, source) {
					continue
				}
				c := evidenceRef(out.RunID, source)
				if !slices.Contains(visible, c) {
					return errTree
				}
				if !slices.Contains(out.Citations, c) {
					out.Citations = append(out.Citations, c)
				}
				found = true
				break
			}
			if !found {
				return errTree
			}
		}
	}
	return nil
}

func evidenceRef(run, source string) ledger.Citation {
	sum := sha256.Sum256([]byte(run + ":evidence:" + source))
	return ledger.Citation{Kind: ledger.CiteEvidence, ID: hex.EncodeToString(sum[:])}
}
