package agents

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// The fixture gateway resolves identity and projection independently of the
// runner. No deployment path provisions this bridge or its trusted selector.
type fixtureRouteLedger struct {
	db *ledger.DB
	q  ledger.AgentReadQuery
}

func NewFixtureRouteLedger(db *ledger.DB, q ledger.AgentReadQuery) gateway.RouteLedger {
	return &fixtureRouteLedger{db: db, q: q}
}

func (s *fixtureRouteLedger) lease(ctx context.Context, ref gateway.RunReference) (ledger.AgentRunLease, ledger.AgentScope, error) {
	l, scope, err := s.db.AgentLease(ctx, ref.RunID, ref.LeaseGeneration)
	if err != nil || l.ActorID != ref.ActorID || scope.CaseID != ref.CaseID ||
		l.RunID != ref.RunID || l.Generation != ref.LeaseGeneration || scope.TenantID != "fixture" ||
		scope.Purpose != "fixture" || scope.Residency != "local" || scope.Retention != "offline" {
		return ledger.AgentRunLease{}, ledger.AgentScope{}, errModelRead
	}
	return l, scope, nil
}

func (s *fixtureRouteLedger) Resolve(ctx context.Context, ref gateway.RunReference, turnID string, input int64) (gateway.RouteBinding, error) {
	l, _, err := s.lease(ctx, ref)
	if err != nil || !ledger.ValidID(turnID) {
		return gateway.RouteBinding{}, errModelRead
	}
	page, err := (&Runner{Store: s.db}).ReadModelPage(ctx, l, s.q)
	if err != nil {
		return gateway.RouteBinding{}, errModelRead
	}
	route, remaining, err := s.db.AgentRouteBounds(ctx, l, input)
	if err != nil {
		return gateway.RouteBinding{}, errModelRead
	}
	return gateway.RouteBinding{
		Run: ref, Role: gateway.AgentRole(l.Role), Page: page, RouteID: route,
		Deadline: l.Deadline, RemainingOutput: remaining,
	}, nil
}

func (s *fixtureRouteLedger) Reserve(ctx context.Context, a gateway.RouteAttempt) (gateway.RoutePermit, error) {
	l, scope, err := s.lease(ctx, a.Binding.Run)
	if err != nil || string(a.Binding.Role) != l.Role || (a.Operation != "count" && a.Operation != "generate" && a.Operation != "replay") {
		return gateway.RoutePermit{}, errModelRead
	}
	p, err := s.db.ReserveAgentTurn(ctx, ledger.AgentTurnAdmission{
		Lease: l, Scope: scope, RouteID: a.Binding.RouteID, TurnID: a.TurnID, Attempt: a.Attempt,
		Operation: a.Operation, Digest: a.Digest, Deadline: a.Deadline, InputTokens: a.InputTokens,
		OutputTokens: a.OutputTokens, SpendMicros: a.InputTokens + a.OutputTokens,
	})
	if err != nil {
		return gateway.RoutePermit{}, errModelRead
	}
	return gateway.RoutePermit(p), nil
}

func (s *fixtureRouteLedger) Consume(ctx context.Context, id string, digest [32]byte) error {
	return s.db.ConsumeAgentTurn(ctx, id, digest)
}

func (s *fixtureRouteLedger) Settle(ctx context.Context, id string, r gateway.RouteReceipt) error {
	return s.db.SettleAgentTurn(ctx, id, ledger.AgentTurnReceipt{
		Disposition: r.Disposition, Outcome: r.Reason, Provider: r.Provider, Model: r.Model,
		InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, SpendMicros: r.InputTokens + r.OutputTokens,
	})
}

func fixtureBlocker(reason string, page gateway.ContextPage) ledger.AgentHandoff {
	h := ledger.AgentHandoff{
		Reason: ledger.AgentHandoffReason(reason), NextAction: "review",
		RetryEligible: reason == "throttled" || reason == "unavailable",
	}
	// The ledger rechecks the first page against current custody inside
	// the pause transaction. It resolves the same references itself for
	// summaries and other read kinds, without granting the worker a read.
	if page.Read == "list_evidence" {
		for _, fact := range page.Facts {
			if fact.Kind == "evidence" && len(h.Evidence) < fixturePageSize {
				h.Evidence = append(h.Evidence, ledger.Citation{Kind: ledger.CiteEvidence, ID: fact.ID})
			}
		}
	}
	return h
}

func (s *fixtureRouteLedger) Pause(ctx context.Context, ref gateway.RunReference, reason string) error {
	l, _, err := s.lease(ctx, ref)
	if err != nil {
		return err
	}
	return s.db.PauseAgentRun(ctx, l, fixtureBlocker(reason, gateway.ContextPage{}))
}

func (s *fixtureRouteLedger) Fallback(ctx context.Context, ref gateway.RunReference, route string) (gateway.RunReference, error) {
	l, _, err := s.lease(ctx, ref)
	if err != nil {
		return gateway.RunReference{}, err
	}
	next, created, err := s.db.StartAgentFallback(ctx, l, route)
	if err != nil || !created || next.CaseID != ref.CaseID {
		return gateway.RunReference{}, errModelRead
	}
	ref.RunID, ref.LeaseGeneration = next.ID, 1
	return ref, nil
}

// FixtureScopedTurn supplies the existing FixtureTree.Turn hook. A worker
// only records a blocker itself if it cannot get the gateway's decision.
// A late reply cannot overwrite a terminal handoff or revive stopped work.
func (c *GatewayClient) FixtureScopedTurn(worker *ledger.DB, ref gateway.RunReference, timeout time.Duration) func(context.Context, ledger.AgentRunLease, ledger.AgentReadQuery, gateway.TurnRequest) (gateway.TurnResult, error) {
	return func(ctx context.Context, l ledger.AgentRunLease, q ledger.AgentReadQuery, req gateway.TurnRequest) (gateway.TurnResult, error) {
		if l.RunID != ref.RunID || l.Generation != ref.LeaseGeneration || l.ActorID != ref.ActorID ||
			req.RunID != l.RunID || gateway.ValidateProjectedTurn(req) != nil {
			return gateway.TurnResult{}, errModelRead
		}
		var page gateway.ContextPage
		if json.Unmarshal([]byte(req.Messages[0].Blocks[0].Text), &page) != nil || page.Read != string(q.Kind) || string(page.Role) != l.Role {
			return gateway.TurnResult{}, errModelRead
		}
		out, err := c.TurnScoped(ctx, gateway.RoutedTurn{
			Run: ref, Role: page.Role, Projection: page, TurnID: ledger.NewID(),
		}, timeout)
		if err != nil {
			var failure *GatewayError
			var reason string
			switch {
			case errors.Is(err, context.Canceled):
				reason = "cancelled"
			case errors.Is(err, context.DeadlineExceeded):
				reason = "timeout"
			case errors.As(err, &failure) && failure.Code == "gateway_down":
				reason = "unavailable"
			default:
				return gateway.TurnResult{}, err
			}
			pause, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if worker.PauseAgentRun(pause, l, fixtureBlocker(reason, page)) != nil {
				return gateway.TurnResult{}, errModelRead
			}
			return gateway.TurnResult{}, err
		}

		// Translate only the closed fixture acknowledgement. Never forward
		// provider prose, continuation or a tool call to the existing runner.
		if out.StopReason != gateway.StopEnd || !out.UsageKnown || out.ValidateMetadata() != nil ||
			string(out.StructuredOutput) != `{"ok":true}` {
			return gateway.TurnResult{}, errModelRead
		}
		return gateway.TurnResult{
			StopReason: gateway.StopEnd, Usage: out.Usage, UsageKnown: true,
			Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: fixtureAcknowledgement}},
		}, nil
	}
}
