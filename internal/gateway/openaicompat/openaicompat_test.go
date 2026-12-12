package openaicompat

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
const testKey = "sk-proj-test-0123456789abcdefghijklmnop-FIXTURE"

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

func writeKey(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "provider.key")
	if err := os.WriteFile(path, []byte(testKey+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newProvider(t *testing.T, baseURL string, tweak ...func(*Config)) *Provider {
	t.Helper()
	cfg := Config{CredentialFile: writeKey(t), BaseURL: baseURL + "/v1", Model: "test-model-7b"}
	for _, f := range tweak {
		f(&cfg)
	}
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func reply(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, body)
}

// completion builds a chat completions response in the wire format.
func completion(finish, message string, usage string) string {
	if usage != "" {
		usage = `,"usage":` + usage
	}
	return fmt.Sprintf(`{"id":"chatcmpl-abc123","object":"chat.completion","created":1760000000,"model":"test-model-7b","choices":[{"index":0,"message":%s,"finish_reason":%s}]%s}`, message, finish, usage)
}

func textMessage(text string) string {
	data, _ := json.Marshal(map[string]any{"role": "assistant", "content": text})
	return string(data)
}

func toolMessage(calls ...string) string {
	return `{"role":"assistant","content":null,"tool_calls":[` + strings.Join(calls, ",") + `]}`
}

func call(id, name, arguments string) string {
	return fmt.Sprintf(`{"id":%q,"type":"function","function":{"name":%q,"arguments":%s}}`, id, name, quote(arguments))
}

func quote(s string) string {
	data, _ := json.Marshal(s)
	return string(data)
}

var lookupSchema = json.RawMessage(`{"type":"object","properties":{"entity_id":{"type":"string"}},"required":["entity_id"],"additionalProperties":false}`)

func simpleRequest() gateway.TurnRequest {
	return gateway.TurnRequest{
		System:          "You are a careful analyst.",
		Messages:        []gateway.Message{{Role: gateway.RoleUser, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "What is ent-7?"}}}},
		Tools:           []gateway.Tool{{Name: "lookup_entity", Description: "Look up one entity.", Schema: lookupSchema}},
		MaxOutputTokens: 1024,
		Effort:          gateway.EffortHigh,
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

func generate(t *testing.T, body string, tweak ...func(*Config)) (gateway.TurnResult, error) {
	t.Helper()
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { reply(w, body) })
	return newProvider(t, server.URL, tweak...).GenerateTurn(context.Background(), simpleRequest())
}

func TestRequestShape(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		reply(w, completion(`"stop"`, textMessage("ok"), `{"prompt_tokens":5,"completion_tokens":2}`))
	})
	if _, err := newProvider(t, server.URL).GenerateTurn(context.Background(), simpleRequest()); err != nil {
		t.Fatal(err)
	}
	r := server.all()[0]
	if r.method != http.MethodPost || r.path != "/v1/chat/completions" {
		t.Errorf("request = %s %s", r.method, r.path)
	}
	if r.header.Get("Authorization") != "Bearer "+testKey || r.header.Get("Content-Type") != "application/json" {
		t.Errorf("headers = %v", r.header)
	}
	body := decode(t, r.body)
	if body["model"] != "test-model-7b" || body["max_tokens"] != float64(1024) || body["tool_choice"] != "auto" {
		t.Errorf("model/max_tokens/tool_choice = %v/%v/%v", body["model"], body["max_tokens"], body["tool_choice"])
	}
	if stream, ok := body["stream"]; ok && stream != false {
		t.Errorf("stream = %v", stream)
	}
	for _, forbidden := range []string{"temperature", "top_p", "top_k", "stop", "seed", "reasoning_effort", "max_completion_tokens", "n"} {
		if _, ok := body[forbidden]; ok {
			t.Errorf("body has %q", forbidden)
		}
	}
	messages := body["messages"].([]any)
	if len(messages) != 2 || messages[0].(map[string]any)["role"] != "system" || messages[0].(map[string]any)["content"] != "You are a careful analyst." ||
		messages[1].(map[string]any)["role"] != "user" || messages[1].(map[string]any)["content"] != "What is ent-7?" {
		t.Errorf("messages = %v", messages)
	}
	tool := body["tools"].([]any)[0].(map[string]any)
	fn := tool["function"].(map[string]any)
	var wantSchema map[string]any
	_ = json.Unmarshal(lookupSchema, &wantSchema)
	if tool["type"] != "function" || fn["name"] != "lookup_entity" || fn["description"] != "Look up one entity." || !reflect.DeepEqual(fn["parameters"], wantSchema) {
		t.Errorf("tool = %v", tool)
	}
	if _, ok := fn["strict"]; ok {
		t.Error("strict is not sent: many compatible servers reject it")
	}
	if bytes.Contains(r.body, []byte(testKey)) {
		t.Error("the credential is in the request body")
	}
}

func TestMaxTokensFieldIsConfigurable(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		reply(w, completion(`"stop"`, textMessage("ok"), ""))
	})
	p := newProvider(t, server.URL, func(c *Config) { c.MaxTokensField = "max_completion_tokens" })
	if _, err := p.GenerateTurn(context.Background(), simpleRequest()); err != nil {
		t.Fatal(err)
	}
	body := decode(t, server.all()[0].body)
	if body["max_completion_tokens"] != float64(1024) {
		t.Errorf("body = %v", body)
	}
	if _, ok := body["max_tokens"]; ok {
		t.Error("both token fields were sent")
	}
	if _, err := New(Config{BaseURL: server.URL, Model: "m", MaxTokensField: "max_tokenz"}); err == nil {
		t.Error("an unknown token field name was accepted")
	}
}

func TestNoToolsMeansNoToolFields(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		reply(w, completion(`"stop"`, textMessage("ok"), ""))
	})
	req := simpleRequest()
	req.Tools = nil
	if _, err := newProvider(t, server.URL).GenerateTurn(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	body := decode(t, server.all()[0].body)
	if _, ok := body["tools"]; ok {
		t.Error("tools sent without tools")
	}
	if _, ok := body["tool_choice"]; ok {
		t.Error("tool_choice sent without tools")
	}
}

func TestKeylessServer(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		reply(w, completion(`"stop"`, textMessage("ok"), ""))
	})
	p, err := New(Config{BaseURL: server.URL + "/v1", Model: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.GenerateTurn(context.Background(), simpleRequest()); err != nil {
		t.Fatal(err)
	}
	if got := server.all()[0].header.Get("Authorization"); got != "" {
		t.Errorf("Authorization = %q for a keyless server", got)
	}
	if len(p.Secrets()) != 0 {
		t.Errorf("Secrets() = %v", p.Secrets())
	}
}

func TestHistoryIsTranslated(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		reply(w, completion(`"stop"`, textMessage("done"), ""))
	})
	req := simpleRequest()
	req.Messages = []gateway.Message{
		{Role: gateway.RoleUser, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "look up both"}, {Kind: gateway.BlockText, Text: "carefully"}}},
		{Role: gateway.RoleAssistant, Blocks: []gateway.Block{
			{Kind: gateway.BlockProviderState, State: json.RawMessage(`{"adapter":"other","content":[]}`)},
			{Kind: gateway.BlockText, Text: "On it."},
			{Kind: gateway.BlockToolUse, ID: "c1", Name: "lookup_entity", Arguments: json.RawMessage(`{"entity_id":"ent-1"}`)},
			{Kind: gateway.BlockToolUse, ID: "c2", Name: "lookup_entity", Arguments: json.RawMessage(`{"entity_id":"ent-2"}`)},
		}},
		{Role: gateway.RoleTool, Blocks: []gateway.Block{
			{Kind: gateway.BlockToolResult, ToolUseID: "c1", Result: json.RawMessage(`{"name": "WS-01"}`)},
			{Kind: gateway.BlockToolResult, ToolUseID: "c2", Text: "WS-02"},
		}},
		{Role: gateway.RoleAssistant, Blocks: []gateway.Block{{Kind: gateway.BlockToolUse, ID: "c3", Name: "lookup_entity", Arguments: json.RawMessage(`{"entity_id":"ent-3"}`)}}},
		{Role: gateway.RoleTool, Blocks: []gateway.Block{{Kind: gateway.BlockToolResult, ToolUseID: "c3"}}},
	}
	if _, err := newProvider(t, server.URL).GenerateTurn(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	messages := decode(t, server.all()[0].body)["messages"].([]any)
	m := func(i int) map[string]any { return messages[i].(map[string]any) }
	if len(messages) != 7 {
		t.Fatalf("%d messages: %v", len(messages), messages)
	}
	if m(1)["content"] != "look up both\ncarefully" {
		t.Errorf("user text = %v", m(1)["content"])
	}
	calls := m(2)["tool_calls"].([]any)
	first := calls[0].(map[string]any)
	if m(2)["role"] != "assistant" || m(2)["content"] != "On it." || len(calls) != 2 || first["id"] != "c1" || first["type"] != "function" {
		t.Errorf("assistant = %v", m(2))
	}
	// Arguments travel as a JSON string, as the format requires.
	if args, ok := first["function"].(map[string]any)["arguments"].(string); !ok || args != `{"entity_id":"ent-1"}` {
		t.Errorf("arguments = %#v", first["function"])
	}
	if m(3)["role"] != "tool" || m(3)["tool_call_id"] != "c1" || m(3)["content"] != `{"name":"WS-01"}` {
		t.Errorf("first tool message = %v", m(3))
	}
	if m(4)["role"] != "tool" || m(4)["tool_call_id"] != "c2" || m(4)["content"] != "WS-02" {
		t.Errorf("second tool message = %v", m(4))
	}
	if content, present := m(5)["content"]; !present || content != nil {
		t.Errorf("a tool-call-only assistant message should have content null: %v", m(5))
	}
	if m(6)["role"] != "tool" || m(6)["content"] != "" {
		t.Errorf("an empty tool result must still be a string: %v", m(6))
	}
}

func TestTextResponse(t *testing.T) {
	result, err := generate(t, completion(`"stop"`, textMessage("Ent-7 is a host."), `{"prompt_tokens":25,"completion_tokens":12,"total_tokens":37}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.StopReason != gateway.StopEnd || result.ProviderRequestID != "chatcmpl-abc123" ||
		result.Usage != (gateway.Usage{InputTokens: 25, OutputTokens: 12}) ||
		len(result.Blocks) != 1 || result.Blocks[0].Kind != gateway.BlockText || result.Blocks[0].Text != "Ent-7 is a host." {
		t.Errorf("result = %+v", result)
	}
}

func TestServersThatOmitUsageOrSendUnusualContent(t *testing.T) {
	for name, test := range map[string]struct {
		body     string
		wantText string
		wantErr  bool
	}{
		"no usage":          {completion(`"stop"`, textMessage("hello"), ""), "hello", false},
		"empty usage":       {completion(`"stop"`, textMessage("hello"), `{}`), "hello", false},
		"null usage":        {completion(`"stop"`, textMessage("hello"), `null`), "hello", false},
		"parts array":       {completion(`"stop"`, `{"role":"assistant","content":[{"type":"text","text":"he"},{"type":"text","text":"llo"}]}`, ""), "hello", false},
		"missing role":      {completion(`"stop"`, `{"content":"hello"}`, ""), "hello", false},
		"reasoning ignored": {completion(`"stop"`, `{"role":"assistant","content":"hello","reasoning_content":"secret thoughts"}`, ""), "hello", false},
		"empty content":     {completion(`"stop"`, `{"role":"assistant","content":""}`, ""), "", false},
		"object content":    {completion(`"stop"`, `{"role":"assistant","content":{"a":1}}`, ""), "", true},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := generate(t, test.body)
			if (err != nil) != test.wantErr {
				t.Fatalf("error = %v, want error %v", err, test.wantErr)
			}
			if err != nil {
				if !errors.Is(err, gateway.ErrBadResponse{}) {
					t.Errorf("error = %v, want ErrBadResponse", err)
				}
				return
			}
			var got string
			for _, b := range result.Blocks {
				got += b.Text
			}
			if got != test.wantText || result.Usage != (gateway.Usage{}) {
				t.Errorf("text = %q, usage = %+v", got, result.Usage)
			}
		})
	}
}

func TestToolCalls(t *testing.T) {
	result, err := generate(t, completion(`"tool_calls"`, toolMessage(
		call("call_aaa", "lookup_entity", `{"entity_id": "ent-7"}`),
		call("call_bbb", "lookup_entity", ``),
	), `{"prompt_tokens":40,"completion_tokens":30}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.StopReason != gateway.StopToolUse || len(result.Blocks) != 2 {
		t.Fatalf("result = %+v", result)
	}
	first, second := result.Blocks[0], result.Blocks[1]
	var args map[string]any
	if first.Kind != gateway.BlockToolUse || first.ID != "call_aaa" || first.Name != "lookup_entity" ||
		json.Unmarshal(first.Arguments, &args) != nil || args["entity_id"] != "ent-7" {
		t.Errorf("first call = %+v", first)
	}
	if second.ID != "call_bbb" || string(second.Arguments) != "{}" {
		t.Errorf("a call with empty arguments should get {}: %+v", second)
	}
}

func TestToolCallArgumentsAsAnObject(t *testing.T) {
	// Some servers send arguments as a JSON object, not a string.
	body := completion(`"tool_calls"`, `{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"lookup_entity","arguments":{"entity_id":"ent-7"}}}]}`, "")
	result, err := generate(t, body)
	if err != nil || len(result.Blocks) != 1 || string(result.Blocks[0].Arguments) != `{"entity_id":"ent-7"}` {
		t.Errorf("result = %+v, %v", result, err)
	}
}

func TestToolCallIDsAreMadeUniqueAndPresent(t *testing.T) {
	server := serve(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		reply(w, completion(`"tool_calls"`, toolMessage(
			call("", "lookup_entity", `{"entity_id":"a"}`),
			call("dup", "lookup_entity", `{"entity_id":"b"}`),
			call("dup", "lookup_entity", `{"entity_id":"c"}`),
			call("seen-before", "lookup_entity", `{"entity_id":"d"}`),
		), ""))
	})
	req := simpleRequest()
	req.Messages = append(req.Messages,
		gateway.Message{Role: gateway.RoleAssistant, Blocks: []gateway.Block{{Kind: gateway.BlockToolUse, ID: "seen-before", Name: "lookup_entity", Arguments: json.RawMessage(`{"entity_id":"x"}`)}}},
		gateway.Message{Role: gateway.RoleTool, Blocks: []gateway.Block{{Kind: gateway.BlockToolResult, ToolUseID: "seen-before", Text: "x"}}})
	result, err := newProvider(t, server.URL).GenerateTurn(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{"seen-before": true}
	for i, b := range result.Blocks {
		if b.ID == "" || seen[b.ID] {
			t.Errorf("call %d has id %q: ids must be present and unique across the conversation", i, b.ID)
		}
		seen[b.ID] = true
	}
	if result.Blocks[1].ID != "dup" {
		t.Errorf("a usable id was replaced: %q", result.Blocks[1].ID)
	}
	// The ids the loop sees are the ones that go back to the server.
	req.Messages = append(req.Messages,
		gateway.Message{Role: gateway.RoleAssistant, Blocks: result.Blocks},
		gateway.Message{Role: gateway.RoleTool, Blocks: []gateway.Block{{Kind: gateway.BlockToolResult, ToolUseID: result.Blocks[0].ID, Text: "r"}}})
	if _, err := newProvider(t, server.URL).GenerateTurn(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	last := decode(t, server.all()[1].body)["messages"].([]any)
	if got := last[len(last)-1].(map[string]any)["tool_call_id"]; got != result.Blocks[0].ID {
		t.Errorf("tool_call_id = %v, want %v", got, result.Blocks[0].ID)
	}
}

func TestMalformedToolArgumentsAreAnErrorNeverEmptyObject(t *testing.T) {
	for name, arguments := range map[string]string{
		"truncated":    `{"entity_id": "ent-7`,
		"array":        `["ent-7"]`,
		"string":       `"ent-7"`,
		"null":         `null`,
		"number":       `42`,
		"trailing":     `{"entity_id":"a"} {"x":1}`,
		"not json":     `entity_id=ent-7`,
		"single quote": `{'entity_id': 'ent-7'}`,
	} {
		t.Run(name, func(t *testing.T) {
			result, err := generate(t, completion(`"tool_calls"`, toolMessage(call("c1", "lookup_entity", arguments)), ""))
			if !errors.Is(err, gateway.ErrBadResponse{}) {
				t.Errorf("error = %v, want ErrBadResponse", err)
			}
			if len(result.Blocks) != 0 {
				t.Errorf("a malformed call produced blocks: %+v", result.Blocks)
			}
		})
	}
}

func TestToolCallsWithoutNameOrOfAnotherTypeAreUnusable(t *testing.T) {
	for name, message := range map[string]string{
		"no name":     `{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"arguments":"{}"}}]}`,
		"no function": `{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function"}]}`,
		"other type":  `{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"custom","function":{"name":"x","arguments":"{}"}}]}`,
	} {
		if _, err := generate(t, completion(`"tool_calls"`, message, "")); !errors.Is(err, gateway.ErrBadResponse{}) {
			t.Errorf("%s: error = %v, want ErrBadResponse", name, err)
		}
	}
}

func TestFinishReasonLengthDropsToolCalls(t *testing.T) {
	for name, message := range map[string]string{
		"valid call":     toolMessage(call("c1", "lookup_entity", `{"entity_id":"ent-7"}`)),
		"cut off call":   toolMessage(call("c1", "lookup_entity", `{"entity_id":"en`)),
		"text and calls": `{"role":"assistant","content":"Let me","tool_calls":[` + call("c1", "lookup_entity", `{"entity_id":"ent-7"}`) + `]}`,
	} {
		t.Run(name, func(t *testing.T) {
			result, err := generate(t, completion(`"length"`, message, `{"prompt_tokens":1,"completion_tokens":1024}`))
			if err != nil {
				t.Fatal(err)
			}
			if result.StopReason != gateway.StopMaxTokens {
				t.Errorf("stop reason = %q", result.StopReason)
			}
			for _, b := range result.Blocks {
				if b.Kind == gateway.BlockToolUse {
					t.Errorf("a length-limited turn returned a tool call: %+v", b)
				}
			}
		})
	}
}

func TestFinishReasonMapping(t *testing.T) {
	for _, test := range []struct {
		finish  string
		message string
		want    gateway.StopReason
		wantErr bool
	}{
		{`"stop"`, textMessage("x"), gateway.StopEnd, false},
		{`"length"`, textMessage("x"), gateway.StopMaxTokens, false},
		{`"content_filter"`, textMessage(""), gateway.StopFiltered, false},
		{`"tool_calls"`, toolMessage(call("c", "lookup_entity", `{}`)), gateway.StopToolUse, false},
		{`"function_call"`, toolMessage(call("c", "lookup_entity", `{}`)), gateway.StopToolUse, false},
		// A server that says "stop" but sends tool calls means a tool turn.
		{`"stop"`, toolMessage(call("c", "lookup_entity", `{}`)), gateway.StopToolUse, false},
		// A tool stop with no call, a missing reason, and an unknown reason are unusable.
		{`"tool_calls"`, textMessage("x"), "", true},
		{`null`, textMessage("x"), "", true},
		{`"something_new"`, textMessage("x"), "", true},
	} {
		result, err := generate(t, completion(test.finish, test.message, ""))
		if (err != nil) != test.wantErr || (err != nil && !errors.Is(err, gateway.ErrBadResponse{})) || result.StopReason != test.want {
			t.Errorf("finish %s: stop %q, error %v; want %q (error %v)", test.finish, result.StopReason, err, test.want, test.wantErr)
		}
	}
}

func TestRefusalField(t *testing.T) {
	result, err := generate(t, completion(`"stop"`, `{"role":"assistant","content":null,"refusal":"I can't help with that."}`, ""))
	if err != nil || result.StopReason != gateway.StopRefused {
		t.Fatalf("result = %+v, %v", result, err)
	}
	// A tool call in a refused turn is not returned.
	result, err = generate(t, completion(`"stop"`, `{"role":"assistant","content":null,"refusal":"no","tool_calls":[`+call("c1", "lookup_entity", `{}`)+`]}`, ""))
	hasCall := false
	for _, b := range result.Blocks {
		hasCall = hasCall || b.Kind == gateway.BlockToolUse
	}
	if err != nil || result.StopReason != gateway.StopRefused || hasCall {
		t.Errorf("refusal with a call = %+v, %v", result, err)
	}
}

func TestUnusableResponses(t *testing.T) {
	for name, body := range map[string]string{
		"no choices":     `{"id":"x","choices":[]}`,
		"not json":       `<html>gateway page</html>`,
		"empty":          ``,
		"error in 200":   `{"error":{"message":"model is loading ` + testKey + `","type":"server_error"}}`,
		"choice no body": `{"id":"x","choices":[{"index":0,"finish_reason":"stop"}]}`,
		"json array":     `[]`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := generate(t, body)
			if !errors.Is(err, gateway.ErrBadResponse{}) {
				t.Errorf("error = %v, want ErrBadResponse", err)
			}
			if err != nil && (strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "gateway page")) {
				t.Errorf("the error repeats the response: %v", err)
			}
		})
	}
}

func TestErrorMappingAndNoRetries(t *testing.T) {
	for _, test := range []struct {
		status int
		want   error
	}{
		{401, gateway.ErrAuth{}}, {403, gateway.ErrAuth{}},
		{400, gateway.ErrBadRequest{}}, {404, gateway.ErrBadRequest{}}, {422, gateway.ErrBadRequest{}},
		{429, gateway.ErrRateLimited{}},
		{500, gateway.ErrUnavailable{}}, {503, gateway.ErrUnavailable{}},
		{504, gateway.ErrTimeout{}},
	} {
		t.Run(fmt.Sprint(test.status), func(t *testing.T) {
			server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "42")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(test.status)
				fmt.Fprintf(w, `{"error":{"message":"Incorrect API key provided: %s. See docs.","type":"invalid_request_error","code":"invalid_api_key"}}`, testKey)
			})
			p := newProvider(t, server.URL)
			for name, run := range map[string]func() error{
				"turn":  func() error { _, err := p.GenerateTurn(context.Background(), simpleRequest()); return err },
				"probe": func() error { return p.Probe(context.Background()) },
			} {
				err := run()
				if !errors.Is(err, test.want) {
					t.Fatalf("%s: error = %T %v, want %T", name, err, err, test.want)
				}
				if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "sk-proj") {
					t.Errorf("%s: the error repeats the credential: %v", name, err)
				}
				var limited gateway.ErrRateLimited
				if test.status == 429 && (!errors.As(err, &limited) || limited.RetryAfter != 42*time.Second) {
					t.Errorf("%s: rate limit error = %+v", name, err)
				}
			}
			if n := len(server.all()); n != 2 {
				t.Errorf("%d upstream requests for two calls: the adapter must not retry", n)
			}
		})
	}
}

func TestProbe(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		reply(w, `{"object":"list","data":[{"id":"test-model-7b","object":"model"}]}`)
	})
	if err := newProvider(t, server.URL).Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := server.all()[0]
	if r.method != http.MethodGet || r.path != "/v1/models" || len(r.body) != 0 || r.header.Get("Authorization") != "Bearer "+testKey {
		t.Errorf("probe request = %s %s %q %v", r.method, r.path, r.body, r.header)
	}
}

func TestDeadlineCancellationAndFallback(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	p := newProvider(t, server.URL, func(c *Config) { c.Timeout = 150 * time.Millisecond })

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := p.GenerateTurn(ctx, simpleRequest()); !errors.Is(err, gateway.ErrTimeout{}) || time.Since(started) > 3*time.Second {
		t.Errorf("caller deadline: error = %v after %v", err, time.Since(started))
	}
	started = time.Now()
	if _, err := p.GenerateTurn(context.Background(), simpleRequest()); !errors.Is(err, gateway.ErrTimeout{}) || time.Since(started) > 3*time.Second {
		t.Errorf("fallback: error = %v after %v", err, time.Since(started))
	}
	ctx, cancel = context.WithCancel(context.Background())
	go func() { time.Sleep(80 * time.Millisecond); cancel() }()
	if _, err := p.GenerateTurn(ctx, simpleRequest()); !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: error = %v", err)
	}
}

func TestResponseSizeCap(t *testing.T) {
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		reply(w, completion(`"stop"`, textMessage(strings.Repeat("a", 5000)), ""))
	})
	p := newProvider(t, server.URL, func(c *Config) { c.MaxResponseBytes = 1000 })
	if _, err := p.GenerateTurn(context.Background(), simpleRequest()); !errors.Is(err, gateway.ErrBadResponse{}) {
		t.Errorf("error = %v, want ErrBadResponse", err)
	}
	// Chunked bodies of unknown length are capped too.
	chunked := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		for range 20 {
			_, _ = io.WriteString(w, strings.Repeat(" ", 500))
			w.(http.Flusher).Flush()
		}
	})
	p = newProvider(t, chunked.URL, func(c *Config) { c.MaxResponseBytes = 1000 })
	if _, err := p.GenerateTurn(context.Background(), simpleRequest()); !errors.Is(err, gateway.ErrBadResponse{}) {
		t.Errorf("chunked: error = %v, want ErrBadResponse", err)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	target := serve(t, func(int, http.ResponseWriter, *http.Request) {})
	redirector := serve(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/v1/chat/completions", http.StatusTemporaryRedirect)
	})
	if _, err := newProvider(t, redirector.URL).GenerateTurn(context.Background(), simpleRequest()); err == nil || len(target.all()) != 0 {
		t.Errorf("error = %v, redirect target saw %d requests", err, len(target.all()))
	}
}

func TestConfiguration(t *testing.T) {
	p := newProvider(t, "http://127.0.0.1:1")
	var _ gateway.Provider = p
	var _ gateway.SecretHolder = p
	if p.Name() != "openai_compatible" || !reflect.DeepEqual(p.Secrets(), []string{testKey}) {
		t.Errorf("Name() = %q, Secrets() = %v", p.Name(), p.Secrets())
	}
	key := writeKey(t)
	for name, cfg := range map[string]Config{
		"no base url":      {Model: "m"},
		"no model":         {BaseURL: "https://api.example.com/v1"},
		"junk model":       {BaseURL: "https://api.example.com/v1", Model: "a b"},
		"http remote":      {BaseURL: "http://llm.example.net/v1", Model: "m"},
		"missing key file": {BaseURL: "https://api.example.com/v1", Model: "m", CredentialFile: filepath.Join(t.TempDir(), "gone")},
		"query in url":     {BaseURL: "https://api.example.com/v1?key=" + testKey, Model: "m", CredentialFile: key},
		"userinfo in url":  {BaseURL: "https://u:" + testKey + "@api.example.com/v1", Model: "m"},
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
	// A server on a private network over plain http needs an explicit choice.
	if _, err := New(Config{BaseURL: "http://llm.internal:8000/v1", Model: "m", AllowInsecureHTTP: true}); err != nil {
		t.Errorf("explicit insecure http: %v", err)
	}
	// A trailing slash on the base URL is harmless.
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		reply(w, completion(`"stop"`, textMessage("ok"), ""))
	})
	if _, err := newProvider(t, server.URL, func(c *Config) { c.BaseURL += "/" }).GenerateTurn(context.Background(), simpleRequest()); err != nil {
		t.Fatal(err)
	}
	if server.all()[0].path != "/v1/chat/completions" {
		t.Errorf("path = %q", server.all()[0].path)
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
			fmt.Fprintf(w, `{"error":{"message":"bad key %s"}}`, testKey)
		case 1:
			reply(w, `{"error":{"message":"`+testKey+`"}}`)
		default:
			reply(w, completion(`"stop"`, textMessage("fine"), ""))
		}
	})
	p := newProvider(t, server.URL)
	texts := []string{}
	for range 6 {
		if _, err := p.GenerateTurn(context.Background(), simpleRequest()); err != nil {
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
				if strings.Contains(v, testKey) && name != "Authorization" {
					t.Errorf("the credential is in header %s", name)
				}
			}
		}
	}
}

func TestPassesThroughCredentialShapedEvidence(t *testing.T) {
	shaped := "found AKIAIOSFODNN7EXAMPLE and sk-live-abcdefghijkl and Bearer abc.def.ghi in the registry"
	server := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		reply(w, completion(`"stop"`, textMessage("quoted: "+shaped), ""))
	})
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

func TestRequestContract(t *testing.T) {
	server := serve(t, func(int, http.ResponseWriter, *http.Request) { t.Error("request reached the provider") })
	p := newProvider(t, server.URL)
	user := gateway.Message{Role: gateway.RoleUser, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "hi"}}}
	assistant := gateway.Message{Role: gateway.RoleAssistant, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "partial"}}}
	for name, messages := range map[string][]gateway.Message{
		"assistant first":                {assistant, user},
		"ends with an assistant message": {user, assistant},
	} {
		req := simpleRequest()
		req.Messages = messages
		if _, err := p.GenerateTurn(context.Background(), req); !errors.Is(err, gateway.ErrBadRequest{}) {
			t.Errorf("%s: error = %v, want ErrBadRequest", name, err)
		}
	}
}
