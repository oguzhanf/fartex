package agents

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/ledger"
)

var errModelRead = errors.New("model read unavailable")

// ReadModelCall is the complete projected dispatch table. Provider call IDs
// and argument bytes are never copied into another request.
func (r *Runner) ReadModelCall(ctx context.Context, lease ledger.AgentRunLease, call gateway.Block) (gateway.ContextPage, error) {
	a, err := modelReadArgs(call)
	if err != nil {
		return gateway.ContextPage{}, errModelRead
	}
	q := ledger.AgentReadQuery{
		Kind: ledger.AgentReadKind(call.Name), ID: a.str("id"), SourceID: a.str("source_id"), Cursor: a.str("cursor"),
		Family: a.str("family"), Code: a.str("code"), Predicate: a.str("predicate"), Status: a.str("status"),
		Start: a["start"].(time.Time), End: a["end"].(time.Time), Limit: int(a.num("limit")),
		Depth: int(a.num("depth")), Revision: a.num("revision"),
	}
	return r.ReadModelPage(ctx, lease, q)
}

func (r *Runner) ReadModelPage(ctx context.Context, lease ledger.AgentRunLease, q ledger.AgentReadQuery) (gateway.ContextPage, error) {
	store, ok := r.Store.(ProjectionStore)
	if !ok || !slices.Contains(ModelReads(), string(q.Kind)) || !q.Start.Before(q.End) ||
		q.Start.Location() != time.UTC || q.End.Location() != time.UTC || q.Limit < 1 || q.Limit > 100 {
		return gateway.ContextPage{}, errModelRead
	}
	page, err := store.AgentModelProjection(ctx, lease, q)
	if err != nil || page.ProjectionRevision != 1 || len(page.Facts) > q.Limit {
		return gateway.ContextPage{}, errModelRead
	}
	out := gateway.ContextPage{
		Revision: uint32(page.ProjectionRevision), Role: gateway.AgentRole(lease.Role), Read: string(q.Kind),
		Coverage: page.Coverage, NextCursor: page.NextCursor, Facts: make([]gateway.ContextFact, 0, len(page.Facts)),
	}
	for _, row := range page.Facts {
		// Explicitly copy only reviewed values. A future ledger field does
		// not implicitly become eligible for model processing.
		f := gateway.ContextFact{
			Kind: row.Kind, ID: row.ID, SourceID: row.SourceID, EvidenceID: row.EvidenceID, EntityID: row.EntityID,
			RelatedID: row.RelatedID, Severity: row.Severity, Status: row.Status, Certainty: row.Certainty,
			Family: row.Family, Code: row.Code, Predicate: row.Predicate, Count: row.Count, Revision: row.Revision,
			At: row.At, Earliest: row.Earliest, Latest: row.Latest,
		}
		if out.Role == gateway.AgentRoleBulkExtraction {
			f.RelatedID, f.Predicate, f.Severity = "", "", ""
		}
		out.Facts = append(out.Facts, f)
	}
	if out.Validate() != nil {
		return gateway.ContextPage{}, errModelRead
	}
	return out, nil
}

// FixtureProjection is bound at server creation, outside the HTTP request.
// The runner and the gateway independently obtain the page. Matching shape
// alone is insufficient even when the request uses only valid opaque IDs.
func FixtureProjection(db *ledger.DB, lease ledger.AgentRunLease, q ledger.AgentReadQuery) gateway.FixtureAdmission {
	return func(ctx context.Context, digest [32]byte) (func(gateway.TurnResult, error) error, error) {
		current, scope, err := db.AgentLease(ctx, lease.RunID, lease.Generation)
		if err != nil || current != lease {
			return nil, errModelRead
		}
		page, err := (&Runner{Store: db}).ReadModelPage(ctx, current, q)
		if err != nil {
			return nil, errModelRead
		}
		req, err := gateway.ProjectedTurn(current.RunID, page)
		if err != nil {
			return nil, errModelRead
		}
		expected, err := gateway.ProjectionDigest(req)
		if err != nil || expected != digest {
			return nil, errModelRead
		}
		// Only the fixture route exists here. Reserve one synthetic unit per
		// input byte and output token using the provisional ledger contract.
		raw, err := json.Marshal(req)
		if err != nil {
			return nil, errModelRead
		}
		input, output := int64(len(raw)), int64(req.MaxOutputTokens)
		permit, err := db.ReserveAgentTurn(ctx, ledger.AgentTurnAdmission{
			Lease: current, Scope: scope, RouteID: "fixture", TurnID: ledger.NewID(), Attempt: 1,
			Digest: digest, Deadline: lease.Deadline, InputTokens: input, OutputTokens: output, SpendMicros: input + output,
		})
		if err != nil {
			return nil, errModelRead
		}
		// A reservation may wait behind other workers. Recheck the same
		// projection after that wait, including current lineage and grants.
		fresh, err := (&Runner{Store: db}).ReadModelPage(ctx, current, q)
		if err != nil || !reflect.DeepEqual(page, fresh) || db.ConsumeAgentTurn(ctx, permit.ID, digest) != nil {
			_ = db.SettleAgentTurn(ctx, permit.ID, ledger.AgentTurnReceipt{Disposition: "cancelled"})
			return nil, errModelRead
		}
		return func(result gateway.TurnResult, callErr error) error {
			receipt := ledger.AgentTurnReceipt{Disposition: "unknown"}
			// The compatible adapter reports missing buckets as zero. A
			// partial or unknown result must retain the full reservation.
			if callErr == nil && result.ValidateMetadata() == nil && result.Usage.InputTokens > 0 && result.Usage.OutputTokens > 0 {
				receipt.Disposition = "settled"
				receipt.InputTokens = int64(result.Usage.InputTokens)
				receipt.OutputTokens = int64(result.Usage.OutputTokens)
				receipt.SpendMicros = receipt.InputTokens + receipt.OutputTokens
			}
			settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if err := db.SettleAgentTurn(settleCtx, permit.ID, receipt); err != nil {
				return err
			}
			if receipt.Disposition != "settled" {
				return errModelRead
			}
			return nil
		}, nil
	}
}

// FixtureEventProjection supplies the M3 broker and API-role ledger locally
// on the server. Neither the caller nor the provider can select a reader.
func FixtureEventProjection(db, api *ledger.DB, reader ledger.AgentEventReader, lease ledger.AgentRunLease, q ledger.AgentReadQuery) gateway.FixtureAdmission {
	admit := FixtureProjection(db, lease, q)
	return func(ctx context.Context, digest [32]byte) (func(gateway.TurnResult, error) error, error) {
		return admit(ledger.WithAgentEventReader(ctx, api, reader), digest)
	}
}
