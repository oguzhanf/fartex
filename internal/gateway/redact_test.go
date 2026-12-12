package gateway

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestRedact(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		secrets []string
	}{
		{"configured", "pass={private} and {private}", "pass=[redacted] and [redacted]", []string{"{private}", ""}},
		{"bearer", "send bEaReR abc.DEF_9-=; done", "send bEaReR [redacted]; done", nil},
		{"key prefix", "failed with sk-proj_123-key", "failed with [redacted]", nil},
		{"authorization", "Authorization: Basic dXNlcjpwYXNz\r\nAccept: text/plain", "Authorization: [redacted]\r\nAccept: text/plain", nil},
		{"quoted authorization", `{"Authorization":"Basic dXNlcjpwYXNz"}`, `{"Authorization":"[redacted]"}`, nil},
		{"long key parameter", "?key=ab1234567890+ABC_DEF/==&ok=true", "?key=[redacted]&ok=true", nil},
		{"long token parameter", `token="ab1234567890+ABC_DEF/=="`, `token="[redacted]"`, nil},
		{"short parameter", "key=short token=abc", "key=short token=abc", nil},
		{"overlap", "abcabc sk-secret-tail suffix", "[redacted] [redacted] suffix", []string{"abcab", "bcabc", "tail"}},
		{"ordinary text", "Evidence shows a login.", "Evidence shows a login.", nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := Redact(test.input, test.secrets...); got != test.want {
				t.Errorf("Redact() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestRedactWrappedError(t *testing.T) {
	err := fmt.Errorf("provider failed: %w", ErrUnavailable{Message: "received fixture-password with Bearer sample.value"})
	want := "provider failed: received [redacted] with Bearer [redacted]"
	if got := Redact(err.Error(), "fixture-password"); got != want {
		t.Errorf("Redact(wrapped error) = %q, want %q", got, want)
	}
}

func TestSafeJSON(t *testing.T) {
	for _, test := range []struct {
		data string
		safe bool
	}{
		{`{"opaque":[1e9999,true,null]}`, true},
		{`{"value":"private\u002dvalue"}`, false},
		{`{"private\u002dvalue":true}`, false},
		{`{"value":"\u0073k-secret123"}`, true}, // credential-shaped, but not a configured secret
		{`{} {}`, false},
	} {
		if got := safeJSON(json.RawMessage(test.data), []string{"private-value"}); got != test.safe {
			t.Errorf("safeJSON(%q) = %v, want %v", test.data, got, test.safe)
		}
	}
}

func TestRedactExact(t *testing.T) {
	got := RedactExact("Bearer abc.def and sk-live-1 and the-secret, the-secret", "the-secret", "")
	if want := "Bearer abc.def and sk-live-1 and [redacted], [redacted]"; got != want {
		t.Errorf("RedactExact() = %q, want %q", got, want)
	}
	if RedactExact("nothing here", "the-secret") != "nothing here" {
		t.Error("RedactExact changed text without a secret")
	}
}

// Review item 12: error text may echo part of a secret, cut or masked. Redact
// (errors and logs) removes a prefix or suffix of 8 bytes or more, and the first
// or last 4 bytes or more next to a mask of dots, stars, or bullets.
func TestRedactPartialSecrets(t *testing.T) {
	const secret = "Zq7mP9xK-abcdefgh1234WXYZ"
	for _, test := range []struct{ name, in, want string }{
		{"prefix of 8", "bad key Zq7mP9xK was refused", "bad key [redacted] was refused"},
		{"long prefix", "bad key Zq7mP9xK-abcdef was refused", "bad key [redacted] was refused"},
		{"7 byte prefix is left", "bad key Zq7mP9x was refused", "bad key Zq7mP9x was refused"},
		{"suffix of 8", "ends in 1234WXYZ here", "ends in [redacted] here"},
		{"long suffix", "ends in efgh1234WXYZ here", "ends in [redacted] here"},
		{"7 byte suffix is left", "ends in 234WXYZ here", "ends in 234WXYZ here"},
		{"first and last with dots", "key Zq7m...WXYZ is invalid", "key [redacted] is invalid"},
		{"first and last with stars", "key Zq7m***WXYZ is invalid", "key [redacted] is invalid"},
		{"first and last with an ellipsis", "key Zq7m…WXYZ is invalid", "key [redacted] is invalid"},
		{"first and last with bullets", "key Zq7m•••WXYZ is invalid", "key [redacted] is invalid"},
		{"long first and last", "key Zq7mP9xK-ab...34WXYZ is invalid", "key [redacted] is invalid"},
		{"first only", "key Zq7m... is invalid", "key [redacted] is invalid"},
		{"last only", "key ending ...WXYZ is invalid", "key ending [redacted] is invalid"},
		{"last only with stars", "key ending ****WXYZ is invalid", "key ending [redacted] is invalid"},
		{"three characters are not enough", "key Zq7...XYZ is invalid", "key Zq7...XYZ is invalid"},
		{"two dots are not a mask", "key Zq7m..WXYZ is invalid", "key Zq7m..WXYZ is invalid"},
		{"plain text", "The provider answered with HTTP status 401.", "The provider answered with HTTP status 401."},
		{"a full stop after the head", "read Zq7m. Then stop.", "read Zq7m. Then stop."},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := Redact(test.in, secret); got != test.want {
				t.Errorf("Redact(%q) = %q, want %q", test.in, got, test.want)
			}
		})
	}
	// Short secrets have no partial rule. Model text and evidence are never
	// touched by it: RedactExact removes only the whole secret.
	if got := Redact("abc...xyz abcdefg", "abcdefg"); got != "abc...xyz [redacted]" {
		t.Errorf("a 7 byte secret = %q", got)
	}
	for _, in := range []string{"Zq7mnt-a", "Zq7m...WXYZ", "1234WXYZ"} {
		if got := RedactExact(in, secret); got != in {
			t.Errorf("RedactExact(%q) = %q: partial redaction must not touch model text", in, got)
		}
	}
	// A secret and its masked echo in one text.
	if got := Redact("full "+secret+" masked Zq7m...WXYZ", secret); got != "full [redacted] masked [redacted]" {
		t.Errorf("mixed = %q", got)
	}
}
