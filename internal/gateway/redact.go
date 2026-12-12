package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"sort"
	"strings"
)

const redacted = "[redacted]"

// Each pattern captures the credential while leaving its label in place.
var credentialPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?im)\bauthorization[ \t]*:[ \t]*([^\r\n]+)`),
	regexp.MustCompile(`(?i)"authorization"[ \t]*:[ \t]*"([^"\r\n]+)"`),
	regexp.MustCompile(`(?i)\bbearer[ \t]+([a-z0-9._~+/=-]+)`),
	regexp.MustCompile(`(?i)\b(sk-[a-z0-9_-]+)`),
	regexp.MustCompile(`(?i)\b(?:key|token)=["']?([a-z0-9_+/=-]{20,})`),
}

type redactionSpan struct{ start, end int }

// Redact removes text shaped like a credential, every exact secret, and the
// partial forms an error message may echo (see partialSecretSpans). Use it
// for text that leaves the gateway as an error or a log line. Do not use it on
// evidence or model text, which may legitimately contain credential-shaped
// strings: use RedactExact there.
func Redact(s string, secrets ...string) string {
	var spans []redactionSpan
	for _, pattern := range credentialPatterns {
		for _, match := range pattern.FindAllStringSubmatchIndex(s, -1) {
			spans = append(spans, redactionSpan{match[2], match[3]})
		}
	}
	spans = append(spans, secretSpans(s, secrets)...)
	return applyRedaction(s, append(spans, partialSecretSpans(s, secrets)...))
}

// RedactExact removes only the exact secrets and leaves everything else,
// including credential-shaped text, unchanged.
func RedactExact(s string, secrets ...string) string {
	return applyRedaction(s, secretSpans(s, secrets))
}

func secretSpans(s string, secrets []string) []redactionSpan {
	var spans []redactionSpan
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		for from := 0; from < len(s); {
			offset := strings.Index(s[from:], secret)
			if offset < 0 {
				break
			}
			start := from + offset
			spans = append(spans, redactionSpan{start, start + len(secret)})
			from = start + 1
		}
	}
	return spans
}

func applyRedaction(s string, spans []redactionSpan) string {
	if len(spans) == 0 {
		return s
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })

	var output strings.Builder
	cursor, i := 0, 0
	for i < len(spans) {
		span := spans[i]
		i++
		for i < len(spans) && spans[i].start < span.end {
			span.end = max(span.end, spans[i].end)
			i++
		}
		output.WriteString(s[cursor:span.start])
		output.WriteString(redacted)
		cursor = span.end
	}
	output.WriteString(s[cursor:])
	return output.String()
}

// containsSecret reports whether s holds one of the exact secrets.
// Partial redaction is for text that leaves the gateway as an error or a log
// line, where a provider may repeat part of a credential: cut short, or masked
// as "abcd...wxyz". For a secret of 8 bytes or more it removes:
//   - a prefix of the secret that is 8 bytes or longer, and a suffix of 8 bytes
//     or longer, as far as the text matches the secret;
//   - a mask (3 or more of "." "*" or a bullet, or one ellipsis) together with
//     the prefix of the secret before it and the suffix of the secret after it,
//     when either one is 4 bytes or longer.
//
// Model text and evidence never go through this: RedactExact removes only the
// whole secret.
const (
	minPartialSecretBytes = 8
	minMaskedEdgeBytes    = 4
)

func partialSecretSpans(s string, secrets []string) []redactionSpan {
	var spans []redactionSpan
	masks := maskRuns(s)
	for _, secret := range secrets {
		if len(secret) < minPartialSecretBytes {
			continue
		}
		head, tail := secret[:minPartialSecretBytes], secret[len(secret)-minPartialSecretBytes:]
		for from := 0; from < len(s); {
			offset := strings.Index(s[from:], head)
			if offset < 0 {
				break
			}
			start := from + offset
			end := start + len(head)
			for end < len(s) && end-start < len(secret) && s[end] == secret[end-start] {
				end++
			}
			spans = append(spans, redactionSpan{start, end})
			from = end
		}
		for from := 0; from < len(s); {
			offset := strings.Index(s[from:], tail)
			if offset < 0 {
				break
			}
			start, end := from+offset, from+offset+len(tail)
			for start > 0 && end-start < len(secret) && s[start-1] == secret[len(secret)-(end-start)-1] {
				start--
			}
			spans = append(spans, redactionSpan{start, end})
			from = end
		}
		for _, mask := range masks {
			before, after := 0, 0
			for k := min(len(secret), mask.start); k >= minMaskedEdgeBytes; k-- {
				if strings.HasSuffix(s[:mask.start], secret[:k]) {
					before = k
					break
				}
			}
			for k := min(len(secret), len(s)-mask.end); k >= minMaskedEdgeBytes; k-- {
				if strings.HasPrefix(s[mask.end:], secret[len(secret)-k:]) {
					after = k
					break
				}
			}
			if before > 0 || after > 0 {
				spans = append(spans, redactionSpan{mask.start - before, mask.end + after})
			}
		}
	}
	return spans
}

// maskRuns finds the runs of mask characters in s that could stand for the
// hidden middle of a credential.
func maskRuns(s string) []redactionSpan {
	var runs []redactionSpan
	start, count, ellipsis := -1, 0, false
	flush := func(end int) {
		if start >= 0 && (count >= 3 || ellipsis) {
			runs = append(runs, redactionSpan{start, end})
		}
		start, count, ellipsis = -1, 0, false
	}
	for i, r := range s {
		switch r {
		case '.', '*', '•', '…':
			if start < 0 {
				start = i
			}
			count++
			ellipsis = ellipsis || r == '…'
		default:
			flush(i)
		}
	}
	flush(len(s))
	return runs
}

func containsSecret(s string, secrets []string) bool {
	for _, secret := range secrets {
		if secret != "" && strings.Contains(s, secret) {
			return true
		}
	}
	return false
}

// safeJSON reports whether the data is valid JSON that holds none of the exact
// secrets. It checks decoded keys and values so JSON escapes cannot conceal a
// secret. Text that is only shaped like a credential is safe: evidence will
// contain it. Callers keep safe opaque values in their original representation.
func safeJSON(data json.RawMessage, secrets []string) bool {
	if len(data) == 0 {
		return true
	}
	if !json.Valid(data) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return true
		}
		if err != nil {
			return false
		}
		switch value := token.(type) {
		case string:
			if containsSecret(value, secrets) {
				return false
			}
		case json.Number:
			if containsSecret(value.String(), secrets) {
				return false
			}
		}
	}
}
