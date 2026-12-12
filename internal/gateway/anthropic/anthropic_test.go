package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

// The key is a made-up value. No real credential is used or looked for.
const testKey = "sk-ant-test-0123456789abcdefghijklmnop-FIXTURE"

type captured struct {
	method string
	path   string
	header http.Header
	body   []byte
}

type fixture struct {
	*httptest.Server
	mu       sync.Mutex
	requests []captured
}

func (f *fixture) all() []captured {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]captured(nil), f.requests...)
}

// serve starts a server that records each request and answers with handler.
// The handler gets the index of the request, starting at zero.
func serve(t *testing.T, handler func(n int, w http.ResponseWriter, r *http.Request)) *fixture {
	t.Helper()
	f := &fixture{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		n := len(f.requests)
		f.requests = append(f.requests, captured{r.Method, r.URL.Path, r.Header.Clone(), body})
		f.mu.Unlock()
		handler(n, w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func writeKey(t *testing.T, key string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "provider.key")
	if err := os.WriteFile(path, []byte(key+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newProvider(t *testing.T, baseURL string, tweak ...func(*Config)) *Provider {
	t.Helper()
	cfg := Config{CredentialFile: writeKey(t, testKey), BaseURL: baseURL}
	for _, f := range tweak {
		f(&cfg)
	}
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// sse writes server-sent events in the Messages streaming wire format.
func sse(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	for _, event := range events {
		name := event[:strings.Index(event, "|")]
		data := event[strings.Index(event, "|")+1:]
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
	}
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func ev(name, data string) string { return name + "|" + data }

func messageStart(id string, inputTokens int) string {
	return ev("message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":%q,"type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":%d,"output_tokens":1}}}`, id, inputTokens))
}

func blockStart(i int, block string) string {
	return ev("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":%s}`, i, block))
}

func blockDelta(i int, delta string) string {
	return ev("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":%s}`, i, delta))
}

func blockStop(i int) string {
	return ev("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, i))
}

func messageEnd(stop string, outputTokens int) []string {
	return []string{
		ev("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q,"stop_sequence":null},"usage":{"output_tokens":%d}}`, stop, outputTokens)),
		ev("message_stop", `{"type":"message_stop"}`),
	}
}

func textBlock(i int, text string) []string {
	return []string{
		blockStart(i, `{"type":"text","text":""}`),
		blockDelta(i, fmt.Sprintf(`{"type":"text_delta","text":%q}`, text)),
		blockStop(i),
	}
}

func toolBlock(i int, id, name string, jsonPieces ...string) []string {
	out := []string{blockStart(i, fmt.Sprintf(`{"type":"tool_use","id":%q,"name":%q,"input":{}}`, id, name))}
	for _, piece := range jsonPieces {
		out = append(out, blockDelta(i, fmt.Sprintf(`{"type":"input_json_delta","partial_json":%q}`, piece)))
	}
	return append(out, blockStop(i))
}

const thinkingSignature = "EqQBCkYIBxgCKkD+signature/with+base64=="

func thinkingBlock(i int) []string {
	return []string{
		blockStart(i, `{"type":"thinking","thinking":"","signature":""}`),
		blockDelta(i, `{"type":"thinking_delta","thinking":"The user wants the entity. "}`),
		blockDelta(i, `{"type":"thinking_delta","thinking":"I will look it up."}`),
		blockDelta(i, fmt.Sprintf(`{"type":"signature_delta","signature":%q}`, thinkingSignature)),
		blockStop(i),
	}
}

func join(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func textStream(id, text string) []string {
	return join([]string{messageStart(id, 25)}, textBlock(0, text), messageEnd("end_turn", 12))
}

var lookupSchema = json.RawMessage(`{"type":"object","properties":{"entity_id":{"type":"string","pattern":"^ent-[0-9]+$"},"limit":{"type":"integer","minimum":1,"maximum":10}},"required":["entity_id"],"additionalProperties":false}`)

func simpleRequest() gateway.TurnRequest {
	return gateway.TurnRequest{
		System:          "You are a careful analyst.",
		Messages:        []gateway.Message{{Role: gateway.RoleUser, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "What is ent-7?"}}}},
		Tools:           []gateway.Tool{{Name: "lookup_entity", Description: "Look up one entity.", Schema: lookupSchema}},
		MaxOutputTokens: 2048,
		Effort:          gateway.EffortMedium,
	}
}

func decode(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("request body is not JSON: %v\n%s", err, body)
	}
	return out
}

func TestRequestShape(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, textStream("msg_1", "Hello.")...) })
	p := newProvider(t, server.URL)
	if _, err := p.GenerateTurn(context.Background(), simpleRequest()); err != nil {
		t.Fatal(err)
	}
	requests := server.all()
	if len(requests) != 1 {
		t.Fatalf("%d upstream requests, want 1", len(requests))
	}
	r := requests[0]
	if r.method != http.MethodPost || r.path != "/v1/messages" {
		t.Errorf("request = %s %s", r.method, r.path)
	}
	if r.header.Get("X-Api-Key") != testKey {
		t.Errorf("X-Api-Key = %q, want the configured credential", r.header.Get("X-Api-Key"))
	}
	if r.header.Get("Authorization") != "" || r.header.Get("Anthropic-Version") == "" {
		t.Errorf("headers = %v: want no Authorization header and an anthropic-version header", r.header)
	}
	body := decode(t, r.body)
	if body["model"] != "claude-opus-5-5" || body["stream"] != true || body["max_tokens"] != float64(2048) {
		t.Errorf("model/stream/max_tokens = %v/%v/%v", body["model"], body["stream"], body["max_tokens"])
	}
	if !reflect.DeepEqual(body["thinking"], map[string]any{"type": "adaptive"}) {
		t.Errorf("thinking = %v, want exactly {type: adaptive}", body["thinking"])
	}
	if !reflect.DeepEqual(body["output_config"], map[string]any{"effort": "medium"}) {
		t.Errorf("output_config = %v", body["output_config"])
	}
	if !reflect.DeepEqual(body["tool_choice"], map[string]any{"type": "auto"}) {
		t.Errorf("tool_choice = %v, want auto", body["tool_choice"])
	}
	for _, forbidden := range []string{"temperature", "top_p", "top_k", "budget_tokens", "stop_sequences", "service_tier"} {
		if bytes.Contains(r.body, []byte(`"`+forbidden+`"`)) {
			t.Errorf("request body contains %q", forbidden)
		}
	}
	system, _ := body["system"].([]any)
	if len(system) != 1 || system[0].(map[string]any)["text"] != "You are a careful analyst." {
		t.Errorf("system = %v", body["system"])
	}
	tools, _ := body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %v", body["tools"])
	}
	tool := tools[0].(map[string]any)
	if tool["name"] != "lookup_entity" || tool["strict"] != true || tool["description"] != "Look up one entity." {
		t.Errorf("tool = %v", tool)
	}
	var wantSchema map[string]any
	_ = json.Unmarshal(lookupSchema, &wantSchema)
	if !reflect.DeepEqual(tool["input_schema"], wantSchema) {
		t.Errorf("input_schema = %v\nwant       %v", tool["input_schema"], wantSchema)
	}
	// The credential travels only in the auth header.
	if bytes.Contains(r.body, []byte(testKey)) {
		t.Error("the credential is in the request body")
	}
}

func TestStrictToolSchemaGetsAdditionalPropertiesFalse(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, textStream("msg_1", "ok")...) })
	req := simpleRequest()
	req.Tools[0].Schema = json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`)
	if _, err := newProvider(t, server.URL).GenerateTurn(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	schema := decode(t, server.all()[0].body)["tools"].([]any)[0].(map[string]any)["input_schema"]
	if schema.(map[string]any)["additionalProperties"] != false {
		t.Errorf("input_schema = %v, want additionalProperties false for a strict tool", schema)
	}
}

func TestNoToolsMeansNoToolChoiceAndNoEffortMeansNoOutputConfig(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, textStream("msg_1", "ok")...) })
	req := simpleRequest()
	req.Tools, req.Effort = nil, ""
	if _, err := newProvider(t, server.URL).GenerateTurn(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	body := decode(t, server.all()[0].body)
	for _, key := range []string{"tools", "tool_choice", "output_config"} {
		if _, ok := body[key]; ok {
			t.Errorf("body has %q: %v", key, body[key])
		}
	}
}

func TestEffortMapping(t *testing.T) {
	for hint, want := range map[gateway.Effort]string{gateway.EffortLow: "low", gateway.EffortMedium: "medium", gateway.EffortHigh: "high"} {
		server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, textStream("msg_1", "ok")...) })
		req := simpleRequest()
		req.Effort = hint
		if _, err := newProvider(t, server.URL).GenerateTurn(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		got := decode(t, server.all()[0].body)["output_config"].(map[string]any)["effort"]
		if got != want {
			t.Errorf("effort %q sent as %v, want %v", hint, got, want)
		}
	}
}

func TestModelIsConfiguration(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, textStream("msg_1", "ok")...) })
	p := newProvider(t, server.URL, func(c *Config) { c.Model = "claude-sonnet-5-5" })
	if _, err := p.GenerateTurn(context.Background(), simpleRequest()); err != nil {
		t.Fatal(err)
	}
	if got := decode(t, server.all()[0].body)["model"]; got != "claude-sonnet-5-5" {
		t.Errorf("model = %v", got)
	}
	if DefaultModel != "claude-opus-5-5" {
		t.Errorf("DefaultModel = %q", DefaultModel)
	}
	if _, err := New(Config{CredentialFile: writeKey(t, testKey), BaseURL: server.URL, Model: "bad model id"}); err == nil {
		t.Error("a model id with a space was accepted")
	}
}

func TestEnvironmentIsNotUsed(t *testing.T) {
	// The SDK reads credentials, a base URL, and profiles from the environment
	// unless told not to. The decoy server must see nothing, and the real server
	// must see only the configured credential.
	decoy := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })
	t.Setenv("ANTHROPIC_BASE_URL", decoy.URL)
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "env-decoy-token")
	// A real-looking key: if the adapter read the environment it would send this.
	const envKey = "sk-ant-api03-ENV-FIXTURE-0123456789abcdefghijklmnopqrstuvwxyz-AAAA"
	t.Setenv("ANTHROPIC_API_KEY", envKey)
	t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "X-Env-Decoy: yes")
	t.Setenv("ANTHROPIC_PROFILE", "decoy-profile")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	real := serve(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/models/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"type":"model","id":"claude-opus-5-5","display_name":"x","created_at":"2026-01-01T00:00:00Z"}`)
			return
		}
		sse(w, textStream("msg_1", "ok")...)
	})
	p := newProvider(t, real.URL)
	if _, err := p.GenerateTurn(context.Background(), simpleRequest()); err != nil {
		t.Fatal(err)
	}
	if err := p.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(decoy.all()); n != 0 {
		t.Errorf("the decoy server got %d requests from the environment", n)
	}
	for _, r := range real.all() {
		if r.header.Get("Authorization") != "" || r.header.Get("X-Env-Decoy") != "" || r.header.Get("X-Api-Key") != testKey {
			t.Errorf("headers leaked from the environment: %v", r.header)
		}
		if strings.Contains(fmt.Sprint(r.header)+string(r.body), "ENV-FIXTURE") {
			t.Errorf("the environment API key reached the server: %v", r.header)
		}
	}
}

func TestNoRetriesInsideTheAdapter(t *testing.T) {
	// Retries belong to the gateway. The SDK would retry 429 and 5xx twice and
	// sleep on retry-after, which would break the caller's deadline.
	for _, status := range []int{429, 500, 502, 503, 529} {
		server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`)
		})
		started := time.Now()
		_, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest())
		if err == nil {
			t.Fatalf("status %d: no error", status)
		}
		if n := len(server.all()); n != 1 {
			t.Errorf("status %d: %d upstream requests, want 1", status, n)
		}
		if time.Since(started) > 3*time.Second {
			t.Errorf("status %d: the adapter waited %v", status, time.Since(started))
		}
	}
}

func TestErrorMapping(t *testing.T) {
	for _, test := range []struct {
		status    int
		errorType string
		want      error
	}{
		{401, "authentication_error", gateway.ErrAuth{}},
		{403, "permission_error", gateway.ErrAuth{}},
		{402, "billing_error", gateway.ErrAuth{}},
		{400, "invalid_request_error", gateway.ErrBadRequest{}},
		{404, "not_found_error", gateway.ErrBadRequest{}},
		{413, "request_too_large", gateway.ErrBadRequest{}},
		{429, "rate_limit_error", gateway.ErrRateLimited{}},
		{500, "api_error", gateway.ErrUnavailable{}},
		{529, "overloaded_error", gateway.ErrUnavailable{}},
		{504, "timeout_error", gateway.ErrTimeout{}},
	} {
		t.Run(fmt.Sprint(test.status), func(t *testing.T) {
			server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
				if test.status == 429 {
					w.Header().Set("Retry-After", "42")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(test.status)
				// A server that echoes the credential back, as some do.
				fmt.Fprintf(w, `{"type":"error","error":{"type":%q,"message":"invalid x-api-key %s"}}`, test.errorType, testKey)
			})
			p := newProvider(t, server.URL)
			for name, call := range map[string]func() error{
				"turn":  func() error { _, err := p.GenerateTurn(context.Background(), simpleRequest()); return err },
				"probe": func() error { return p.Probe(context.Background()) },
			} {
				err := call()
				if !errors.Is(err, test.want) {
					t.Fatalf("%s: error = %T %v, want %T", name, err, err, test.want)
				}
				if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "sk-ant") {
					t.Errorf("%s: the error repeats the credential: %v", name, err)
				}
				var limited gateway.ErrRateLimited
				if test.status == 429 && (!errors.As(err, &limited) || limited.RetryAfter != 42*time.Second) {
					t.Errorf("%s: rate limit error = %+v, want retry-after 42s", name, err)
				}
			}
		})
	}
}

func TestStreamingText(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		sse(w, join([]string{messageStart("msg_text", 25), ev("ping", `{"type":"ping"}`)},
			textBlock(0, "Ent-7 is a host."), messageEnd("end_turn", 12))...)
	})
	result, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest())
	if err != nil {
		t.Fatal(err)
	}
	if result.StopReason != gateway.StopEnd || result.ProviderRequestID != "msg_text" ||
		result.Usage != (gateway.Usage{InputTokens: 25, OutputTokens: 12}) ||
		len(result.Blocks) != 1 || result.Blocks[0].Kind != gateway.BlockText || result.Blocks[0].Text != "Ent-7 is a host." {
		t.Errorf("result = %+v", result)
	}
}

func TestUsageCountsCachedInputTokens(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		start := `{"type":"message_start","message":{"id":"msg_u","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"cache_creation_input_tokens":20,"cache_read_input_tokens":30,"output_tokens":1}}}`
		sse(w, join([]string{ev("message_start", start)}, textBlock(0, "x"), messageEnd("end_turn", 5))...)
	})
	result, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest())
	if err != nil || result.Usage != (gateway.Usage{InputTokens: 60, OutputTokens: 5}) {
		t.Errorf("usage = %+v, %v; want 10+20+30 input tokens", result.Usage, err)
	}
}

func TestStreamingToolUseWithSplitJSON(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		sse(w, join([]string{messageStart("msg_tool", 40)},
			textBlock(0, "Looking it up."),
			toolBlock(1, "toolu_01", "lookup_entity", `{"entity_`, `id": "ent-7",`, ` "limit": 3}`),
			messageEnd("tool_use", 30))...)
	})
	result, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest())
	if err != nil {
		t.Fatal(err)
	}
	if result.StopReason != gateway.StopToolUse || len(result.Blocks) != 2 {
		t.Fatalf("result = %+v", result)
	}
	call := result.Blocks[1]
	var args map[string]any
	if call.Kind != gateway.BlockToolUse || call.ID != "toolu_01" || call.Name != "lookup_entity" ||
		json.Unmarshal(call.Arguments, &args) != nil || args["entity_id"] != "ent-7" || args["limit"] != float64(3) {
		t.Errorf("tool call = %+v (%s)", call, call.Arguments)
	}
}

func TestToolUseWithoutArgumentsGetsAnEmptyObject(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		sse(w, join([]string{messageStart("m", 1)}, toolBlock(0, "toolu_02", "lookup_entity"), messageEnd("tool_use", 2))...)
	})
	result, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest())
	if err != nil || len(result.Blocks) != 1 || string(result.Blocks[0].Arguments) != "{}" {
		t.Errorf("result = %+v, %v", result, err)
	}
}

func TestThinkingBlocksAreCarriedBackUnchanged(t *testing.T) {
	var turn int
	server := serve(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		turn = n
		if n == 0 {
			sse(w, join([]string{messageStart("msg_think", 40)}, thinkingBlock(0),
				[]string{blockStart(1, `{"type":"redacted_thinking","data":"EmwKAhgBEgy3va3pzix/LafPsn4aDFIT2Xlxh0L5L8rLVyIwxtE3rAFBa8cr3qpP"}`), blockStop(1)},
				textBlock(2, "I will look it up."),
				toolBlock(3, "toolu_01", "lookup_entity", `{"entity_id":"ent-7"}`),
				messageEnd("tool_use", 50))...)
			return
		}
		sse(w, textStream("msg_done", "Ent-7 is a host.")...)
	})
	p := newProvider(t, server.URL)
	req := simpleRequest()
	first, err := p.GenerateTurn(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []gateway.BlockKind
	var state json.RawMessage
	for _, b := range first.Blocks {
		kinds = append(kinds, b.Kind)
		if b.Kind == gateway.BlockProviderState {
			state = b.State
		}
	}
	if !reflect.DeepEqual(kinds, []gateway.BlockKind{gateway.BlockProviderState, gateway.BlockText, gateway.BlockToolUse}) {
		t.Fatalf("block kinds = %v", kinds)
	}

	// Second turn: replay the assistant blocks exactly as the first turn
	// returned them, and answer the tool call.
	req.Messages = append(req.Messages,
		gateway.Message{Role: gateway.RoleAssistant, Blocks: first.Blocks},
		gateway.Message{Role: gateway.RoleTool, Blocks: []gateway.Block{{Kind: gateway.BlockToolResult, ToolUseID: "toolu_01", Text: "ent-7: host WS-04"}}},
	)
	if _, err := p.GenerateTurn(context.Background(), req); err != nil || turn != 1 {
		t.Fatalf("second turn: %v (turn %d)", err, turn)
	}
	body := decode(t, server.all()[1].body)
	messages := body["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("messages = %v", messages)
	}
	assistant := messages[1].(map[string]any)["content"].([]any)
	if len(assistant) != 4 {
		t.Fatalf("assistant content = %v", assistant)
	}
	order := []string{"thinking", "redacted_thinking", "text", "tool_use"}
	for i, want := range order {
		if got := assistant[i].(map[string]any)["type"]; got != want {
			t.Errorf("assistant block %d type = %v, want %v (order must be kept)", i, got, want)
		}
	}
	think := assistant[0].(map[string]any)
	if think["signature"] != thinkingSignature || think["thinking"] != "The user wants the entity. I will look it up." {
		t.Errorf("thinking block changed: %v", think)
	}
	if assistant[1].(map[string]any)["data"] != "EmwKAhgBEgy3va3pzix/LafPsn4aDFIT2Xlxh0L5L8rLVyIwxtE3rAFBa8cr3qpP" {
		t.Errorf("redacted thinking changed: %v", assistant[1])
	}
	// The tool call came back from the state too, with its original input.
	if tu := assistant[3].(map[string]any); tu["id"] != "toolu_01" || !reflect.DeepEqual(tu["input"], map[string]any{"entity_id": "ent-7"}) {
		t.Errorf("tool_use = %v", tu)
	}
	// The tool result is a user message with the result first.
	last := messages[2].(map[string]any)
	if last["role"] != "user" || last["content"].([]any)[0].(map[string]any)["type"] != "tool_result" {
		t.Errorf("last message = %v", last)
	}
	// The state is what the server returned, byte for byte.
	var raw struct {
		Adapter string            `json:"adapter"`
		Content []json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(state, &raw); err != nil || raw.Adapter == "" || len(raw.Content) != 4 {
		t.Errorf("state = %s (%v)", state, err)
	}
}

func TestStateMustMatchTheToolCalls(t *testing.T) {
	server := serve(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		sse(w, join([]string{messageStart("m", 1)}, thinkingBlock(0), toolBlock(1, "toolu_01", "lookup_entity", `{"entity_id":"ent-7"}`), messageEnd("tool_use", 2))...)
	})
	p := newProvider(t, server.URL)
	req := simpleRequest()
	first, err := p.GenerateTurn(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	tamper := func(change func(blocks []gateway.Block)) error {
		blocks := append([]gateway.Block(nil), first.Blocks...)
		change(blocks)
		r := req
		r.Messages = append(append([]gateway.Message(nil), req.Messages...),
			gateway.Message{Role: gateway.RoleAssistant, Blocks: blocks},
			gateway.Message{Role: gateway.RoleTool, Blocks: []gateway.Block{{Kind: gateway.BlockToolResult, ToolUseID: "toolu_01", Text: "x"}}})
		_, err := p.GenerateTurn(context.Background(), r)
		return err
	}
	before := len(server.all())
	err = tamper(func(blocks []gateway.Block) {
		for i := range blocks {
			if blocks[i].Kind == gateway.BlockToolUse {
				blocks[i].Arguments = json.RawMessage(`{"entity_id":"ent-9"}`)
			}
		}
	})
	if !errors.Is(err, gateway.ErrBadRequest{}) {
		t.Errorf("replay with changed arguments: %v, want ErrBadRequest", err)
	}
	err = tamper(func(blocks []gateway.Block) { blocks[1].ID = "toolu_99" })
	if !errors.Is(err, gateway.ErrBadRequest{}) {
		t.Errorf("replay with changed call id: %v, want ErrBadRequest", err)
	}
	if len(server.all()) != before {
		t.Error("a mismatched replay reached the provider")
	}
	// State from another adapter is ignored: the turn is built from the blocks.
	err = tamper(func(blocks []gateway.Block) {
		blocks[0] = gateway.Block{Kind: gateway.BlockProviderState, State: json.RawMessage(`{"adapter":"someone-else","content":[{"type":"thinking","thinking":"x","signature":"y"}]}`)}
	})
	if err != nil {
		t.Errorf("foreign state: %v", err)
	}
	last := decode(t, server.all()[len(server.all())-1].body)["messages"].([]any)[1].(map[string]any)["content"].([]any)
	if len(last) != 1 || last[0].(map[string]any)["type"] != "tool_use" {
		t.Errorf("foreign state was not ignored: %v", last)
	}
}

func TestStateWithUnexpectedBlockTypesIsRefused(t *testing.T) {
	server := serve(t, func(int, http.ResponseWriter, *http.Request) { t.Error("request reached the provider") })
	p := newProvider(t, server.URL)
	req := simpleRequest()
	req.Messages = append(req.Messages,
		gateway.Message{Role: gateway.RoleAssistant, Blocks: []gateway.Block{{Kind: gateway.BlockProviderState,
			State: json.RawMessage(`{"adapter":"` + stateTag + `","content":[{"type":"server_tool_use","id":"x","name":"web_search","input":{}}]}`)}}},
		gateway.Message{Role: gateway.RoleUser, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "go on"}}})
	if _, err := p.GenerateTurn(context.Background(), req); !errors.Is(err, gateway.ErrBadRequest{}) {
		t.Errorf("error = %v, want ErrBadRequest", err)
	}
}

func TestRefusalMapsToRefused(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		sse(w, join([]string{messageStart("msg_ref", 20)},
			textBlock(0, "I can't help with that."),
			toolBlock(1, "toolu_x", "lookup_entity", `{"entity_id":"ent-1"}`),
			messageEnd("refusal", 4))...)
	})
	result, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest())
	if err != nil {
		t.Fatal(err)
	}
	if result.StopReason != gateway.StopRefused {
		t.Errorf("stop reason = %q", result.StopReason)
	}
	for _, b := range result.Blocks {
		if b.Kind == gateway.BlockToolUse {
			t.Error("a refusal returned a tool call")
		}
	}
}

func TestMaxTokensDropsToolCalls(t *testing.T) {
	// A turn that ran out of tokens may hold a cut-off tool call. The SDK would
	// turn its broken input into {}. No tool call may leave such a turn.
	for name, stream := range map[string][]string{
		"complete call then text": join([]string{messageStart("m", 1)}, toolBlock(0, "t1", "lookup_entity", `{"entity_id":"ent-1"}`),
			[]string{blockStart(1, `{"type":"text","text":""}`), blockDelta(1, `{"type":"text_delta","text":"and"}`)},
			messageEnd("max_tokens", 9)),
		"cut call": join([]string{messageStart("m", 1)}, textBlock(0, "Starting."),
			[]string{blockStart(1, `{"type":"tool_use","id":"t2","name":"lookup_entity","input":{}}`),
				blockDelta(1, `{"type":"input_json_delta","partial_json":"{\"entity_id\": \"ent"}`)},
			messageEnd("max_tokens", 9)),
	} {
		t.Run(name, func(t *testing.T) {
			server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, stream...) })
			result, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest())
			if err != nil {
				t.Fatal(err)
			}
			if result.StopReason != gateway.StopMaxTokens {
				t.Errorf("stop reason = %q", result.StopReason)
			}
			for _, b := range result.Blocks {
				if b.Kind == gateway.BlockToolUse {
					t.Errorf("a max_tokens turn returned a tool call: %+v", b)
				}
			}
		})
	}
}

func TestStreamCutMidWayIsAnError(t *testing.T) {
	for name, events := range map[string][]string{
		"inside text":      join([]string{messageStart("m", 1)}, []string{blockStart(0, `{"type":"text","text":""}`), blockDelta(0, `{"type":"text_delta","text":"half an ans"}`)}),
		"between blocks":   join([]string{messageStart("m", 1)}, textBlock(0, "whole block")),
		"before any event": nil,
		"after last delta": join([]string{messageStart("m", 1)}, textBlock(0, "x"), messageEnd("end_turn", 3)[:1]),
	} {
		t.Run(name, func(t *testing.T) {
			server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, events...) })
			result, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest())
			if !errors.Is(err, gateway.ErrUnavailable{}) {
				t.Errorf("error = %v, want ErrUnavailable", err)
			}
			if len(result.Blocks) != 0 {
				t.Errorf("a cut stream returned blocks: %+v", result)
			}
		})
	}
}

func TestConnectionDroppedMidBody(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", "100000") // promise more than we send
		w.WriteHeader(200)
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\"")
	})
	_, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest())
	if !errors.Is(err, gateway.ErrUnavailable{}) {
		t.Errorf("error = %v, want ErrUnavailable", err)
	}
}

func TestMidStreamErrorEvents(t *testing.T) {
	for _, test := range []struct {
		kind string
		want error
	}{
		{"overloaded_error", gateway.ErrUnavailable{}},
		{"api_error", gateway.ErrUnavailable{}},
		{"rate_limit_error", gateway.ErrRateLimited{}},
		{"authentication_error", gateway.ErrAuth{}},
		{"invalid_request_error", gateway.ErrBadRequest{}},
	} {
		t.Run(test.kind, func(t *testing.T) {
			server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
				sse(w, messageStart("m", 1), ev("error", fmt.Sprintf(`{"type":"error","error":{"type":%q,"message":"stop here %s"}}`, test.kind, testKey)))
			})
			_, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest())
			if !errors.Is(err, test.want) {
				t.Errorf("error = %T %v, want %T", err, err, test.want)
			}
			if err != nil && strings.Contains(err.Error(), testKey) {
				t.Errorf("error repeats the credential: %v", err)
			}
		})
	}
}

func TestUnusableStopReasons(t *testing.T) {
	for _, reason := range []string{"pause_turn", "something_new", ""} {
		t.Run(reason, func(t *testing.T) {
			server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
				sse(w, join([]string{messageStart("m", 1)}, textBlock(0, "x"), messageEnd(reason, 3))...)
			})
			if _, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest()); !errors.Is(err, gateway.ErrBadResponse{}) {
				t.Errorf("stop reason %q: error = %v, want ErrBadResponse", reason, err)
			}
		})
	}
}

func TestToolUseStopWithoutAToolCallIsUnusable(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		sse(w, join([]string{messageStart("m", 1)}, textBlock(0, "x"), messageEnd("tool_use", 3))...)
	})
	if _, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest()); !errors.Is(err, gateway.ErrBadResponse{}) {
		t.Errorf("error = %v, want ErrBadResponse", err)
	}
}

func TestUnknownContentBlockIsUnusable(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		sse(w, join([]string{messageStart("m", 1)},
			[]string{blockStart(0, `{"type":"server_tool_use","id":"s1","name":"web_search","input":{}}`), blockStop(0)},
			messageEnd("end_turn", 3))...)
	})
	if _, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest()); !errors.Is(err, gateway.ErrBadResponse{}) {
		t.Errorf("error = %v, want ErrBadResponse", err)
	}
}

func TestRequestContract(t *testing.T) {
	server := serve(t, func(int, http.ResponseWriter, *http.Request) { t.Error("request reached the provider") })
	p := newProvider(t, server.URL)
	user := gateway.Message{Role: gateway.RoleUser, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "hi"}}}
	assistant := gateway.Message{Role: gateway.RoleAssistant, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "partial answer"}}}
	for name, messages := range map[string][]gateway.Message{
		"assistant first":                  {assistant, user},
		"ends with an assistant (prefill)": {user, assistant},
		"blank text only":                  {{Role: gateway.RoleUser, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "  "}}}},
	} {
		req := simpleRequest()
		req.Messages = messages
		if _, err := p.GenerateTurn(context.Background(), req); !errors.Is(err, gateway.ErrBadRequest{}) {
			t.Errorf("%s: error = %v, want ErrBadRequest", name, err)
		}
	}
	bad := simpleRequest()
	bad.Tools[0].Schema = json.RawMessage(`{"type":"array"}`)
	if _, err := p.GenerateTurn(context.Background(), bad); !errors.Is(err, gateway.ErrBadRequest{}) {
		t.Errorf("array schema: error = %v, want ErrBadRequest", err)
	}
}

func TestToolResultsAreMergedIntoOneUserMessage(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, textStream("m", "done")...) })
	req := simpleRequest()
	req.Messages = []gateway.Message{
		{Role: gateway.RoleUser, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "look up both"}}},
		{Role: gateway.RoleAssistant, Blocks: []gateway.Block{
			{Kind: gateway.BlockToolUse, ID: "c1", Name: "lookup_entity", Arguments: json.RawMessage(`{"entity_id":"ent-1"}`)},
			{Kind: gateway.BlockToolUse, ID: "c2", Name: "lookup_entity", Arguments: json.RawMessage(`{"entity_id":"ent-2"}`)},
		}},
		{Role: gateway.RoleTool, Blocks: []gateway.Block{{Kind: gateway.BlockToolResult, ToolUseID: "c1", Result: json.RawMessage(`{"name":"WS-01"}`)}}},
		{Role: gateway.RoleTool, Blocks: []gateway.Block{{Kind: gateway.BlockToolResult, ToolUseID: "c2", Text: "WS-02", Result: json.RawMessage(`{"os":"win"}`)}}},
		{Role: gateway.RoleUser, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "summarise"}}},
	}
	if _, err := newProvider(t, server.URL).GenerateTurn(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	messages := decode(t, server.all()[0].body)["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("%d messages, want user/assistant/user: %v", len(messages), messages)
	}
	content := messages[2].(map[string]any)["content"].([]any)
	var types []string
	for _, c := range content {
		types = append(types, c.(map[string]any)["type"].(string))
	}
	if !reflect.DeepEqual(types, []string{"tool_result", "tool_result", "text"}) {
		t.Errorf("user content types = %v, want tool results first", types)
	}
	first := content[0].(map[string]any)
	if first["tool_use_id"] != "c1" {
		t.Errorf("first tool result = %v", first)
	}
	if got := content[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]; got != `{"name":"WS-01"}` {
		t.Errorf("result JSON sent as %v", got)
	}
	if got := content[1].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]; got != "WS-02\n"+`{"os":"win"}` {
		t.Errorf("text and result sent as %q", got)
	}
}

func TestSecretsNameAndConfiguration(t *testing.T) {
	p := newProvider(t, "http://127.0.0.1:1")
	if p.Name() != "anthropic" || !reflect.DeepEqual(p.Secrets(), []string{testKey}) {
		t.Errorf("Name() = %q, Secrets() = %v", p.Name(), p.Secrets())
	}
	var _ gateway.Provider = p
	var _ gateway.SecretHolder = p

	// Bad configuration fails without echoing paths, URLs, or credentials.
	for name, cfg := range map[string]Config{
		"no file":         {BaseURL: "https://api.anthropic.com"},
		"missing file":    {CredentialFile: filepath.Join(t.TempDir(), "gone.key")},
		"http remote":     {CredentialFile: writeKey(t, testKey), BaseURL: "http://api.example.net"},
		"userinfo":        {CredentialFile: writeKey(t, testKey), BaseURL: "https://user:" + testKey + "@example.com"},
		"query":           {CredentialFile: writeKey(t, testKey), BaseURL: "https://example.com/?key=" + testKey},
		"model with junk": {CredentialFile: writeKey(t, testKey), Model: "x\ny"},
	} {
		_, err := New(cfg)
		if err == nil {
			t.Errorf("%s: New() succeeded", name)
			continue
		}
		if strings.Contains(err.Error(), testKey) || (cfg.CredentialFile != "" && strings.Contains(err.Error(), cfg.CredentialFile)) {
			t.Errorf("%s: error leaks: %v", name, err)
		}
	}
	// The default base URL is the provider's own host, over https.
	if _, err := New(Config{CredentialFile: writeKey(t, testKey)}); err != nil {
		t.Errorf("default configuration: %v", err)
	}
}

func TestProbeUsesTheFreeModelsCall(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"type":"model","id":"claude-opus-5-5","display_name":"Claude Opus 5.5","created_at":"2026-01-01T00:00:00Z"}`)
	})
	p := newProvider(t, server.URL)
	if err := p.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := server.all()[0]
	if r.method != http.MethodGet || r.path != "/v1/models/claude-opus-5-5" || len(r.body) != 0 || r.header.Get("X-Api-Key") != testKey {
		t.Errorf("probe request = %s %s body %q", r.method, r.path, r.body)
	}
}

func TestDeadlineAndCancellation(t *testing.T) {
	release := make(chan struct{})
	server := serve(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer close(release)
	p := newProvider(t, server.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := p.GenerateTurn(ctx, simpleRequest())
	if !errors.Is(err, gateway.ErrTimeout{}) && !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("deadline: error = %v", err)
	}
	if time.Since(started) > 3*time.Second {
		t.Errorf("the call outlived its deadline by %v", time.Since(started))
	}

	ctx, cancel = context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	if _, err := p.GenerateTurn(ctx, simpleRequest()); !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: error = %v, want context.Canceled", err)
	}
}

func TestFallbackTimeoutWhenTheCallerSetsNone(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	p := newProvider(t, server.URL, func(c *Config) { c.Timeout = 150 * time.Millisecond })
	started := time.Now()
	_, err := p.GenerateTurn(context.Background(), simpleRequest())
	if !errors.Is(err, gateway.ErrTimeout{}) || time.Since(started) > 3*time.Second {
		t.Errorf("error = %v after %v, want a timeout from the fallback", err, time.Since(started))
	}
}

func TestResponseSizeCap(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		sse(w, join([]string{messageStart("m", 1)}, textBlock(0, strings.Repeat("a", 5000)), messageEnd("end_turn", 3))...)
	})
	p := newProvider(t, server.URL, func(c *Config) { c.MaxResponseBytes = 1000 })
	if _, err := p.GenerateTurn(context.Background(), simpleRequest()); !errors.Is(err, gateway.ErrBadResponse{}) {
		t.Errorf("error = %v, want ErrBadResponse", err)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	var targetRequests int
	target := serve(t, func(int, http.ResponseWriter, *http.Request) { targetRequests++ })
	redirector := serve(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/v1/messages", http.StatusTemporaryRedirect)
	})
	_, err := newProvider(t, redirector.URL).GenerateTurn(context.Background(), simpleRequest())
	if err == nil || len(target.all()) != 0 {
		t.Errorf("error = %v, redirect target saw %d requests", err, len(target.all()))
	}
}

func TestSecretNeverAppearsInLogsErrorsOrBodies(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)

	server := serve(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		switch n % 3 {
		case 0:
			w.WriteHeader(401)
			fmt.Fprintf(w, `{"type":"error","error":{"type":"authentication_error","message":"bad key %s"}}`, testKey)
		case 1:
			sse(w, messageStart("m", 1), ev("error", fmt.Sprintf(`{"type":"error","error":{"type":"api_error","message":"%s"}}`, testKey)))
		default:
			sse(w, textStream("m", "fine")...)
		}
	})
	p := newProvider(t, server.URL)
	var texts []string
	for range 6 {
		_, err := p.GenerateTurn(context.Background(), simpleRequest())
		if err != nil {
			texts = append(texts, err.Error())
		}
		if err := p.Probe(context.Background()); err != nil {
			texts = append(texts, err.Error())
		}
	}
	if len(texts) == 0 {
		t.Fatal("no errors were produced")
	}
	texts = append(texts, logs.String())
	for _, text := range texts {
		if strings.Contains(text, testKey) || strings.Contains(text, "FIXTURE") {
			t.Errorf("the credential appears in %q", text)
		}
	}
	for _, r := range server.all() {
		if bytes.Contains(r.body, []byte(testKey)) {
			t.Error("the credential is in an outgoing body")
		}
		for name, values := range r.header {
			for _, v := range values {
				if strings.Contains(v, testKey) && name != "X-Api-Key" {
					t.Errorf("the credential is in header %s", name)
				}
			}
		}
	}
}

func TestPassesThroughCredentialShapedEvidence(t *testing.T) {
	// Evidence text that looks like a credential goes to the model unchanged, and
	// model text that looks like one comes back unchanged. Only the configured
	// credential is the adapter's concern, and it never reaches the body.
	shaped := "found AKIAIOSFODNN7EXAMPLE and sk-live-abcdefghijkl and Bearer abc.def.ghi in the registry"
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, textStream("m", "quoted: "+shaped)...) })
	req := simpleRequest()
	req.Messages[0].Blocks[0].Text = shaped
	result, err := newProvider(t, server.URL).GenerateTurn(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(server.all()[0].body, []byte("AKIAIOSFODNN7EXAMPLE")) || result.Blocks[0].Text != "quoted: "+shaped {
		t.Errorf("credential-shaped evidence was altered: %q", result.Blocks[0].Text)
	}
}
