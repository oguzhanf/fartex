package reach

import (
	"context"
	"errors"
	"io"
	"time"
)

var (
	ErrBounds      = errors.New("collection limit reached")
	ErrUnsupported = errors.New("collection operation unavailable")
	ErrNoSession   = errors.New("no source session opened")
)

// Attempt describes a claimed job and the authoritative records it must use.
// Previous is present only when custody has a signed, durable checkpoint.
type Attempt struct {
	CaseID                                                               string
	Execution                                                            Execution
	Scope                                                                Scope
	Previous                                                             *Checkpoint
	HasEvidence                                                          bool
	Usage                                                                Usage
	Deadline                                                             time.Time
	RequestID, AuthorityRecord, AuthorityDigest, ApproverID, RequesterID string
	SourceOwner, ExpectedCoverage                                        string
}

type Usage struct {
	Requests int64 `json:"requests"`
	Pages    int64 `json:"pages"`
	Objects  int64 `json:"objects"`
	Bytes    int64 `json:"bytes"`
}

type Cursor string

type CoverageState string

const (
	CoverageUnknown  CoverageState = "unknown"
	CoverageVerified CoverageState = "verified"
	CoveragePartial  CoverageState = "partial"
)

type Coverage struct {
	State CoverageState `json:"state"`
	// With gaps, the window bounds the gap report. Verified coverage requires
	// the entire approved window and no gaps.
	WindowStart       time.Time     `json:"window_start"`
	WindowEnd         time.Time     `json:"window_end"`
	EarliestAvailable time.Time     `json:"earliest_available"`
	ExpectedClasses   []string      `json:"expected_classes"`
	Gaps              []string      `json:"gaps"`
	SourceLive        bool          `json:"source_live"`
	ClockUncertainty  time.Duration `json:"clock_uncertainty_ns"`
}

const (
	GapAccessDenied       = "access-denied"
	GapQueryFailed        = "query-failed"
	GapTruncated          = "truncated"
	GapUnavailable        = "unavailable"
	GapRetention          = "retention"
	GapVerificationFailed = "verification-failed"
)

type Checkpoint struct {
	Cursor   Cursor   `json:"cursor"`
	Coverage Coverage `json:"coverage"`
}

type Classification uint8

const (
	Uncertain Classification = iota
	Ordinary
	SuspectedSecret
)

type SourceSignature struct {
	KeyRef    string
	Signature []byte
}

// Item describes one native object from the verified logical source. Size is
// the length declared by the provider. The reader must end at that length.
type Item struct {
	Source, ObjectKey, Version, OriginalName string
	Size                                     int64
	SourceTime                               time.Time
	ProviderReceipt, SHA256                  string
	SourceSignature                          *SourceSignature
}

// Sink is the only route from a connector to custody. A connector must use
// Request immediately before dispatch, Page before obtaining each page, and
// Put for every native object before it advances that object's cursor.
type Sink interface {
	Request(context.Context) error
	Page(context.Context) error
	Put(context.Context, Item, io.Reader) error
	Checkpoint(context.Context, Cursor, Coverage) error
	Resume() (Checkpoint, bool)
}

type OutcomeState string

const (
	OutcomeComplete        OutcomeState = "complete"
	OutcomeEmpty           OutcomeState = "empty"
	OutcomePartial         OutcomeState = "partial"
	OutcomeDenied          OutcomeState = "denied"
	OutcomeUnsupported     OutcomeState = "unsupported"
	OutcomeFailed          OutcomeState = "failed"
	OutcomeStopped         OutcomeState = "stopped"
	OutcomeUnknownCoverage OutcomeState = "unknown_coverage"
)

type Outcome struct {
	State    OutcomeState `json:"state"`
	Coverage Coverage     `json:"coverage"`
}
