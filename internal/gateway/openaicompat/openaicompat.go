// Package openaicompat is the gateway adapter for any server that speaks the
// chat completions format with tool calling: hosted providers and self-hosted
// servers alike. It uses plain net/http.
//
// What the adapter promises:
//   - The credential, if any, is read from a file and sent only in the
//     Authorization header. A keyless local server needs no file.
//   - Tool arguments that are not a JSON object are an error. The adapter never
//     replaces them with an empty object.
//   - A turn cut off by the token limit returns no tool calls.
//   - Nothing from a response body is placed in an error except a short,
//     redacted message, and nothing is logged.
package openaicompat

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

const (
	// Family is the provider family name used in configuration.
	Family = "openai_compatible"
	// DefaultTimeout applies only when the caller's context has no deadline.
	DefaultTimeout = 10 * time.Minute

	defaultMaxResponseBytes = 8 << 20
	maxErrorBodyBytes       = 64 << 10
)

var modelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,127}$`)

// Config holds the adapter settings. Only the path of the credential file is
// given here, never the credential.
type Config struct {
	Fixture *FixtureProfile `json:"-"`
	// CredentialFile is optional: some local servers need no key.
	CredentialFile string
	// BaseURL is the API root, for example https://api.example.com/v1.
	BaseURL string
	Model   string
	// AllowInsecureHTTP allows http to a host that is not on this machine.
	AllowInsecureHTTP bool
	// MaxTokensField names the request field for the output limit:
	// "max_tokens" (the default, understood by most servers) or
	// "max_completion_tokens" (required by some hosted models).
	MaxTokensField   string
	Timeout          time.Duration
	MaxResponseBytes int64
}

// FixtureProfile describes a synthetic loopback peer only. It is deliberately
// absent from gateway configuration files and never takes a credential.
type FixtureProfile struct {
	Endpoint                                        string
	Capabilities                                    gateway.RouteCapabilities
	CertificateDER                                  []byte
	IsolatedLocal                                   bool
	Server, Weights, Quantization, Template, Parser string
}

// Provider is the OpenAI-compatible adapter.
type Provider struct {
	fixture       *gateway.RouteCapabilities
	responseLimit int64
	client        *http.Client
	baseURL       string
	model         string
	key           string
	tokensField   string
	timeout       time.Duration
	identity      gateway.ProviderIdentity
}

var (
	_ gateway.Provider       = (*Provider)(nil)
	_ gateway.SecretHolder   = (*Provider)(nil)
	_ gateway.IdentityHolder = (*Provider)(nil)
)

// New reads the credential file, if one is configured, and builds the client.
func New(cfg Config) (*Provider, error) {
	if cfg.Fixture != nil && (cfg.CredentialFile != "" || cfg.AllowInsecureHTTP) {
		return nil, errors.New("Fixture routes require keyless, restricted transport.")
	}
	var key string
	if cfg.CredentialFile != "" {
		var err error
		if key, err = gateway.ReadSecretFile(cfg.CredentialFile); err != nil {
			return nil, err
		}
	}
	if cfg.BaseURL == "" {
		return nil, errors.New("The provider base URL is required.")
	}
	base, err := gateway.ValidateBaseURL(cfg.BaseURL, cfg.AllowInsecureHTTP)
	if err != nil {
		return nil, err
	}
	if !modelPattern.MatchString(cfg.Model) {
		return nil, errors.New("A valid model id is required.")
	}
	tokensField := cfg.MaxTokensField
	switch tokensField {
	case "":
		tokensField = "max_tokens"
	case "max_tokens", "max_completion_tokens":
	default:
		return nil, errors.New("The output token field must be max_tokens or max_completion_tokens.")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	maxBytes := cfg.MaxResponseBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxResponseBytes
	}
	p := &Provider{
		client:      gateway.NewHTTPClient(gateway.HTTPClientOptions{MaxResponseBytes: maxBytes}),
		baseURL:     base.String(),
		model:       cfg.Model,
		key:         key,
		tokensField: tokensField,
		timeout:     timeout,
		identity: gateway.NewProviderIdentity(Family, base.String(), cfg.Model,
			"max_tokens_field="+tokensField, fmt.Sprintf("allow_insecure_http=%t", cfg.AllowInsecureHTTP)),
	}
	if cfg.Fixture != nil {
		if err := p.bindFixture(*cfg.Fixture, maxBytes); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (*Provider) Name() string { return Family }

// Identity names the model and address this provider uses. It holds no credential.
func (p *Provider) Identity() (gateway.ProviderIdentity, bool) { return p.identity, true }

// Secrets returns the credential, if there is one.
func (p *Provider) Secrets() []string {
	if p.key == "" {
		return nil
	}
	return []string{p.key}
}

// Probe lists the models: a free call that checks the address and the key.
func (p *Provider) Probe(ctx context.Context) error {
	ctx, cancel := p.deadline(ctx)
	defer cancel()
	_, _, err := p.do(ctx, http.MethodGet, "/models", nil)
	return err
}

func (p *Provider) deadline(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok && p.fixture == nil {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, p.timeout)
}

// do sends one request, once, and returns the body of a successful answer. A
// failed answer becomes a typed error.
func (p *Provider) do(ctx context.Context, method, path string, body []byte) ([]byte, http.Header, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, p.baseURL+path, reader)
	if err != nil {
		return nil, nil, gateway.ErrBadRequest{Message: "The provider request could not be built."}
	}
	request.Header.Set("Accept", "application/json")
	if p.fixture != nil && p.fixture.Streaming && body != nil {
		request.Header.Set("Accept", "text/event-stream")
	}
	request.Header.Set("User-Agent", "fartex-gateway")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if p.key != "" {
		request.Header.Set("Authorization", "Bearer "+p.key)
	}
	response, err := p.client.Do(request)
	if err != nil {
		if p.fixture != nil {
			return nil, nil, gateway.NotRetryable(gateway.ErrorForTransport(ctx, err), nil)
		}
		return nil, nil, gateway.ErrorForTransport(ctx, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(response.Body, maxErrorBodyBytes))
		retryAfter := gateway.ParseRetryAfter(response.Header.Get("Retry-After"), time.Now())
		if p.fixture != nil {
			return nil, nil, gateway.FixtureStatus(response.StatusCode, retryAfter)
		}
		return nil, nil, gateway.ErrorForStatus(response.StatusCode, retryAfter, errorMessage(detail), p.Secrets())
	}
	if p.fixture != nil {
		data, err := io.ReadAll(io.LimitReader(response.Body, p.responseLimit+1))
		if int64(len(data)) > p.responseLimit {
			err = gateway.ErrResponseTooLarge
		}
		if err != nil {
			return data, response.Header, gateway.NotRetryable(gateway.ErrorForTransport(ctx, err), nil)
		}
		return data, response.Header, nil
	}
	data, err := io.ReadAll(response.Body)
	if err != nil {
		// The answer began to arrive, so the provider may bill for it: no retry.
		return nil, nil, gateway.NotRetryable(gateway.ErrorForTransport(ctx, err), nil)
	}
	return data, response.Header, nil
}

// errorMessage pulls the human message out of an error body, if it has one.
func errorMessage(body []byte) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return ""
	}
	return parsed.Error.Message
}

// ---- request ----

type chatMessage struct {
	Role       string         `json:"role"`
	Content    *string        `json:"content"`
	ToolCalls  []chatToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
}

type chatToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function chatFunctionCall `json:"function"`
}

type chatFunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type chatTool struct {
	Type     string       `json:"type"`
	Function chatFunction `json:"function"`
}

type chatFunction struct {
	Strict      bool            `json:"strict,omitempty"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

func (p *Provider) buildBody(req gateway.TurnRequest) ([]byte, error) {
	return p.encodeTurn(req, false)
}

func (p *Provider) encodeTurn(req gateway.TurnRequest, qualification bool) ([]byte, error) {
	if p.fixture != nil {
		if err := validateCapabilities(req, *p.fixture); err != nil {
			return nil, err
		}
	}
	messages, err := buildMessages(req)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"model":    p.model,
		"messages": messages,
		"stream":   false,
	}
	body[p.tokensField] = req.MaxOutputTokens
	if qualification {
		body["reasoning_effort"] = req.Effort
	}
	if p.fixture != nil {
		body["store"] = false
		if p.fixture.Streaming {
			body["stream"] = true
			body["stream_options"] = map[string]bool{"include_usage": true}
		}
	}
	if p.fixture != nil || qualification {
		if len(req.OutputSchema) != 0 {
			body["response_format"] = map[string]any{
				"type":        "json_schema",
				"json_schema": map[string]any{"name": "result", "strict": true, "schema": req.OutputSchema},
			}
		}
	}
	if len(req.Tools) > 0 {
		tools := make([]chatTool, 0, len(req.Tools))
		for _, tool := range req.Tools {
			tools = append(tools, chatTool{Type: "function", Function: chatFunction{
				Name: tool.Name, Description: tool.Description, Parameters: tool.Schema, Strict: p.fixture != nil || qualification,
			}})
		}
		body["tools"] = tools
		body["tool_choice"] = "auto"
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(body); err != nil {
		return nil, gateway.ErrBadRequest{Message: "The turn could not be encoded."}
	}
	return out.Bytes(), nil
}

func buildMessages(req gateway.TurnRequest) ([]chatMessage, error) {
	if len(req.Messages) == 0 || req.Messages[0].Role != gateway.RoleUser {
		return nil, gateway.ErrBadRequest{Message: "A turn must start with a user message."}
	}
	if req.Messages[len(req.Messages)-1].Role == gateway.RoleAssistant {
		return nil, gateway.ErrBadRequest{Message: "A turn must not end with an assistant message."}
	}
	var out []chatMessage
	if strings.TrimSpace(req.System) != "" {
		system := req.System
		out = append(out, chatMessage{Role: "system", Content: &system})
	}
	for _, message := range req.Messages {
		switch message.Role {
		case gateway.RoleUser:
			text := joinText(message.Blocks)
			out = append(out, chatMessage{Role: "user", Content: &text})
		case gateway.RoleAssistant:
			// Provider state from another adapter is not ours to use.
			assistant := chatMessage{Role: "assistant"}
			if text := joinText(message.Blocks); text != "" {
				assistant.Content = &text
			}
			for _, block := range message.Blocks {
				if block.Kind == gateway.BlockToolUse {
					assistant.ToolCalls = append(assistant.ToolCalls, chatToolCall{
						ID: block.ID, Type: "function",
						Function: chatFunctionCall{Name: block.Name, Arguments: compact(block.Arguments)},
					})
				}
			}
			if assistant.Content == nil && len(assistant.ToolCalls) == 0 {
				return nil, gateway.ErrBadRequest{Message: "An assistant message has no content the provider accepts."}
			}
			out = append(out, assistant)
		case gateway.RoleTool:
			for _, block := range message.Blocks {
				if block.Kind != gateway.BlockToolResult {
					continue
				}
				content := block.Text
				if len(block.Result) > 0 {
					if content != "" {
						content += "\n"
					}
					content += compact(block.Result)
				}
				out = append(out, chatMessage{Role: "tool", ToolCallID: block.ToolUseID, Content: &content})
			}
		}
	}
	return out, nil
}

func joinText(blocks []gateway.Block) string {
	var parts []string
	for _, block := range blocks {
		if block.Kind == gateway.BlockText && strings.TrimSpace(block.Text) != "" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func compact(raw json.RawMessage) string {
	var out bytes.Buffer
	if json.Compact(&out, raw) != nil {
		return string(raw)
	}
	return out.String()
}

// ---- response ----

type chatResponse struct {
	ID      string `json:"id"`
	Choices []struct {
		Message *struct {
			Content   json.RawMessage `json:"content"`
			Refusal   *string         `json:"refusal"`
			ToolCalls []struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function *struct {
					Name      string          `json:"name"`
					Arguments json.RawMessage `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     *int `json:"prompt_tokens"`
		CompletionTokens *int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (p *Provider) GenerateTurn(ctx context.Context, req gateway.TurnRequest) (gateway.TurnResult, error) {
	body, err := p.buildBody(req)
	if err != nil {
		return gateway.TurnResult{}, err
	}
	ctx, cancel := p.deadline(ctx)
	defer cancel()
	data, header, err := p.do(ctx, http.MethodPost, "/chat/completions", body)
	if p.fixture != nil && (err == nil || len(data) != 0) {
		return p.fixtureResult(ctx, req, data, header, err)
	}
	if err != nil {
		return gateway.TurnResult{}, err
	}
	var response chatResponse
	if err := json.Unmarshal(data, &response); err != nil {
		return gateway.TurnResult{}, gateway.ErrBadResponse{Message: "The provider answer is not valid JSON of the expected shape."}
	}
	result, err := p.result(req, response, header)
	if err != nil {
		// The server answered with 200, so it may bill for this answer. Report the
		// usage it gave and do not retry.
		var usage *gateway.Usage
		if u := responseUsage(response); u != (gateway.Usage{}) {
			usage = &u
		}
		return gateway.TurnResult{}, gateway.NotRetryable(err, usage)
	}
	return result, nil
}

func responseUsage(response chatResponse) gateway.Usage {
	var usage gateway.Usage
	if response.Usage != nil {
		if response.Usage.PromptTokens != nil {
			usage.InputTokens = max(0, *response.Usage.PromptTokens)
		}
		if response.Usage.CompletionTokens != nil {
			usage.OutputTokens = max(0, *response.Usage.CompletionTokens)
		}
	}
	return usage
}

func (p *Provider) result(req gateway.TurnRequest, response chatResponse, header http.Header) (gateway.TurnResult, error) {
	if response.Error != nil {
		return gateway.TurnResult{}, gateway.ErrBadResponse{Message: "The provider answered 200 with an error: " + gateway.CleanDetail(response.Error.Message, p.Secrets())}
	}
	if len(response.Choices) == 0 || response.Choices[0].Message == nil {
		return gateway.TurnResult{}, gateway.ErrBadResponse{Message: "The provider answer holds no choice."}
	}
	choice := response.Choices[0]
	message := choice.Message

	text, err := contentText(message.Content)
	if err != nil {
		return gateway.TurnResult{}, err
	}
	refused := message.Refusal != nil && strings.TrimSpace(*message.Refusal) != ""
	finish := ""
	if choice.FinishReason != nil {
		finish = *choice.FinishReason
	}

	var stop gateway.StopReason
	switch finish {
	case "stop":
		stop = gateway.StopEnd
		// Some servers say "stop" when they mean a tool turn.
		if len(message.ToolCalls) > 0 {
			stop = gateway.StopToolUse
		}
	case "tool_calls", "function_call":
		stop = gateway.StopToolUse
	case "length":
		stop = gateway.StopMaxTokens
	case "content_filter":
		stop = gateway.StopFiltered
	default:
		return gateway.TurnResult{}, gateway.ErrBadResponse{Message: "The provider ended the turn for a reason the gateway does not handle."}
	}
	if refused {
		stop = gateway.StopRefused
		if text == "" {
			text = strings.TrimSpace(*message.Refusal)
		}
	}

	var blocks []gateway.Block
	if text != "" {
		blocks = append(blocks, gateway.Block{Kind: gateway.BlockText, Text: text})
	}
	// Tool calls count only when the turn stopped to use tools. After a length
	// stop they may be cut off, and after a refusal they are not wanted.
	if stop == gateway.StopToolUse {
		used := map[string]bool{}
		for _, m := range req.Messages {
			for _, b := range m.Blocks {
				if b.Kind == gateway.BlockToolUse {
					used[b.ID] = true
				}
			}
		}
		if len(message.ToolCalls) == 0 {
			return gateway.TurnResult{}, gateway.ErrBadResponse{Message: "The provider stopped to use a tool but sent no tool call."}
		}
		for _, call := range message.ToolCalls {
			if (call.Type != "" && call.Type != "function") || call.Function == nil || call.Function.Name == "" {
				return gateway.TurnResult{}, gateway.ErrBadResponse{Message: "The provider sent a tool call the gateway cannot use."}
			}
			arguments, err := toolArguments(call.Function.Arguments)
			if err != nil {
				return gateway.TurnResult{}, err
			}
			id := call.ID
			if id == "" || len(id) > 200 || used[id] {
				if id, err = newCallID(used); err != nil {
					return gateway.TurnResult{}, gateway.ErrBadResponse{Message: "A tool call id could not be made."}
				}
			}
			used[id] = true
			blocks = append(blocks, gateway.Block{Kind: gateway.BlockToolUse, ID: id, Name: call.Function.Name, Arguments: arguments})
		}
	}

	result := gateway.TurnResult{Blocks: blocks, StopReason: stop, ProviderRequestID: gateway.CleanRequestID(response.ID)}
	if id := gateway.CleanRequestID(header.Get("X-Request-Id")); id != "" {
		result.ProviderRequestID = id
	}
	// Servers may leave usage out. Then the counts stay zero.
	result.Usage = responseUsage(response)
	return result, nil
}

// contentText reads message content: null, a string, or a list of text parts.
func contentText(raw json.RawMessage) (string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return "", nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var out strings.Builder
		for _, part := range parts {
			if part.Type == "text" || part.Type == "" {
				out.WriteString(part.Text)
			}
		}
		return out.String(), nil
	}
	return "", gateway.ErrBadResponse{Message: "The provider message content has an unexpected shape."}
}

// toolArguments turns the arguments of a tool call into one JSON object.
// Arguments usually arrive as a string holding JSON, and sometimes as an
// object. An empty string means no arguments. Anything else is an error: a
// guess here would make the model's call look different from what it sent.
func toolArguments(raw json.RawMessage) (json.RawMessage, error) {
	bad := gateway.ErrBadResponse{Message: "The model sent tool arguments that are not a valid JSON object."}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return json.RawMessage(`{}`), nil
	}
	if raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return nil, bad
		}
		raw = bytes.TrimSpace([]byte(text))
		if len(raw) == 0 {
			return json.RawMessage(`{}`), nil
		}
	}
	if raw[0] != '{' || !json.Valid(raw) {
		return nil, bad
	}
	return json.RawMessage(append([]byte(nil), raw...)), nil
}

func newCallID(used map[string]bool) (string, error) {
	for range 8 {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		id := "call_" + hex.EncodeToString(b[:])
		if !used[id] {
			return id, nil
		}
	}
	return "", errors.New("no unique id")
}
