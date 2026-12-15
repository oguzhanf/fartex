package anthropic

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"math"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

var fixtureCallID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)

type streamTurn struct {
	model, id, stop string
	open            wireObject
	value           strings.Builder
	content         []wireObject
	usage           gateway.Usage
	started, done   bool
}

// Token counts are cumulative. Each delta replaces only reported buckets.
// Do not infer an unreported cache TTL or double count aggregate writes.
func (s *streamTurn) updateUsage(raw wireObject) bool {
	if raw == nil {
		return false
	}
	counter := func(m wireObject, name string, prev int, required bool) (int, bool) {
		value, present := m[name]
		if !present {
			return prev, !required
		}
		number, _ := value.(json.Number)
		n, err := number.Int64()
		if err != nil || n < int64(prev) || n > math.MaxInt32 {
			return 0, false
		}
		return int(n), true
	}
	u := s.usage
	input, a := counter(raw, "input_tokens", u.UncachedInputTokens, !s.started)
	output, b := counter(raw, "output_tokens", u.OutputTokens, s.started)
	read, c := counter(raw, "cache_read_input_tokens", u.CacheReadInputTokens, false)
	cache, hasCache := raw["cache_creation"].(wireObject)
	if _, exists := raw["cache_creation"]; exists && !hasCache {
		return false
	}
	short, d := counter(cache, "ephemeral_5m_input_tokens", u.CacheWrite5mInputTokens, false)
	long, e := counter(cache, "ephemeral_1h_input_tokens", u.CacheWrite1hInputTokens, false)
	total, f := counter(raw, "cache_creation_input_tokens", u.CacheWrite5mInputTokens+u.CacheWrite1hInputTokens, false)
	if !a || !b || !c || !d || !e || !f || total != short+long || input > math.MaxInt32-read || input+read > math.MaxInt32-total {
		return false
	}
	s.usage = gateway.Usage{InputTokens: input + read + total, OutputTokens: output, UncachedInputTokens: input,
		CacheReadInputTokens: read, CacheWrite5mInputTokens: short, CacheWrite1hInputTokens: long}
	return true
}

func (s *streamTurn) event(name string, data []byte) error {
	bad := gateway.ErrBadResponse{}
	var event wireObject
	// Preserve integer syntax so a fractional counter or index cannot round
	// to the expected integer during JSON decoding.
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if s.done || gateway.ValidateUniqueJSON(data) != nil || decoder.Decode(&event) != nil || event["type"] != name {
		return bad
	}
	switch name {
	case "ping":
		return nil
	case "error":
		detail, _ := event["error"].(wireObject)
		kind, _ := detail["type"].(string)
		return gateway.ErrorForStatus(statusForType(kind), 0, "", nil)
	case "message_start":
		m, _ := event["message"].(wireObject)
		content, ok := m["content"].([]any)
		usage, _ := m["usage"].(wireObject)
		id, _ := m["id"].(string)
		if s.started || m["model"] != s.model || m["role"] != "assistant" || m["type"] != "message" ||
			!ok || len(content) != 0 || m["stop_reason"] != nil || !fixtureCallID.MatchString(id) || !s.updateUsage(usage) {
			return bad
		}
		s.id, s.started = id, true
		return nil
	}
	if !s.started {
		return bad
	}
	if name == "message_stop" {
		if s.stop == "" {
			return bad
		}
		s.done = true
		return nil
	}
	if s.stop != "" {
		return bad
	}
	if name == "message_delta" {
		delta, _ := event["delta"].(wireObject)
		usage, _ := event["usage"].(wireObject)
		stop, _ := delta["stop_reason"].(string)
		if stop == "" || s.open != nil || !s.updateUsage(usage) {
			return bad
		}
		s.stop = stop
		return nil
	}
	number, _ := event["index"].(json.Number)
	index, err := number.Int64()
	if err != nil || index != int64(len(s.content)) || len(s.content) >= 127 {
		return bad
	}
	switch name {
	case "content_block_start":
		block, _ := event["content_block"].(wireObject)
		if s.open != nil || block == nil {
			return bad
		}
		switch block["type"] {
		case "thinking":
			if len(block) != 3 || block["thinking"] != "" || block["signature"] != "" {
				return bad
			}
		case "redacted_thinking":
			if data, _ := block["data"].(string); len(block) != 2 || data == "" {
				return bad
			}
		case "text":
			if len(block) != 2 || block["text"] != "" {
				return bad
			}
		case "tool_use":
			if input, ok := block["input"].(wireObject); !ok || len(input) != 0 || len(block) != 4 {
				return bad
			}
		default:
			return bad
		}
		s.open = block
	case "content_block_delta":
		delta, _ := event["delta"].(wireObject)
		if s.open == nil || len(delta) != 2 {
			return bad
		}
		field := ""
		switch s.open["type"] {
		case "text":
			if delta["type"] != "text_delta" {
				return bad
			}
			field = "text"
		case "tool_use":
			if delta["type"] != "input_json_delta" {
				return bad
			}
			field = "partial_json"
		case "thinking":
			if s.open["signature"] != "" {
				return bad
			}
			if delta["type"] == "signature_delta" {
				signature, _ := delta["signature"].(string)
				if signature == "" {
					return bad
				}
				s.open["signature"] = signature
				return nil
			}
			if delta["type"] != "thinking_delta" {
				return bad
			}
			field = "thinking"
		default:
			return bad
		}
		piece, ok := delta[field].(string)
		if !ok || len(piece)+s.value.Len() > 1<<20 {
			return bad
		}
		s.value.WriteString(piece)
	case "content_block_stop":
		if s.open == nil {
			return bad
		}
		switch s.open["type"] {
		case "thinking":
			if s.open["signature"] == "" {
				return bad
			}
			s.open["thinking"] = s.value.String()
		case "text":
			s.open["text"] = s.value.String()
		case "tool_use":
			args := s.value.String()
			if args == "" {
				args = "{}"
			}
			s.open["input"] = json.RawMessage(args)
		}
		s.content = append(s.content, s.open)
		s.open = nil
		s.value.Reset()
	default:
		return bad
	}
	return nil
}

func (p *Provider) readFixtureStream(ctx context.Context, req gateway.TurnRequest, resp *http.Response) (gateway.TurnResult, error) {
	s := streamTurn{model: p.model}
	fail := func(err error) (gateway.TurnResult, error) {
		var usage *gateway.Usage
		if s.stop != "" {
			usage = &s.usage
		}
		return gateway.TurnResult{}, gateway.NotRetryable(err, usage)
	}
	bad := gateway.ErrBadResponse{}
	if media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || media != "text/event-stream" {
		return fail(bad)
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(nil, gateway.MaxRequestBytes)
	idle := p.fixture.policy.IdleTimeout
	timer := time.AfterFunc(idle, func() { resp.Body.Close() })
	defer timer.Stop()
	var name, data string
	for scanner.Scan() {
		if !timer.Reset(idle) {
			return fail(gateway.ErrTimeout{})
		}
		line := scanner.Text()
		switch {
		case line == "":
			if name == "" && data == "" {
				continue
			}
			if err := s.event(name, []byte(data)); err != nil {
				return fail(err)
			}
			name, data = "", ""
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:") && name == "":
			name = strings.TrimSpace(line[len("event:"):])
		case strings.HasPrefix(line, "data:") && data == "":
			data = strings.TrimSpace(line[len("data:"):])
		default:
			return fail(bad)
		}
	}
	if !timer.Stop() {
		return fail(gateway.ErrTimeout{})
	}
	if ctx.Err() != nil {
		return fail(gateway.ErrorForTransport(ctx, ctx.Err()))
	}
	if scanner.Err() != nil || name != "" || data != "" || !s.done {
		return fail(bad)
	}
	out, err := s.result(p.fixture, req)
	if err != nil {
		return fail(err)
	}
	return out, nil
}

func (s *streamTurn) result(f *fixtureWire, req gateway.TurnRequest) (gateway.TurnResult, error) {
	bad := gateway.ErrBadResponse{}
	out := gateway.TurnResult{ProviderRequestID: s.id, ModelID: s.model, ModelFamily: Family, UsageKnown: true, Usage: s.usage, RawStopCode: s.stop}
	switch s.stop {
	case "refusal":
		out.StopReason = gateway.StopRefused
		return out, nil
	case "max_tokens":
		out.StopReason = gateway.StopMaxTokens
		return out, nil
	case "end_turn":
		out.StopReason = gateway.StopEnd
	case "tool_use":
		out.StopReason = gateway.StopToolUse
	default:
		return gateway.TurnResult{}, bad
	}
	seen := make(map[string]bool)
	for _, m := range req.Messages {
		for _, b := range m.Blocks {
			if b.Kind == gateway.BlockToolUse {
				seen[b.ID] = true
			}
		}
	}
	schemas := make(map[string]json.RawMessage)
	for _, tool := range req.Tools {
		schemas[tool.Name] = tool.Schema
	}
	calls := 0
	for _, b := range s.content {
		switch b["type"] {
		case "text":
			text := b["text"].(string)
			if text != "" {
				out.Blocks = append(out.Blocks, gateway.Block{Kind: gateway.BlockText, Text: text})
			}
		case "tool_use":
			id, _ := b["id"].(string)
			name, _ := b["name"].(string)
			args := b["input"].(json.RawMessage)
			if seen[id] || !fixtureCallID.MatchString(id) || gateway.ValidateStrictObject(schemas[name], args) != nil {
				return gateway.TurnResult{}, bad
			}
			seen[id] = true
			calls++
			out.Blocks = append(out.Blocks, gateway.Block{Kind: gateway.BlockToolUse, ID: id, Name: name, Arguments: append(json.RawMessage(nil), args...)})
		}
	}
	if len(out.Blocks) == 0 || (calls > 0) != (out.StopReason == gateway.StopToolUse) {
		return gateway.TurnResult{}, bad
	}
	if calls > 0 {
		var err error
		out.Blocks, err = f.remember(req, out.Blocks, s.content)
		if err != nil {
			return gateway.TurnResult{}, err
		}
	} else if len(req.OutputSchema) > 0 {
		data := json.RawMessage(out.Blocks[0].Text)
		if len(out.Blocks) != 1 || gateway.ValidateStrictObject(req.OutputSchema, data) != nil {
			return gateway.TurnResult{}, bad
		}
		out.StructuredOutput = data
		out.Blocks = nil
	}
	return out, nil
}
