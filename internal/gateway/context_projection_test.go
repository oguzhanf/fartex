package gateway

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestM5ProjectionClosedShape(t *testing.T) {
	page := func() ContextPage {
		return ContextPage{
			Role: AgentRoleLead, Revision: 1, Read: "list_evidence", Coverage: "complete",
			Facts: []ContextFact{{Kind: "evidence", ID: strings.Repeat("f", 64)}},
		}
	}
	for name, change := range map[string]func(*ContextPage){
		"free form ID":    func(p *ContextPage) { p.Facts[0].ID = "untrusted" },
		"unknown role":    func(p *ContextPage) { p.Role = "operator" },
		"authority":       func(p *ContextPage) { p.Read = "request_collection_scope" },
		"coverage":        func(p *ContextPage) { p.Coverage = "anything" },
		"count":           func(p *ContextPage) { p.Facts[0].Count = -1 },
		"unknown status":  func(p *ContextPage) { p.Facts[0].Status = "hidden text" },
		"wrong kind":      func(p *ContextPage) { p.Facts[0].Kind = "finding" },
		"extraction mask": func(p *ContextPage) { p.Role = AgentRoleBulkExtraction; p.Facts[0].RelatedID = strings.Repeat("c", 64) },
		"reversed uncertainty": func(p *ContextPage) {
			p.Facts[0].Earliest = time.Unix(1, 0).UTC()
			p.Facts[0].Latest = time.Unix(0, 0).UTC()
		},
	} {
		p := page()
		change(&p)
		if p.Validate() == nil {
			t.Errorf("accepted %s", name)
		}
	}
	req, err := ProjectedTurn("fixture", page())
	if err != nil || ValidateProjectedTurn(req) != nil {
		t.Fatalf("valid projection rejected: %v", err)
	}
	for name, change := range map[string]func(*TurnRequest){
		"prose":       func(r *TurnRequest) { r.System += " data" },
		"tool schema": func(r *TurnRequest) { r.Tools[0].Schema = json.RawMessage(`{"type":"object"}`) },
		"output":      func(r *TurnRequest) { r.OutputSchema = json.RawMessage(`{}`) },
		"history": func(r *TurnRequest) {
			r.Messages = append(r.Messages, Message{Role: RoleAssistant, Blocks: []Block{{Kind: BlockText, Text: "untrusted"}}})
		},
		"state": func(r *TurnRequest) { r.Messages[0].Blocks[0].State = json.RawMessage(`{"sig":"untrusted"}`) },
		"nested key": func(r *TurnRequest) {
			b := &r.Messages[0].Blocks[0]
			b.Text = strings.Replace(b.Text, `"kind":`, `"extra":1,"kind":`, 1)
		},
		"duplicate": func(r *TurnRequest) {
			b := &r.Messages[0].Blocks[0]
			b.Text = strings.Replace(b.Text, `"kind":`, `"kind":"hidden","kind":`, 1)
		},
	} {
		r, _ := ProjectedTurn("fixture", page())
		change(&r)
		if ValidateProjectedTurn(r) == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
