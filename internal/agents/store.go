package agents

import (
	"context"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

// ProjectionStore is deliberately smaller than the legacy Store. The
// projected reader has no fallback to the legacy text-bearing reads.
type ProjectionStore interface {
	AgentModelProjection(context.Context, ledger.AgentRunLease, ledger.AgentReadQuery) (ledger.AgentReadPage, error)
}

// Store is what the investigator needs of the ledger. *ledger.DB implements it,
// and in the service it is connected as the investigator role. The reads are
// scoped to a case: the case id comes from the run, never from the model.
type Store interface {
	GetAgentRun(ctx context.Context, id string) (ledger.AgentRun, error)
	BeginAgentRun(ctx context.Context, id string) (ledger.AgentRun, bool, error)
	AddAgentStep(ctx context.Context, runID string, in ledger.AgentStepInput) (ledger.AgentRun, int, error)
	RecordAgentNote(ctx context.Context, runID string, in ledger.NoteInput) (ledger.AgentNote, bool, error)
	FinishAgentRun(ctx context.Context, runID, status, reason, message string) (ledger.AgentRun, error)
	// SetAgentRunModel records the model that answers the run, once, before its first turn.
	SetAgentRunModel(ctx context.Context, runID, family, model string) (ledger.AgentRun, error)

	AgentCaseSummary(ctx context.Context, caseID string) (ledger.AgentCaseSummary, error)
	AgentProjectionEpoch(ctx context.Context, caseID string) (string, error)
	AgentCaseChanged(ctx context.Context, caseID string, since int64) (bool, int64, error)
	AgentFindings(ctx context.Context, caseID string, q ledger.AgentFindingsQuery) ([]ledger.AgentFinding, bool, error)
	AgentFinding(ctx context.Context, caseID, id string) (ledger.AgentFindingDetail, error)
	AgentOccurrences(ctx context.Context, caseID, findingID string, after int64, limit int) ([]ledger.AgentOccurrence, bool, error)
	AgentTimeline(ctx context.Context, caseID string, q ledger.AgentTimelineQuery) ([]ledger.AgentOccurrence, bool, error)
	AgentEntity(ctx context.Context, caseID, id string) (ledger.AgentEntity, error)
	AgentNeighbours(ctx context.Context, caseID, entityID, after string, limit int) ([]ledger.AgentNeighbour, bool, error)
	AgentEvidenceList(ctx context.Context, caseID, after string, limit int) ([]ledger.AgentEvidence, bool, error)
	AgentCollectionList(ctx context.Context, caseID, after string, limit int) ([]ledger.AgentCollection, bool, error)
	AgentReachLease(ctx context.Context, runID string) (reach.Actor, error)
	AgentReachChoices(ctx context.Context, actor reach.Actor) ([]ledger.ReachTargetChoice, error)
	AgentReachScope(ctx context.Context, actor reach.Actor, targetID, profileID string, start, end time.Time) (reach.Scope, error)
}

// JobStore is the job queue, as the service uses it.
type JobStore interface {
	ClaimJob(ctx context.Context, kinds []string, worker string) (*ledger.Job, error)
	TouchJob(ctx context.Context, id, worker string) error
	CompleteJob(ctx context.Context, id, worker string) error
	FailJob(ctx context.Context, id, worker string, retryAfter time.Duration, reason string) error
}

var _ Store = (*ledger.DB)(nil)
var _ ProjectionStore = (*ledger.DB)(nil)
var _ JobStore = (*ledger.DB)(nil)
