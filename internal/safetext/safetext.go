// Package safetext makes text from evidence safe to store and to show. Every
// value that an event log, a file name or a host name gives is data: it is cut
// to a bound, made valid UTF-8, and control and direction characters are written
// out as \uXXXX so they are never raw in a key, a display or an API response.
package safetext

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxDisplayBytes bounds the text that names an entity.
const MaxDisplayBytes = 512

// Clean makes text safe to store: valid UTF-8, no NUL (PostgreSQL cannot hold
// it), at most max bytes, cut at a character boundary. Nothing else changes.
func Clean(s string, max int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "�")
	}
	return Cut(s, max)
}

// Cut shortens s to at most max bytes at a character boundary.
func Cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	n := max
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Escape writes control characters as visible text, so they are never raw in a
// key or a display and two names that differ in a hidden character stay apart.
// With bidi set it also writes the reviewed format and invisible characters out.
func Escape(s string, bidi bool) string {
	return escape(s, func(r rune) bool { return bidi && invisible(r) })
}

// EscapeProse writes out controls and format characters in diagnostic prose.
// It keeps the joiner and non-joiner used for orthography and emoji.
func EscapeProse(s string) string {
	return escape(s, func(r rune) bool {
		return unicode.Is(unicode.Cf, r) && r != '\u200c' && r != '\u200d'
	})
}

func escape(s string, escapeFormat func(rune) bool) string {
	var b strings.Builder
	for _, r := range s {
		if !unicode.IsControl(r) && !escapeFormat(r) {
			b.WriteRune(r)
		} else if r <= 0xffff {
			fmt.Fprintf(&b, `\u%04x`, r)
		} else {
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	return b.String()
}

// IsBidi is true for the direction controls and the zero-width characters.
func IsBidi(r rune) bool {
	return r == 0x200e || r == 0x200f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) ||
		r == 0x061c || unicode.Is(unicode.Cf, r) && (r == 0x200b || r == 0x200c || r == 0x200d || r == 0xfeff)
}

// Display is the form of a name that an analyst reads: escaped and bounded.
func Display(s string) string { return Show(s, MaxDisplayBytes) }

// Show makes a legacy plain string safe to display within max encoded bytes.
// Project carries the distinction between literal strings and escape tokens.
func Show(s string, max int) string { return Terminal(s, max) }
