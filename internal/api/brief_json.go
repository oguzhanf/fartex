package api

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	briefOpaque = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	briefDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func briefRevision(s string) (int64, bool) {
	v, err := strconv.ParseInt(s, 10, 64)
	return v, err == nil && v >= 0 && strconv.FormatInt(v, 10) == s
}

// encoding/json normally accepts duplicates, case-folded aliases, omitted
// required values and nulls. Check the exact tagged command shape first.
// Recursion follows the closed set of command types, never arbitrary input.
func briefJSONValue(dec *json.Decoder, t reflect.Type, name string) bool {
	token, err := dec.Token()
	if err != nil {
		return false
	}
	if token == nil {
		return name == "earliest" || name == "latest"
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == reflect.TypeFor[time.Time]() {
		text, ok := token.(string)
		if !ok {
			return false
		}
		at, err := time.Parse(time.RFC3339Nano, text)
		return err == nil && !at.IsZero() && at.Nanosecond()%1000 == 0
	}
	switch t.Kind() {
	case reflect.Struct:
		if token != json.Delim('{') {
			return false
		}
		fields := map[string]reflect.StructField{}
		for i := 0; i < t.NumField(); i++ {
			field := t.Field(i)
			key, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			fields[key] = field
		}
		for dec.More() {
			next, err := dec.Token()
			key, ok := next.(string)
			field, exists := fields[key]
			if err != nil || !ok || !exists || !briefJSONValue(dec, field.Type, key) {
				return false
			}
			delete(fields, key)
		}
		for _, f := range fields {
			if !strings.Contains(f.Tag.Get("json"), ",omitempty") {
				return false
			}
		}
		end, err := dec.Token()
		return err == nil && end == json.Delim('}')
	case reflect.Slice:
		if token != json.Delim('[') {
			return false
		}
		for i := 0; dec.More(); i++ {
			if i >= 64 || !briefJSONValue(dec, t.Elem(), "") {
				return false
			}
		}
		end, err := dec.Token()
		return err == nil && end == json.Delim(']')
	case reflect.Int64:
		if strings.HasSuffix(name, "revision") || name == "expected_version" {
			text, ok := token.(string)
			v, valid := briefRevision(text)
			return ok && valid && (v > 0 || name == "expected_revision" || name == "expected_record_revision" || name == "expected_work_revision")
		}
		_, ok := token.(json.Number)
		return ok
	case reflect.Bool:
		_, ok := token.(bool)
		return ok
	case reflect.String:
		text, ok := token.(string)
		if !ok || strings.ContainsRune(text, 0) || utf8.RuneCountInString(text) > 4096 {
			return false
		}
		switch name {
		case "locator":
			return text == ""
		case "digest", "expected_binding_digest":
			return briefDigest.MatchString(text)
		case "claim_id", "id", "audience_id", "recipient_id", "preview_id", "trigger_id", "supersedes_id", "decision_id", "judgement_id", "kind", "reason_code", "exception_code":
			return briefOpaque.MatchString(text)
		}
		return true
	}
	return false
}

func briefBody(w http.ResponseWriter, r *http.Request, out any) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return false
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<10))
	if err != nil || !utf8.Valid(data) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return briefJSONValue(dec, reflect.TypeOf(out), "") && json.Unmarshal(data, out) == nil
}
