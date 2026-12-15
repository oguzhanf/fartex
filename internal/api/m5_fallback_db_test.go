package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/anthropic"
)

func scopedAlternate(t *testing.T) gateway.Provider {
	t.Helper()
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/v1/messages" {
			t.Errorf("unexpected route %s", req.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// Keep the successor in flight through a full predecessor lease poll.
		select {
		case <-time.After(500 * time.Millisecond):
		case <-req.Context().Done():
			t.Error("successor cancelled during predecessor lease poll")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `event: message_start
data: {"type":"message_start","message":{"id":"alt","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":21,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"{\"ok\":true}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

`)
	}))
	t.Cleanup(stub.Close)
	p, err := anthropic.New(anthropic.Config{
		BaseURL: stub.URL, Model: "claude-haiku-5-5",
		Fixture: &anthropic.FixtureConfig{
			RouteID: "fixture-alt", Thinking: "disabled", APIVersion: "2026-10-21",
			MaxOutputTokens: 512, AllowedEfforts: []gateway.Effort{gateway.EffortMedium},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}
