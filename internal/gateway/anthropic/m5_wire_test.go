package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"

	"github.com/oguzhanf/fartex/internal/gateway"
)

const (
	opus       = "claude-opus-5-5"
	sonnet     = "claude-sonnet-5-5"
	haiku      = "claude-haiku-5-5"
	wireSchema = `{"type":"object","properties":{"ref":{"type":"string"}},"required":["ref"],"additionalProperties":false}`
	wireAnswer = `{"ref":"a"}`
)

func wireConfig(f *fixture) Config {
	return Config{BaseURL: f.URL, Model: opus, Fixture: &FixtureConfig{
		APIVersion: "2026-10-21", Thinking: "adaptive", RouteID: "fixture",
		AllowedEfforts: []gateway.Effort{"low", "medium", "high", "xhigh", "max"}, MaxOutputTokens: 100,
	}}
}

func wireProvider(t *testing.T, c Config) *Provider {
	t.Helper()
	p, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func wireRequest() gateway.TurnRequest {
	req := simpleRequest()
	req.RunID = "run-a"
	req.Tools[0].Schema = json.RawMessage(wireSchema)
	return req
}

func TestM5ClaudeWireModelMatrix(t *testing.T) {
	// Measure the pinned legacy SDK separately from the proposed net/http wire.
	t.Run("pinned SDK headers", func(t *testing.T) {
		f := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, textStream("msg", "ok")...) })
		client := sdk.NewClient(
			option.WithoutEnvironmentDefaults(), option.WithoutOpenTelemetry(),
			option.WithBaseURL(f.URL+"/"), option.WithMaxRetries(0),
			option.WithHTTPClient(gateway.NewHTTPClient(gateway.HTTPClientOptions{})),
		)
		p := &Provider{model: opus}
		params, err := p.buildParams(wireRequest())
		if err != nil {
			t.Fatal(err)
		}
		for i, want := range []string{"2023-06-01", "2026-10-21"} {
			var opts []option.RequestOption
			if i == 1 {
				opts = append(opts, option.WithHeader("Anthropic-Version", want))
			}
			stream := client.Messages.NewStreaming(t.Context(), params, opts...)
			for stream.Next() {
			}
			stream.Close()
			if err := stream.Err(); err != nil {
				t.Fatalf("keyless recorder: %v", err)
			}
			if len(f.all()) != i+1 {
				t.Fatal("wrong attempt count")
			}
			r := f.all()[i]
			if r.method != "POST" || r.path != "/v1/messages" || !reflect.DeepEqual(r.header.Values("Anthropic-Version"), []string{want}) || r.header.Get("Authorization") != "" || r.header.Get("X-Api-Key") != "" {
				t.Fatalf("unexpected SDK request, version %q", r.header.Values("Anthropic-Version"))
			}
		}
	})
	for _, profile := range []struct{ model, thinking, def string }{
		{opus, "adaptive", "medium"}, {sonnet, "adaptive", "high"}, {haiku, "adaptive", "medium"},
		{sonnet, "between_tools", "high"}, {haiku, "disabled", "medium"},
	} {
		t.Run(profile.model+"/"+profile.thinking, func(t *testing.T) {
			f := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
				events := textStream("msg", "ok")
				events[0] = strings.Replace(events[0], opus, profile.model, 1)
				sse(w, events...)
			})
			cfg := wireConfig(f)
			cfg.Model, cfg.Fixture.Thinking = profile.model, profile.thinking
			p := wireProvider(t, cfg)
			for _, effort := range []gateway.Effort{"", "low", "medium", "high", "xhigh", "max", "unknown"} {
				req := wireRequest()
				req.Effort = effort
				n := len(f.all())
				_, err := p.GenerateTurn(t.Context(), req)
				if effort == "unknown" || (profile.thinking != "adaptive" && (effort == "max" || effort == "xhigh")) {
					if !errors.Is(err, gateway.ErrBadRequest{}) || len(f.all()) != n {
						t.Fatalf("accepted %s: %v", effort, err)
					}
					continue
				}
				if err != nil || len(f.all()) != n+1 {
					t.Fatalf("%s: %v", effort, err)
				}
				r := f.all()[n]
				if r.method != "POST" || r.path != "/v1/messages" || r.header.Get("Anthropic-Version") != "2026-10-21" || r.header.Get("Anthropic-Beta") != "" || r.header.Get("Authorization") != "" || r.header.Get("X-Api-Key") != "" {
					t.Fatal("unexpected endpoint, version, beta or auth")
				}
				body := decode(t, r.body)
				want := string(effort)
				if want == "" {
					want = profile.def
				}
				if body["model"] != profile.model || body["stream"] != true || body["max_tokens"] != float64(100) ||
					!reflect.DeepEqual(body["output_config"], map[string]any{"effort": want}) ||
					!reflect.DeepEqual(body["thinking"], map[string]any{"type": profile.thinking}) ||
					!reflect.DeepEqual(body["tool_choice"], map[string]any{"type": "auto"}) {
					t.Fatalf("wrong wire: %s", r.body)
				}
				for _, key := range []string{"temperature", "top_p", "top_k", "budget_tokens", "fallback", "cache_control", "run_id"} {
					if strings.Contains(string(r.body), `"`+key+`"`) {
						t.Fatalf("unexpected %s", key)
					}
				}
			}
		})
	}
	f := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })
	for _, tc := range [][2]string{{opus, "disabled"}, {opus, "between_tools"}, {haiku, "between_tools"}, {sonnet, "disabled"}, {haiku, "enabled"}, {opus, "enabled"}, {sonnet, "enabled"}, {"unknown", "adaptive"}} {
		c := wireConfig(f)
		c.Model, c.Fixture.Thinking = tc[0], tc[1]
		if _, err := New(c); err == nil {
			t.Errorf("accepted %v", tc)
		}
	}
	for _, edit := range []func(*Config){
		func(c *Config) { c.Fixture.APIVersion = "unreviewed" },
		func(c *Config) { c.BaseURL = "https://example.invalid" },
		func(c *Config) { c.CredentialSource = "wif" },
		func(c *Config) { c.Fixture.AllowedEfforts = nil },
	} {
		c := wireConfig(f)
		edit(&c)
		if _, err := New(c); err == nil {
			t.Error("accepted invalid config")
		}
	}
	c := wireConfig(f)
	c.Fixture.AllowedEfforts = []gateway.Effort{"medium"}
	p := wireProvider(t, c)
	req := wireRequest()
	req.Effort = "low"
	if _, err := p.GenerateTurn(t.Context(), req); err == nil {
		t.Error("ignored capability")
	}
	req.Effort = "medium"
	req.Messages = append(req.Messages, gateway.Message{Role: gateway.RoleAssistant, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "prefill"}}})
	if _, err := p.GenerateTurn(t.Context(), req); err == nil || len(f.all()) != 0 {
		t.Error("invalid requests reached network")
	}
}

func TestM5ClaudeWireStructuredAndCache(t *testing.T) {
	req := wireRequest()
	req.OutputSchema = json.RawMessage(wireSchema)
	req.MaxOutputTokens = 80
	for _, answer := range []string{wireAnswer, `{"ref":3}`, `{"ref":"a","extra":1}`, `{"ref":"b","ref":"a"}`, `{}`} {
		f := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
			start := strings.Replace(messageStart("msg", 10), `"output_tokens":1`, `"output_tokens":1,"cache_read_input_tokens":2,"cache_creation_input_tokens":7,"cache_creation":{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":4}`, 1)
			sse(w, join([]string{start}, textBlock(0, answer), messageEnd("end_turn", 12))...)
		})
		c := wireConfig(f)
		c.Fixture.CacheSystem = req.System
		c.Fixture.CacheTools = req.Tools
		p := wireProvider(t, c)
		out, err := p.GenerateTurn(t.Context(), req)
		want := gateway.Usage{InputTokens: 19, OutputTokens: 12, UncachedInputTokens: 10, CacheReadInputTokens: 2, CacheWrite5mInputTokens: 3, CacheWrite1hInputTokens: 4}
		if answer != wireAnswer {
			if u, ok := gateway.UsageOf(err); !errors.Is(err, gateway.ErrBadResponse{}) || !ok || u != want || len(out.Blocks)+len(out.StructuredOutput) != 0 {
				t.Fatalf("invalid output %s: %+v %v", answer, out, err)
			}
			continue
		}
		if err != nil || string(out.StructuredOutput) != wireAnswer || out.StopReason != gateway.StopEnd || out.RawStopCode != "end_turn" || !out.UsageKnown || out.Usage != want {
			t.Fatalf("result %+v %v", out, err)
		}
		r := f.all()[0]
		body := decode(t, r.body)
		schema := decode(t, []byte(wireSchema))
		if body["max_tokens"] != float64(80) || !reflect.DeepEqual(body["tools"], []any{map[string]any{"name": "lookup_entity", "description": req.Tools[0].Description, "strict": true, "input_schema": schema}}) ||
			!reflect.DeepEqual(body["output_config"], map[string]any{"effort": "medium", "format": map[string]any{"type": "json_schema", "schema": schema}}) ||
			strings.Count(string(r.body), "cache_control") != 1 || !reflect.DeepEqual(body["system"], []any{map[string]any{"type": "text", "text": req.System, "cache_control": map[string]any{"type": "ephemeral"}}}) {
			t.Fatalf("wrong schema or prefix %s", r.body)
		}
		changed := req
		changed.System += " case-a"
		if _, err := p.GenerateTurn(t.Context(), changed); err == nil || len(f.all()) != 1 {
			t.Error("cached changed system")
		}
		changed = wireRequest()
		changed.Tools[0].Description += " case-a"
		if _, err := p.GenerateTurn(t.Context(), changed); err == nil || len(f.all()) != 1 {
			t.Error("cached changed tools")
		}
	}
}

func TestM5ClaudeWireStreamTerminal(t *testing.T) {
	start := []string{messageStart("msg", 10)}
	call := toolBlock(0, "call-a", "lookup_entity", `{"ref":`, `"a"}`)
	end := messageEnd("tool_use", 12)
	fractional := toolBlock(1, "call-a", "lookup_entity", wireAnswer)
	fractional[0] = strings.Replace(fractional[0], `"index":1`, `"index":1.0000000000000000001`, 1)
	for _, tc := range []struct {
		name   string
		events []string
		stop   gateway.StopReason
	}{
		{"refusal", join(start, call, messageEnd("refusal", 12)), gateway.StopRefused},
		{"truncated", join(start, call, messageEnd("max_tokens", 12)), gateway.StopMaxTokens},
		{"unknown", join(start, call, messageEnd("new_reason", 12)), ""},
		{"wrong model", join([]string{strings.Replace(start[0], opus, haiku, 1)}, call, end), ""},
		{"missing stop", join(start, call, end[:1]), ""},
		{"missing delta", join(start, call, end[1:]), ""},
		{"open", join(start, call[:3], end), ""},
		{"idle", join(start, call), ""},
		{"bad usage", join(start, call, []string{strings.Replace(end[0], `"output_tokens":12`, `"other":12`, 1), end[1]}), ""},
		{"fractional usage", join(start, call, []string{strings.Replace(end[0], `"output_tokens":12`, `"output_tokens":1.0000000000000000001`, 1), end[1]}), ""},
		{"fractional index", join(start, textBlock(0, "before"), fractional, end), ""},
		{"duplicate", join(start, call, toolBlock(1, "call-a", "lookup_entity", wireAnswer), end), ""},
		{"duplicate key", join(start, toolBlock(0, "one", "lookup_entity", `{"ref":"b","ref":"a"}`), end), ""},
		{"wrong type", join(start, toolBlock(0, "one", "lookup_entity", `{"ref":1}`), end), ""},
		{"unlisted", join(start, toolBlock(0, "one", "other", wireAnswer), end), ""},
		{"error", join(start, call, []string{ev("error", `{"type":"error","error":{"type":"overloaded_error"}}`)}), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := serve(t, func(_ int, w http.ResponseWriter, r *http.Request) {
				sse(w, tc.events...)
				if tc.name == "idle" {
					<-r.Context().Done()
				}
			})
			c := wireConfig(f)
			if tc.name == "idle" {
				c.Fixture.IdleTimeout = 100 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			out, err := wireProvider(t, c).GenerateTurn(ctx, wireRequest())
			if (err == nil) != (tc.stop != "") || out.StopReason != tc.stop || len(out.Blocks)+len(out.StructuredOutput) != 0 || len(f.all()) != 1 {
				t.Fatalf("terminal %+v %v", out, err)
			}
			if tc.name == "idle" && (!errors.Is(err, gateway.ErrTimeout{}) || ctx.Err() != nil) {
				t.Fatalf("idle timeout: %v", err)
			}
			if tc.stop != "" && (!out.UsageKnown || out.Usage.OutputTokens != 12) {
				t.Fatal("lost charges")
			}
		})
	}
	f := serve(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		if n == 0 {
			sse(w, join(start, thinkingBlock(0), toolBlock(1, "call-a", "lookup_entity", `{"ref":`, `"a"}`), end)...)
			return
		}
		sse(w, textStream("next", "ok")...)
	})
	c := wireConfig(f)
	p := wireProvider(t, c)
	req := wireRequest()
	out, err := p.GenerateTurn(t.Context(), req)
	if err != nil || out.StopReason != gateway.StopToolUse || len(out.Blocks) != 2 || out.Blocks[0].Kind != gateway.BlockProviderState || strings.Contains(string(out.Blocks[0].State), thinkingSignature) || out.Blocks[1].Kind != gateway.BlockToolUse || out.Blocks[1].ID != "call-a" || out.Blocks[1].Name != "lookup_entity" || string(out.Blocks[1].Arguments) != wireAnswer {
		t.Fatalf("tool result %+v %v", out, err)
	}
	req.Messages = append(req.Messages, gateway.Message{Role: gateway.RoleAssistant, Blocks: out.Blocks}, gateway.Message{Role: gateway.RoleTool, Blocks: []gateway.Block{{Kind: gateway.BlockToolResult, ToolUseID: "call-a", Text: "found"}}})
	for _, edit := range []func(*gateway.TurnRequest){
		func(r *gateway.TurnRequest) { r.System += "x" },
		func(r *gateway.TurnRequest) { r.RunID = "run-b" },
		func(r *gateway.TurnRequest) { r.Messages[0].Blocks[0].Text += "x" },
		func(r *gateway.TurnRequest) { r.Messages[2].Blocks[0].ToolUseID = "call-b" },
		func(r *gateway.TurnRequest) { r.Messages[1].Blocks[1].Arguments = json.RawMessage(`{"ref":"b"}`) },
		func(r *gateway.TurnRequest) { r.Tools[0].Description += "x" },
	} {
		data, _ := json.Marshal(req)
		var other gateway.TurnRequest
		if err := json.Unmarshal(data, &other); err != nil {
			t.Fatal(err)
		}
		edit(&other)
		if _, err := p.GenerateTurn(t.Context(), other); err == nil {
			t.Error("accepted mismatched history")
		}
	}
	c.Fixture.RouteID = "other"
	if _, err := wireProvider(t, c).GenerateTurn(t.Context(), req); err == nil || len(f.all()) != 1 {
		t.Error("state crossed route")
	}
	if _, err := p.GenerateTurn(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	body := decode(t, f.all()[1].body)
	msgs := body["messages"].([]any)
	assistant := msgs[1].(map[string]any)["content"].([]any)
	if assistant[0].(map[string]any)["signature"] != thinkingSignature || assistant[1].(map[string]any)["id"] != "call-a" ||
		!reflect.DeepEqual(msgs[2], map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "call-a", "content": "found"}}}) {
		t.Fatalf("bad continuation %+v", msgs)
	}
}
