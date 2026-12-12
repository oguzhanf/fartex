package qualify

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"unicode/utf8"
)

// validateArguments checks tool arguments against a JSON Schema. It supports the
// subset the investigator's tool schemas use: type, properties, required,
// additionalProperties (false), enum, pattern, minimum, maximum, minLength,
// maxLength, and items. A keyword it does not know is ignored, so the check is
// never stricter than the schema says. It returns a short description of the
// first problem, or an empty string when the arguments are valid.
func validateArguments(schema, arguments json.RawMessage) string {
	var s map[string]any
	if err := json.Unmarshal(schema, &s); err != nil {
		return "the tool schema is not an object"
	}
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "the arguments are not valid JSON"
	}
	if _, err := decoder.Token(); err == nil {
		return "the arguments hold more than one JSON value"
	}
	if _, ok := value.(map[string]any); !ok {
		return "the arguments are not a JSON object"
	}
	return check("arguments", s, value)
}

func check(path string, schema map[string]any, value any) string {
	if kind, ok := schema["type"].(string); ok {
		if problem := checkType(path, kind, value); problem != "" {
			return problem
		}
	}
	if allowed, ok := schema["enum"].([]any); ok {
		found := false
		for _, candidate := range allowed {
			if fmt.Sprint(candidate) == fmt.Sprint(normalise(value)) {
				found = true
			}
		}
		if !found {
			return path + " is not one of the allowed values"
		}
	}
	switch v := value.(type) {
	case string:
		if pattern, ok := schema["pattern"].(string); ok {
			if re, err := regexp.Compile(pattern); err == nil && !re.MatchString(v) {
				return path + " does not match the required pattern"
			}
		}
		if limit, ok := number(schema["minLength"]); ok && float64(utf8.RuneCountInString(v)) < limit {
			return path + " is too short"
		}
		if limit, ok := number(schema["maxLength"]); ok && float64(utf8.RuneCountInString(v)) > limit {
			return path + " is too long"
		}
	case json.Number:
		n, err := v.Float64()
		if err != nil || math.IsInf(n, 0) {
			return path + " is not a usable number"
		}
		if limit, ok := number(schema["minimum"]); ok && n < limit {
			return path + " is below the minimum"
		}
		if limit, ok := number(schema["maximum"]); ok && n > limit {
			return path + " is above the maximum"
		}
	case []any:
		if items, ok := schema["items"].(map[string]any); ok {
			for i, item := range v {
				if problem := check(fmt.Sprintf("%s[%d]", path, i), items, item); problem != "" {
					return problem
				}
			}
		}
	case map[string]any:
		properties, _ := schema["properties"].(map[string]any)
		if required, ok := schema["required"].([]any); ok {
			for _, name := range required {
				if key, ok := name.(string); ok {
					if _, present := v[key]; !present {
						return path + " is missing the required field " + key
					}
				}
			}
		}
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			sub, known := properties[key].(map[string]any)
			if !known {
				if closed, ok := schema["additionalProperties"].(bool); ok && !closed {
					return path + " has the field " + shorten(key) + ", which the schema does not allow"
				}
				continue
			}
			if problem := check(path+"."+shorten(key), sub, v[key]); problem != "" {
				return problem
			}
		}
	}
	return ""
}

func checkType(path, kind string, value any) string {
	ok := false
	switch kind {
	case "object":
		_, ok = value.(map[string]any)
	case "array":
		_, ok = value.([]any)
	case "string":
		_, ok = value.(string)
	case "boolean":
		_, ok = value.(bool)
	case "null":
		ok = value == nil
	case "number":
		_, ok = value.(json.Number)
	case "integer":
		if n, isNumber := value.(json.Number); isNumber {
			f, err := n.Float64()
			ok = err == nil && f == math.Trunc(f)
		}
	default:
		return "" // an unknown type name is not something to fail on
	}
	if !ok {
		return path + " must be of type " + kind
	}
	return ""
}

func number(v any) (float64, bool) {
	f, ok := v.(float64)
	return f, ok
}

// normalise gives enum comparison one representation for numbers.
func normalise(v any) any {
	if n, ok := v.(json.Number); ok {
		if f, err := n.Float64(); err == nil {
			return f
		}
	}
	return v
}
