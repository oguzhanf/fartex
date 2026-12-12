package ledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

// What the model chooses (a tool call id, the words of a note, the text inside a
// step payload) is stored only after it is cleaned: valid UTF-8, no NUL and no
// other control character (a NUL cannot be stored in text or jsonb at all), and
// bounded. The loop cleans the same text before it gets here. This is the second
// line, for any other caller.

// MaxCallIDBytes is the longest call id that is stored.
const MaxCallIDBytes = 128

// stripControls removes invalid UTF-8, NUL and every other control character. A
// line break and a tab are kept when keepSpace is true.
func stripControls(s string, keepSpace bool) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case keepSpace && (r == '\n' || r == '\t'):
			b.WriteRune(r)
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), unicode.Is(unicode.Co, r):
			// dropped: NUL, escape, C1 controls, direction marks, zero-width characters
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// SafeCallID returns the call id that is stored for a call id of the model. A clean
// id of at most MaxCallIDBytes is kept as it is. Any other id loses its control
// characters and is cut, and a short hash of the original is added, so two ids that
// differ only where they were cut, or only by a control character, stay two ids
// and the same id always gives the same result. It returns "" for an empty id.
func SafeCallID(raw string) string {
	if raw == "" {
		return ""
	}
	clean := stripControls(raw, false)
	if clean == raw && len(raw) <= MaxCallIDBytes {
		return raw
	}
	sum := sha256.Sum256([]byte(raw))
	suffix := "~" + hex.EncodeToString(sum[:8])
	return scrub(clean, MaxCallIDBytes-len(suffix)) + suffix
}

// cleanPayload removes NUL characters from the strings of a JSON payload. A NUL
// is written \u0000 by the encoder, and jsonb refuses it.
func cleanPayload(data []byte) ([]byte, error) {
	if !bytes.Contains(data, []byte(`\u0000`)) {
		return data, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return json.Marshal(stripValue(value))
}

func stripValue(v any) any {
	switch x := v.(type) {
	case string:
		return stripControls(x, true)
	case []any:
		for i := range x {
			x[i] = stripValue(x[i])
		}
		return x
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[stripControls(k, true)] = stripValue(e)
		}
		return out
	}
	return v
}
