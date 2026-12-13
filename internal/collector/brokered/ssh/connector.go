// Package ssh collects fixed, bounded endpoint artifacts through a broker-owned
// SSH capability. The macOS profile is available for protocol fixtures only.
package ssh

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/collector/brokered"
	"github.com/oguzhanf/fartex/internal/reach"
)

const (
	LinuxProfileID  = reach.BrokeredProfilePrefix + "linux-ssh"
	MacOSProfileID  = reach.BrokeredProfilePrefix + "macos-logical"
	ProfileRevision = 1
	MaxWindow       = 24 * time.Hour
)

const maxWireTime = int64(4102444800000000) // 2100-01-01T00:00:00Z, in microseconds.

// Operation is a fixed dispatcher token. No request supplies a command line.
type Operation string

const (
	Journal      Operation = "journal"
	Audit        Operation = "audit"
	State        Operation = "state"
	UnifiedLog   Operation = "unified-log"
	LogicalState Operation = "logical-state"
)

type Unit string

const (
	sshUnit   Unit = "sshd.service"
	loginUnit Unit = "systemd-logind.service"
)

// Window contains UTC source bounds with an exclusive end, at microsecond precision.
type Window struct{ Start, End time.Time }

type Request struct {
	Operation Operation
	Window    Window
	Units     []Unit
}

type Status string

const (
	StatusOK             Status = "ok"
	StatusMissingJournal Status = "missing-journal"
	StatusMissingAudit   Status = "missing-audit"
	StatusDenied         Status = "denied"
	StatusRetention      Status = "retention"
	StatusUnavailable    Status = "unavailable"
	StatusFailed         Status = "failed"
	StatusTruncated      Status = "truncated"
)

// Reply holds validated metadata and the native byte stream. Its Body must
// validate the source operation's end and return an error on an incomplete
// transfer. The connector owns Body until it closes it.
type Reply struct {
	Status            Status
	Size              int64
	SampleTime        time.Time
	EarliestAvailable time.Time
	Body              io.ReadCloser
}

// Connection is the operation-specific broker capability. Source identifies
// the verified dispatcher. Matches binds it to the exact approved scope.
type Connection interface {
	broker.Connection
	Source() string
	Matches(reach.Scope) bool
	ReadArtifact(context.Context, Request) (*Reply, error)
}

type artifact struct {
	operation Operation
	name      string
}

// Connector can only be constructed for one of the fixed endpoint profiles.
type Connector struct {
	id, operation string
	fixtureOnly   bool
	artifacts     []artifact
}

var _ brokered.Connector = Connector{}

func Linux() Connector {
	return Connector{id: LinuxProfileID, operation: "ssh-fixed-reads", artifacts: []artifact{
		{Journal, "journal.export"}, {Audit, "audit.log"}, {State, "live-state.tsv"},
	}}
}

// MacOSFixture interprets only the fixed protocol fixtures for the planned
// loginwindow unified-log query and login-item metadata. OpenLinux cannot open it.
func MacOSFixture() Connector {
	return Connector{id: MacOSProfileID, operation: "macos-logical-fixture", fixtureOnly: true, artifacts: []artifact{
		{UnifiedLog, "unified-log.ndjson"}, {LogicalState, "logical-state.json"},
	}}
}

func (c Connector) scopeAllowed(scope reach.Scope) bool {
	return c.id != "" && scope.Target.ProfileID == c.id && scope.Target.Operation == c.operation &&
		scope.Target.Revision > 0 && scope.Target.ProfileRevision == ProfileRevision && validSource(scope.Target.Source) &&
		validWindow(Window{scope.WindowStart, scope.WindowEnd}) && !scope.WindowEnd.After(scope.ExpiresAt)
}

func validWindow(w Window) bool {
	return validTime(w.Start) && validTime(w.End) && w.Start.Before(w.End) && w.End.Sub(w.Start) <= MaxWindow
}

func validTime(stamp time.Time) bool {
	_, offset := stamp.Zone()
	return offset == 0 && stamp.Nanosecond()%1000 == 0 && stamp.After(time.Unix(0, 0)) && !stamp.After(time.UnixMicro(maxWireTime))
}

func validSource(s string) bool {
	if len(s) == 0 || len(s) > 256 {
		return false
	}
	for _, ch := range s {
		if ch < '!' || ch > '~' {
			return false
		}
	}
	return true
}

func (c Connector) Collect(ctx context.Context, connection broker.Connection, scope reach.Scope, sink reach.Sink) error {
	conn, ok := connection.(Connection)
	if !ok || !c.scopeAllowed(scope) || !conn.Matches(scope) || conn.Source() != scope.Target.Source {
		return reach.ErrDenied
	}
	window := Window{scope.WindowStart, scope.WindowEnd}
	classes := []string{strings.TrimPrefix(c.id, reach.BrokeredProfilePrefix)}
	for _, a := range c.artifacts {
		classes = append(classes, string(a.operation))
	}
	coverage := reach.Coverage{State: reach.CoverageUnknown, WindowStart: window.Start, WindowEnd: window.End,
		ExpectedClasses: classes, SourceLive: !c.fixtureOnly}
	cursor, err := completedCursor(scope)
	if err != nil {
		return reach.ErrDenied
	}
	if previous, ok := sink.Resume(); ok && previous.Cursor != "" {
		if previous.Cursor != cursor || !previous.Coverage.WindowStart.Equal(window.Start) || !previous.Coverage.WindowEnd.Equal(window.End) ||
			!slices.Equal(previous.Coverage.ExpectedClasses, classes) || previous.Coverage.SourceLive != coverage.SourceLive {
			return reach.ErrDenied
		}
		return safeSinkError(sink.Checkpoint(ctx, cursor, previous.Coverage))
	}
	stored, proof, allDenied := false, true, true
	for _, a := range c.artifacts {
		if ctx.Err() != nil {
			return brokered.ErrStopped
		}
		if err := sink.Request(ctx); err != nil {
			return safeSinkError(err)
		}
		if err := sink.Page(ctx); err != nil {
			return safeSinkError(err)
		}
		req := Request{Operation: a.operation, Window: window}
		if a.operation == Journal {
			req.Units = []Unit{sshUnit, loginUnit}
		}
		result, err := collectArtifact(ctx, conn, req, a, scope, sink)
		if err != nil {
			return err
		}
		stored = stored || result.stored
		if !isState(a.operation) && result.earliest.IsZero() {
			proof = false
		}
		if result.earliest.After(coverage.EarliestAvailable) {
			coverage.EarliestAvailable = result.earliest
		}
		allDenied = allDenied && result.gap == reach.GapAccessDenied
		if result.gap != "" && !slices.Contains(coverage.Gaps, result.gap) {
			coverage.Gaps = append(coverage.Gaps, result.gap)
		}
	}
	switch {
	case len(coverage.Gaps) > 0:
		coverage.State = reach.CoveragePartial
	case proof && coverage.SourceLive:
		coverage.State = reach.CoverageVerified
	}
	// A batch cursor requires new durable evidence. A proven empty window can
	// checkpoint coverage alone. Uncheckpointed puts replay by source version.
	if stored {
		return safeSinkError(sink.Checkpoint(ctx, cursor, coverage))
	}
	if coverage.State == reach.CoverageVerified {
		return safeSinkError(sink.Checkpoint(ctx, "", coverage))
	}
	if len(coverage.Gaps) != 0 {
		if err := sink.Checkpoint(ctx, "", coverage); err != nil {
			return safeSinkError(err)
		}
		return &gapError{codes: coverage.Gaps, denied: allDenied}
	}
	return nil
}

type gapError struct {
	codes  []string
	denied bool
}

func (e *gapError) Error() string {
	return e.Unwrap().Error() + " (" + strings.Join(e.codes, ", ") + ")"
}

func (e *gapError) Unwrap() error {
	if e.denied {
		return reach.ErrDenied
	}
	return brokered.ErrCollectionFailed
}

func completedCursor(scope reach.Scope) (reach.Cursor, error) {
	scope.WindowStart = scope.WindowStart.UTC()
	scope.WindowEnd = scope.WindowEnd.UTC()
	scope.ExpiresAt = scope.ExpiresAt.UTC()
	data, err := json.Marshal(scope)
	if err != nil {
		return "", err
	}
	return reach.Cursor(fmt.Sprintf("ssh-v1/%x", sha256.Sum256(data))), nil
}

func isState(op Operation) bool { return op == State || op == LogicalState }

type artifactResult struct {
	earliest time.Time
	gap      string
	stored   bool
}

func collectArtifact(ctx context.Context, conn Connection, request Request, a artifact, scope reach.Scope, sink reach.Sink) (artifactResult, error) {
	reply, err := conn.ReadArtifact(ctx, request)
	if reply != nil && reply.Body != nil {
		defer reply.Body.Close()
	}
	if ctx.Err() != nil {
		return artifactResult{}, brokered.ErrStopped
	}
	if err != nil || reply == nil || reply.Body == nil {
		return artifactResult{gap: reach.GapQueryFailed}, nil
	}
	if reply.Size > scope.Limits.Bytes {
		return artifactResult{}, reach.ErrBounds
	}
	sample, earliest, gap, valid := interpretReply(request, reply)
	if !valid {
		return artifactResult{gap: reach.GapVerificationFailed}, nil
	}
	if reply.Size == 0 {
		var probe [1]byte
		n, err := reply.Body.Read(probe[:])
		if ctx.Err() != nil {
			return artifactResult{}, brokered.ErrStopped
		}
		if n != 0 || err != io.EOF {
			return artifactResult{gap: reach.GapQueryFailed}, nil
		}
		return artifactResult{earliest: earliest, gap: gap}, nil
	}
	item := reach.Item{Source: scope.Target.Source, ObjectKey: string(a.operation), OriginalName: a.name,
		Version: fmt.Sprintf("v1-%d-%d-%d", request.Window.Start.UnixMicro(), request.Window.End.UnixMicro(), sample.UnixMicro()),
		Size:    reply.Size, SourceTime: sample}
	if err := sink.Put(ctx, item, safeReader{reply.Body}); err != nil {
		if ctx.Err() != nil {
			return artifactResult{}, brokered.ErrStopped
		}
		return artifactResult{}, safeSinkError(err)
	}
	return artifactResult{earliest: earliest, gap: gap, stored: true}, nil
}

func interpretReply(request Request, reply *Reply) (time.Time, time.Time, string, bool) {
	var absent time.Time
	sample, earliest := request.Window.Start, reply.EarliestAvailable
	gap, output, valid := statusDetails(request.Operation, reply.Status)
	if !valid || reply.Size < 0 || !output && reply.Size != 0 ||
		!earliest.IsZero() && !validTime(earliest) || !output && !earliest.IsZero() {
		return absent, absent, "", false
	}
	if !output {
		return sample, absent, gap, reply.SampleTime.IsZero()
	}
	if isState(request.Operation) {
		sample = reply.SampleTime
		return sample, absent, gap, earliest.IsZero() && validTime(sample) &&
			!sample.Before(request.Window.Start) && sample.Before(request.Window.End)
	}
	if !reply.SampleTime.IsZero() || reply.Status == StatusRetention && !earliest.After(request.Window.Start) {
		return absent, absent, "", false
	}
	if earliest.After(request.Window.Start) {
		if !earliest.Before(request.Window.End) && reply.Size != 0 {
			return absent, absent, "", false
		}
		sample = earliest
		if gap == "" {
			gap = reach.GapRetention
		}
	}
	return sample, earliest, gap, true
}

func statusDetails(op Operation, status Status) (gap string, body, valid bool) {
	switch status {
	case StatusOK:
		return "", true, true
	case StatusDenied:
		return reach.GapAccessDenied, false, true
	case StatusMissingJournal:
		return reach.GapUnavailable, false, op == Journal
	case StatusMissingAudit:
		// Without configured audit classes the source cannot prove audit coverage.
		return reach.GapVerificationFailed, false, op == Audit
	case StatusRetention:
		return reach.GapRetention, true, !isState(op)
	case StatusUnavailable:
		return reach.GapUnavailable, false, true
	case StatusFailed:
		return reach.GapQueryFailed, false, true
	case StatusTruncated:
		return reach.GapTruncated, true, true
	default:
		return "", false, false
	}
}

var errProtocol = errors.New("SSH collection protocol failed")

type safeReader struct{ input io.Reader }

func (r safeReader) Read(p []byte) (int, error) {
	n, err := r.input.Read(p)
	if err != nil && err != io.EOF {
		return n, errProtocol
	}
	return n, err
}

func safeSinkError(err error) error {
	if err == nil {
		return nil
	}
	for _, safe := range []error{reach.ErrBounds, reach.ErrDenied, reach.ErrUnsupported, brokered.ErrStopped} {
		if errors.Is(err, safe) {
			return safe
		}
	}
	return brokered.ErrCollectionFailed
}
