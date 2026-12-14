package safetext

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const truncationMark = "…"

// Text is the bounded display projection. Parts use fixed keys and keep
// genuine escapes distinct from identical-looking source text.
type Text struct {
	Parts     []Part `json:"parts"`
	Truncated bool   `json:"truncated"`
}

// Part is either a plain run or one escape token.
type Part struct {
	Text string `json:"text,omitempty"`
	Esc  string `json:"esc,omitempty"`
}

// String returns the bounded plain display form, with escapes in brackets.
func (t Text) String() string {
	var out strings.Builder
	for _, part := range t.Parts {
		if part.Esc == "" {
			out.WriteString(part.Text)
		} else {
			out.WriteByte('[')
			out.WriteString(part.Esc)
			out.WriteByte(']')
		}
	}
	return out.String()
}

// Project limits source code points and the UTF-8 bytes of the plain display
// form, including expanded escapes and the truncation mark. Each invalid
// source byte consumes one code point from the allowance. Wire encoders still
// need their own response budget for framing and JSON escaping.
func Project(s string, maxRunes, maxBytes int) (Text, error) {
	if maxRunes < 0 || maxBytes < 0 {
		return Text{}, errors.New("negative text projection limit")
	}
	prefix, truncated := projectedPrefix(s, maxRunes, maxBytes, false)
	text := Text{Parts: []Part{}, Truncated: truncated}
	runStart := 0
	for i := 0; i < len(prefix); {
		r, size := utf8.DecodeRuneInString(prefix[i:])
		invalid := r == utf8.RuneError && size == 1
		if invalid || invisible(r) {
			if runStart < i {
				text.Parts = append(text.Parts, Part{Text: strings.Clone(prefix[runStart:i])})
			}
			var token string
			if invalid {
				token = fmt.Sprintf("INVALID-%02X", prefix[i])
			} else {
				token = fmt.Sprintf("U+%04X", r)
			}
			text.Parts = append(text.Parts, Part{Esc: token})
			runStart = i + size
		}
		i += size
	}
	run := prefix[runStart:]
	if truncated && maxBytes >= len(truncationMark) {
		run += truncationMark
	}
	if run != "" {
		text.Parts = append(text.Parts, Part{Text: strings.Clone(run)})
	}
	return text, nil
}

// Terminal writes one diagnostic payload. Callers supply record delimiters
// and redact sensitive values before projection.
func Terminal(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	prefix, truncated := projectedPrefix(s, len(s), maxBytes, true)
	var out strings.Builder
	out.Grow(len(prefix))
	for i := 0; i < len(prefix); {
		r, size := utf8.DecodeRuneInString(prefix[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&out, `\x%02x`, prefix[i])
		case invisible(r) && r <= 0xffff:
			fmt.Fprintf(&out, `\u%04x`, r)
		case invisible(r):
			fmt.Fprintf(&out, `\U%08x`, r)
		default:
			out.WriteString(prefix[i : i+size])
		}
		i += size
	}
	if truncated && maxBytes >= len(truncationMark) {
		out.WriteString(truncationMark)
	}
	return out.String()
}

// Find the displayable source prefix. Track the last whole item with room for
// the marker so clipping never splits UTF-8 or an escape token.
func projectedPrefix(s string, maxRunes, maxBytes int, terminal bool) (string, bool) {
	i, used, marked := 0, 0, 0
	for remaining := maxRunes; i < len(s) && remaining > 0 && used < maxBytes; remaining-- {
		r, size := utf8.DecodeRuneInString(s[i:])
		width := projectedWidth(r, size, terminal)
		if width > maxBytes-used {
			break
		}
		i += size
		used += width
		if used <= maxBytes-len(truncationMark) {
			marked = i
		}
	}
	truncated := i < len(s)
	if truncated && maxBytes >= len(truncationMark) {
		i = marked
	}
	return s[:i], truncated
}

func projectedWidth(r rune, size int, terminal bool) int {
	if r == utf8.RuneError && size == 1 {
		if terminal {
			return len(`\xff`)
		}
		return len("[INVALID-FF]")
	}
	if !invisible(r) {
		return size
	}
	if terminal {
		if r <= 0xffff {
			return len(`\u0000`)
		}
		return len(`\U00000000`)
	}
	if r <= 0xffff {
		return len("[U+0000]")
	}
	if r <= 0xfffff {
		return len("[U+00000]")
	}
	return len("[U+000000]")
}

// The shared portal fixture exercises the reviewed format and default
// ignorable characters, including the variation and tag ranges.
func invisible(r rune) bool {
	return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
		unicode.IsOneOf([]*unicode.RangeTable{unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector}, r)
}
