package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
)

const (
	MaxRequestBytes    = 4 << 20
	MaxToolResultBytes = 64 << 10
	MaxOutputTokens    = 40_000

	maxSystemBytes      = 256 << 10
	maxMessages         = 1024
	maxBlocksPerMessage = 128
	maxBlockBytes       = 1 << 20
	// maxStateBlockBytes is the limit for a provider state block in a request. It
	// is larger than maxBlockBytes because the gateway signs the state a provider
	// returns and sends it as a base64 envelope, a third larger than the state.
	maxStateBlockBytes      = 2 << 20
	maxTools                = 128
	maxToolDescriptionBytes = 4 << 10
	maxToolSchemaBytes      = 64 << 10
	maxBlockIDBytes         = 256
)

type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

type BlockKind string

const (
	BlockText          BlockKind = "text"
	BlockToolUse       BlockKind = "tool_use"
	BlockToolResult    BlockKind = "tool_result"
	BlockProviderState BlockKind = "provider_state"
)

type StopReason string

const (
	StopEnd       StopReason = "end"
	StopToolUse   StopReason = "tool_use"
	StopMaxTokens StopReason = "max_tokens"
	StopRefused   StopReason = "refused"
	StopFiltered  StopReason = "filtered"
)

type Effort string

const (
	EffortLow    Effort = "low"
	EffortMedium Effort = "medium"
	EffortHigh   Effort = "high"
	EffortXHigh  Effort = "xhigh"
	EffortMax    Effort = "max"
)

type Block struct {
	Kind      BlockKind       `json:"kind"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	State     json.RawMessage `json:"state,omitempty"`
}

type Message struct {
	Role   Role    `json:"role"`
	Blocks []Block `json:"blocks"`
}

type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

type Usage struct {
	// InputTokens includes all four disjoint buckets. OutputTokens includes
	// billed thinking when reported. All buckets zero means totals only.
	InputTokens             int `json:"input_tokens"`
	OutputTokens            int `json:"output_tokens"`
	UncachedInputTokens     int `json:"uncached_input_tokens,omitempty"`
	CacheReadInputTokens    int `json:"cache_read_input_tokens,omitempty"`
	CacheWrite5mInputTokens int `json:"cache_write_5m_input_tokens,omitempty"`
	CacheWrite1hInputTokens int `json:"cache_write_1h_input_tokens,omitempty"`
}

func (u Usage) valid() bool {
	if u.InputTokens < 0 || u.OutputTokens < 0 {
		return false
	}
	remaining := u.InputTokens
	for _, n := range [...]int{u.UncachedInputTokens, u.CacheReadInputTokens, u.CacheWrite5mInputTokens, u.CacheWrite1hInputTokens} {
		if n < 0 || n > remaining {
			return false
		}
		remaining -= n
	}
	return remaining == 0 || remaining == u.InputTokens
}

// InputRates uses fixed-point units per token. Set excluded cache rates to
// zero. The caller supplies only rates applicable to the selected policy.
type InputRates struct {
	Uncached, CacheRead, CacheWrite5m, CacheWrite1h int64
}

// InputCharge prices known usage. Unknown usage requires the reservation ceiling.
func (u Usage) InputCharge(r InputRates) (int64, error) {
	if !u.valid() || min(r.Uncached, r.CacheRead, r.CacheWrite5m, r.CacheWrite1h) < 0 {
		return 0, ErrBadRequest{Message: "Invalid usage or rates."}
	}
	if u.UncachedInputTokens == 0 && u.CacheReadInputTokens == 0 && u.CacheWrite5mInputTokens == 0 && u.CacheWrite1hInputTokens == 0 {
		u.UncachedInputTokens = u.InputTokens
		r.Uncached = max(r.Uncached, r.CacheRead, r.CacheWrite5m, r.CacheWrite1h)
	}
	var charge int64
	for _, bucket := range [...]struct {
		n    int
		rate int64
	}{
		{u.UncachedInputTokens, r.Uncached}, {u.CacheReadInputTokens, r.CacheRead},
		{u.CacheWrite5mInputTokens, r.CacheWrite5m}, {u.CacheWrite1hInputTokens, r.CacheWrite1h},
	} {
		if bucket.n > 0 && bucket.rate > (math.MaxInt64-charge)/int64(bucket.n) {
			return 0, ErrBadRequest{Message: "Input charge overflow."}
		}
		charge += int64(bucket.n) * bucket.rate
	}
	return charge, nil
}

type TurnRequest struct {
	OutputSchema    json.RawMessage `json:"output_schema,omitempty"`
	System          string          `json:"system"`
	Messages        []Message       `json:"messages"`
	Tools           []Tool          `json:"tools,omitempty"`
	MaxOutputTokens int             `json:"max_output_tokens"`
	Effort          Effort          `json:"effort,omitempty"`
	// RunID names the investigation the turn belongs to. It is optional, except
	// that a turn which carries provider state, or gets it back, needs one: the
	// gateway signs provider state for one run and refuses it for any other.
	RunID string `json:"run_id,omitempty"`
}

type TurnResult struct {
	StructuredOutput  json.RawMessage `json:"structured_output,omitempty"`
	RawStopCode       string          `json:"raw_stop_code,omitempty"`
	UsageKnown        bool            `json:"usage_known,omitempty"`
	Blocks            []Block         `json:"blocks"`
	StopReason        StopReason      `json:"stop_reason"`
	Usage             Usage           `json:"usage"`
	ProviderRequestID string          `json:"provider_request_id,omitempty"`
	// ModelFamily and ModelID name the model that answered this turn, as the
	// provider's identity states them (the same plain strings as GET /v1/status).
	// The server sets them on every turn from the provider that served it, and
	// replaces any value a provider put there. They are empty for a provider that
	// has no identity. A caller compares them from turn to turn: a gateway that
	// is restarted with another provider or model between two turns of a run shows
	// at once.
	ModelFamily string `json:"model_family,omitempty"`
	ModelID     string `json:"model_id,omitempty"`
	// ModelFingerprint is populated by the caller from the gateway response header.
	ModelFingerprint string `json:"-"`
}

func (result TurnResult) ValidateMetadata() error {
	if !result.Usage.valid() || (result.RawStopCode != "" && !toolNamePattern.MatchString(result.RawStopCode)) ||
		len(result.StructuredOutput) > maxBlockBytes || (len(result.StructuredOutput) != 0 && !isJSONObject(result.StructuredOutput)) {
		return ErrBadRequest{Message: "Invalid turn metadata."}
	}
	return nil
}

// Provider implementations must observe context cancellation.
type Provider interface {
	Name() string
	GenerateTurn(ctx context.Context, req TurnRequest) (TurnResult, error)
	Probe(ctx context.Context) error
}

var toolNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// runIDPattern limits what a run id may hold: it is signed into provider state
// and may end up in logs.
var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

func (req TurnRequest) Validate() error {
	return req.validate(false)
}

func (req TurnRequest) validate(routed bool) error {
	if len(req.System) > maxSystemBytes || len(req.Messages) > maxMessages || len(req.Tools) > maxTools {
		return ErrBadRequest{Message: "The turn exceeds a request size limit."}
	}
	if req.MaxOutputTokens < 1 || req.MaxOutputTokens > MaxOutputTokens {
		return ErrBadRequest{Message: "The output token limit is out of range."}
	}
	switch req.Effort {
	case "", EffortLow, EffortMedium, EffortHigh:
	case EffortXHigh, EffortMax:
		if !routed {
			return ErrBadRequest{Message: "Extended effort requires a route."}
		}
	default:
		return ErrBadRequest{Message: "Unknown effort."}
	}

	if len(req.OutputSchema) != 0 && (!routed || len(req.OutputSchema) > maxToolSchemaBytes || !isJSONObject(req.OutputSchema)) {
		return ErrBadRequest{Message: "Invalid or unsupported output schema."}
	}
	size := len(req.System) + len(req.OutputSchema)
	seenTools := make(map[string]struct{}, len(req.Tools))
	for _, tool := range req.Tools {
		if !toolNamePattern.MatchString(tool.Name) {
			return ErrBadRequest{Message: "A tool name is invalid."}
		}
		if _, exists := seenTools[tool.Name]; exists {
			return ErrBadRequest{Message: "A tool name appears more than once."}
		}
		seenTools[tool.Name] = struct{}{}
		if len(tool.Description) > maxToolDescriptionBytes || len(tool.Schema) > maxToolSchemaBytes {
			return ErrBadRequest{Message: "A tool definition is too large."}
		}
		if !isJSONObject(tool.Schema) {
			return ErrBadRequest{Message: "Each tool schema must be a JSON object."}
		}
		size += len(tool.Name) + len(tool.Description) + len(tool.Schema)
	}

	if len(req.Messages) == 0 {
		return ErrBadRequest{Message: "The turn needs at least one message."}
	}
	if req.Messages[0].Role != RoleUser {
		return ErrBadRequest{Message: "A turn must start with a user message."}
	}
	if req.RunID != "" && !runIDPattern.MatchString(req.RunID) {
		return ErrBadRequest{Message: "The run id is invalid."}
	}
	calls := make(map[string]struct{})
	for _, message := range req.Messages {
		switch message.Role {
		case RoleUser, RoleAssistant, RoleTool:
		default:
			return ErrBadRequest{Message: "A message role is invalid."}
		}
		if len(message.Blocks) == 0 || len(message.Blocks) > maxBlocksPerMessage {
			return ErrBadRequest{Message: "A message needs between one and 128 blocks."}
		}
		for _, block := range message.Blocks {
			if err := block.validate(); err != nil {
				return err
			}
			if !block.allowedIn(message.Role) {
				return ErrBadRequest{Message: "A content block is not allowed in a message with this role."}
			}
			switch block.Kind {
			case BlockToolUse:
				if _, seen := calls[block.ID]; seen {
					return ErrBadRequest{Message: "A tool call ID appears more than once."}
				}
				calls[block.ID] = struct{}{}
			case BlockToolResult:
				if _, seen := calls[block.ToolUseID]; !seen {
					return ErrBadRequest{Message: "A tool result refers to a tool call that does not appear earlier."}
				}
			case BlockProviderState:
				if req.RunID == "" {
					return ErrBadRequest{Message: "A turn with provider state needs a run id."}
				}
			}
			size += len(block.Text) + len(block.ID) + len(block.Name) + len(block.ToolUseID) +
				len(block.Arguments) + len(block.Result) + len(block.State)
			if size > MaxRequestBytes {
				return ErrBadRequest{Message: "The turn exceeds the request size limit."}
			}
		}
	}
	return nil
}

// allowedIn reports whether a block of this kind may appear in a message with
// the given role: tool calls and provider state come from the assistant, and
// tool results travel alone in tool messages.
func (block Block) allowedIn(role Role) bool {
	switch block.Kind {
	case BlockText:
		return role == RoleUser || role == RoleAssistant
	case BlockToolUse, BlockProviderState:
		return role == RoleAssistant
	case BlockToolResult:
		return role == RoleTool
	}
	return false
}

// validateResult checks a block a provider returned. Only the kinds a model can
// produce are allowed.
func (block Block) validateResult() error {
	if err := block.validate(); err != nil {
		return err
	}
	if !block.allowedIn(RoleAssistant) {
		return ErrBadRequest{Message: "A content block kind is invalid."}
	}
	return nil
}

func (block Block) validate() error {
	if len(block.Text) > maxBlockBytes || len(block.ID) > maxBlockIDBytes ||
		len(block.ToolUseID) > maxBlockIDBytes || len(block.Name) > 64 ||
		len(block.Arguments) > maxBlockBytes || len(block.Result) > MaxToolResultBytes ||
		len(block.State) > maxStateBlockBytes || (block.Kind != BlockProviderState && len(block.State) > maxBlockBytes) {
		return ErrBadRequest{Message: "A content block is too large."}
	}
	for _, data := range []json.RawMessage{block.Arguments, block.Result, block.State} {
		if len(data) > 0 && !json.Valid(data) {
			return ErrBadRequest{Message: "A content block contains invalid JSON."}
		}
	}
	// Fields that do not belong to the block kind must stay empty.
	stray := func(fields ...bool) bool {
		for _, set := range fields {
			if set {
				return true
			}
		}
		return false
	}
	hasText, hasID, hasName := block.Text != "", block.ID != "", block.Name != ""
	hasUse, hasArgs := block.ToolUseID != "", len(block.Arguments) > 0
	hasResult, hasState := len(block.Result) > 0, len(block.State) > 0
	switch block.Kind {
	case BlockText:
		if stray(hasID, hasName, hasUse, hasArgs, hasResult, hasState) {
			return ErrBadRequest{Message: "A text block may only contain text."}
		}
	case BlockToolUse:
		if block.ID == "" || !toolNamePattern.MatchString(block.Name) || !isJSONObject(block.Arguments) {
			return ErrBadRequest{Message: "A tool call needs an ID, a valid tool name, and JSON object arguments."}
		}
		if stray(hasText, hasUse, hasResult, hasState) {
			return ErrBadRequest{Message: "A tool call block has fields that do not belong to it."}
		}
	case BlockToolResult:
		if block.ToolUseID == "" || len(block.Text)+len(block.Result) > MaxToolResultBytes {
			return ErrBadRequest{Message: "A tool result needs a call ID and must fit within the size limit."}
		}
		if stray(hasID, hasName, hasArgs, hasState) {
			return ErrBadRequest{Message: "A tool result block has fields that do not belong to it."}
		}
	case BlockProviderState:
		if !hasState {
			return ErrBadRequest{Message: "A provider state block needs a JSON value."}
		}
		if stray(hasText, hasID, hasName, hasUse, hasArgs, hasResult) {
			return ErrBadRequest{Message: "A provider state block may only contain state."}
		}
	default:
		return ErrBadRequest{Message: "A content block kind is invalid."}
	}
	return nil
}

func isJSONObject(raw json.RawMessage) bool {
	for _, b := range raw {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			return b == '{' && json.Valid(raw)
		}
	}
	return false
}

// SecretHolder is an optional interface for providers that hold credentials.
// The server reads Secrets at every request, so a provider swapped in at run
// time is covered, and redacts or refuses these exact values.
type SecretHolder interface {
	Secrets() []string
}

// ProviderSecrets returns the credentials a provider holds, if it holds any.
func ProviderSecrets(provider Provider) []string {
	if holder, ok := provider.(SecretHolder); ok {
		return holder.Secrets()
	}
	return nil
}

// ProviderIdentity says which model a provider serves and where. It holds no
// credential. Fingerprint is a hash of the settings that decide which model
// answers, so a stored qualification result can be matched to the provider it
// was made for.
type ProviderIdentity struct {
	Family      string `json:"family"`
	BaseURL     string `json:"base_url"`
	Model       string `json:"model"`
	Fingerprint string `json:"fingerprint"`
}

// IdentityHolder is an optional interface for providers that know their model
// and address.
type IdentityHolder interface {
	Identity() (ProviderIdentity, bool)
}

// IdentityOf returns the identity of a provider, if it has one.
func IdentityOf(provider Provider) (ProviderIdentity, bool) {
	if holder, ok := provider.(IdentityHolder); ok {
		return holder.Identity()
	}
	return ProviderIdentity{}, false
}

// NewProviderIdentity builds an identity and its fingerprint from the settings
// that decide which model answers. Pass every such setting in extra, as
// name=value text. Never pass a credential.
func NewProviderIdentity(family, baseURL, model string, extra ...string) ProviderIdentity {
	sum := sha256.New()
	for _, part := range append([]string{"fartex-provider-identity-v1", family, baseURL, model}, extra...) {
		fmt.Fprintf(sum, "%d:%s;", len(part), part)
	}
	return ProviderIdentity{Family: family, BaseURL: baseURL, Model: model, Fingerprint: hex.EncodeToString(sum.Sum(nil))}
}
