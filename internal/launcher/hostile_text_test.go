package launcher

import (
	"bytes"
	"strings"
	"testing"
)

func TestM3HostileLauncherDiagnostics(t *testing.T) {
	for _, sample := range []struct{ name, raw, want string }{
		{"ANSI", "\x1b[31mred\x1b[0m", "\\u001b[31mred\\u001b[0m"},
		{"OSC", "\x1b]8;;https://example.invalid\x07link\x1b]8;;\x1b\\", "\\u001b]8;;https://example.invalid\\u0007link\\u001b]8;;\\u001b\\"},
		{"carriage_return", "\rmessage\roverwrite\r", "\\u000dmessage\\u000doverwrite\\u000d"},
		{"bidi", "left\u202eright\u202c", "left\\u202eright\\u202c"},
		{"oversized", strings.Repeat("é", 1100), strings.Repeat("é", 1022) + "…"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			t.Run("compose_error", func(t *testing.T) {
				var out bytes.Buffer
				New(&fakeRunner{}, &out).showComposeError(sample.raw, nil)
				want := "Docker Compose reported this error:\n" + sample.want + "\n"
				if out.String() != want {
					t.Errorf("Compose output = %q (%d bytes), want %q (%d bytes)", previewDiagnostic(out.String()), out.Len(), previewDiagnostic(want), len(want))
				}
			})
			t.Run("service_logs", func(t *testing.T) {
				l, runner, out, home := testLauncher(t)
				runner.logOutput = sample.raw
				l.showLogs(t.Context(), home, "api", nil)
				if runner.count("logs") != 1 {
					t.Fatal("the launcher did not request container logs")
				}
				want := "Recent logs for the api service\n" + sample.want + "\n"
				if out.String() != want {
					t.Errorf("logs output = %q (%d bytes), want %q (%d bytes)", previewDiagnostic(out.String()), out.Len(), previewDiagnostic(want), len(want))
				}
			})
		})
	}
}

func previewDiagnostic(s string) string {
	if len(s) <= 120 {
		return s
	}
	return s[:80] + "..." + s[len(s)-20:]
}
