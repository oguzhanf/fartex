package main

import (
	"strings"
	"testing"
)

func TestM8S4ModuleClassification(t *testing.T) {
	const name, version = "github.com/cespare/xxhash/v2", "v2.3.0"
	clear := "| `" + name + "` | `" + version + "` | `MIT` | `LICENSE` | `" + strings.Repeat("a", 64) + "` | linked | clear | retain notice | provisional |"
	held := strings.Replace(clear, "| clear |", "| needs-owner |", 1)
	legacy := "| library | `" + name + " " + version + "` | **Yes.** MIT. |"
	if got := moduleLicense(clear, name, version); got != "MIT" {
		t.Fatalf("clear row: %q", got)
	}
	for _, row := range []string{held, clear + "\n" + held, legacy + "\n" + held,
		strings.Replace(clear, version, "v1.3.1", 1), strings.Replace(clear, "clear", "unclear", 1)} {
		if got := moduleLicense(row, name, version); got != "" {
			t.Errorf("unexpected licence %q from %s", got, row)
		}
	}
}

func TestM8S4ImageClassification(t *testing.T) {
	const version = "22.16.0-bookworm-slim"
	digest := "sha256:" + strings.Repeat("b", 64)
	clear := "| `node` | `" + version + "` | `MIT` | `" + digest + "` | builder | clear | retain notice | provisional |"
	if got := imageLicense(clear, "node", version, digest); got != "MIT" {
		t.Fatalf("clear row: %q", got)
	}
	for _, row := range []string{strings.Replace(clear, "clear", "needs-owner", 1),
		strings.Replace(clear, digest, "sha256:"+strings.Repeat("c", 64), 1)} {
		if got := imageLicense(row, "node", version, digest); got != "" {
			t.Errorf("unexpected licence %q from %s", got, row)
		}
	}
}
