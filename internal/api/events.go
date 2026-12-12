package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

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
	var sessionToken string
	if cookie, err := r.Cookie(auth.CookieName); err == nil {
		sessionToken = cookie.Value
	}

	controller := http.NewResponseController(w)
	clearReadDeadline(w) // a stream lasts longer than the server's ReadTimeout
	header := w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Accel-Buffering", "no")
	write := func(format string, args ...any) error {
		_ = controller.SetWriteDeadline(time.Now().Add(eventWriteDeadline)) // each write restarts the deadline
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return err
		}
		return controller.Flush()
	}
	w.WriteHeader(http.StatusOK)
	if err := write("retry: 3000\n\n"); err != nil {
		return
	}

	send := func() error {
		for {
			events, err := s.backend.Ledger.CaseEventsAfter(ctx, caseID, last, eventBatchSize)
			if err != nil {
				return err
			}
			for _, event := range events {
				// The type is chosen by the server. json.Marshal makes the payload one
				// line and escapes < > & and the line separators, so text from evidence
				// (a file name) is never raw markup in the stream.
				data, err := caseEventData(event)
				if err != nil {
					return err
				}
				if err := write("id: %d\nevent: %s\ndata: %s\n\n", event.ID, event.Type, data); err != nil {
					return errClientGone
				}
				last = event.ID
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
	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
			if err := send(); err != nil {
				logStreamError(err)
				return
			}
		case <-keepAlive.C:
			// A stream must not outlive its session.
			if _, err := s.backend.Auth.Authenticate(ctx, sessionToken); err != nil {
				if errors.Is(err, auth.ErrNoSession) {
					_ = write("event: session.ended\ndata: {}\n\n")
				}
				return
			}
			if err := write(": keepalive\n\n"); err != nil {
				return
			}
		}
	}
}

func caseEventData(event ledger.CaseEvent) ([]byte, error) {
	if event.Type != ledger.EventAgentStep {
		return json.Marshal(event.Payload)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(event.Payload, &fields); err != nil {
		return json.Marshal(event.Payload)
	}
	var summary string
	if err := json.Unmarshal(fields["summary"], &summary); err == nil {
		shown, err := json.Marshal(showText(summary))
		if err != nil {
			return nil, err
		}
		fields["summary"] = shown
	}
	return json.Marshal(fields)
}

func logStreamError(err error) {
	if err != nil && !errors.Is(err, errClientGone) && !errors.Is(err, context.Canceled) {
		log.Printf("event stream ended: %v", err)
	}
}

var errClientGone = errors.New("client gone")
