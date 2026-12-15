package main

import (
	"os"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/release"
)

func TestM8S4RegisterMatchesInventory(t *testing.T) {
	t.Chdir("../..")
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	s4 := read(register)
	modules, err := goModules(map[string]string{register: s4, "go.sum": read("go.sum")})
	if err != nil {
		t.Fatal(err)
	}
	check := func(name, version, want string) {
		t.Helper()
		if got := release.RegisteredMaterial(name, version); got != want {
			t.Errorf("%s %s: inventory %q, S4 %q", name, version, got, want)
		}
	}
	for _, m := range modules {
		check(m.Name, m.Version, m.License)
	}
	for name, version := range map[string]string{"DuckDB": "2.0.1", "YARA-X": "1.25.0", "Chainsaw": "2.18.1", "Velociraptor": "0.77.4"} {
		check(name, version, componentLicense(s4, name, version))
	}

	// Read the classified tables independently of the generator. A missing
	// row, duplicate or unknown classification must also break this test.
	_, tables, ok := strings.Cut(s4, "## M8 Task 1 Go modules")
	if !ok {
		t.Fatal("missing M8 register")
	}
	seen := map[string]bool{}
	held := 0
	for _, row := range strings.Split(tables, "\n") {
		if !strings.HasPrefix(row, "| `") {
			continue
		}
		cells := strings.Split(row, "|")
		if len(cells) != 11 && len(cells) != 10 {
			t.Fatalf("malformed register row %q", row)
		}
		field := func(i int) string { return strings.Trim(strings.TrimSpace(cells[i]), "`") }
		name, version, want := field(1), field(2), field(3)
		if seen[name] || want == "" || version == "" {
			t.Fatalf("invalid or duplicate row for %s", name)
		}
		seen[name] = true
		switch field(len(cells) - 4) {
		case "needs-owner":
			held++
			want = ""
		case "clear":
		default:
			t.Fatalf("unknown classification for %s", name)
		}
		check(name, version, want)
		if name == "node" && !strings.Contains(read("build/api.Dockerfile"), "FROM node:"+version+"@"+field(4)+" AS ") {
			t.Error("S4 Node digest differs from the registered API builder")
		}
	}
	if len(seen) != 34 || held != 7 || !seen["node"] {
		t.Fatalf("review S4 coverage: %d rows, %d holds", len(seen), held)
	}
}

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
