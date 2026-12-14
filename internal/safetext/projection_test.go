package safetext

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestM3HostileProjection(t *testing.T) {
	t.Run("shared control policy", func(t *testing.T) {
		fixture, err := os.ReadFile("../../web/portal/src/hostile-codepoints.json")
		if err != nil {
			t.Fatal(err)
		}
		var ranges [][2]rune
		if err := json.Unmarshal(fixture, &ranges); err != nil {
			t.Fatal(err)
		}
		for _, interval := range ranges {
			for cp := interval[0]; cp <= interval[1]; cp++ {
				got, err := Project(string(cp), 1, 32)
				want := fmt.Sprintf("[U+%04X]", cp)
				if err != nil || got.String() != want || got.Truncated {
					t.Fatalf("%U: got %q (truncated=%v, err=%v), want %q", cp, got.String(), got.Truncated, err, want)
				}
			}
		}
	})
	t.Run("typed escapes and literal lookalikes", func(t *testing.T) {
		got, err := Project("[U+202E]‮<img>שלום🙂", 100, 200)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(got)
		want := `{"parts":[{"text":"[U+202E]"},{"esc":"U+202E"},{"text":"\u003cimg\u003eשלום🙂"}],"truncated":false}`
		if err != nil || string(encoded) != want {
			t.Fatalf("got %s (%v), want %s", encoded, err, want)
		}
	})
	t.Run("invalid bytes", func(t *testing.T) {
		got, err := Project("�\xff\xfe", 3, 40)
		if err != nil || got.String() != "�[INVALID-FF][INVALID-FE]" || !utf8.ValidString(got.String()) {
			t.Fatalf("invalid input: %#v, %v", got, err)
		}
	})
	t.Run("rune and display byte limits", func(t *testing.T) {
		for _, tc := range []struct {
			input        string
			runes, bytes int
			want         string
			cut          bool
		}{
			{"🙂éx", 2, 9, "🙂é…", true},
			{"🙂éx", 3, 7, "🙂éx", false},
			{"x\x1b\x1b", 3, 12, "x[U+001B]…", true},
			{"x\x1bx", 3, 9, "x…", true},
			{"x\x1bx", 3, 2, "x", true},
			{"abcd", 0, 3, "…", true},
			{"abcd", 4, 0, "", true},
			{"", 0, 0, "", false},
		} {
			got, err := Project(tc.input, tc.runes, tc.bytes)
			if err != nil || got.String() != tc.want || got.Truncated != tc.cut || len(got.String()) > tc.bytes {
				t.Errorf("Project(%q, %d, %d) = %q, truncated=%v, %v", tc.input, tc.runes, tc.bytes, got.String(), got.Truncated, err)
			}
		}
		if _, err := Project("x", 1, -1); err == nil {
			t.Error("accepted negative byte limit")
		}
	})
	t.Run("legacy display is bounded and escapes reviewed invisibles", func(t *testing.T) {
		input := "x\u034f\u2028" + strings.Repeat("\u2066", 200)
		if got := Show(input, 24); got != `x\u034f\u2028\u2066…` {
			t.Errorf("legacy show = %q", got)
		}
		if got := Display(input); len(got) > MaxDisplayBytes || !strings.HasSuffix(got, "…") {
			t.Errorf("legacy display is %d bytes, truncation marker missing=%v", len(got), !strings.HasSuffix(got, "…"))
		}
	})
}

func TestM3CSVFormulaAndTerminal(t *testing.T) {
	t.Run("terminal controls", func(t *testing.T) {
		input := "前\x1b[0m\x1b]0;diagnostic\x07\u009b\u009d\r\n\t\u202e\u034f\xff"
		want := "前" + `\u001b[0m\u001b]0;diagnostic\u0007\u009b\u009d\u000d\u000a\u0009\u202e\u034f\xff`
		if got := Terminal(input, 256); got != want || !utf8.ValidString(got) {
			t.Fatalf("terminal output = %q, want %q", got, want)
		}
	})
	t.Run("terminal byte cap", func(t *testing.T) {
		if got := Terminal("🙂\x1bextra", 10); got != "🙂…" {
			t.Fatalf("terminal cap = %q", got)
		}
		if got := Terminal("🙂\xff", 8); got != `🙂\xff` {
			t.Fatalf("terminal exact cap = %q", got)
		}
		if got := Terminal("🙂", 2); got != "" {
			t.Fatalf("terminal tiny cap = %q", got)
		}
	})
}
