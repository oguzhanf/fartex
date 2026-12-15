package anthropic

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

type fixtureWire struct {
	policy FixtureConfig
	client *http.Client
	mu     sync.Mutex
	states map[string]continuation
}

type continuation struct {
	binding [32]byte
	content []wireObject
}

type wireObject = map[string]any

func defaultEffort(model string) gateway.Effort {
	if model == "claude-sonnet-5-5" {
		return gateway.EffortHigh
	}
	return gateway.EffortMedium
}

func validateModelOptions(model string, effort gateway.Effort, thinking string) error {
	bad := gateway.ErrBadRequest{Message: "Unsupported Claude model, thinking mode or effort."}
	switch model {
	case "claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5":
	default:
		return bad
	}
	switch effort {
	case "", gateway.EffortLow, gateway.EffortMedium, gateway.EffortHigh:
	case gateway.EffortXHigh, gateway.EffortMax:
		if thinking != "adaptive" {
			return bad
		}
	default:
		return bad
	}
	if thinking == "adaptive" ||
		(thinking == "between_tools" && model == "claude-sonnet-5-5") ||
		(thinking == "disabled" && model == "claude-haiku-5-5") {
		return nil
	}
	return bad
}

func newFixture(cfg Config) (*Provider, error) {
	bad := errors.New("Invalid synthetic Claude fixture configuration.")
	base, err := gateway.ValidateBaseURL(cfg.BaseURL, false)
	if err != nil || !net.ParseIP(base.Hostname()).IsLoopback() || base.Path != "" || base.Port() == "" ||
		cfg.CredentialFile != "" || cfg.CredentialSource != "" || cfg.AllowInsecureHTTP {
		return nil, bad
	}
	policy := *cfg.Fixture
	if policy.APIVersion != "2026-10-21" || policy.RouteID == "" || len(policy.AllowedEfforts) == 0 ||
		policy.MaxOutputTokens < 1 || policy.MaxOutputTokens > gateway.MaxOutputTokens ||
		(policy.CacheSystem == "" && len(policy.CacheTools) > 0) ||
		validateModelOptions(cfg.Model, "", policy.Thinking) != nil {
		return nil, bad
	}
	policy.AllowedEfforts = slices.Clone(policy.AllowedEfforts)
	for _, effort := range policy.AllowedEfforts {
		if effort == "" || validateModelOptions(cfg.Model, effort, "adaptive") != nil {
			return nil, bad
		}
	}
	policy.CacheTools = slices.Clone(policy.CacheTools)
	for i, tool := range policy.CacheTools {
		policy.CacheTools[i].Schema = slices.Clone(tool.Schema)
	}
	policy.IdleTimeout = cmpDuration(policy.IdleTimeout, 30*time.Second)
	metadata, err := json.Marshal(policy)
	if err != nil {
		return nil, bad
	}
	client := gateway.NewHTTPClient(gateway.HTTPClientOptions{
		MaxResponseBytes:      cmpOr(cfg.MaxResponseBytes, defaultMaxResponseBytes),
		ResponseHeaderTimeout: cmpDuration(cfg.ResponseHeaderTimeout, policy.IdleTimeout),
	})
	return &Provider{
		model: cfg.Model, timeout: cmpDuration(cfg.Timeout, DefaultTimeout),
		identity: gateway.NewProviderIdentity(Family, base.String(), cfg.Model, "fixture", string(metadata)),
		fixture:  &fixtureWire{policy: policy, client: client, states: make(map[string]continuation)},
	}, nil
}

// Bind each handle to the prior transcript and the visible assistant blocks.
// The private content stays in this route instance, outside the transcript.
func binding(req gateway.TurnRequest, visible []gateway.Block) [32]byte {
	data, _ := json.Marshal(struct {
		Request gateway.TurnRequest
		Visible []gateway.Block
	}{req, visible})
	return sha256.Sum256(data)
}

func (f *fixtureWire) remember(req gateway.TurnRequest, visible []gateway.Block, content []wireObject) ([]gateway.Block, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.states) >= 64 {
		return nil, gateway.ErrUnavailable{Message: "Synthetic continuation capacity reached."}
	}
	id := rand.Text()
	f.states[id] = continuation{binding(req, visible), content}
	time.AfterFunc(10*time.Minute, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.states, id)
	})
	handle, _ := json.Marshal(id)
	return append([]gateway.Block{{Kind: gateway.BlockProviderState, State: handle}}, visible...), nil
}

func (f *fixtureWire) resume(prefix gateway.TurnRequest, blocks []gateway.Block) ([]wireObject, error) {
	bad := gateway.ErrBadRequest{Message: "Invalid Claude continuation."}
	var id string
	if len(blocks) < 2 || blocks[0].Kind != gateway.BlockProviderState || json.Unmarshal(blocks[0].State, &id) != nil {
		return nil, bad
	}
	f.mu.Lock()
	state, ok := f.states[id]
	f.mu.Unlock()
	if !ok || state.binding != binding(prefix, blocks[1:]) {
		return nil, bad
	}
	return state.content, nil
}

func (f *fixtureWire) messages(req gateway.TurnRequest) ([]wireObject, error) {
	var messages []wireObject
	var user []wireObject
	flush := func() {
		if len(user) > 0 {
			messages = append(messages, wireObject{"role": "user", "content": user})
			user = nil
		}
	}
	for i, m := range req.Messages {
		if m.Role == gateway.RoleAssistant {
			flush()
			prefix := req
			prefix.Messages = req.Messages[:i]
			content, err := f.resume(prefix, m.Blocks)
			if err != nil {
				return nil, err
			}
			messages = append(messages, wireObject{"role": "assistant", "content": content})
			continue
		}
		for _, b := range m.Blocks {
			if b.Kind == gateway.BlockText {
				user = append(user, wireObject{"type": "text", "text": b.Text})
				continue
			}
			text := b.Text
			if len(b.Result) > 0 {
				if text != "" {
					text += "\n"
				}
				text += string(b.Result)
			}
			user = append(user, wireObject{"type": "tool_result", "tool_use_id": b.ToolUseID, "content": text})
		}
	}
	flush()
	return messages, nil
}

func (p *Provider) fixtureBody(req gateway.TurnRequest) ([]byte, error) {
	policy := p.fixture.policy
	bad := gateway.ErrBadRequest{Message: "Invalid Claude fixture request."}
	if req.RunID == "" || !slices.Contains(policy.AllowedEfforts, req.Effort) ||
		validateModelOptions(p.model, req.Effort, policy.Thinking) != nil || gateway.ValidateWireRequest(req) != nil ||
		req.Messages[len(req.Messages)-1].Role == gateway.RoleAssistant {
		return nil, bad
	}
	messages, err := p.fixture.messages(req)
	if err != nil {
		return nil, err
	}
	output := wireObject{"effort": req.Effort}
	if len(req.OutputSchema) > 0 {
		output["format"] = wireObject{"type": "json_schema", "schema": req.OutputSchema}
	}
	body := wireObject{
		"model": p.model, "messages": messages, "stream": true,
		"max_tokens": min(req.MaxOutputTokens, policy.MaxOutputTokens),
		"thinking":   wireObject{"type": policy.Thinking}, "output_config": output,
	}
	system := wireObject{"type": "text", "text": req.System}
	if policy.CacheSystem != "" {
		if req.System != policy.CacheSystem || !reflect.DeepEqual(req.Tools, policy.CacheTools) {
			return nil, bad
		}
		system["cache_control"] = wireObject{"type": "ephemeral"}
	}
	if req.System != "" {
		body["system"] = []wireObject{system}
	}
	if len(req.Tools) > 0 {
		tools := make([]wireObject, 0, len(req.Tools))
		for _, tool := range req.Tools {
			tools = append(tools, wireObject{"name": tool.Name, "description": tool.Description, "input_schema": tool.Schema, "strict": true})
		}
		body["tools"] = tools
		body["tool_choice"] = wireObject{"type": "auto"}
	}
	data, err := json.Marshal(body)
	if err != nil || len(data) > gateway.MaxRequestBytes {
		return nil, bad
	}
	return data, nil
}

func (p *Provider) generateFixture(ctx context.Context, req gateway.TurnRequest) (gateway.TurnResult, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	if req.Effort == "" {
		req.Effort = defaultEffort(p.model)
	}
	data, err := p.fixtureBody(req)
	if err != nil {
		return gateway.TurnResult{}, err
	}
	return p.sendFixture(ctx, req, data, false)
}

func (p *Provider) PrepareFixture(req gateway.TurnRequest) ([]byte, gateway.FixtureSend, error) {
	if p.fixture == nil || p.fixture.policy.RouteID != "fixture-alt" || p.fixture.policy.Thinking != "disabled" {
		return nil, nil, gateway.ErrBadRequest{}
	}
	body, err := p.fixtureBody(req)
	if err != nil {
		return nil, nil, err
	}
	return bytes.Clone(body), func(ctx context.Context, count bool) (gateway.TurnResult, error) {
		ctx, cancel := context.WithTimeout(ctx, p.timeout)
		defer cancel()
		return p.sendFixture(ctx, req, body, count)
	}, nil
}

func (p *Provider) sendFixture(ctx context.Context, req gateway.TurnRequest, data []byte, count bool) (gateway.TurnResult, error) {
	path := "/v1/messages"
	if count {
		path += "/count_tokens"
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, p.identity.BaseURL+path, bytes.NewReader(data))
	if err != nil {
		return gateway.TurnResult{}, gateway.ErrBadRequest{}
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "text/event-stream")
	if count {
		r.Header.Set("Accept", "application/json")
	}
	r.Header.Set("Anthropic-Version", p.fixture.policy.APIVersion)
	resp, err := p.fixture.client.Do(r)
	if err != nil {
		return gateway.TurnResult{}, gateway.NotRetryable(gateway.ErrorForTransport(ctx, err), nil)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		retry := gateway.ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		return gateway.TurnResult{}, gateway.FixtureStatus(resp.StatusCode, retry)
	}
	if count {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 1025))
		if err != nil {
			return gateway.TurnResult{}, gateway.NotRetryable(gateway.ErrorForTransport(ctx, err), nil)
		}
		return gateway.FixtureCount(raw)
	}
	return p.readFixtureStream(ctx, req, resp)
}
