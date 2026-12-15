package gateway

import (
	"bytes"
	"encoding/json"
	"regexp"
	"unicode/utf8"
)

var (
	wireCallID     = regexp.MustCompile("^[A-Za-z0-9_-]{1,256}$")
	errWireJSON    = ErrBadRequest{Message: "Invalid, ambiguous or oversized wire JSON."}
	errWireSchema  = ErrBadRequest{Message: "Unsupported strict wire schema."}
	errWireObject  = ErrBadRequest{Message: "Wire object does not match the strict schema."}
	errWireHistory = ErrBadRequest{Message: "Invalid tool call or incomplete turn history."}
)

// ValidateUniqueJSON rejects duplicate keys at every level, including keys
// spelled differently on the wire that decode to the same string.
func ValidateUniqueJSON(data []byte) error {
	_, err := decodeWireJSON(data)
	return err
}

func decodeWireJSON(data []byte) (any, error) {
	if len(data) > MaxRequestBytes || !utf8.Valid(data) || !json.Valid(data) {
		return nil, errWireJSON
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	// Bound allocation even for dense arrays of tiny values. json.Valid
	// already checks delimiters and excludes trailing values.
	left := 65536
	var read func(int) (any, error)
	read = func(depth int) (any, error) {
		left--
		if depth > 32 || left < 0 {
			return nil, errWireJSON
		}
		tok, err := dec.Token()
		if err != nil {
			return nil, errWireJSON
		}
		switch tok {
		case json.Delim('{'):
			obj := make(map[string]any)
			for dec.More() {
				key, err := dec.Token()
				name, ok := key.(string)
				if err != nil || !ok {
					return nil, errWireJSON
				}
				if _, exists := obj[name]; exists {
					return nil, errWireJSON
				}
				v, err := read(depth + 1)
				if err != nil {
					return nil, err
				}
				obj[name] = v
			}
			tok = obj
		case json.Delim('['):
			var items []any
			for dec.More() {
				v, err := read(depth + 1)
				if err != nil {
					return nil, err
				}
				items = append(items, v)
			}
			tok = items
		default:
			return tok, nil
		}
		if _, err := dec.Token(); err != nil {
			return nil, errWireJSON
		}
		return tok, nil
	}
	return read(0)
}

// A deliberately small common subset. Compile every branch before matching
// data, so an empty array cannot hide unsupported constraints on its items.
type wireSchema struct {
	kind  string
	props map[string]*wireSchema
	items *wireSchema
	enum  map[any]bool
}

// ValidateStrictSchema checks a closed, all-required object schema.
func ValidateStrictSchema(schema json.RawMessage) error {
	_, err := strictRoot(schema)
	return err
}

func strictRoot(schema json.RawMessage) (*wireSchema, error) {
	if len(schema) > maxToolSchemaBytes {
		return nil, errWireSchema
	}
	raw, err := decodeWireJSON(schema)
	if err != nil {
		return nil, err
	}
	s := compileWireSchema(raw)
	if s == nil || s.kind != "object" {
		return nil, errWireSchema
	}
	return s, nil
}

func compileWireSchema(raw any) *wireSchema {
	obj, _ := raw.(map[string]any)
	kind, _ := obj["type"].(string)
	s := &wireSchema{kind: kind}
	for key, value := range obj {
		switch key {
		case "type":
		case "description":
			if _, ok := value.(string); !ok {
				return nil
			}
		case "properties", "required", "additionalProperties":
			if kind != "object" {
				return nil
			}
		case "items":
			if kind != "array" {
				return nil
			}
		case "enum":
			if kind == "object" || kind == "array" {
				return nil
			}
		default:
			return nil
		}
	}
	switch kind {
	case "object":
		props, ok := obj["properties"].(map[string]any)
		required, listed := obj["required"].([]any)
		if !ok || !listed || len(required) != len(props) || obj["additionalProperties"] != false {
			return nil
		}
		s.props = make(map[string]*wireSchema, len(props))
		for _, field := range required {
			name, ok := field.(string)
			if !ok || name == "" || s.props[name] != nil {
				return nil
			}
			s.props[name] = compileWireSchema(props[name])
			if s.props[name] == nil {
				return nil
			}
		}
	case "array":
		s.items = compileWireSchema(obj["items"])
		if s.items == nil {
			return nil
		}
	case "string", "integer", "number", "boolean":
		if values, exists := obj["enum"]; exists {
			list, ok := values.([]any)
			if !ok || len(list) == 0 {
				return nil
			}
			choices := make(map[any]bool, len(list))
			for _, v := range list {
				if !s.matches(v) || choices[v] {
					return nil
				}
				choices[v] = true
			}
			s.enum = choices
		}
	default:
		return nil
	}
	return s
}

func (s *wireSchema) matches(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		if s.kind != "object" || len(v) != len(s.props) {
			return false
		}
		for name, field := range s.props {
			if !field.matches(v[name]) {
				return false
			}
		}
		return true
	case []any:
		if s.kind != "array" {
			return false
		}
		for _, item := range v {
			if !s.items.matches(item) {
				return false
			}
		}
		return true
	case string:
		if s.kind != "string" {
			return false
		}
	case bool:
		if s.kind != "boolean" {
			return false
		}
	case json.Number:
		if len(v) > 64 {
			return false
		}
		switch s.kind {
		case "integer":
			if _, err := v.Int64(); err != nil {
				return false
			}
		case "number":
			if _, err := v.Float64(); err != nil {
				return false
			}
		default:
			return false
		}
	default:
		return false
	}
	// Match numeric enum members by exact JSON spelling, without rounding.
	return s.enum == nil || s.enum[value]
}

// ValidateStrictObject validates tool arguments or a final structured result.
func ValidateStrictObject(schema, data json.RawMessage) error {
	s, err := strictRoot(schema)
	if err != nil {
		return err
	}
	return s.validateObject(data)
}

func (s *wireSchema) validateObject(data json.RawMessage) error {
	if len(data) > maxBlockBytes {
		return errWireObject
	}
	value, err := decodeWireJSON(data)
	if err != nil || !s.matches(value) {
		return errWireObject
	}
	return nil
}

// ValidateWireRequest adds strict adapter checks to the routed turn contract.
// Each assistant call group must be answered exactly once before continuing.
func ValidateWireRequest(req TurnRequest) error {
	if err := req.validate(true); err != nil {
		return err
	}
	if req.Messages[len(req.Messages)-1].Role == RoleAssistant {
		return errWireHistory
	}
	if len(req.OutputSchema) > 0 {
		if err := ValidateStrictSchema(req.OutputSchema); err != nil {
			return err
		}
	}
	tools := make(map[string]*wireSchema, len(req.Tools))
	for _, tool := range req.Tools {
		s, err := strictRoot(tool.Schema)
		if err != nil {
			return err
		}
		tools[tool.Name] = s
	}
	pending := make(map[string]bool)
	for _, msg := range req.Messages {
		if len(pending) != 0 && msg.Role != RoleTool {
			return errWireHistory
		}
		for _, b := range msg.Blocks {
			switch b.Kind {
			case BlockToolUse:
				s := tools[b.Name]
				if s == nil || !wireCallID.MatchString(b.ID) || s.validateObject(b.Arguments) != nil {
					return errWireHistory
				}
				pending[b.ID] = true
			case BlockToolResult:
				if !pending[b.ToolUseID] || (len(b.Result) != 0 && ValidateUniqueJSON(b.Result) != nil) {
					return errWireHistory
				}
				delete(pending, b.ToolUseID)
			case BlockProviderState:
				if ValidateUniqueJSON(b.State) != nil {
					return errWireHistory
				}
			}
		}
	}
	if len(pending) != 0 {
		return errWireHistory
	}
	return nil
}
