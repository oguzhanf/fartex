package safetext

import (
	"fmt"
	"strings"
	"testing"
)

// u returns the text that Escape writes for a rune.
func u(r rune) string { return fmt.Sprintf("\\u%04x", r) }

func TestEscapeWritesControlAndBidiCharactersOut(t *testing.T) {
	runes := []rune{0x202e, 0, '\n', 0x85, 0x200b, 0x2066, 0x7f, 0x200f, 0xfeff, 0x061c}
	var in strings.Builder
	for _, r := range runes {
		in.WriteString("a")
		in.WriteRune(r)
	}
	got := Escape(in.String(), true)
	for _, r := range got {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || IsBidi(r) {
			t.Fatalf("raw character %U left in %q", r, got)
		}
	}
	for _, r := range runes {
		if !strings.Contains(got, u(r)) {
			t.Errorf("%q is missing %s", got, u(r))
		}
	}
	if Escape("plain ünï", true) != "plain ünï" {
		t.Error("plain text changed")
	}
}

func TestEscapeWithoutBidiLeavesDirectionControls(t *testing.T) {
	if got := Escape("a"+string(rune(0x202e))+"b\n", false); got != "a"+string(rune(0x202e))+"b"+u('\n') {
		t.Errorf("got %q", got)
	}
}

func TestCleanBoundsAndRepairs(t *testing.T) {
	if got := Clean("a\x00b\xff", 100); got != "a�b�" {
		t.Errorf("got %q", got)
	}
	long := strings.Repeat("é", 400)
	if got := Clean(long, 513); len(got) > 513 || !strings.HasPrefix(long, got) {
		t.Errorf("len %d", len(got))
	}
}

func TestDisplayIsBoundedAndEscaped(t *testing.T) {
	got := Display(strings.Repeat(string(rune(0x202e)), 1000))
	if len(got) > MaxDisplayBytes || strings.ContainsRune(got, 0x202e) {
		t.Errorf("display %d bytes, raw bidi %v", len(got), strings.ContainsRune(got, 0x202e))
	}
}

func TestShowEscapesAndBounds(t *testing.T) {
	got := Show(strings.Repeat("a\n", 100), 10)
	if strings.Contains(got, "\n") || len(got) > 10*6+16 {
		t.Errorf("show %q", got)
	}
}
