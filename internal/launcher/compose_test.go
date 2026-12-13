package launcher

import (
	"context"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	kit "github.com/oguzhanf/fartex/deploy/compose"
)

func TestComposeUsesFartexProjectAndStateFiles(t *testing.T) {
	app, runner, _, home := testLauncher(t)
	if result := app.compose(context.Background(), home, "up", "-d"); !result.ok() {
		t.Fatal("fake compose up did not succeed")
	}
	want := []string{
		"docker", "compose", "--project-name", "fartex", "--project-directory", home,
		"--file", filepath.Join(home, "kit.yaml"), "--env-file", filepath.Join(home, "compose.env"),
		"--env-file", filepath.Join(home, "secrets.env"), "up", "-d",
	}
	actual := runner.calls[len(runner.calls)-1]
	if !reflect.DeepEqual(actual, want) {
		t.Fatalf("compose command = %v, want %v", actual, want)
	}
}

func TestComposeParsesBothStatusFormats(t *testing.T) {
	for _, status := range []string{healthyServices, "[" + strings.ReplaceAll(healthyServices, "\n", ",") + "]"} {
		services, err := parseServices(status)
		if err != nil || !services["ledger"].healthy() || services["api"].publishedPort() != defaultPort {
			t.Fatalf("unexpected service status: %+v, error: %v", services, err)
		}
	}
}

// kitService returns the text of one service block of the kit file: from its
// name line to the next line at service level.
func kitService(t *testing.T, name string) string {
	t.Helper()
	start := strings.Index(kit.Kit, "\n  "+name+":\n")
	if start < 0 {
		t.Fatalf("the kit file has no %s service", name)
	}
	lines := strings.SplitAfter(kit.Kit[start+1:], "\n")
	block := lines[0]
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "   ") {
			break // a line at service level, or at top level
		}
		block += line
	}
	return block
}

// TestKitServicesAreHardened: no Linux capability beyond what a service needs,
// no new privileges, and a read-only root file system where the image allows it.
func TestKitServicesAreHardened(t *testing.T) {
	for _, name := range []string{"ledger", "api", "velociraptor", "collector", "detect"} {
		block := kitService(t, name)
		for _, want := range []string{"cap_drop: [ALL]", "no-new-privileges:true", "read_only: true"} {
			if !strings.Contains(block, want) {
				t.Errorf("service %s lacks %q:\n%s", name, want, block)
			}
		}
	}
	if api := kitService(t, "api"); strings.Contains(api, "cap_add") || strings.Contains(api, "tmpfs") || strings.Contains(api, "privileged") {
		t.Errorf("the api service needs no added capability, no tmpfs and no privilege:\n%s", api)
	}
	// PostgreSQL starts as root, fixes ownership of its data directory and drops
	// to its own user: those are the only capabilities it gets back.
	ledgerBlock := kitService(t, "ledger")
	if !strings.Contains(ledgerBlock, "cap_add: [CHOWN, DAC_OVERRIDE, FOWNER, SETGID, SETUID]") {
		t.Errorf("the ledger service must add back only the capabilities PostgreSQL needs:\n%s", ledgerBlock)
	}
}

// TestKitPinsTheLedgerImageToAMinorVersion: postgres:17 moves with every release.
func TestKitPinsTheLedgerImageToAMinorVersion(t *testing.T) {
	pinned := regexp.MustCompile(`(?m)^    image: (postgres:17\.[0-9]+)@sha256:[0-9a-f]{64}$`).FindStringSubmatch(kit.Kit)
	if pinned == nil {
		t.Fatalf("the ledger image is not pinned to a minor version:\n%s", kitService(t, "ledger"))
	}
	if pinned[1] != ledgerImage {
		t.Fatalf("the kit file uses %s but the launcher state records %s", pinned[1], ledgerImage)
	}
}
