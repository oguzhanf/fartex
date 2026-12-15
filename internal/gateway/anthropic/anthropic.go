// Package anthropic is the gateway adapter for the Anthropic Messages API. It
// uses the official Go SDK for deployed providers. The separate synthetic
// fixture path exercises the proposed Messages contract with net/http.
//
// What the adapter promises:
//   - The credential is read from a file and sent only in the auth header. The
//     SDK is told not to read the environment or any profile file.
//   - The SDK does not retry. Retries, with backoff and a deadline, belong to the
//     gateway.
//   - A turn is streamed and assembled with the SDK's own accumulator. A stream
//     that ends before message_stop is an error, never a partial turn.
//   - Thinking blocks go back to the provider exactly as they came, in order, in
//     one provider_state block.
//   - No sampling parameters, no forced tool choice, no prefill.
//   - Nothing from a provider response body is placed in an error except a short,
//     redacted message, and nothing is logged.
package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"net/http"
	"reflect"
	"regexp"
	"strings"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/anthropics/anthropic-sdk-go/packages/param"

	"github.com/oguzhanf/fartex/internal/gateway"
)

const (
	// Family is the provider family name used in configuration.
	Family = "anthropic"
	// DefaultModel is the suggested model id. Model ids are configuration: exact
	// strings, no date suffix added here.
	DefaultModel   = "claude-opus-5-5"
	DefaultBaseURL = "https://api.anthropic.com"
	// DefaultTimeout applies only when the caller's context has no deadline.
	DefaultTimeout = 10 * time.Minute

	defaultMaxResponseBytes = 16 << 20
	stateTag                = "anthropic.messages.v1"
)

// A model id is one path segment: no slash, no "..", no characters that need
// escaping. The SDK escapes the id in the one URL that holds it, and this check
// keeps a bad id from reaching it at all.
var modelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// FixtureConfig is the synthetic, loopback-only Messages wire policy. It has
// no live credentials and cannot be selected from a gateway provider file.
type FixtureConfig struct {
	APIVersion, Thinking, RouteID string
	AllowedEfforts                []gateway.Effort
	MaxOutputTokens               int
	IdleTimeout                   time.Duration
	CacheSystem                   string
	CacheTools                    []gateway.Tool
}

// Config holds the adapter settings. Only the path of the credential file is
// given here, never the credential.
type Config struct {
	Fixture           *FixtureConfig
	CredentialSource  string
	CredentialFile    string
	BaseURL           string // default DefaultBaseURL
	Model             string // default DefaultModel
	AllowInsecureHTTP bool   // allow http to a non-loopback host
	Timeout           time.Duration
	MaxResponseBytes  int64
	// ResponseHeaderTimeout bounds the wait for the first response bytes. Zero
	// means 2 minutes. A timeout here is not retried: the request was accepted
	// and the provider may be working on it.
	ResponseHeaderTimeout time.Duration
}

// Provider is the Anthropic adapter.
type Provider struct {
	fixture  *fixtureWire
	client   sdk.Client
	model    string
	key      string
	timeout  time.Duration
	identity gateway.ProviderIdentity
}

var (
	_ gateway.Provider       = (*Provider)(nil)
	_ gateway.SecretHolder   = (*Provider)(nil)
	_ gateway.IdentityHolder = (*Provider)(nil)
)

// New reads the credential file and builds the client.
func New(cfg Config) (*Provider, error) {
	if cfg.Fixture != nil {
		return newFixture(cfg)
	}
	if cfg.CredentialSource != "" && cfg.CredentialSource != "file" {
		return nil, errors.New("Unsupported Anthropic credential source.")
	}
	key, err := gateway.ReadSecretFile(cfg.CredentialFile)
	if err != nil {
		return nil, err
	}
	baseURL := cfg.BaseURL
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	base, err := gateway.ValidateBaseURL(baseURL, cfg.AllowInsecureHTTP)
	if err != nil {
		return nil, err
	}
	model := cfg.Model
	if model == "" {
		model = DefaultModel
	}
	if !modelPattern.MatchString(model) || strings.Contains(model, "..") {
		return nil, errors.New("The model id is not valid.")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	httpClient := gateway.NewHTTPClient(gateway.HTTPClientOptions{
		MaxResponseBytes:      cmpOr(cfg.MaxResponseBytes, defaultMaxResponseBytes),
		ResponseHeaderTimeout: cmpDuration(cfg.ResponseHeaderTimeout, 2*time.Minute),
	})
	client := sdk.NewClient(
		// Without this the SDK reads ANTHROPIC_API_KEY, ANTHROPIC_AUTH_TOKEN,
		// ANTHROPIC_BASE_URL, ANTHROPIC_PROFILE and profile files.
		option.WithoutEnvironmentDefaults(),
		option.WithAPIKey(key),
		option.WithBaseURL(base.String()+"/"),
		// The gateway retries. The SDK would retry 429 and 5xx on its own.
		option.WithMaxRetries(0),
		option.WithHTTPClient(httpClient),
		// The SDK also reads ANTHROPIC_OPEN_TELEMETRY* from the environment, even
		// with WithoutEnvironmentDefaults, and could capture request content in a
		// span or add trace headers. The gateway wants neither.
		option.WithoutOpenTelemetry(),
	)
	identity := gateway.NewProviderIdentity(Family, base.String(), model, fmt.Sprintf("allow_insecure_http=%t", cfg.AllowInsecureHTTP))
	return &Provider{client: client, model: model, key: key, timeout: timeout, identity: identity}, nil
}

func cmpDuration(value, fallback time.Duration) time.Duration {
	if value > 0 {
		return value
	}
	return fallback
}

func cmpOr(value, fallback int64) int64 {
	if value > 0 {
		return value
	}
	return fallback
}

func (*Provider) Name() string { return Family }

// Identity names the model and address this provider uses. It holds no credential.
func (p *Provider) Identity() (gateway.ProviderIdentity, bool) { return p.identity, true }

// Secrets returns the credential, so the gateway can redact and refuse it.
func (p *Provider) Secrets() []string {
	if p.fixture != nil {
		return nil
	}
	return []string{p.key}
}

// Probe checks the credential and the model id with the free model lookup. It
// spends no tokens.
func (p *Provider) Probe(ctx context.Context) error {
	if p.fixture != nil {
		return gateway.ErrUnavailable{Message: "Synthetic fixtures do not support live probes."}
	}
	ctx, cancel := p.deadline(ctx)
	defer cancel()
	if _, err := p.client.Models.Get(ctx, p.model, sdk.ModelGetParams{}); err != nil {
		return p.classify(ctx, err)
	}
	return nil
}

func (p *Provider) deadline(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, p.timeout)
}

func (p *Provider) GenerateTurn(ctx context.Context, req gateway.TurnRequest) (gateway.TurnResult, error) {
	if p.fixture != nil {
		return p.generateFixture(ctx, req)
	}
	params, err := p.buildParams(req)
	if err != nil {
		return gateway.TurnResult{}, err
	}
	ctx, cancel := p.deadline(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return gateway.TurnResult{}, p.classify(ctx, err)
	}

	stream := p.client.Messages.NewStreaming(ctx, params)
	defer stream.Close()
	var message sdk.Message
	complete := map[int64]bool{}
	finished, started := false, false
	starts := int64(0)
	// After message_start the provider may bill for output, so every failure from
	// then on is marked NotRetryable and carries the usage the provider gave.
	fail := func(err error) error {
		if !started {
			return err
		}
		usage := usageOf(message)
		return gateway.NotRetryable(err, &usage)
	}
	for stream.Next() {
		event := stream.Current()
		switch event.Type {
		case "message_start":
			started = true
		case "content_block_start":
			// Blocks start in order, one after the other. The SDK checks this as
			// well. The adapter keeps its own count, because it keys the finished
			// blocks by index and reads them by position.
			if event.Index != starts {
				return gateway.TurnResult{}, fail(gateway.ErrBadResponse{Message: "The provider sent content blocks out of order."})
			}
			starts++
		}
		if err := message.Accumulate(event); err != nil {
			return gateway.TurnResult{}, fail(gateway.ErrBadResponse{Message: "The provider sent a stream the gateway could not assemble."})
		}
		switch event.Type {
		case "content_block_stop":
			if event.Index < 0 || event.Index >= starts {
				return gateway.TurnResult{}, fail(gateway.ErrBadResponse{Message: "The provider stopped a content block that did not start."})
			}
			complete[event.Index] = true
		case "message_stop":
			finished = true
		}
	}
	if err := stream.Err(); err != nil {
		return gateway.TurnResult{}, fail(p.classify(ctx, err))
	}
	if !finished {
		return gateway.TurnResult{}, fail(gateway.ErrUnavailable{Message: "The provider closed the stream before the turn was complete."})
	}
	result, err := p.result(message, complete)
	if err != nil {
		return gateway.TurnResult{}, fail(err)
	}
	return result, nil
}

// usageOf reads the token counts of a message, cache tokens included.
func usageOf(message sdk.Message) gateway.Usage {
	usage := message.Usage
	return gateway.Usage{
		InputTokens:  int(usage.InputTokens + usage.CacheCreationInputTokens + usage.CacheReadInputTokens),
		OutputTokens: int(usage.OutputTokens),
	}
}

// result turns an assembled message into a gateway turn result. The stop reason
// is read before any content.
func (p *Provider) result(message sdk.Message, complete map[int64]bool) (gateway.TurnResult, error) {
	var stop gateway.StopReason
	switch message.StopReason {
	case sdk.StopReasonEndTurn, sdk.StopReasonStopSequence:
		stop = gateway.StopEnd
	case sdk.StopReasonToolUse:
		stop = gateway.StopToolUse
	case sdk.StopReasonMaxTokens, sdk.StopReasonModelContextWindowExceeded:
		stop = gateway.StopMaxTokens
	case sdk.StopReasonRefusal:
		stop = gateway.StopRefused
	default:
		// pause_turn belongs to server tools, which are never enabled here.
		return gateway.TurnResult{}, gateway.ErrBadResponse{Message: "The provider stopped the turn for a reason the gateway does not handle."}
	}

	// Keep only blocks that finished. A tool call is kept only when the turn
	// stopped to use tools: after max_tokens or a refusal it may be cut off, and
	// the SDK would turn its broken input into {}.
	var kept []sdk.ContentBlockUnion
	var thinking bool
	for i, block := range message.Content {
		if !complete[int64(i)] {
			continue
		}
		switch block.Type {
		case "text":
			kept = append(kept, block)
		case "thinking", "redacted_thinking":
			thinking = true
			kept = append(kept, block)
		case "tool_use":
			if stop == gateway.StopToolUse {
				kept = append(kept, block)
			}
		default:
			return gateway.TurnResult{}, gateway.ErrBadResponse{Message: "The provider returned a content block the gateway does not handle."}
		}
	}

	var blocks []gateway.Block
	calls := 0
	seenIDs := map[string]bool{}
	for _, block := range kept {
		switch block.Type {
		case "text":
			if block.Text != "" {
				blocks = append(blocks, gateway.Block{Kind: gateway.BlockText, Text: block.Text})
			}
		case "tool_use":
			arguments := bytes.TrimSpace(block.Input)
			if len(arguments) == 0 || arguments[0] != '{' || !json.Valid(arguments) {
				return gateway.TurnResult{}, gateway.ErrBadResponse{Message: "The provider returned tool input that is not a JSON object."}
			}
			if seenIDs[block.ID] {
				// Refused, not renamed: the provider state names these ids.
				return gateway.TurnResult{}, gateway.ErrBadResponse{Message: "The provider sent two tool calls with the same id."}
			}
			seenIDs[block.ID] = true
			calls++
			blocks = append(blocks, gateway.Block{
				Kind: gateway.BlockToolUse, ID: block.ID, Name: block.Name, Arguments: json.RawMessage(arguments),
			})
		}
	}
	if stop == gateway.StopToolUse && calls == 0 {
		return gateway.TurnResult{}, gateway.ErrBadResponse{Message: "The provider stopped to use a tool but sent no tool call."}
	}
	if thinking {
		state, err := encodeState(kept)
		if err != nil {
			return gateway.TurnResult{}, gateway.ErrBadResponse{Message: "The provider content could not be kept for the next turn."}
		}
		blocks = append([]gateway.Block{{Kind: gateway.BlockProviderState, State: state}}, blocks...)
	}

	return gateway.TurnResult{
		Blocks:            blocks,
		StopReason:        stop,
		Usage:             usageOf(message),
		ProviderRequestID: message.ID,
	}, nil
}

// replayState is the provider_state value: the assistant content as the
// provider sent it, so thinking blocks can be sent back unchanged.
type replayState struct {
	Adapter string            `json:"adapter"`
	Content []json.RawMessage `json:"content"`
}

func encodeState(kept []sdk.ContentBlockUnion) (json.RawMessage, error) {
	state := replayState{Adapter: stateTag}
	for _, block := range kept {
		raw := block.RawJSON()
		if !json.Valid([]byte(raw)) {
			return nil, errors.New("invalid block")
		}
		state.Content = append(state.Content, json.RawMessage(raw))
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(state); err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimSpace(out.Bytes())), nil
}

// classify maps an SDK error to a typed gateway error. It never formats the SDK
// error itself, which holds the request URL and the raw response body.
func (p *Provider) classify(ctx context.Context, err error) error {
	var apiError *sdk.Error
	if errors.As(err, &apiError) {
		status := apiError.StatusCode
		if status < 400 {
			// An error event inside a 200 stream: use the error type.
			status = statusForType(string(apiError.Type()))
		}
		var retryAfter time.Duration
		if apiError.Response != nil {
			retryAfter = gateway.ParseRetryAfter(apiError.Response.Header.Get("Retry-After"), time.Now())
		}
		return gateway.ErrorForStatus(status, retryAfter, errorMessage(apiError.RawJSON()), p.Secrets())
	}
	return gateway.ErrorForTransport(ctx, err)
}

func statusForType(errorType string) int {
	switch errorType {
	case "rate_limit_error":
		return http.StatusTooManyRequests
	case "overloaded_error":
		return 529
	case "api_error":
		return http.StatusInternalServerError
	case "authentication_error":
		return http.StatusUnauthorized
	case "permission_error":
		return http.StatusForbidden
	case "billing_error":
		return http.StatusPaymentRequired
	case "invalid_request_error":
		return http.StatusBadRequest
	case "not_found_error":
		return http.StatusNotFound
	case "timeout_error":
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}

// errorMessage pulls the human message out of an error body, if it has one.
func errorMessage(raw string) string {
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(raw), &body) != nil {
		return ""
	}
	return body.Error.Message
}

// buildParams turns a gateway turn into Messages API parameters.
func (p *Provider) buildParams(req gateway.TurnRequest) (sdk.MessageNewParams, error) {
	messages, err := buildMessages(req.Messages)
	if err != nil {
		return sdk.MessageNewParams{}, err
	}
	params := sdk.MessageNewParams{
		Model:     p.model,
		MaxTokens: int64(req.MaxOutputTokens),
		Messages:  messages,
		// Adaptive thinking. No budget_tokens, no sampling parameters.
		Thinking: sdk.ThinkingConfigParamUnion{OfAdaptive: &sdk.ThinkingConfigAdaptiveParam{}},
	}
	if strings.TrimSpace(req.System) != "" {
		params.System = []sdk.TextBlockParam{{Text: req.System}}
	}
	switch req.Effort {
	case gateway.EffortLow:
		params.OutputConfig.Effort = sdk.OutputConfigEffortLow
	case gateway.EffortMedium:
		params.OutputConfig.Effort = sdk.OutputConfigEffortMedium
	case gateway.EffortHigh:
		params.OutputConfig.Effort = sdk.OutputConfigEffortHigh
	}
	for _, tool := range req.Tools {
		converted, err := buildTool(tool)
		if err != nil {
			return sdk.MessageNewParams{}, err
		}
		params.Tools = append(params.Tools, sdk.ToolUnionParam{OfTool: converted})
	}
	if len(params.Tools) > 0 {
		// Let the model decide. A forced tool choice is not allowed with thinking.
		params.ToolChoice = sdk.ToolChoiceUnionParam{OfAuto: &sdk.ToolChoiceAutoParam{}}
	}
	return params, nil
}

// buildTool converts a tool definition. Tools are strict: the provider checks
// the model's arguments against the schema.
func buildTool(tool gateway.Tool) (*sdk.ToolParam, error) {
	var schema map[string]json.RawMessage
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		return nil, gateway.ErrBadRequest{Message: "A tool schema must be a JSON object."}
	}
	var schemaType string
	if raw, ok := schema["type"]; !ok || json.Unmarshal(raw, &schemaType) != nil || schemaType != "object" {
		return nil, gateway.ErrBadRequest{Message: "A tool schema must describe an object."}
	}
	input := sdk.ToolInputSchemaParam{ExtraFields: map[string]any{}}
	for key, raw := range schema {
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, gateway.ErrBadRequest{Message: "A tool schema must be valid JSON."}
		}
		switch key {
		case "type":
		case "properties":
			input.Properties = value
		case "required":
			list, ok := value.([]any)
			if !ok {
				return nil, gateway.ErrBadRequest{Message: "A tool schema has a required list that is not a list."}
			}
			for _, item := range list {
				name, ok := item.(string)
				if !ok {
					return nil, gateway.ErrBadRequest{Message: "A tool schema has a required name that is not text."}
				}
				input.Required = append(input.Required, name)
			}
		default:
			input.ExtraFields[key] = value
		}
	}
	if _, ok := input.ExtraFields["additionalProperties"]; !ok {
		// Strict tools need a closed object.
		input.ExtraFields["additionalProperties"] = false
	}
	converted := &sdk.ToolParam{Name: tool.Name, InputSchema: input, Strict: sdk.Bool(true)}
	if tool.Description != "" {
		converted.Description = sdk.String(tool.Description)
	}
	return converted, nil
}

// buildMessages converts the turn's messages. Tool results become tool_result
// blocks in a user message, ahead of any user text that follows them.
func buildMessages(messages []gateway.Message) ([]sdk.MessageParam, error) {
	if len(messages) == 0 || messages[0].Role != gateway.RoleUser {
		return nil, gateway.ErrBadRequest{Message: "A turn must start with a user message."}
	}
	if messages[len(messages)-1].Role == gateway.RoleAssistant {
		return nil, gateway.ErrBadRequest{Message: "A turn must not end with an assistant message."}
	}
	var out []sdk.MessageParam
	var results, texts []sdk.ContentBlockParamUnion
	flush := func() error {
		if len(results)+len(texts) == 0 {
			return nil
		}
		out = append(out, sdk.NewUserMessage(append(results, texts...)...))
		results, texts = nil, nil
		return nil
	}
	for _, message := range messages {
		switch message.Role {
		case gateway.RoleUser, gateway.RoleTool:
			for _, block := range message.Blocks {
				switch block.Kind {
				case gateway.BlockText:
					if strings.TrimSpace(block.Text) != "" {
						texts = append(texts, sdk.NewTextBlock(block.Text))
					}
				case gateway.BlockToolResult:
					results = append(results, toolResult(block))
				}
			}
		case gateway.RoleAssistant:
			if err := flush(); err != nil {
				return nil, err
			}
			blocks, err := assistantBlocks(message)
			if err != nil {
				return nil, err
			}
			out = append(out, sdk.NewAssistantMessage(blocks...))
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if len(out) == 0 || out[0].Role != sdk.MessageParamRoleUser {
		return nil, gateway.ErrBadRequest{Message: "A turn needs a user message with content."}
	}
	return out, nil
}

func toolResult(block gateway.Block) sdk.ContentBlockParamUnion {
	result := sdk.ToolResultBlockParam{ToolUseID: block.ToolUseID}
	content := block.Text
	if len(block.Result) > 0 {
		var compact bytes.Buffer
		if err := json.Compact(&compact, block.Result); err == nil {
			if content != "" {
				content += "\n"
			}
			content += compact.String()
		}
	}
	// An empty text block is invalid, so an empty result carries no content.
	if content != "" {
		result.Content = []sdk.ToolResultBlockParamContentUnion{{OfText: &sdk.TextBlockParam{Text: content}}}
	}
	return sdk.ContentBlockParamUnion{OfToolResult: &result}
}

// assistantBlocks rebuilds an assistant message. When the message carries this
// adapter's state, the content comes from the state, byte for byte, after a
// check that it still agrees with the message's tool calls.
func assistantBlocks(message gateway.Message) ([]sdk.ContentBlockParamUnion, error) {
	var state *replayState
	for _, block := range message.Blocks {
		if block.Kind != gateway.BlockProviderState {
			continue
		}
		var candidate replayState
		if json.Unmarshal(block.State, &candidate) != nil || candidate.Adapter != stateTag {
			continue // state from another adapter is not ours to use
		}
		if state != nil {
			return nil, gateway.ErrBadRequest{Message: "An assistant message holds two provider states."}
		}
		state = &candidate
	}
	if state != nil {
		return replay(state, message)
	}
	var out []sdk.ContentBlockParamUnion
	for _, block := range message.Blocks {
		switch block.Kind {
		case gateway.BlockText:
			if strings.TrimSpace(block.Text) != "" {
				out = append(out, sdk.NewTextBlock(block.Text))
			}
		case gateway.BlockToolUse:
			out = append(out, sdk.NewToolUseBlock(block.ID, json.RawMessage(block.Arguments), block.Name))
		}
	}
	if len(out) == 0 {
		return nil, gateway.ErrBadRequest{Message: "An assistant message has no content the provider accepts."}
	}
	return out, nil
}

func replay(state *replayState, message gateway.Message) ([]sdk.ContentBlockParamUnion, error) {
	type toolCall struct {
		ID, Name string
		Input    any
	}
	var fromState, fromBlocks []toolCall
	var out []sdk.ContentBlockParamUnion
	for _, raw := range state.Content {
		var head struct {
			Type  string          `json:"type"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		}
		if json.Unmarshal(raw, &head) != nil {
			return nil, gateway.ErrBadRequest{Message: "The provider state holds a block that is not JSON."}
		}
		switch head.Type {
		case "text", "thinking", "redacted_thinking":
		case "tool_use":
			var input any
			if json.Unmarshal(head.Input, &input) != nil {
				return nil, gateway.ErrBadRequest{Message: "The provider state holds a tool call with invalid input."}
			}
			fromState = append(fromState, toolCall{head.ID, head.Name, input})
		default:
			return nil, gateway.ErrBadRequest{Message: "The provider state holds a block type the gateway does not accept."}
		}
		out = append(out, param.Override[sdk.ContentBlockParamUnion](raw))
	}
	for _, block := range message.Blocks {
		if block.Kind != gateway.BlockToolUse {
			continue
		}
		var input any
		if json.Unmarshal(block.Arguments, &input) != nil {
			return nil, gateway.ErrBadRequest{Message: "A tool call has invalid arguments."}
		}
		fromBlocks = append(fromBlocks, toolCall{block.ID, block.Name, input})
	}
	if len(fromState) != len(fromBlocks) {
		return nil, gateway.ErrBadRequest{Message: "The provider state does not match the tool calls in the message."}
	}
	for i := range fromState {
		if fromState[i].ID != fromBlocks[i].ID || fromState[i].Name != fromBlocks[i].Name ||
			!reflect.DeepEqual(fromState[i].Input, fromBlocks[i].Input) {
			return nil, gateway.ErrBadRequest{Message: "The provider state does not match the tool calls in the message."}
		}
	}
	if len(out) == 0 {
		return nil, gateway.ErrBadRequest{Message: "The provider state holds no content."}
	}
	return out, nil
}
