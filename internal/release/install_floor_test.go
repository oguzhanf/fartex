package release

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestInstallerLatestFloor(t *testing.T) {
	// Provisional, awaiting owner. M1e's first release fixture is 0.1.0.
	const floor = "0.1.0"
	for _, script := range []struct{ name, assignment string }{
		{"install.sh", `(?m)^minimum_version=['"]?([0-9]+\.[0-9]+\.[0-9]+)['"]?\r?$`},
		{"install.ps1", `(?m)^\$minimumVersion\s*=\s*['"]([0-9]+\.[0-9]+\.[0-9]+)['"]\r?$`},
	} {
		data, err := os.ReadFile(filepath.Join("..", "..", "scripts", script.name))
		if err != nil {
			t.Fatal(err)
		}
		matches := regexp.MustCompile(script.assignment).FindAllSubmatch(data, -1)
		if len(matches) != 1 || string(matches[0][1]) != floor {
			t.Errorf("%s must declare exactly one latest version floor of %s, got %q", script.name, floor, matches)
		}
	}
}
