package gateway

import (
	"strings"
	"testing"
	"unicode"
)

// A provider message can hold characters that change how text is drawn: direction
// overrides and isolates, zero-width marks, the byte order mark, tag characters.
// Preserve shaping joiners in prose and replace the other format characters.
func TestCleanDetailReplacesUnicodeFormatAndDirectionCharacters(t *testing.T) {
	formatRunes := []rune{
		0x00AD,                 // soft hyphen
		0x200B, 0x200E, 0x200F, // zero-width space, direction marks
		0x202A, 0x202B, 0x202C, 0x202D, 0x202E, // embeddings and overrides
		0x2060, 0x2061, // word joiner, function application
		0x2066, 0x2067, 0x2068, 0x2069, // isolates
		0xFEFF,           // byte order mark
		0xE0001, 0xE0041, // tag characters
	}
	for _, r := range formatRunes {
		if !unicode.Is(unicode.Cf, r) {
			t.Fatalf("U+%04X is not in category Cf: the test list is wrong", r)
		}
		got := CleanDetail("before"+string(r)+"after", nil)
		if got != "before after" {
			t.Errorf("U+%04X: CleanDetail = %q, want %q", r, got, "before after")
		}
	}
	// A whole message of disallowed format characters.
	var all strings.Builder
	for _, r := range formatRunes {
		all.WriteString("x")
		all.WriteRune(r)
	}
	for _, r := range CleanDetail(all.String(), nil) {
		if unicode.Is(unicode.Cf, r) || unicode.IsControl(r) {
			t.Errorf("U+%04X is still in the clean text", r)
		}
	}
	// Plain text, including accents and CJK, is left alone.
	if got := CleanDetail("Café 日本 is fine.", nil); got != "Café 日本 is fine." {
		t.Errorf("plain text changed: %q", got)
	}
}

func TestCleanDetailPreservesShapingJoiners(t *testing.T) {
	text := "👩\u200d💻 می\u200cروم क्\u200dष"
	if got := CleanDetail("before\u202e"+text+"\u2069after", nil); got != "before "+text+" after" {
		t.Errorf("clean detail = %q, want the shaping joiners and no bidi controls", got)
	}
}
