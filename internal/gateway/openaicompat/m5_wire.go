package openaicompat

import (
	"bytes"
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/oguzhanf/fartex/internal/gateway"
)

func validateCapabilities(req gateway.TurnRequest, caps gateway.RouteCapabilities) error {
	gap := gateway.ErrBadRequest{Message: "Compatible fixture does not support this turn."}
	if !caps.RefusalSignaling || caps.TokenBoundMode != "fixture" ||
		(len(req.Tools) == 0 && len(req.OutputSchema) == 0) ||
		(caps.OutputTokenField != "max_tokens" && caps.OutputTokenField != "max_completion_tokens") ||
		(len(req.Tools) > 0 && (!caps.Tools || !caps.StrictTools)) ||
		(len(req.OutputSchema) > 0 && !caps.StructuredOutputs) || req.Effort != "" {
		return gap
	}
	if err := gateway.ValidateWireRequest(req); err != nil {
		return err
	}
	for _, m := range req.Messages {
		for _, b := range m.Blocks {
			if b.Kind == gateway.BlockProviderState {
				return gap
			}
			if b.Kind == gateway.BlockToolUse && !canonicalArguments(b.Arguments) {
				return gap
			}
		}
	}
	return nil
}

// UseNumber keeps integer selectors exact. Encoding maps sorts their keys.
// Require that history and newly emitted calls use the same byte spelling.
func canonicalArguments(data []byte) bool {
	var object map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if dec.Decode(&object) != nil || object == nil {
		return false
	}
	encoded, err := json.Marshal(object)
	return err == nil && bytes.Equal(encoded, data)
}

// ErrStrictSchemaGap identifies ignored schema constraints for qualification.
// It also matches gateway.ErrBadResponse and contains no provider data.
var ErrStrictSchemaGap error = strictSchemaGap{gateway.ErrBadResponse{Message: "Compatible fixture ignored a strict schema."}}

type strictSchemaGap struct{ gateway.ErrBadResponse }

var fixtureID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)

// Use exact field names. encoding/json struct decoding also matches case
// aliases, which would make call IDs and refusal signals ambiguous.
type fields = map[string]any

// PrepareFixture freezes the exact bytes sent by either operation. Only the
// isolated, keyless profile has a synthetic count endpoint.
func (p *Provider) PrepareFixture(req gateway.TurnRequest) ([]byte, gateway.FixtureSend, error) {
	if p.fixture == nil || p.fixture.Streaming || p.tokensField != "max_tokens" {
		return nil, nil, gateway.ErrBadRequest{}
	}
	body, err := p.buildBody(req)
	if err != nil {
		return nil, nil, err
	}
	return bytes.Clone(body), func(ctx context.Context, count bool) (gateway.TurnResult, error) {
		ctx, cancel := p.deadline(ctx)
		defer cancel()
		path := "/chat/completions"
		if count {
			path = "/count_tokens"
		}
		data, header, err := p.do(ctx, http.MethodPost, path, body)
		if err != nil && (count || len(data) == 0) {
			return gateway.TurnResult{}, err
		}
		if count {
			return gateway.FixtureCount(data)
		}
		return p.fixtureResult(ctx, req, data, header, err)
	}, nil
}

func only(obj fields, names ...string) bool {
	if obj == nil {
		return false
	}
	for name := range obj {
		if !slices.Contains(names, name) {
			return false
		}
	}
	return true
}

func count(v any) (int, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	parsed, err := strconv.Atoi(n.String())
	return parsed, err == nil && parsed >= 0 && strconv.Itoa(parsed) == n.String()
}

func parseUsage(raw any) *gateway.Usage {
	obj, _ := raw.(fields)
	input, iok := count(obj["prompt_tokens"])
	output, ook := count(obj["completion_tokens"])
	// Supplemental breakdowns are already included in these totals. Do not
	// add them again or discard the charge when a server reports them.
	if !iok || !ook || !only(obj, "prompt_tokens", "completion_tokens", "total_tokens", "prompt_tokens_details", "completion_tokens_details") {
		return nil
	}
	if value, exists := obj["total_tokens"]; exists {
		total, ok := count(value)
		if !ok || total-input != output {
			return nil
		}
	}
	return &gateway.Usage{InputTokens: input, OutputTokens: output}
}

type callParts struct {
	id, name string
	args     strings.Builder
}

type wireCompletion struct {
	qualification, modelMatched bool
	stream, done, role, refused bool
	id, finish                  string
	content                     strings.Builder
	calls                       []*callParts
	usage                       *gateway.Usage
	usageSeen                   bool
}

// Decode every complete frame even after a malformed choice so a separately
// reported charge survives. A single bad frame invalidates the whole result.
func (c *wireCompletion) packet(data []byte, model string) bool {
	if gateway.ValidateUniqueJSON(data) != nil {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var obj fields
	if dec.Decode(&obj) != nil {
		return false
	}
	if c.qualification {
		c.modelMatched = obj["model"] == model
		// Ignore supplemental accounting metadata. Both aggregate counts
		// remain mandatory, and total_tokens must agree when supplied.
		if usage, ok := obj["usage"].(fields); ok {
			for key := range usage {
				switch key {
				case "prompt_tokens", "completion_tokens", "total_tokens":
				default:
					delete(usage, key)
				}
			}
		}
		delete(obj, "service_tier")
		delete(obj, "provider")
		delete(obj, "prompt_logprobs")
	}
	priorUsage := c.usageSeen
	if obj["usage"] != nil {
		c.usageSeen = true
		c.usage = parseUsage(obj["usage"])
		if priorUsage {
			c.usage = nil
			return false
		}
	}
	if priorUsage || c.done || !only(obj, "id", "model", "choices", "usage", "object", "created", "system_fingerprint") || obj["model"] != model {
		return false
	}
	id, _ := obj["id"].(string)
	if !fixtureID.MatchString(id) || (c.id != "" && c.id != id) {
		return false
	}
	c.id = id
	choices, ok := obj["choices"].([]any)
	if !ok {
		return false
	}
	if c.stream && c.usageSeen {
		return c.finish != "" && len(choices) == 0
	}
	if len(choices) != 1 || c.finish != "" {
		return false
	}
	choice, _ := choices[0].(fields)
	if c.qualification {
		delete(choice, "stop_reason")
		delete(choice, "native_finish_reason")
		delete(choice, "token_ids")
	}
	key := "message"
	if c.stream {
		key = "delta"
	}
	if !only(choice, "index", key, "finish_reason", "logprobs") || choice["index"] != json.Number("0") {
		return false
	}
	message, _ := choice[key].(fields)
	if c.qualification {
		// Some thinking models return private reasoning separately. Never
		// treat it as output, retain it in history or include it in reports.
		delete(message, "reasoning_content")
		delete(message, "reasoning")
		// Some servers serialize unused assistant fields as explicit nulls.
		// Keep populated fields (including legacy calls) for rejection below.
		for _, key := range []string{"name", "tool_call_id", "function_call", "annotations"} {
			if message[key] == nil {
				delete(message, key)
			}
		}
		if calls, ok := message["tool_calls"].([]any); ok && len(calls) == 0 {
			delete(message, "tool_calls")
		}
	}
	if !only(message, "role", "content", "tool_calls", "refusal") {
		return false
	}
	if role, exists := message["role"]; exists {
		if c.role || role != "assistant" {
			return false
		}
		c.role = true
	}
	if !c.role {
		return false
	}
	if message["refusal"] != nil {
		if _, ok := message["refusal"].(string); !ok {
			return false
		}
		c.refused = true
	}
	if message["content"] != nil {
		text, ok := message["content"].(string)
		if !ok {
			return false
		}
		c.content.WriteString(text)
	}
	if message["tool_calls"] != nil {
		calls, ok := message["tool_calls"].([]any)
		if !ok || len(calls) == 0 {
			return false
		}
		for _, value := range calls {
			call, _ := value.(fields)
			if !c.fragment(call) {
				return false
			}
		}
	}
	if choice["finish_reason"] != nil {
		finish, ok := choice["finish_reason"].(string)
		if !ok || finish == "" {
			return false
		}
		c.finish = finish
	}
	return true
}

func (c *wireCompletion) fragment(call fields) bool {
	index := len(c.calls)
	if c.stream {
		n, ok := count(call["index"])
		if !ok || n > index || !only(call, "index", "id", "type", "function") {
			return false
		}
		index = n
	} else if !only(call, "id", "type", "function") {
		return false
	}
	fn, _ := call["function"].(fields)
	if !only(fn, "name", "arguments") {
		return false
	}
	if index == len(c.calls) {
		id, _ := call["id"].(string)
		name, _ := fn["name"].(string)
		if index >= 128 || call["type"] != "function" || !fixtureID.MatchString(id) || name == "" {
			return false
		}
		c.calls = append(c.calls, &callParts{id: id, name: name})
	} else if len(call) != 2 || len(fn) != 1 {
		return false
	}
	args, ok := fn["arguments"].(string)
	if !ok {
		return false
	}
	if c.qualification {
		// Tool argument whitespace is insignificant. Reject duplicate keys
		// before normalizing the history returned to the caller.
		if gateway.ValidateUniqueJSON([]byte(args)) != nil {
			return false
		}
		args = compact([]byte(args))
	}
	c.calls[index].args.WriteString(args)
	return true
}

func (c *wireCompletion) decode(data []byte, model string) bool {
	if !c.stream {
		return c.packet(data, model)
	}
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	valid := true
	for len(data) > 0 {
		record, rest, complete := bytes.Cut(data, []byte("\n\n"))
		if !complete {
			return false
		}
		data = rest
		frame, ok := bytes.CutPrefix(record, []byte("data:"))
		if !ok || bytes.ContainsAny(frame, "\r\n") {
			valid = false
			continue
		}
		frame = bytes.TrimSpace(frame)
		if bytes.Equal(frame, []byte("[DONE]")) {
			if c.done || !c.usageSeen || c.finish == "" {
				valid = false
			}
			c.done = true
		} else if !c.packet(frame, model) {
			valid = false
		}
	}
	return valid && c.done
}

// PrepareQualification checks the exact body before a caller reserves spend.
// This strict, non-streaming operation does not change GenerateTurn, grant
// route admission, or expose the credential to the caller.
func (p *Provider) PrepareQualification(req gateway.TurnRequest, limit int) (func(context.Context) (gateway.TurnResult, error), error) {
	if p.fixture != nil || !strings.HasPrefix(p.baseURL, "https://") ||
		(req.Effort != gateway.EffortLow && req.Effort != gateway.EffortMedium) ||
		(len(req.Tools) == 0 && len(req.OutputSchema) == 0) || gateway.ValidateWireRequest(req) != nil {
		return nil, gateway.ErrBadRequest{}
	}
	body, err := p.encodeTurn(req, true)
	if err != nil || len(body) > limit {
		return nil, gateway.ErrBadRequest{}
	}
	return func(ctx context.Context) (gateway.TurnResult, error) {
		ctx, cancel := p.deadline(ctx)
		defer cancel()
		data, header, err := p.do(ctx, http.MethodPost, "/chat/completions", body)
		if err != nil {
			return gateway.TurnResult{}, err
		}
		c := wireCompletion{qualification: true}
		out, err := p.strictResult(ctx, req, data, header, nil, &c)
		if c.modelMatched {
			out.ModelFamily, out.ModelID = Family, p.model
		}
		return out, err
	}, nil
}

func (p *Provider) fixtureResult(ctx context.Context, req gateway.TurnRequest, data []byte, header http.Header, readErr error) (gateway.TurnResult, error) {
	return p.strictResult(ctx, req, data, header, readErr, &wireCompletion{stream: p.fixture.Streaming})
}

func (p *Provider) strictResult(ctx context.Context, req gateway.TurnRequest, data []byte, header http.Header, readErr error, c *wireCompletion) (gateway.TurnResult, error) {
	valid := c.decode(data, p.model)
	if readErr != nil {
		return gateway.TurnResult{}, gateway.NotRetryable(readErr, c.usage)
	}
	if ctx.Err() != nil {
		return gateway.TurnResult{}, gateway.NotRetryable(gateway.ErrorForTransport(ctx, ctx.Err()), c.usage)
	}
	expected := "application/json"
	if c.stream {
		expected = "text/event-stream"
	}
	media, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	if valid && err == nil && media == expected && c.usage != nil && c.usage.OutputTokens <= req.MaxOutputTokens {
		result, err := c.terminal(req)
		if err != nil {
			return gateway.TurnResult{}, gateway.NotRetryable(err, c.usage)
		}
		return result, nil
	}
	bad := gateway.ErrBadResponse{Message: "Compatible fixture failed its wire, usage or strict schema contract."}
	return gateway.TurnResult{}, gateway.NotRetryable(bad, c.usage)
}

func (c *wireCompletion) terminal(req gateway.TurnRequest) (gateway.TurnResult, error) {
	bad := gateway.ErrBadResponse{Message: "Invalid compatible fixture terminal response."}
	result := gateway.TurnResult{ProviderRequestID: c.id, UsageKnown: true, Usage: *c.usage, RawStopCode: c.finish}
	switch c.finish {
	case "length":
		result.StopReason = gateway.StopMaxTokens
	case "content_filter":
		result.StopReason = gateway.StopFiltered
	case "tool_calls":
		result.StopReason = gateway.StopToolUse
	case "stop":
		result.StopReason = gateway.StopEnd
	default:
		return gateway.TurnResult{}, bad
	}
	if c.refused {
		result.StopReason = gateway.StopRefused
	}
	switch result.StopReason {
	case gateway.StopEnd:
		if len(c.calls) != 0 || len(req.OutputSchema) == 0 {
			return gateway.TurnResult{}, bad
		}
		data := json.RawMessage(c.content.String())
		if gateway.ValidateUniqueJSON(data) != nil {
			return gateway.TurnResult{}, bad
		}
		if gateway.ValidateStrictObject(req.OutputSchema, data) != nil {
			return gateway.TurnResult{}, ErrStrictSchemaGap
		}
		result.StructuredOutput = data
	case gateway.StopToolUse:
		if len(c.calls) == 0 || c.content.Len() != 0 {
			return gateway.TurnResult{}, bad
		}
		schemas := make(map[string]json.RawMessage)
		for _, tool := range req.Tools {
			schemas[tool.Name] = tool.Schema
		}
		used := make(map[string]bool)
		for _, m := range req.Messages {
			for _, b := range m.Blocks {
				if b.Kind == gateway.BlockToolUse {
					used[b.ID] = true
				}
			}
		}
		for _, call := range c.calls {
			args := json.RawMessage(call.args.String())
			if used[call.id] || schemas[call.name] == nil || gateway.ValidateUniqueJSON(args) != nil || !canonicalArguments(args) {
				return gateway.TurnResult{}, bad
			}
			if gateway.ValidateStrictObject(schemas[call.name], args) != nil {
				return gateway.TurnResult{}, ErrStrictSchemaGap
			}
			used[call.id] = true
			result.Blocks = append(result.Blocks, gateway.Block{Kind: gateway.BlockToolUse, ID: call.id, Name: call.name, Arguments: args})
		}
	}
	return result, nil
}
