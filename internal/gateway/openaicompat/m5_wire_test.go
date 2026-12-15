package openaicompat

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/oguzhanf/fartex/internal/gateway"
)

const (
	fixtureSchema  = `{"type":"object","properties":{"page":{"type":"integer","enum":[1,2]}},"required":["page"],"additionalProperties":false}`
	fixtureOutput  = `{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}`
	fixtureCall    = `{"id":"call_1","type":"function","function":{"name":"read_page","arguments":"{\"page\":1}"}}`
	fixtureMessage = `{"role":"assistant","tool_calls":[` + fixtureCall + `]}`
	fixtureFinal   = `{"role":"assistant","content":"{\"ok\":true}"}`
	fixtureUsage   = `{"prompt_tokens":17,"completion_tokens":5}`
)

func fixtureRequest() gateway.TurnRequest {
	return gateway.TurnRequest{
		MaxOutputTokens: 64, OutputSchema: json.RawMessage(fixtureOutput),
		Tools:    []gateway.Tool{{Name: "read_page", Schema: json.RawMessage(fixtureSchema)}},
		Messages: []gateway.Message{{Role: gateway.RoleUser, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "fixture"}}}},
	}
}

func fixtureConfig(s *httptest.Server) Config {
	f := &FixtureProfile{Endpoint: s.URL + "/v1", Capabilities: gateway.RouteCapabilities{
		Tools: true, StrictTools: true, StructuredOutputs: true, RefusalSignaling: true, TokenBoundMode: "fixture", OutputTokenField: "max_tokens",
	}}
	if s.TLS != nil {
		f.CertificateDER = append([]byte(nil), s.Certificate().Raw...)
		f.Capabilities.OutputTokenField = "max_completion_tokens"
	} else {
		f.IsolatedLocal = true
		f.Server, f.Weights, f.Quantization, f.Template, f.Parser = "s1", "w1", "q1", "t1", "p1"
	}
	return Config{BaseURL: f.Endpoint, Model: "fixture-model", MaxTokensField: f.Capabilities.OutputTokenField, Fixture: f}
}

func fixtureAnswer(message, finish string) string {
	return `{"id":"answer","model":"fixture-model","choices":[{"index":0,"message":` + message + `,"finish_reason":"` + finish + `"}],"usage":` + fixtureUsage + `}`
}

func fixtureStream() string {
	return `data: {"id":"answer","model":"fixture-model","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"type":"function","id":"call_1","function":{"name":"read_page","arguments":"{\"pa"}}]},"finish_reason":null}]}

data: {"id":"answer","model":"fixture-model","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"ge\":1}"}}]},"finish_reason":null}]}

data: {"id":"answer","model":"fixture-model","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}

data: {"id":"answer","model":"fixture-model","choices":[],"usage":` + fixtureUsage + `}

data: [DONE]

`
}

func TestM5CompatibleWireRoundTrip(t *testing.T) {
	for _, profile := range []string{"hosted", "local", "stream"} {
		t.Run(profile, func(t *testing.T) {
			stream := profile == "stream"
			var hits atomic.Int32
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := hits.Add(1)
				if r.Method != "POST" || r.URL.String() != "/v1/chat/completions" || r.Header.Get("Authorization") != "" {
					t.Errorf("unexpected request %v", r.URL)
				}
				field := "max_tokens"
				if profile == "hosted" {
					field = "max_completion_tokens"
				}
				msgs := `{"role":"user","content":"fixture"}`
				if n == 2 {
					msgs += `,{"role":"assistant","content":null,"tool_calls":[` + fixtureCall + `]},{"role":"tool","content":"{\"count\":3}","tool_call_id":"call_1"}`
				}
				options := ""
				if stream {
					options = `,"stream_options":{"include_usage":true}`
				}
				want := fmt.Sprintf(`{"model":"fixture-model","messages":[%s],"store":false,"stream":%t%s,"%s":64,"tools":[{"type":"function","function":{"name":"read_page","strict":true,"parameters":%s}}],"tool_choice":"auto","response_format":{"type":"json_schema","json_schema":{"name":"result","strict":true,"schema":%s}}}`, msgs, stream, options, field, fixtureSchema, fixtureOutput)
				data, _ := io.ReadAll(r.Body)
				var got, expected any
				if gateway.ValidateUniqueJSON(data) != nil || json.Unmarshal(data, &got) != nil || json.Unmarshal([]byte(want), &expected) != nil || !reflect.DeepEqual(got, expected) {
					t.Errorf("wire mismatch %s want %s", data, want)
				}
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, fixtureStream())
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if n == 1 {
					io.WriteString(w, fixtureAnswer(fixtureMessage, "tool_calls"))
				} else {
					io.WriteString(w, fixtureAnswer(fixtureFinal, "stop"))
				}
			})
			serve := httptest.NewServer
			if profile == "hosted" {
				serve = httptest.NewTLSServer
			}
			s := serve(handler)
			defer s.Close()
			cfg := fixtureConfig(s)
			cfg.Fixture.Capabilities.Streaming = stream
			p, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Fixture.Capabilities = gateway.RouteCapabilities{}
			clear(cfg.Fixture.CertificateDER)
			req := fixtureRequest()
			call, err := p.GenerateTurn(t.Context(), req)
			usage := gateway.Usage{InputTokens: 17, OutputTokens: 5}
			if err != nil || !call.UsageKnown || call.Usage != usage || call.RawStopCode != "tool_calls" || call.StopReason != gateway.StopToolUse || len(call.Blocks) != 1 || call.Blocks[0].Kind != gateway.BlockToolUse || call.Blocks[0].Name != "read_page" || call.Blocks[0].ID != "call_1" || string(call.Blocks[0].Arguments) != `{"page":1}` || hits.Load() != 1 {
				t.Fatalf("call %+v %v", call, err)
			}
			if stream {
				return
			}
			req.Messages = append(req.Messages, gateway.Message{Role: gateway.RoleAssistant, Blocks: call.Blocks}, gateway.Message{Role: gateway.RoleTool, Blocks: []gateway.Block{{Kind: gateway.BlockToolResult, ToolUseID: "call_1", Result: json.RawMessage(`{"count":3}`)}}})
			final, err := p.GenerateTurn(t.Context(), req)
			if err != nil || !final.UsageKnown || final.Usage != usage || final.RawStopCode != "stop" || final.StopReason != gateway.StopEnd || string(final.StructuredOutput) != `{"ok":true}` || len(final.Blocks) != 0 || hits.Load() != 2 {
				t.Fatalf("final %+v %v", final, err)
			}
		})
	}
}

func TestM5CompatibleWireFailClosed(t *testing.T) {
	valid := fixtureAnswer(fixtureMessage, "tool_calls")
	replace := func(old, new string) string { return strings.Replace(valid, old, new, 1) }
	for name, data := range map[string]string{
		"invalid":               replace(`{\"page\":1}`, `[]`),
		"duplicate":             replace(`{\"page\":1}`, `{\"page\":2,\"page\":1}`),
		"ignored_enum":          replace(`page\":1`, `page\":3`),
		"noncanonical":          replace(`page\":1`, `page\": 1`),
		"supplemental_details":  strings.Replace(replace(`page\":1`, `page\":3`), fixtureUsage, `{"prompt_tokens":17,"completion_tokens":5,"total_tokens":22,"prompt_tokens_details":{"cached_tokens":3},"completion_tokens_details":{"reasoning_tokens":2}}`, 1),
		"object":                replace(`"{\"page\":1}"`, `{"page":1}`),
		"missing_id":            replace("call_1", ""),
		"bad_id":                replace("call_1", "bad id"),
		"collision":             replace(fixtureCall, fixtureCall+","+fixtureCall),
		"history_collision":     valid,
		"unknown_tool":          replace("read_page", "other"),
		"alias":                 replace(`"id":"call_1"`, `"ID":"call_2","id":"call_1"`),
		"wrong_model":           replace("fixture-model", "other"),
		"bad_final":             fixtureAnswer(strings.Replace(fixtureFinal, "true", "1", 1), "stop"),
		"unknown":               fixtureAnswer(fixtureMessage, "mystery"),
		"wrong_finish":          fixtureAnswer(fixtureMessage, "stop"),
		"length":                fixtureAnswer(fixtureMessage, "length"),
		"filtered":              fixtureAnswer(fixtureMessage, "content_filter"),
		"refusal":               replace(`"role":"assistant"`, `"role":"assistant","refusal":"declined"`),
		"usage_missing":         replace(fixtureUsage, "null"),
		"usage_partial":         replace(fixtureUsage, `{"prompt_tokens":17}`),
		"usage_negative":        replace(fixtureUsage, `{"prompt_tokens":-2,"completion_tokens":5}`),
		"usage_fraction":        replace(fixtureUsage, `{"prompt_tokens":17.000000000000000001,"completion_tokens":5}`),
		"stream_fraction":       strings.Replace(fixtureStream(), `"index":0,"type"`, `"index":0.000000000000000001,"type"`, 1),
		"stream_partial":        strings.Split(fixtureStream(), "data: [DONE]")[0],
		"stream_bad_index":      strings.Replace(fixtureStream(), `"index":0`, `"index":1`, 1),
		"stream_after_done":     fixtureStream() + "data: {}\n\n",
		"stream_missing_finish": strings.Replace(fixtureStream(), `"finish_reason":"tool_calls"`, `"finish_reason":null`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			stream := strings.HasPrefix(name, "stream_")
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				io.WriteString(w, data)
			}))
			defer s.Close()
			cfg := fixtureConfig(s)
			cfg.Fixture.Capabilities.Streaming = stream
			p, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			req := fixtureRequest()
			if name == "history_collision" {
				req.Messages = append(req.Messages, gateway.Message{Role: gateway.RoleAssistant, Blocks: []gateway.Block{{Kind: gateway.BlockToolUse, ID: "call_1", Name: "read_page", Arguments: json.RawMessage(`{"page":1}`)}}}, gateway.Message{Role: gateway.RoleTool, Blocks: []gateway.Block{{Kind: gateway.BlockToolResult, ToolUseID: "call_1", Text: "done"}}})
			}
			result, err := p.GenerateTurn(t.Context(), req)
			if len(result.Blocks) != 0 || len(result.StructuredOutput) != 0 {
				t.Fatalf("dispatchable result %+v", result)
			}
			want := gateway.Usage{InputTokens: 17, OutputTokens: 5}
			if stop := map[string]gateway.StopReason{"length": gateway.StopMaxTokens, "filtered": gateway.StopFiltered, "refusal": gateway.StopRefused}[name]; stop != "" {
				if err != nil || result.StopReason != stop || !result.UsageKnown || result.Usage != want {
					t.Fatalf("terminal result %+v %v", result, err)
				}
				return
			}
			if !errors.Is(err, gateway.ErrBadResponse{}) {
				t.Fatalf("expected bad response, got %+v %v", result, err)
			}
			wantGap := name == "ignored_enum" || name == "bad_final" || name == "supplemental_details"
			if errors.Is(err, ErrStrictSchemaGap) != wantGap || (wantGap && err.Error() != ErrStrictSchemaGap.Error()) {
				t.Errorf("unexpected strict schema classification or unsafe detail %v", err)
			}
			usage, known := gateway.UsageOf(err)
			if strings.HasPrefix(name, "usage_") {
				if known {
					t.Fatal("invented complete usage")
				}
			} else if !known || usage != want {
				t.Fatalf("lost reported charge %+v %v", usage, err)
			}
		})
	}
	t.Run("preflight", func(t *testing.T) {
		var hits atomic.Int32
		s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
		defer s.Close()
		for _, gap := range []string{"strict", "tools", "schema", "count", "refusal", "field", "invalid_schema", "unknown_result", "effort", "no_output"} {
			cfg := fixtureConfig(s)
			caps := &cfg.Fixture.Capabilities
			req := fixtureRequest()
			switch gap {
			case "strict":
				caps.StrictTools = false
			case "tools":
				caps.Tools = false
			case "schema":
				caps.StructuredOutputs = false
			case "count":
				caps.TokenBoundMode = ""
			case "refusal":
				caps.RefusalSignaling = false
			case "field":
				caps.OutputTokenField = "other"
			case "invalid_schema":
				req.Tools[0].Schema = json.RawMessage(`{"type":"object"}`)
			case "unknown_result":
				req.Messages = append(req.Messages, gateway.Message{Role: gateway.RoleTool, Blocks: []gateway.Block{{Kind: gateway.BlockToolResult, ToolUseID: "unknown"}}})
			case "effort":
				req.Effort = gateway.EffortMax
			case "no_output":
				req.Tools = nil
				req.OutputSchema = nil
			}
			p, err := New(cfg)
			if err == nil {
				_, err = p.GenerateTurn(t.Context(), req)
			}
			if err == nil || hits.Load() != 0 {
				t.Fatalf("unsupported %s reached provider or passed", gap)
			}
		}
	})
}

func TestM5CompatibleWireEgress(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer other.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer s.Close()
	for _, invalid := range []string{"host", "endpoint", "insecure", "isolation", "revision", "path"} {
		cfg := fixtureConfig(s)
		switch invalid {
		case "host":
			cfg.BaseURL = "https://example.invalid/v1"
			cfg.Fixture.Endpoint = cfg.BaseURL
		case "endpoint":
			cfg.BaseURL = other.URL + "/v1"
		case "insecure":
			cfg.AllowInsecureHTTP = true
		case "isolation":
			cfg.Fixture.IsolatedLocal = false
		case "revision":
			cfg.Fixture.Parser = ""
		case "path":
			cfg.BaseURL += "/../models"
			cfg.Fixture.Endpoint = cfg.BaseURL
		}
		if _, err := New(cfg); err == nil {
			t.Errorf("accepted %s", invalid)
		}
	}
	cfg := fixtureConfig(s)
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := p.Identity()
	cfg.Fixture.Weights = "w2"
	changed, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := changed.Identity()
	if before.Fingerprint == after.Fingerprint {
		t.Error("identity omitted weights")
	}
	if _, err = p.GenerateTurn(t.Context(), fixtureRequest()); err == nil || hits.Load() != 0 {
		t.Fatal("followed redirect")
	}
	p.baseURL = other.URL + "/v1"
	if err = p.Probe(t.Context()); err == nil || hits.Load() != 0 {
		t.Fatal("dialed an unapproved destination")
	}
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer tlsServer.Close()
	bad := fixtureConfig(tlsServer)
	bad.Fixture.CertificateDER[len(bad.Fixture.CertificateDER)-1] ^= 1
	if p, err := New(bad); err == nil && p.Probe(t.Context()) == nil {
		t.Fatal("accepted different certificate")
	}
	if hits.Load() != 0 {
		t.Fatal("request sent despite failed pin")
	}
}
