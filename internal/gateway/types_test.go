package gateway

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func exampleTurn() TurnRequest {
	return TurnRequest{
		System: "Cite the evidence.",
		Messages: []Message{{
			Role:   RoleUser,
			Blocks: []Block{{Kind: BlockText, Text: "What happened?"}},
		}},
		Tools:           []Tool{{Name: "read_evidence", Schema: json.RawMessage(`{"type":"object"}`)}},
		MaxOutputTokens: 256,
		Effort:          EffortMedium,
	}
}

func TestValidateTurn(t *testing.T) {
	tests := []struct {
		name   string
		change func(*TurnRequest)
	}{
		{"system too long", func(r *TurnRequest) { r.System = strings.Repeat("x", maxSystemBytes+1) }},
		{"too many messages", func(r *TurnRequest) { r.Messages = make([]Message, maxMessages+1) }},
		{"too many blocks", func(r *TurnRequest) { r.Messages[0].Blocks = make([]Block, maxBlocksPerMessage+1) }},
		{"too many tools", func(r *TurnRequest) { r.Tools = make([]Tool, maxTools+1) }},
		{"zero token limit", func(r *TurnRequest) { r.MaxOutputTokens = 0 }},
		{"token limit too high", func(r *TurnRequest) { r.MaxOutputTokens = MaxOutputTokens + 1 }},
		{"bad effort", func(r *TurnRequest) { r.Effort = "maximum" }},
		{"unknown role", func(r *TurnRequest) { r.Messages[0].Role = "system" }},
		{"unknown block kind", func(r *TurnRequest) { r.Messages[0].Blocks[0].Kind = "image" }},
		{"block too large", func(r *TurnRequest) {
			r.Messages[0].Blocks[0].Text = strings.Repeat("x", maxBlockBytes+1)
		}},
		{"total size too large", func(r *TurnRequest) {
			text := strings.Repeat("x", maxBlockBytes)
			for range 4 {
				r.Messages[0].Blocks = append(r.Messages[0].Blocks, Block{Kind: BlockText, Text: text})
			}
		}},
		{"oversized tool result", func(r *TurnRequest) {
			r.Messages[0].Blocks[0] = Block{Kind: BlockToolResult, ToolUseID: "call-1", Text: strings.Repeat("x", MaxToolResultBytes+1)}
		}},
		{"invalid tool name", func(r *TurnRequest) { r.Tools[0].Name = "Read-evidence" }},
		{"tool name too long", func(r *TurnRequest) { r.Tools[0].Name = strings.Repeat("a", 65) }},
		{"duplicate tool", func(r *TurnRequest) { r.Tools = append(r.Tools, r.Tools[0]) }},
		{"tool schema is an array", func(r *TurnRequest) { r.Tools[0].Schema = json.RawMessage(`[]`) }},
		{"tool schema is null", func(r *TurnRequest) { r.Tools[0].Schema = json.RawMessage(`null`) }},
		{"malformed tool schema", func(r *TurnRequest) { r.Tools[0].Schema = json.RawMessage(`{`) }},
		{"missing tool schema", func(r *TurnRequest) { r.Tools[0].Schema = nil }},
		{"missing provider state", func(r *TurnRequest) { r.Messages[0].Blocks[0].Kind = BlockProviderState }},
		{"invalid block JSON", func(r *TurnRequest) { r.Messages[0].Blocks[0].State = json.RawMessage(`{`) }},
		{"no messages", func(r *TurnRequest) { r.Messages = nil }},
		{"message without blocks", func(r *TurnRequest) { r.Messages[0].Blocks = nil }},
		{"tool use from user", func(r *TurnRequest) {
			r.Messages[0].Blocks[0] = Block{Kind: BlockToolUse, ID: "c1", Name: "read_evidence", Arguments: json.RawMessage(`{}`)}
		}},
		{"tool use with array arguments", func(r *TurnRequest) {
			r.Messages = append(r.Messages, Message{Role: RoleAssistant, Blocks: []Block{
				{Kind: BlockToolUse, ID: "c1", Name: "read_evidence", Arguments: json.RawMessage(`[]`)}}})
		}},
		{"provider state from user", func(r *TurnRequest) {
			r.Messages[0].Blocks[0] = Block{Kind: BlockProviderState, State: json.RawMessage(`{}`)}
		}},
		{"tool result from user", func(r *TurnRequest) {
			r.Messages[0].Blocks[0] = Block{Kind: BlockToolResult, ToolUseID: "c1", Text: "x"}
		}},
		{"text in tool message", func(r *TurnRequest) {
			r.Messages = append(r.Messages, Message{Role: RoleTool, Blocks: []Block{{Kind: BlockText, Text: "x"}}})
		}},
		{"tool result without earlier call", func(r *TurnRequest) {
			r.Messages = append(r.Messages, Message{Role: RoleTool, Blocks: []Block{{Kind: BlockToolResult, ToolUseID: "c1", Text: "x"}}})
		}},
		{"duplicate tool call id", func(r *TurnRequest) {
			call := Block{Kind: BlockToolUse, ID: "c1", Name: "read_evidence", Arguments: json.RawMessage(`{}`)}
			r.Messages = append(r.Messages, Message{Role: RoleAssistant, Blocks: []Block{call, call}})
		}},
		{"first message from the assistant", func(r *TurnRequest) {
			r.Messages = append([]Message{{Role: RoleAssistant, Blocks: []Block{{Kind: BlockText, Text: "I begin."}}}}, r.Messages...)
		}},
		{"first message from a tool", func(r *TurnRequest) {
			r.Messages = append([]Message{{Role: RoleTool, Blocks: []Block{{Kind: BlockToolResult, ToolUseID: "c0", Text: "x"}}}}, r.Messages...)
		}},
		{"provider state without a run id", func(r *TurnRequest) {
			r.Messages = append(r.Messages, Message{Role: RoleAssistant, Blocks: []Block{{Kind: BlockProviderState, State: json.RawMessage(`{}`)}}})
		}},
		{"run id with a space", func(r *TurnRequest) { r.RunID = "run 1" }},
		{"run id with a control character", func(r *TurnRequest) { r.RunID = "run\n1" }},
		{"run id too long", func(r *TurnRequest) { r.RunID = strings.Repeat("r", 129) }},
		{"text block with tool fields", func(r *TurnRequest) {
			r.Messages[0].Blocks[0].Arguments = json.RawMessage(`{}`)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := exampleTurn()
			test.change(&req)
			if err := req.Validate(); !errors.Is(err, ErrBadRequest{}) {
				t.Fatalf("Validate() = %v, want ErrBadRequest", err)
			}
		})
	}
}

func TestValidateTurnAcceptsHistory(t *testing.T) {
	for _, effort := range []Effort{"", EffortLow, EffortMedium, EffortHigh} {
		req := exampleTurn()
		req.Effort = effort
		req.RunID = "run-1"
		req.Tools[0].Name = "a" + strings.Repeat("_9", 31) + "z"
		req.Tools[0].Schema = json.RawMessage(" \n{}\t")
		req.Messages = append(req.Messages,
			Message{Role: RoleAssistant, Blocks: []Block{
				{Kind: BlockProviderState, State: json.RawMessage(`[{"opaque": 9007199254740993}, null]`)},
				{Kind: BlockToolUse, ID: "call-1", Name: req.Tools[0].Name, Arguments: json.RawMessage(`{}`)},
			}},
			Message{Role: RoleTool, Blocks: []Block{{Kind: BlockToolResult, ToolUseID: "call-1", Result: json.RawMessage(`{"ok":true}`)}}},
		)
		if err := req.Validate(); err != nil {
			t.Errorf("Validate() with effort %q = %v", effort, err)
		}
	}
}

func TestRunIDIsOptionalWithoutProviderState(t *testing.T) {
	req := exampleTurn()
	if err := req.Validate(); err != nil {
		t.Fatalf("Validate() without a run id = %v", err)
	}
	req.RunID = "case-12.run_3:a"
	if err := req.Validate(); err != nil {
		t.Fatalf("Validate() with a run id = %v", err)
	}
}
