package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"time"
)

// The recorded lane has no address, HTTP adapter, probe, count or fallback.
// Only the fixed synthetic lead can bind this recording. The ledger separately
// checks the replay-only epoch grant and charges its synthetic quota counters.
type recordedProvider interface {
	Provider
	ReplayOnly() bool
	ReplayScope() (caseID, runID string)
	VerifyReplay(TurnRequest) error
}

const (
	recordedCase = "00000000-0000-4000-8000-000000000001"
	recordedRun  = "00000000-0000-4000-8000-000000000002"
)

type recordedGate struct{}

func (recordedGate) AllowRole(_ context.Context, role AgentRole, route Route) error {
	if role != AgentRoleLead || route.ID != "fixture" || route.Provider != "replay" || route.Model != "replay" {
		return ErrBadRequest{}
	}
	return nil
}

func NewReplayRouter(db RouteLedger, p Provider) (*Router, error) {
	recording, ok := p.(recordedProvider)
	if !ok || db == nil || !recording.ReplayOnly() || recording.Name() != "replay" {
		return nil, ErrBadRequest{}
	}
	_, addressed := p.(IdentityHolder)
	_, transport := p.(routeAdapter)
	_, credentials := p.(SecretHolder)
	caseID, runID := recording.ReplayScope()
	if addressed || transport || credentials || caseID != recordedCase || runID != recordedRun {
		return nil, ErrBadRequest{}
	}
	identity := NewProviderIdentity("replay", "", "replay", "readonly-run.v1", caseID, runID)
	route := Route{
		ID: "fixture", Provider: "replay", Model: "replay", EndpointFingerprint: identity.Fingerprint,
		PolicyRevision: "fixture-v1", RetentionRevision: "fixture-v1", SuiteRevision: "readonly-run.v1",
	}
	return &Router{ledger: db, gate: recordedGate{}, main: &fixtureRoute{route: route}, replay: recording}, nil
}

func (r *Router) recordedAttempt(ctx context.Context, b RouteBinding, turn string, req TurnRequest) routeOutcome {
	if b.Run.CaseID != recordedCase || b.Run.RunID != recordedRun || b.Run.LeaseGeneration != 1 ||
		b.Page.Role != AgentRoleLead || ValidateProjectedTurn(req) != nil {
		return routeOutcome{reason: "policy"}
	}
	raw, err := json.Marshal(req)
	if err != nil || !safeJSON(raw, r.opts.Secrets) || r.replay.VerifyReplay(req) != nil {
		return routeOutcome{reason: "policy"}
	}
	input, output := int64(len(raw)), int64(req.MaxOutputTokens)
	current, err := r.ledger.Resolve(ctx, b.Run, turn, input)
	if err != nil || !sameBinding(current, b) {
		return routeOutcome{reason: "policy"}
	}
	// Reducing a recorded output limit would change the immutable digest.
	if current.RemainingOutput < output {
		return routeOutcome{reason: "budget"}
	}
	deadline, _ := ctx.Deadline()
	a := RouteAttempt{
		Binding: current, TurnID: turn, Attempt: 1, Operation: "replay",
		Digest: sha256.Sum256(raw), InputTokens: input, OutputTokens: output,
		Deadline: deadline.UTC().Truncate(time.Microsecond),
	}
	return r.dispatch(ctx, r.main, a, func(ctx context.Context, _ bool) (TurnResult, error) {
		return r.replay.GenerateTurn(ctx, req)
	})
}
