package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
)

type sseEvent struct {
	ID      int64
	Type    string
	Data    string
	Comment string
}

type sseStream struct {
	response *http.Response
	events   chan sseEvent
	cancel   context.CancelFunc
}

// openStream connects to the event stream of a case and parses it in the background.
func (f *dbFixture) openStream(caseID, lastEventID string) *sseStream {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	request, _ := http.NewRequestWithContext(ctx, "GET", f.listener.URL+"/api/v1/cases/"+caseID+"/events", nil)
	request.AddCookie(f.cookie)
	if lastEventID != "" {
		request.Header.Set("Last-Event-ID", lastEventID)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		cancel()
		f.t.Fatal(err)
	}
	stream := &sseStream{response: response, events: make(chan sseEvent, 100), cancel: cancel}
	f.t.Cleanup(func() { cancel(); response.Body.Close() })
	go func() {
		defer close(stream.events)
		scanner := bufio.NewScanner(response.Body)
		var event sseEvent
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case line == "":
				if event.Type != "" {
					stream.events <- event
				}
				event = sseEvent{}
			case strings.HasPrefix(line, ":"):
				stream.events <- sseEvent{Comment: strings.TrimSpace(line[1:])}
			case strings.HasPrefix(line, "id: "):
				event.ID, _ = strconv.ParseInt(line[4:], 10, 64)
			case strings.HasPrefix(line, "event: "):
				event.Type = line[7:]
			case strings.HasPrefix(line, "data: "):
				event.Data = line[6:]
			}
		}
	}()
	return stream
}

// next reads the pre-M4 stream. Graph invalidations are checked separately
// against their ledger IDs in TestM4GraphLegacyScope.
func (s *sseStream) next(t *testing.T, wait time.Duration) (sseEvent, bool) {
	t.Helper()
	timer := time.After(wait)
	for {
		select {
		case event, ok := <-s.events:
			if !ok {
				return sseEvent{}, false
			}
			if event.Comment != "" || event.Type == "graph.changed" {
				continue
			}
			return event, true
		case <-timer:
			return sseEvent{}, false
		}
	}
}

func fastStream(t *testing.T) {
	t.Helper()
	poll, keep := eventPollInterval, eventKeepAlive
	eventPollInterval, eventKeepAlive = 20*time.Millisecond, 15*time.Second
	t.Cleanup(func() { eventPollInterval, eventKeepAlive = poll, keep })
}

func TestEventStreamResume(t *testing.T) {
	fastStream(t)
	f := newDBFixture(t)
	f.start(10*time.Second, 10*time.Second)
	caseID := f.createCase("Stream")["id"].(string) // event 1: case.created
	for i := 0; i < 3; i++ {                        // events 2, 3, 4
		if r := f.upload(caseID, "", `filename="x<script> .bin"`, []byte(fmt.Sprint("file ", i))); r.Code != 201 {
			t.Fatal(r.Code, r.Body)
		}
	}
	var all []int64
	// Verify resume ordering for the original event types.
	rows, err := f.db.Query(context.Background(), `SELECT id FROM case_events WHERE case_id = $1 AND type <> 'graph.changed' ORDER BY id`, caseID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		all = append(all, id)
	}
	rows.Close()
	if len(all) != 4 {
		t.Fatalf("case events = %v, want 4", all)
	}

	// Resume after the second event: exactly the later ones, in order, once.
	stream := f.openStream(caseID, strconv.FormatInt(all[1], 10))
	if got := stream.response.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q", got)
	}
	for _, want := range all[2:] {
		event, ok := stream.next(t, 3*time.Second)
		if !ok || event.ID != want || event.Type != "evidence.added" || !json.Valid([]byte(event.Data)) {
			t.Fatalf("event = %+v (ok %v), want id %d evidence.added with JSON data", event, ok, want)
		}
		if strings.ContainsAny(event.Data, "<>") || !strings.Contains(event.Data, "\\u003cscript\\u003e") {
			t.Fatalf("text from evidence must be escaped in the stream: %s", event.Data)
		}
	}
	if event, ok := stream.next(t, 300*time.Millisecond); ok {
		t.Fatalf("an event was repeated or invented: %+v", event)
	}

	// A new event arrives live, with the next id.
	if r := f.upload(caseID, "", `filename="late.bin"`, []byte("late")); r.Code != 201 {
		t.Fatal(r.Code)
	}
	event, ok := stream.next(t, 3*time.Second)
	if !ok || event.ID <= all[3] || event.Type != "evidence.added" {
		t.Fatalf("live event = %+v (ok %v)", event, ok)
	}
	liveID := event.ID
	if _, ok := stream.next(t, 300*time.Millisecond); ok {
		t.Fatal("the live event was delivered twice")
	}
	stream.cancel()

	// Reconnect with the last id seen: nothing is repeated.
	again := f.openStream(caseID, strconv.FormatInt(liveID, 10))
	if event, ok := again.next(t, 400*time.Millisecond); ok {
		t.Fatalf("a reconnect after the last event got %+v", event)
	}
	again.cancel()

	// Last-Event-ID 0 and no header both replay the whole history, in order.
	for _, header := range []string{"0", ""} {
		replay := f.openStream(caseID, header)
		var ids []int64
		for len(ids) < 5 {
			event, ok := replay.next(t, 3*time.Second)
			if !ok {
				t.Fatalf("header %q: got only %v", header, ids)
			}
			ids = append(ids, event.ID)
		}
		for i := 1; i < len(ids); i++ {
			if ids[i] <= ids[i-1] {
				t.Fatalf("header %q: ids are not increasing: %v", header, ids)
			}
		}
		if ids[0] != all[0] || ids[4] != liveID {
			t.Fatalf("header %q: ids = %v", header, ids)
		}
		replay.cancel()
	}
}

func TestEventStreamRejectsBadLastEventID(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Bad id")["id"].(string)
	for _, value := range []string{"abc", "-1", "1.5"} {
		request := newRequestWithCookie(f, "GET", "/api/v1/cases/"+caseID+"/events")
		request.Header.Set("Last-Event-ID", value)
		response := serve(f, request)
		assertError(t, response, 400, "bad_last_event_id")
	}
}

func TestEventStreamNeedsSession(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Auth")["id"].(string)
	path := "/api/v1/cases/" + caseID + "/events"

	// No cookie: a 401 JSON answer, not a stream.
	response := doRequest(f.server, "GET", path, "", nil, false)
	assertError(t, response, 401, "unauthorized")

	// Expired session: the same.
	if _, err := f.db.Exec(context.Background(), `UPDATE sessions SET expires_at = now() - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	response = doRequest(f.server, "GET", path, "", f.cookie, false)
	assertError(t, response, 401, "unauthorized")
}

// TestEventStreamSurvivesServerTimeouts keeps a stream open much longer than
// the server's ReadTimeout and WriteTimeout, and still gets a late event and
// heartbeat comments.
func TestEventStreamSurvivesServerTimeouts(t *testing.T) {
	fastStream(t)
	eventKeepAlive = 300 * time.Millisecond
	f := newDBFixture(t)
	f.start(time.Second, time.Second)
	caseID := f.createCase("Timeouts")["id"].(string)
	stream := f.openStream(caseID, "")
	if event, ok := stream.next(t, 2*time.Second); !ok || event.Type != "case.created" {
		t.Fatalf("first event = %+v", event)
	}

	time.Sleep(2500 * time.Millisecond) // more than twice both timeouts
	if r := f.upload(caseID, "", `filename="late.bin"`, []byte("late")); r.Code != 201 {
		t.Fatal(r.Code)
	}
	sawKeepAlive := false
	deadline := time.After(3 * time.Second)
	for {
		select {
		case event, ok := <-stream.events:
			if !ok {
				t.Fatal("the stream was closed by a server timeout")
			}
			if event.Comment == "keepalive" {
				sawKeepAlive = true
			}
			if event.Type == "evidence.added" {
				if !sawKeepAlive {
					t.Log("no heartbeat before the event (timing); checking afterwards")
				}
				goto gotEvent
			}
		case <-deadline:
			t.Fatal("the late event never arrived")
		}
	}
gotEvent:
	if !sawKeepAlive {
		select {
		case event := <-stream.events:
			sawKeepAlive = event.Comment == "keepalive"
		case <-time.After(time.Second):
		}
	}
	if !sawKeepAlive {
		t.Error("no keepalive comment was sent")
	}
}

func TestEventStreamEndsWhenSessionEnds(t *testing.T) {
	fastStream(t)
	eventKeepAlive = 100 * time.Millisecond
	f := newDBFixture(t)
	f.start(10*time.Second, 10*time.Second)
	caseID := f.createCase("Ends")["id"].(string)
	stream := f.openStream(caseID, "")
	if _, ok := stream.next(t, 2*time.Second); !ok {
		t.Fatal("no first event")
	}
	if err := f.service.Logout(context.Background(), f.cookie.Value); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-stream.events:
			if !ok {
				return // closed
			}
		case <-deadline:
			t.Fatal("the stream stayed open after logout")
		}
	}
}

var _ = auth.CookieName
