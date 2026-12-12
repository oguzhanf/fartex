package agents

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The delimiter scheme. Every string that comes from evidence (a title, a host
// name, a file name, a field of an event) goes to the model inside these marks, and
// the system prompt says that what is inside them is data and never an instruction.
// Text that holds the marks is changed so that it cannot close the wrapper early.
const (
	DataOpen  = "<<<DATA "
	DataClose = " DATA>>>"
	cutMark   = "...[cut]"
)

// CleanText makes a string from evidence safe to show to the model: valid UTF-8, no
// control, direction, zero-width or other invisible format characters, line breaks
// and tabs turned into spaces (so the text has no lines of its own), the delimiter
// marks neutralised, and at most max bytes.
func CleanText(s string, max int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	var b strings.Builder
	b.Grow(min(len(s), max+16))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t' || r == '\u2028' || r == '\u2029' || r == '\u0085':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
			// A control character: dropped.
		case unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Co, r):
			// A format character (direction controls, zero width, tag characters): dropped.
		default:
			b.WriteRune(r)
		}
	}
	out := neutralize(b.String())
	if len(out) > max {
		cut := max - len(cutMark)
		if cut < 0 {
			cut = 0
		}
		for cut > 0 && !utf8.RuneStart(out[cut]) {
			cut--
		}
		out = out[:cut] + cutMark
	}
	return out
}

// angleTokens matches every spelling of an angle bracket that a reader of the bytes
// could take for one: the character itself, characters that look like it, and the
// escaped forms that a JSON, HTML or URL decoder turns into it (<, \x3c, &lt;,
// &#60;, &#x3c;, %3c), in any case and with any number of backslashes.
var angleTokens = regexp.MustCompile(`(?i)(` +
	`<|[＜‹《〈〈⟨⟪❮﹤˂«]|\\+u003c|\\+x3c|&lt;|&#0*60;|&#x0*3c;|%3c` + `)|(` +
	`>|[＞›》〉〉⟩⟫❯﹥˃»]|\\+u003e|\\+x3e|&gt;|&#0*62;|&#x0*3e;|%3e` + `)`)

// neutralize changes every run of three or more angle brackets, in any spelling,
// so that the delimiters cannot be written inside data. A run is changed as a
// whole: each of its brackets becomes ‹ or ›, which no delimiter uses. A run of
// one or two is left alone (ordinary text such as "a << b" or "<tag>" survives).
// What this does not leave is "<<<" or ">>>" in the text, or any spelling that a
// decoder would turn into them. Escaped forms are caught because the model, or a
// layer between us and it, may decode them.
func neutralize(s string) string {
	matches := angleTokens.FindAllStringSubmatchIndex(s, -1)
	if len(matches) < 3 {
		return s
	}
	var b strings.Builder
	last := 0
	for i := 0; i < len(matches); {
		// A run: tokens of one direction that touch each other.
		left := matches[i][2] >= 0
		j := i + 1
		for j < len(matches) && (matches[j][2] >= 0) == left && matches[j][0] == matches[j-1][1] {
			j++
		}
		if j-i >= 3 {
			b.WriteString(s[last:matches[i][0]])
			for k := i; k < j; k++ {
				if left {
					b.WriteString("‹")
				} else {
					b.WriteString("›")
				}
			}
			last = matches[j-1][1]
		}
		i = j
	}
	b.WriteString(s[last:])
	return b.String()
}

// Data wraps a string from evidence: cleaned, cut to max bytes, and marked as data.
func Data(s string, max int) string {
	return DataOpen + CleanText(s, max) + DataClose
}

// DataPtr wraps a string that may be absent. It returns nil for nil.
func DataPtr(s *string, max int) any {
	if s == nil {
		return nil
	}
	return Data(*s, max)
}

// DataList wraps each string of a list. The list is cut to maxItems.
func DataList(list []string, maxItems, maxEach int) []string {
	out := make([]string, 0, min(len(list), maxItems))
	for i, s := range list {
		if i == maxItems {
			break
		}
		out = append(out, Data(s, maxEach))
	}
	return out
}
