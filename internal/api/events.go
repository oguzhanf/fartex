package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/auth"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// These are variables so tests can shorten them.
var (
	eventPollInterval  = 500 * time.Millisecond
	eventKeepAlive     = 15 * time.Second
	eventBatchSize     = 200
	eventWriteDeadline = 30 * time.Second
)

// Session, case and delegation checks cover at most one batch and 500 ms,
// including the time spent projecting frames and flushing a slow connection.
const eventAccessInterval = 500 * time.Millisecond

// streamEvents sends the events of one case as Server-Sent Events. Each event
// has an id (the case_events id), an event name (its type) and JSON data (its
// payload). With a Last-Event-ID header, or a last_event_id query value for a
// first connection, it sends only the later events. With neither it sends the
// whole history of the case, so a reader that loads the case lists first
// cannot miss an event. The server polls case_events every 500 ms and sends a
// comment line every 15 seconds.
func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request) {
	caseID, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	if r.Method == http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Open the event stream with GET.")
		return
	}
	var last int64
	given := r.Header.Get("Last-Event-ID")
	if given == "" {
		given = r.URL.Query().Get("last_event_id")
	}
	if given != "" {
		value, err := strconv.ParseInt(given, 10, 64)
		if err != nil || value < 0 {
			writeError(w, http.StatusBadRequest, "bad_last_event_id", "Last-Event-ID must be a whole number from the last event received.")
			return
		}
		last = value
	}
	ctx := r.Context()
	if _, err := s.backend.Ledger.GetCase(ctx, caseID); err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	actor := sessionFrom(ctx).Operator.ID
	registered, access, err := s.backend.Ledger.ReachCaseAccess(ctx, caseID, actor)
	if err != nil {
		writeReachError(w, err)
		return
	}
	if registered && access == "" {
		writeNotFound(w, "case")
		return
	}
	var sessionToken string
	if cookie, err := r.Cookie(auth.CookieName); err == nil {
		sessionToken = cookie.Value
	}
	ctx = ledger.WithContainmentSession(ctx, sessionToken)
	containmentScope := func(ctx context.Context) (string, error) {
		if !registered {
			return "", nil
		}
		fp, err := s.backend.Ledger.ContainmentScope(ctx, caseID, actor)
		if errors.Is(err, ledger.ErrNotFound) {
			return "", nil
		}
		return fp, err
	}
	initialScope, err := containmentScope(ctx)
	if err != nil {
		containmentFailure(w, "stream", err)
		return
	}
	readAnalysis := func() (analysis.Progress, error) {
		queryCtx, cancel := context.WithTimeout(ctx, databaseCheckTimeout)
		defer cancel()
		return s.backend.Ledger.AnalysisProgress(queryCtx, caseID, actor)
	}
	analysisBefore, analysisErr := readAnalysis()
	var analysisState analysisStreamState
	analysisState.changed(analysisBefore, time.Now())

	controller := http.NewResponseController(w)
	clearReadDeadline(w) // a stream lasts longer than the server's ReadTimeout
	header := w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Accel-Buffering", "no")
	var accessUntil time.Time
	write := func(format string, args ...any) error {
		deadline := time.Now().Add(eventWriteDeadline)
		if !accessUntil.IsZero() && accessUntil.Before(deadline) {
			deadline = accessUntil
		}
		_ = controller.SetWriteDeadline(deadline)
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return err
		}
		return controller.Flush()
	}
	w.WriteHeader(http.StatusOK)
	if err := write("retry: 3000\n\n"); err != nil {
		return
	}
	// A reconnect may have missed a withdrawal. An authorized client should
	// reload the case's currently visible sources before applying replay.
	if registered && last > 0 {
		if err := write("event: reach.access_changed\ndata: {}\n\n"); err != nil {
			return
		}
		if initialScope != "" {
			if err := write("event: containment.access_changed\ndata: {}\n\n"); err != nil {
				return
			}
		}
	}
	checkAccess := func() error {
		// Invalidations can still be sent when the previous access expired.
		accessUntil = time.Time{}
		deadline := time.Now().Add(eventAccessInterval)
		ctx, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		session, err := s.backend.Auth.Authenticate(ctx, sessionToken)
		if errors.Is(err, auth.ErrNoSession) || err == nil && session.Operator.ID != actor {
			_ = write("event: session.ended\ndata: {}\n\n")
			return errClientGone
		}
		if err != nil {
			return err
		}
		isRegistered, current, err := s.backend.Ledger.ReachCaseAccess(ctx, caseID, actor)
		if err != nil {
			return err
		}
		if isRegistered != registered || current != access {
			_ = write("event: reach.access_changed\ndata: {}\n\n")
			return errClientGone
		}
		if fp, err := containmentScope(ctx); err != nil || fp != initialScope {
			_ = write("event: containment.access_changed\ndata: {}\n\n")
			return errClientGone
		}
		accessUntil = deadline
		return nil
	}

	send := func() error {
		for {
			if err := checkAccess(); err != nil {
				return err
			}
			events, err := s.backend.Ledger.CaseEventsAfter(ctx, caseID, last, eventBatchSize)
			if err != nil {
				return err
			}
			for _, event := range events {
				eventType, data, err := s.visibleCaseEvent(ctx, event, actor, registered)
				if err != nil {
					return err
				}
				last = event.ID
				if eventType == "" {
					continue
				}
				// A slow projection or previous write can exhaust a batch's
				// authorization window. Check again immediately before delivery.
				if !time.Now().Before(accessUntil) {
					if err := checkAccess(); err != nil {
						return err
					}
				}
				if err := write("id: %d\nevent: %s\ndata: %s\n\n", event.ID, eventType, data); err != nil {
					return errClientGone
				}
			}
			if len(events) < eventBatchSize {
				return nil
			}
		}
	}

	poll := time.NewTicker(eventPollInterval)
	defer poll.Stop()
	keepAlive := time.NewTicker(eventKeepAlive)
	defer keepAlive.Stop()
	if err := send(); err != nil {
		logStreamError(err)
		return
	}
	// Close the gap between loading an analysis page and opening its stream.
	// On reconnect an empty current scope can also be a withdrawal. Frames
	// never carry or advance a case_events replay ID.
	if analysisErr == nil && (analysisBefore.ScopeToken != "" || s.backend.EventReader != nil && given != "") {
		if !time.Now().Before(accessUntil) {
			if err := checkAccess(); err != nil {
				logStreamError(err)
				return
			}
		}
		if err := write("event: analysis.updated\ndata: {}\n\n"); err != nil {
			return
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
			if err := send(); err != nil {
				logStreamError(err)
				return
			}
			progress, err := readAnalysis()
			if err == nil && analysisState.changed(progress, time.Now()) {
				if err := checkAccess(); err != nil {
					logStreamError(err)
					return
				}
				if err := write("event: analysis.updated\ndata: {}\n\n"); err != nil {
					return
				}
			}
		case <-keepAlive.C:
			if err := checkAccess(); err != nil {
				logStreamError(err)
				return
			}
			if err := write(": keepalive\n\n"); err != nil {
				return
			}
		}
	}
}

type analysisStreamState struct {
	scope              string
	published, pending *time.Time
}

func (state *analysisStreamState) changed(current analysis.Progress, now time.Time) bool {
	scopeChanged := current.ScopeToken != state.scope
	state.scope = current.ScopeToken
	if scopeChanged {
		state.published, state.pending = nil, nil
	}
	at := current.InvalidatedAt
	// The current second can still receive more visible changes. Keep its
	// watermark pending until the whole bucket can be invalidated once.
	if at != nil && now.Before(at.Add(time.Second)) {
		at, state.pending = state.pending, at
		if at == nil || now.Before(at.Add(time.Second)) {
			return scopeChanged
		}
	} else {
		state.pending = nil
	}
	before := state.published
	state.published = at
	return scopeChanged || before == nil && at != nil || before != nil && (at == nil || !before.Equal(*at))
}

func (s *Server) visibleCaseEvent(ctx context.Context, event ledger.CaseEvent, actor string, registered bool) (string, []byte, error) {
	if strings.HasPrefix(event.Type, "containment.") {
		var ref struct {
			Request string `json:"request_id"`
		}
		if !registered || event.Type != "containment.updated" || json.Unmarshal(event.Payload, &ref) != nil ||
			!s.backend.Ledger.ContainmentEventVisible(ctx, event.CaseID, actor, ref.Request) {
			return "", nil, nil
		}
		return "containment.updated", []byte("{}"), nil
	}
	switch event.Type {
	case ledger.EventAgentRun, ledger.EventAgentStep, ledger.EventAgentNote:
		// Roster access controls only agent frames, including historical replay.
		if allowed, err := s.backend.Ledger.AgentRosterStreamAccess(ctx, event.CaseID, actor); err != nil || !allowed {
			return "", nil, nil
		}
		var ref struct {
			RunID string `json:"run_id"`
		}
		if json.Unmarshal(event.Payload, &ref) != nil || !ledger.ValidID(ref.RunID) {
			return "", nil, nil
		}
		run, err := s.backend.Ledger.GetAgentRun(ctx, ref.RunID)
		if errors.Is(err, ledger.ErrNotFound) {
			// A scoped worker emits only an invalidation. Derive visibility
			// again on replay, including the event's actual case binding.
			row, err := s.backend.Ledger.AgentRosterRun(ctx, ref.RunID, actor)
			if err != nil || row.CaseID != event.CaseID {
				return "", nil, nil
			}
			return event.Type, []byte("{}"), nil
		}
		if err != nil {
			return "", nil, err
		}
		if run.CaseID != event.CaseID {
			return "", nil, nil
		}
		if _, err := s.backend.Ledger.GraphAccessScope(ctx, event.CaseID, actor); err != nil {
			return "", nil, nil
		}
	}
	if event.Type == "brief.invalidated" || event.Type == "brief.issued" {
		// Even historical frames are invalidations only. Never forward an
		// issuance identifier or replay content after a membership change.
		if registered || s.backend.BriefLane == nil || s.backend.Ledger.AuthorizeBrief(ctx, event.CaseID, actor, "read") != nil {
			return "", nil, nil
		}
		return "brief.invalidated", []byte("{}"), nil
	}
	if event.Type == "graph.changed" {
		// Never forward an event payload, including on historical replay.
		if _, err := s.backend.Ledger.GraphAccessScope(ctx, event.CaseID, actor); err != nil {
			if errors.Is(err, ledger.ErrNotFound) {
				return "", nil, nil
			}
			return "", nil, err
		}
		return event.Type, []byte("{}"), nil
	}
	if !strings.HasPrefix(event.Type, "reach.") {
		if !publicCaseEvent(event.Type) {
			return "", nil, nil
		}
		if registered {
			var reference struct {
				EvidenceID string `json:"evidence_id"`
			}
			if json.Unmarshal(event.Payload, &reference) == nil && ledger.ValidID(reference.EvidenceID) {
				visible, err := s.backend.Ledger.ReachEvidenceVisible(ctx, event.CaseID, []string{reference.EvidenceID})
				if err != nil || !visible[reference.EvidenceID] {
					return "", nil, err
				}
			}
		}
		data, err := caseEventData(event)
		if err != nil {
			return "", nil, nil
		}
		return event.Type, data, nil
	}
	var receipt struct {
		RequestID    string `json:"request_id"`
		CollectionID string `json:"collection_id"`
		Status       string `json:"status"`
	}
	if err := json.Unmarshal(event.Payload, &receipt); err != nil {
		return "", nil, nil
	}
	var row ledger.ReachRequestView
	var state string
	var err error
	switch event.Type {
	case "reach.pending", "reach.approved", "reach.denied", "reach.revoked", "reach.cancelled_after_restore":
		if !ledger.ValidID(receipt.RequestID) {
			return "", nil, nil
		}
		row, err = s.backend.Ledger.ReachRequest(ctx, event.CaseID, receipt.RequestID, actor)
		state = strings.TrimPrefix(event.Type, "reach.")
		if event.Type == "reach.cancelled_after_restore" {
			state = "cancelled"
		}
	case "reach.finished":
		if !ledger.ValidID(receipt.CollectionID) {
			return "", nil, nil
		}
		row, err = s.backend.Ledger.ReachRequestByCollection(ctx, event.CaseID, receipt.CollectionID, actor)
		state = row.OutcomeStatus
	default:
		return "", nil, nil
	}
	if errors.Is(err, ledger.ErrNotFound) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if state == "" {
		return "", nil, nil
	}
	var collectionID *string
	if state != "pending" && state != "denied" {
		// Use current trusted IDs. Historic pending and denied receipts had
		// no collection, even when a later approval is now present.
		collectionID = reachString(row.CollectionID)
	}
	data, err := json.Marshal(struct {
		RequestID    string  `json:"request_id"`
		CollectionID *string `json:"collection_id"`
		State        string  `json:"state"`
	}{row.ID, collectionID, state})
	return "reach.updated", data, err
}

func publicCaseEvent(kind string) bool {
	switch kind {
	case "case.created", "evidence.added", "custody.added", "collection.updated", "detection.updated",
		"finding.recorded", "finding.updated", "graph.updated", ledger.EventAgentStep, ledger.EventAgentRun, ledger.EventAgentNote:
		return true
	default:
		return false
	}
}

func caseEventData(event ledger.CaseEvent) ([]byte, error) {
	return showInvestigationJSON(event.Payload)
}

func logStreamError(err error) {
	if err != nil && !errors.Is(err, errClientGone) && !errors.Is(err, context.Canceled) {
		log.Printf("event stream ended: %s", showText(err.Error()))
	}
}

var errClientGone = errors.New("client gone")
