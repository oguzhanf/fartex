package ssh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/collector/brokered"
	"github.com/oguzhanf/fartex/internal/reach"
)

const hostile = "source credential-like text: hostile-synthetic-value"

var fixtureStart = time.UnixMicro(1767225600000000).UTC()

func fixtureScope(macos bool) reach.Scope {
	target := reach.Target{ID: "fixture-target", Revision: 3, ProfileID: "brokered:linux-ssh", ProfileRevision: 1,
		Operation: "ssh-fixed-reads", Purpose: "triage", Destination: "fixture.test:22", Peer: "fixture-peer",
		Source: "fxm2-linux-fixture-v1", Boundary: "fixture-boundary", CredentialBinding: "synthetic-binding", CredentialRevision: 4}
	if macos {
		target.ProfileID = "brokered:macos-logical"
		target.Operation = "macos-logical-fixture"
		target.Source = "fxm2-macos-fixture-v1"
	}
	return reach.Scope{TenantID: "fixture-tenant", CaseID: "fixture-case", Target: target, PolicyRevision: 1,
		WindowStart: fixtureStart, WindowEnd: fixtureStart.Add(time.Hour), ExpiresAt: time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour),
		Limits: reach.Limits{Requests: 6, Pages: 6, Objects: 5, Bytes: 1 << 20, Deadline: time.Minute, Concurrent: 1}}
}

type fixtureConnection struct {
	scope  reach.Scope
	source string
	reads  []Request
	handle func(Request) (*Reply, error)
	trace  *[]string
}

var _ Connection = (*fixtureConnection)(nil)

func (f *fixtureConnection) Close() error                   { return nil }
func (f *fixtureConnection) Source() string                 { return f.source }
func (f *fixtureConnection) Matches(scope reach.Scope) bool { return f.scope == scope }

func (f *fixtureConnection) ReadArtifact(_ context.Context, req Request) (*Reply, error) {
	f.reads = append(f.reads, req)
	if f.trace != nil {
		*f.trace = append(*f.trace, "read:"+string(req.Operation))
	}
	return f.handle(req)
}

type captured struct {
	item reach.Item
	body []byte
}

type fixtureSink struct {
	scope                 reach.Scope
	items                 []captured
	checkpoints           []reach.Checkpoint
	previous              *reach.Checkpoint
	checkpointObjectCount int
	trace                 []string
	lastReadErr           error
}

func initialFixtureSink(scope reach.Scope) *fixtureSink {
	return &fixtureSink{scope: scope, previous: &reach.Checkpoint{Coverage: reach.Coverage{State: reach.CoverageUnknown}}}
}

func (s *fixtureSink) Request(context.Context) error {
	s.trace = append(s.trace, "request")
	return nil
}

func (s *fixtureSink) Page(context.Context) error {
	s.trace = append(s.trace, "page")
	return nil
}

func (s *fixtureSink) Put(_ context.Context, item reach.Item, reader io.Reader) error {
	s.trace = append(s.trace, "put:"+item.ObjectKey)
	data, err := io.ReadAll(reader)
	if err != nil {
		s.lastReadErr = err
		return err
	}
	if item.Size != int64(len(data)) {
		return fmt.Errorf("declared size does not match captured bytes")
	}
	for _, prior := range s.items {
		if prior.item.Source == item.Source && prior.item.ObjectKey == item.ObjectKey && prior.item.Version == item.Version {
			if !bytes.Equal(prior.body, data) {
				return errors.New("source version returned different bytes")
			}
			return nil
		}
	}
	s.items = append(s.items, captured{item: item, body: data})
	return nil
}

func (s *fixtureSink) Checkpoint(_ context.Context, cursor reach.Cursor, c reach.Coverage) error {
	s.trace = append(s.trace, "checkpoint")
	next := reach.Checkpoint{Cursor: cursor, Coverage: c}
	prior := s.previous
	if len(s.checkpoints) != 0 {
		prior = &s.checkpoints[len(s.checkpoints)-1]
	}
	// Mirror the ledger's durable evidence predicate after signed receipt validation.
	if prior != nil && reflect.DeepEqual(*prior, next) {
		return nil
	}
	var priorCursor reach.Cursor
	if prior != nil {
		priorCursor = prior.Cursor
	}
	if cursor != priorCursor && len(s.items) <= s.checkpointObjectCount {
		return reach.ErrDenied
	}
	s.checkpoints = append(s.checkpoints, next)
	s.checkpointObjectCount = len(s.items)
	return nil
}

func (s *fixtureSink) Resume() (reach.Checkpoint, bool) {
	if s.previous == nil {
		return reach.Checkpoint{}, false
	}
	return *s.previous, true
}

func fixtureReply(status Status, body []byte, sample, earliest time.Time) *Reply {
	return &Reply{Status: status, Body: io.NopCloser(bytes.NewReader(body)), Size: int64(len(body)), SampleTime: sample, EarliestAvailable: earliest}
}

const (
	loginSubsystem = "com.apple.loginwindow"
	loginCategory  = "login"
)

func TestM2EndpointFixedProfiles(t *testing.T) {
	type logFilter struct {
		Subsystem string `json:"subsystem"`
		Category  string `json:"category"`
	}
	type profile struct {
		ID               string      `json:"id"`
		Revision         int         `json:"revision"`
		OS               string      `json:"os"`
		Operation        string      `json:"operation"`
		Operations       []Operation `json:"operations"`
		MaxWindowSeconds int         `json:"max_window_seconds"`
		JournalUnits     []Unit      `json:"journal_units"`
		UnifiedLog       *logFilter  `json:"unified_log"`
		LogicalArtifacts []string    `json:"logical_artifacts"`
		FixtureOnly      bool        `json:"fixture_only"`
	}
	root := filepath.Join("..", "..", "..", "..", "deploy", "collector")
	for _, tc := range []struct {
		file             string
		connector        Connector
		os               string
		units            []Unit
		unifiedLog       *logFilter
		logicalArtifacts []string
	}{
		{file: "linux-ssh.json", connector: Linux(), os: "linux", units: []Unit{sshUnit, loginUnit}},
		{file: "macos-logical.json", connector: MacOSFixture(), os: "darwin", unifiedLog: &logFilter{loginSubsystem, loginCategory}, logicalArtifacts: []string{"login-item-metadata"}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(root, "brokered-profiles", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			var got profile
			decoder := json.NewDecoder(bytes.NewReader(data))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&got); err != nil {
				t.Fatal(err)
			}
			c := tc.connector
			var operations []Operation
			if tc.os == "linux" {
				operations = append(operations, identify)
			}
			for _, a := range c.artifacts {
				operations = append(operations, a.operation)
			}
			want := profile{ID: c.id, Revision: ProfileRevision, OS: tc.os, Operation: c.operation,
				Operations: operations, MaxWindowSeconds: int(MaxWindow / time.Second), FixtureOnly: c.fixtureOnly,
				JournalUnits: tc.units, UnifiedLog: tc.unifiedLog, LogicalArtifacts: tc.logicalArtifacts}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("catalogue profile differs from fixed connector: got %+v, want %+v", got, want)
			}
		})
	}
	t.Run("macOS qualification", func(t *testing.T) {
		data, err := os.ReadFile(filepath.Join(root, "qualification", "matrix.json"))
		if err != nil {
			t.Fatal(err)
		}
		var rows []struct {
			Source  string `json:"source"`
			Status  string `json:"status"`
			Profile struct {
				Operation       string `json:"operation"`
				LogicalIdentity string `json:"logical_identity"`
			} `json:"profile"`
			Evidence struct {
				Kind string `json:"kind"`
			} `json:"evidence"`
		}
		if err := json.Unmarshal(data, &rows); err != nil {
			t.Fatal(err)
		}
		var fixture, native bool
		for _, row := range rows {
			if row.Source != "macos" {
				continue
			}
			if row.Profile.Operation == MacOSFixture().operation {
				if row.Status != "fixture-only" || row.Evidence.Kind != "fixture-only" {
					t.Fatal("macOS protocol fixture must be recorded as fixture-only")
				}
				if !strings.Contains(row.Profile.LogicalIdentity, "Source") || !strings.Contains(row.Profile.LogicalIdentity, "Matches") {
					t.Fatal("macOS fixture identity must describe the synthetic capability")
				}
				fixture = true
				continue
			}
			if row.Status != "untested" || row.Evidence.Kind != "" {
				t.Fatal("native macOS qualification requires evidence from a real Mac")
			}
			native = native || row.Profile.Operation == "enrolled-macos-logical-triage"
		}
		if !fixture || !native {
			t.Fatal("macOS fixture and native qualification rows must both be present")
		}
	})
}

func TestM2EndpointCapturesNativeArtifacts(t *testing.T) {
	var noTime time.Time
	sample := fixtureStart.Add(30 * time.Minute)
	for _, tc := range []struct {
		name       string
		connector  Connector
		macos      bool
		operations []Operation
		names      []string
		payloads   [][]byte
		state      reach.CoverageState
	}{
		{"Linux", Linux(), false, []Operation{Journal, Audit, State}, []string{"journal.export", "audit.log", "live-state.tsv"},
			[][]byte{[]byte("__REALTIME_TIMESTAMP=1767226500000000\n_SYSTEMD_UNIT=sshd.service\nMESSAGE=" + hostile + "\n\n"),
				[]byte("type=USER_AUTH msg=audit(1767226500.000:1): fixture\n"), []byte("process\t42\tsshd\nservice\tsshd.service\tactive\n")}, reach.CoverageVerified},
		{"macOS fixture", MacOSFixture(), true, []Operation{UnifiedLog, LogicalState}, []string{"unified-log.ndjson", "logical-state.json"},
			[][]byte{[]byte("{\"timestamp\":\"2026-01-01T00:15:00.000Z\",\"subsystem\":\"" + loginSubsystem + "\",\"category\":\"" + loginCategory + "\",\"eventMessage\":\"" + hostile + "\"}\n"),
				[]byte("{\"loginItems\":[{\"name\":\"Fixture\",\"enabled\":true}]}\n")}, reach.CoverageUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := fixtureScope(tc.macos)
			sink := initialFixtureSink(scope)
			conn := &fixtureConnection{scope: scope, source: scope.Target.Source, trace: &sink.trace, handle: func(req Request) (*Reply, error) {
				i := slices.Index(tc.operations, req.Operation)
				if i < 0 {
					t.Fatalf("unexpected operation %q", req.Operation)
				}
				if req.Window.Start != scope.WindowStart || req.Window.End != scope.WindowEnd {
					t.Fatalf("source read did not use the exact approved window: %#v", req.Window)
				}
				if req.Operation == Journal && !slices.Equal(req.Units, []Unit{"sshd.service", "systemd-logind.service"}) || req.Operation != Journal && len(req.Units) != 0 {
					t.Fatalf("unexpected unit selection for %q: %q", req.Operation, req.Units)
				}
				if req.Operation == State || req.Operation == LogicalState {
					return fixtureReply(StatusOK, tc.payloads[i], sample, noTime), nil
				}
				return fixtureReply(StatusOK, tc.payloads[i], noTime, fixtureStart), nil
			}}
			if err := tc.connector.Collect(t.Context(), conn, scope, sink); err != nil {
				t.Fatal(err)
			}
			if len(sink.items) != len(tc.operations) || len(conn.reads) != len(tc.operations) || len(sink.checkpoints) != 1 {
				t.Fatalf("items=%d reads=%d checkpoints=%d", len(sink.items), len(conn.reads), len(sink.checkpoints))
			}
			var wantTrace []string
			for i, got := range sink.items {
				wantTime := fixtureStart
				if tc.operations[i] == State || tc.operations[i] == LogicalState {
					wantTime = sample
				}
				if !bytes.Equal(got.body, tc.payloads[i]) || got.item.Source != scope.Target.Source || got.item.OriginalName != tc.names[i] ||
					got.item.ObjectKey != string(tc.operations[i]) || got.item.Version == "" || !got.item.SourceTime.Equal(wantTime) {
					t.Fatalf("unexpected native artifact receipt for %s: %#v", tc.operations[i], got.item)
				}
				wantTrace = append(wantTrace, "request", "page", "read:"+string(tc.operations[i]), "put:"+got.item.ObjectKey)
			}
			wantTrace = append(wantTrace, "checkpoint")
			if !slices.Equal(sink.trace, wantTrace) {
				t.Fatalf("admission and custody sequence %q, want %q", sink.trace, wantTrace)
			}
			last := sink.checkpoints[0]
			classes := []string{strings.TrimPrefix(scope.Target.ProfileID, reach.BrokeredProfilePrefix)}
			for _, op := range tc.operations {
				classes = append(classes, string(op))
			}
			if last.Cursor == "" || last.Coverage.State != tc.state || len(last.Coverage.Gaps) != 0 || !last.Coverage.WindowStart.Equal(scope.WindowStart) || !last.Coverage.WindowEnd.Equal(scope.WindowEnd) || last.Coverage.SourceLive == tc.macos ||
				!slices.Equal(last.Coverage.ExpectedClasses, classes) || !last.Coverage.EarliestAvailable.Equal(fixtureStart) {
				t.Fatalf("unexpected checkpoint %#v", last)
			}
			if strings.Contains(fmt.Sprint(sink.checkpoints), hostile) || strings.Contains(fmt.Sprint(sink.items[0].item), hostile) {
				t.Fatal("source text escaped native evidence bytes")
			}
			resume := &fixtureSink{scope: scope, previous: &last, items: slices.Clone(sink.items),
				checkpointObjectCount: len(sink.items)}
			conn.reads = nil
			conn.trace = nil
			if err := tc.connector.Collect(t.Context(), conn, scope, resume); err != nil {
				t.Fatal(err)
			}
			if len(conn.reads) != 0 || len(resume.items) != len(sink.items) || len(resume.checkpoints) != 0 || !slices.Equal(resume.trace, []string{"checkpoint"}) {
				t.Fatal("completed checkpoint was not replayed idempotently")
			}
		})
	}
}

type unrestrictedConnection struct{}

func (*unrestrictedConnection) Close() error { return nil }

func TestM2EndpointRefusesUnsafeExecution(t *testing.T) {
	t.Run("wrong logical identity", func(t *testing.T) {
		scope := fixtureScope(false)
		conn := &fixtureConnection{scope: scope, source: hostile}
		assertDeniedBeforeRead(t, Linux(), conn, scope)
	})
	for _, tc := range []struct {
		name   string
		mutate func(*reach.Scope)
	}{
		{"swapped endpoint", func(s *reach.Scope) { s.Target.Destination = "different.test:22" }},
		{"swapped peer", func(s *reach.Scope) { s.Target.Peer = "different-peer" }},
		{"swapped target revision", func(s *reach.Scope) { s.Target.Revision++ }},
		{"wrong profile revision", func(s *reach.Scope) { s.Target.ProfileRevision++ }},
		{"wrong operation", func(s *reach.Scope) { s.Target.Operation = "arbitrary" }},
		{"unapproved window", func(s *reach.Scope) { s.WindowEnd = s.WindowEnd.Add(time.Microsecond) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := fixtureScope(false)
			conn := &fixtureConnection{scope: scope, source: scope.Target.Source}
			tc.mutate(&scope)
			assertDeniedBeforeRead(t, Linux(), conn, scope)
		})
	}
	t.Run("wrong OS profile", func(t *testing.T) {
		scope := fixtureScope(true)
		assertDeniedBeforeRead(t, Linux(), &fixtureConnection{scope: scope, source: scope.Target.Source}, scope)
	})
	t.Run("unrestricted capability", func(t *testing.T) {
		assertDeniedBeforeRead(t, Linux(), &unrestrictedConnection{}, fixtureScope(false))
	})
	for _, tc := range []struct {
		name   string
		mutate func(*Request)
	}{
		{"shell", func(r *Request) { r.Operation = "" }},
		{"arbitrary exec", func(r *Request) { r.Operation = "cat /private" }},
		{"injected journal unit", func(r *Request) { r.Units = []Unit{"sshd.service\nstate"} }},
		{"unlisted journal unit", func(r *Request) { r.Units = []Unit{"auditd.service"} }},
		{"unexpected audit parameters", func(r *Request) { r.Operation = Audit }},
		{"empty window", func(r *Request) { r.Window.End = r.Window.Start }},
		{"greater than 24 hours", func(r *Request) { r.Window.End = r.Window.Start.Add(24*time.Hour + time.Microsecond) }},
		{"non-UTC", func(r *Request) { r.Window.Start = r.Window.Start.In(time.FixedZone("fixture", 3600)) }},
		{"submicrosecond window", func(r *Request) { r.Window.Start = r.Window.Start.Add(time.Nanosecond) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := fixtureScope(false)
			req := Request{Operation: Journal, Window: Window{Start: scope.WindowStart, End: scope.WindowEnd}, Units: []Unit{"sshd.service", "systemd-logind.service"}}
			tc.mutate(&req)
			if _, err := encodeRequest(req); !errors.Is(err, reach.ErrDenied) {
				t.Fatalf("unsafe request accepted or returned unsafe error: %v", err)
			}
		})
	}
	// SSH authentication order, exec-only channel requests and forwarding
	// rejection are exercised against an SSH server in transport_test.go.
	// Named-channel EVTX detection and WinRM delegation are outside this lane.
}

func assertDeniedBeforeRead(t *testing.T, connector Connector, conn broker.Connection, scope reach.Scope) {
	t.Helper()
	sink := &fixtureSink{}
	if err := connector.Collect(t.Context(), conn, scope, sink); !errors.Is(err, reach.ErrDenied) || strings.Contains(err.Error(), hostile) {
		t.Fatalf("want a safe denial, got %v", err)
	}
	if len(sink.trace) != 0 {
		t.Fatalf("unsafe request reached sink or source: %v", sink.trace)
	}
}

func TestM2EndpointReportsUnavailableArtifacts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		operation Operation
		status    Status
		gap       string
		macos     bool
	}{
		{"missing journal", Journal, StatusMissingJournal, reach.GapUnavailable, false},
		{"missing audit configuration", Audit, StatusMissingAudit, reach.GapVerificationFailed, false},
		{"source retention shorter than window", Journal, StatusRetention, reach.GapRetention, false},
		{"insufficient permissions", Audit, StatusDenied, reach.GapAccessDenied, false},
		{"incomplete source export", Journal, StatusTruncated, reach.GapTruncated, false},
		{"macOS fixture privacy denied", LogicalState, StatusDenied, reach.GapAccessDenied, true},
		{"macOS fixture unavailable", UnifiedLog, StatusUnavailable, reach.GapUnavailable, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := fixtureScope(tc.macos)
			connector := Linux()
			if tc.macos {
				connector = MacOSFixture()
			}
			conn := &fixtureConnection{scope: scope, source: scope.Target.Source, handle: func(req Request) (*Reply, error) {
				var noTime time.Time
				if req.Operation == tc.operation {
					if tc.status == StatusRetention {
						return fixtureReply(tc.status, []byte("retained native bytes\n"), noTime, fixtureStart.Add(time.Minute)), nil
					}
					return fixtureReply(tc.status, nil, noTime, noTime), nil
				}
				if req.Operation == State || req.Operation == LogicalState {
					return fixtureReply(StatusOK, []byte("state\n"), fixtureStart.Add(time.Minute), noTime), nil
				}
				return fixtureReply(StatusOK, []byte("log\n"), noTime, fixtureStart), nil
			}}
			sink := initialFixtureSink(scope)
			if err := connector.Collect(t.Context(), conn, scope, sink); err != nil {
				t.Fatal(err)
			}
			if len(sink.checkpoints) != 1 || sink.checkpoints[0].Cursor == "" {
				t.Fatal("partial collection did not save a single durable batch checkpoint")
			}
			c := sink.checkpoints[0].Coverage
			if c.State != reach.CoveragePartial || !slices.Equal(c.Gaps, []string{tc.gap}) || len(sink.items) == 0 || c.SourceLive == tc.macos {
				t.Fatalf("unexpected gap or missed allowed artifacts: %#v, items=%d", c, len(sink.items))
			}
			if tc.status == StatusRetention && !c.EarliestAvailable.Equal(fixtureStart.Add(time.Minute)) {
				t.Fatalf("retention start was lost: %v", c.EarliestAvailable)
			}
		})
	}
	for _, tc := range []struct {
		name string
		sole Operation
		gaps []string
	}{
		{"leading gaps", State, []string{reach.GapUnavailable, reach.GapAccessDenied}},
		{"trailing gaps", Journal, []string{reach.GapAccessDenied, reach.GapQueryFailed}},
		{"leading and trailing gaps", Audit, []string{reach.GapUnavailable, reach.GapQueryFailed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := fixtureScope(false)
			statuses := map[Operation]Status{Journal: StatusMissingJournal, Audit: StatusDenied, State: StatusFailed}
			conn := &fixtureConnection{scope: scope, source: scope.Target.Source, handle: func(req Request) (*Reply, error) {
				if req.Operation != tc.sole {
					return fixtureReply(statuses[req.Operation], nil, time.Time{}, time.Time{}), nil
				}
				if req.Operation == State {
					return fixtureReply(StatusOK, []byte("state\n"), scope.WindowStart, time.Time{}), nil
				}
				return fixtureReply(StatusOK, []byte("log\n"), time.Time{}, scope.WindowStart), nil
			}}
			sink := initialFixtureSink(scope)
			if err := Linux().Collect(t.Context(), conn, scope, sink); err != nil {
				t.Fatal(err)
			}
			if len(conn.reads) != 3 || len(sink.items) != 1 || sink.items[0].item.ObjectKey != string(tc.sole) || len(sink.checkpoints) != 1 {
				t.Fatalf("want three reads, only %s in custody and one checkpoint, got %d reads, %d items and %d checkpoints", tc.sole, len(conn.reads), len(sink.items), len(sink.checkpoints))
			}
			checkpoint := sink.checkpoints[0]
			if checkpoint.Cursor == "" || checkpoint.Coverage.State != reach.CoveragePartial || !slices.Equal(checkpoint.Coverage.Gaps, tc.gaps) {
				t.Fatalf("unexpected batch checkpoint: %+v", checkpoint)
			}
		})
	}
	t.Run("out-of-window live sample is never evidence", func(t *testing.T) {
		scope := fixtureScope(false)
		conn := &fixtureConnection{scope: scope, source: scope.Target.Source, handle: func(req Request) (*Reply, error) {
			if req.Operation == State {
				return fixtureReply(StatusOK, []byte(hostile), scope.WindowEnd, time.Time{}), nil
			}
			return fixtureReply(StatusOK, nil, time.Time{}, scope.WindowStart), nil
		}}
		sink := initialFixtureSink(scope)
		err := Linux().Collect(t.Context(), conn, scope, sink)
		assertGapError(t, err, brokered.ErrCollectionFailed, reach.GapVerificationFailed)
		assertGapCheckpoint(t, sink, reach.GapVerificationFailed)
	})
	t.Run("hostile source error", func(t *testing.T) {
		scope := fixtureScope(false)
		conn := &fixtureConnection{scope: scope, source: scope.Target.Source, handle: func(Request) (*Reply, error) {
			return nil, errors.New(hostile)
		}}
		sink := initialFixtureSink(scope)
		err := Linux().Collect(t.Context(), conn, scope, sink)
		assertGapError(t, err, brokered.ErrCollectionFailed, reach.GapQueryFailed)
		assertGapCheckpoint(t, sink, reach.GapQueryFailed)
	})
	t.Run("mixed gaps without artifacts", func(t *testing.T) {
		scope := fixtureScope(false)
		statuses := map[Operation]Status{Journal: StatusMissingJournal, Audit: StatusDenied, State: StatusDenied}
		conn := &fixtureConnection{scope: scope, source: scope.Target.Source, handle: func(req Request) (*Reply, error) {
			return fixtureReply(statuses[req.Operation], nil, time.Time{}, time.Time{}), nil
		}}
		sink := initialFixtureSink(scope)
		err := Linux().Collect(t.Context(), conn, scope, sink)
		assertGapError(t, err, brokered.ErrCollectionFailed, reach.GapUnavailable, reach.GapAccessDenied)
		assertGapCheckpoint(t, sink, reach.GapUnavailable, reach.GapAccessDenied)
	})
}

func assertGapCheckpoint(t *testing.T, sink *fixtureSink, gaps ...string) {
	t.Helper()
	if len(sink.items) != 0 || len(sink.checkpoints) != 1 {
		t.Fatalf("want no evidence and one gap checkpoint, got %d items and %d checkpoints", len(sink.items), len(sink.checkpoints))
	}
	checkpoint := sink.checkpoints[0]
	c := checkpoint.Coverage
	if checkpoint.Cursor != "" || c.State != reach.CoveragePartial || !slices.Equal(c.Gaps, gaps) ||
		!c.WindowStart.Equal(sink.scope.WindowStart) || !c.WindowEnd.Equal(sink.scope.WindowEnd) {
		t.Fatalf("unexpected gap checkpoint: %+v", checkpoint)
	}
}

func assertGapError(t *testing.T, err, cause error, codes ...string) {
	t.Helper()
	var gap *gapError
	if !errors.Is(err, cause) || !errors.As(err, &gap) || !slices.Equal(gap.codes, codes) || strings.Contains(err.Error(), hostile) {
		t.Fatalf("want safe %v with gaps %v, got %v", cause, codes, err)
	}
}

func assertNoEvidenceCheckpoint(t *testing.T, sink *fixtureSink) {
	t.Helper()
	if len(sink.items) != 0 || len(sink.checkpoints) != 0 || slices.Contains(sink.trace, "checkpoint") {
		t.Fatalf("want no captured evidence or checkpoint, got %d items and trace %v", len(sink.items), sink.trace)
	}
}

func TestM2EndpointTotalDenialSurvivesResume(t *testing.T) {
	scope := fixtureScope(false)
	conn := &fixtureConnection{scope: scope, source: scope.Target.Source, handle: func(Request) (*Reply, error) {
		return fixtureReply(StatusDenied, nil, time.Time{}, time.Time{}), nil
	}}
	assertDenial := func(sink *fixtureSink) {
		t.Helper()
		conn.reads = nil
		err := Linux().Collect(t.Context(), conn, scope, sink)
		assertGapError(t, err, reach.ErrDenied, reach.GapAccessDenied)
		if sink.previous.Coverage.State == reach.CoveragePartial {
			if len(sink.items) != 0 || len(sink.checkpoints) != 0 || !slices.Contains(sink.trace, "checkpoint") {
				t.Fatal("retry neither reused the recorded denial nor kept the cursor")
			}
		} else {
			assertGapCheckpoint(t, sink, reach.GapAccessDenied)
		}
		if len(conn.reads) != 3 {
			t.Fatalf("total denial stopped after %d of 3 reads", len(conn.reads))
		}
	}
	initial := initialFixtureSink(scope)
	assertDenial(initial)
	assertDenial(&fixtureSink{scope: scope, previous: &initial.checkpoints[0]})
}

func TestM2EndpointEmptyCoverageRequiresEveryLogToProveRetention(t *testing.T) {
	for _, tc := range []struct {
		name          string
		auditEarliest time.Time
		verified      bool
	}{
		{"proven", fixtureStart.Add(-time.Hour), true},
		{"unproven", time.Time{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := fixtureScope(false)
			conn := &fixtureConnection{scope: scope, source: scope.Target.Source, handle: func(req Request) (*Reply, error) {
				switch req.Operation {
				case State:
					return fixtureReply(StatusOK, nil, scope.WindowStart, time.Time{}), nil
				case Audit:
					return fixtureReply(StatusOK, nil, time.Time{}, tc.auditEarliest), nil
				default:
					return fixtureReply(StatusOK, nil, time.Time{}, scope.WindowStart), nil
				}
			}}
			sink := initialFixtureSink(scope)
			if err := Linux().Collect(t.Context(), conn, scope, sink); err != nil {
				t.Fatal(err)
			}
			if len(conn.reads) != 3 {
				t.Fatal("empty coverage was decided before completing all reads")
			}
			if !tc.verified {
				assertNoEvidenceCheckpoint(t, sink)
				return
			}
			if len(sink.items) != 0 || len(sink.checkpoints) != 1 {
				t.Fatal("proven empty collection should save one coverage checkpoint without storing empty evidence")
			}
			want := sink.checkpoints[0]
			if want.Cursor != "" || want.Coverage.State != reach.CoverageVerified || len(want.Coverage.Gaps) != 0 || !want.Coverage.EarliestAvailable.Equal(scope.WindowStart) ||
				!want.Coverage.WindowStart.Equal(scope.WindowStart) || !want.Coverage.WindowEnd.Equal(scope.WindowEnd) || !want.Coverage.SourceLive {
				t.Fatalf("unexpected empty collection coverage: %+v", want.Coverage)
			}
			resume := &fixtureSink{scope: scope, previous: &want}
			conn.reads = nil
			if err := Linux().Collect(t.Context(), conn, scope, resume); err != nil {
				t.Fatal(err)
			}
			if len(conn.reads) != 3 || len(resume.items) != 0 || len(resume.checkpoints) != 0 || !slices.Contains(resume.trace, "checkpoint") {
				t.Fatal("resumed empty collection changed the result or lost retention proof")
			}
		})
	}
}

type interruptedBody struct{ closed bool }

func (*interruptedBody) Read(p []byte) (int, error) {
	return copy(p, "frame"), fmt.Errorf("%s: %w", hostile, io.EOF)
}

func (b *interruptedBody) Close() error {
	b.closed = true
	return errors.New(hostile)
}

func TestM2EndpointInterruptedTransferPreservesPriorCheckpoint(t *testing.T) {
	scope := fixtureScope(false)
	body := &interruptedBody{}
	sink := initialFixtureSink(scope)
	conn := &fixtureConnection{scope: scope, source: scope.Target.Source, handle: func(req Request) (*Reply, error) {
		if req.Operation == Audit {
			return &Reply{Status: StatusOK, Size: int64(len("frame")), EarliestAvailable: fixtureStart, Body: body}, nil
		}
		return fixtureReply(StatusOK, []byte("journal\n"), time.Time{}, fixtureStart), nil
	}}
	if err := Linux().Collect(t.Context(), conn, scope, sink); err != brokered.ErrCollectionFailed || sink.lastReadErr != errProtocol {
		t.Fatalf("interrupted transfer returned %v, sink received %v", err, sink.lastReadErr)
	}
	if !body.closed || len(conn.reads) != 2 || len(sink.items) != 1 || sink.items[0].item.ObjectKey != string(Journal) || len(sink.checkpoints) != 0 || slices.Contains(sink.trace, "checkpoint") {
		t.Fatal("failed transfer reached custody, advanced the cursor, or left the source open")
	}
	resume := &fixtureSink{scope: scope, previous: sink.previous, items: slices.Clone(sink.items),
		checkpointObjectCount: sink.checkpointObjectCount}
	conn.reads = nil
	conn.handle = func(req Request) (*Reply, error) {
		if req.Operation == State {
			return fixtureReply(StatusOK, []byte("state\n"), scope.WindowStart, time.Time{}), nil
		}
		return fixtureReply(StatusOK, []byte(string(req.Operation)+"\n"), time.Time{}, scope.WindowStart), nil
	}
	if err := Linux().Collect(t.Context(), conn, scope, resume); err != nil {
		t.Fatal(err)
	}
	if len(conn.reads) != 3 || len(resume.items) != 3 || len(resume.checkpoints) != 1 {
		t.Fatal("recovery did not replay all reads, preserve unique source versions and save the batch checkpoint")
	}
	for i, op := range []Operation{Journal, Audit, State} {
		if conn.reads[i].Operation != op || resume.items[i].item.ObjectKey != string(op) || string(resume.items[i].body) != string(op)+"\n" {
			t.Fatalf("unexpected replay operation or evidence at index %d", i)
		}
	}
	if !reflect.DeepEqual(resume.items[0], sink.items[0]) || resume.checkpoints[0].Cursor == "" || resume.checkpoints[0].Coverage.State != reach.CoverageVerified {
		t.Fatal("replay changed the journal source version or lost verified batch coverage")
	}
}
