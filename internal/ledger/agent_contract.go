package ledger

import "time"

// AgentScope is a frozen intersection of grants. Empty sets confer no access.
// Start and End bound evidence time, independently of the grant expiry.
type AgentScope struct {
	TenantID, CaseID                      string
	Sources, Entities, Tools              []string
	Start, End, ExpiresAt                 time.Time
	AuthorityRevision, ProjectionRevision int64
	Purpose, Residency, Retention         string
}

// AgentRunLease is issued by the ledger. Reclaim changes the generation only.
type AgentRunLease struct {
	RunID, RootID, ParentID, EpochID string
	ActorID, Role                    string
	Generation                       int64
	Deadline                         time.Time
}

// AgentTurnAdmission requests one offline attempt. Operation distinguishes
// count and generate from legacy fixture reservations (empty).
type AgentTurnAdmission struct {
	Lease                                  AgentRunLease
	Scope                                  AgentScope
	RouteID, TurnID                        string
	Operation                              string
	Attempt                                int64
	Digest                                 [32]byte
	InputTokens, OutputTokens, SpendMicros int64
	Deadline                               time.Time
}

type AgentTurnPermit struct {
	ID, RouteID                            string
	Generation                             int64
	InputTokens, OutputTokens, SpendMicros int64
	Deadline                               time.Time
}

// AgentTurnReceipt reports "settled" usage, "unknown" delivery, or a
// "cancelled" unused permit. Provider attribution comes from the bound route.
type AgentTurnReceipt struct {
	Disposition                            string
	InputTokens, OutputTokens, SpendMicros int64
	Provider, Model                        string
	Outcome                                string
}

type AgentSpawn struct {
	Slot, Role, PlaybookStep               string
	Scope                                  AgentScope
	InputTokens, OutputTokens, SpendMicros int64
	Attempts                               int64
	Deadline                               time.Time
}

type AgentHandoffReason string
type AgentAnalystAction string

type AgentHandoff struct {
	Reason        AgentHandoffReason
	Evidence      []Citation
	NextAction    AgentAnalystAction
	BlockedAt     time.Time
	RetryEligible bool
}
