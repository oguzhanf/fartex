package ledger

import (
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
)

// Job kind of the detection service.
const JobDetect = "detect.evtx"

// Entity kinds of the case graph.
const (
	EntityHost    = "host"
	EntityAccount = "account"
	EntityProcess = "process"
	EntityFile    = "file"
	EntityAddress = "address"
)

// Edge kinds of the case graph. The direction is part of the meaning:
//
//	logged_on_to    account -> host
//	ran_on          process -> host
//	started         parent process -> child process
//	ran_as          process -> account
//	wrote           process -> file
//	connected_to    process -> address (the process opened the connection)
//	connected_from  address -> host or process (the address opened the connection)
const (
	EdgeLoggedOnTo    = "logged_on_to"
	EdgeRanOn         = "ran_on"
	EdgeStarted       = "started"
	EdgeRanAs         = "ran_as"
	EdgeWrote         = "wrote"
	EdgeConnectedTo   = "connected_to"
	EdgeConnectedFrom = "connected_from"
)

// EntityInput is an entity as the normaliser names it. Key is the normalised
// identity (unique per case and kind); Display is what the analyst reads.
type EntityInput struct {
	Kind    string
	Key     string
	Display string
	// Attrs is small and fixed in shape: flags such as builtin or domain_unknown.
	Attrs map[string]any
}

// EntityRef names an entity by kind and key.
type EntityRef struct {
	Kind string
	Key  string
}

// EntityLink says that a finding involves an entity, and in which role.
type EntityLink struct {
	Entity EntityInput
	Role   string
}

// EdgeInput is a relation seen in one event.
type EdgeInput struct {
	Src  EntityRef
	Dst  EntityRef
	Kind string
	// Certainty is "observed" or "inferred". An edge between process or file
	// entities is made from a path, not from a process instance, so it is
	// "inferred". Empty means "observed".
	Certainty string
}

// DetectionMatch is one detection (one rule that matched one event), already
// bounded and normalised by the detection service.
type DetectionMatch struct {
	RuleID     string
	Title      string
	Severity   string // info, low, medium, high, critical
	Authors    []string
	References []string
	Tactics    []string
	Techniques []string
	Channel    string
	EventID    int
	RecordID   uint64
	HappenedAt time.Time
	// EventTime retains native clock metadata and uncertainty when supplied.
	// A legacy EVTX time alone does not establish a clock error bound.
	EventTime analysis.EventTime
	// TimeAsClaimed is the event time as the log wrote it, set only when the time
	// is outside the range that is believed (HappenedAt is then the zero time).
	TimeAsClaimed string
	// A different name can indicate forwarding. Unknown never sets the flag.
	HostMismatch          bool
	HostComparison        HostComparison
	SenderHost, EventHost string
	// Host is the computer that wrote the event. It may be nil.
	Host *EntityInput
	// Fields are the allow-listed fields of the event, each already cut.
	Fields map[string]string
	// Links are the other entities of the event, and Edges the relations.
	Links []EntityLink
	Edges []EdgeInput
}

// Limits of what is kept per finding and per edge. The counts keep counting.
const (
	MaxOccurrencesPerFinding = 200
	MaxEdgeSources           = 10
	MaxEntityLinksPerFinding = 200
	MaxRuleReferences        = 10
)

// Limits of the graph and of the findings of one run and one case. When a limit
// is reached the run goes on and records findings, but makes no new entities or
// edges (or, for the finding limit, no new findings), and the worker ends the run
// as partial with a plain message. Named so tests, messages and documents agree.
const (
	// MaxNewEntitiesPerRun is the most entities one run may create.
	MaxNewEntitiesPerRun = 20000
	// MaxNewEdgesPerRun is the most edges one run may create.
	MaxNewEdgesPerRun = 50000
	// MaxEntitiesPerCase is the most entities one case may hold.
	MaxEntitiesPerCase = 100000
	// MaxFindingsPerRun is the most findings one run may create.
	MaxFindingsPerRun = 5000
)
