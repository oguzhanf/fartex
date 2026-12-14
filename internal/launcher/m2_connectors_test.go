package launcher

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	kit "github.com/oguzhanf/fartex/deploy/compose"
	"github.com/oguzhanf/fartex/internal/release"
)

func TestM2InstalledConnectorBoundary(t *testing.T) {
	root := mustParse(t, "kit.yaml", kit.Kit)
	s := root.get("services", "connectors")
	if s == nil || !slices.Contains(serviceNames[:], "connectors") || !slices.Contains(release.Services, "connectors") {
		t.Fatal("connectors missing from default kit, launcher or release")
	}
	if s.get("ports") != nil || s.get("profiles") != nil || s.get("user").scalar != "65532:65532" ||
		s.get("read_only").scalar != "true" || s.get("cap_drop").list[0].scalar != "ALL" ||
		s.get("security_opt").list[0].scalar != "no-new-privileges:true" || s.get("healthcheck") == nil ||
		s.get("depends_on", "ledger-init", "condition").scalar != "service_completed_successfully" {
		t.Fatal("connector isolation or readiness changed")
	}
	if !slices.Equal(networksOf(s), []string{"connectors_db"}) || root.get("networks", "connectors_db", "internal").scalar != "true" {
		t.Fatal("connector must default to private ledger access only")
	}
	for _, name := range root.get("services").keys {
		if slices.Contains(networksOf(root.get("services", name)), "connectors_db") != (name == "ledger" || name == "connectors") {
			t.Errorf("unexpected connector network membership for %s", name)
		}
	}
	for _, role := range []string{"connectors", "custody"} {
		env := root.get("services", "ledger-init", "environment", "FARTEX_ROLE_PASSWORD_FILE_"+strings.ToUpper(role))
		if env == nil || env.scalar != "/run/secrets/db_"+role {
			t.Errorf("missing %s migration password", role)
		}
	}
}

func TestM2InstalledConnectorFiles(t *testing.T) {
	home := t.TempDir()
	inst, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home, "connectors.json"))
	var cfg map[string]any
	if err != nil || json.Unmarshal(data, &cfg) != nil || cfg["state_dir"] != "/data/broker" || cfg["restricted_dir"] != "/data/restricted" || cfg["evidence_dir"] != "/data/collected" {
		t.Fatal("missing or invalid connector configuration")
	}
	seen := map[string]bool{}
	for _, name := range []string{"db_connectors", "db_custody", "broker_key", "custody_seed"} {
		value := readSecret(t, home, name)
		if !validSecretValue(value) || seen[value] || strings.Contains(string(data), value) || !slices.Contains(inst.secrets(), value) {
			t.Fatalf("bad, duplicated or exposed %s", name)
		}
		seen[value] = true
		info, err := os.Stat(filepath.Join(home, secretsDirName, name))
		if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o440 {
			t.Fatalf("unprotected %s", name)
		}
	}
	if _, err := saveInstallation(home, mustLoad(t, home), defaultPort, "dev", endpointRequest{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"broker_key", "custody_seed"} {
		if !seen[readSecret(t, home, name)] {
			t.Fatalf("restart replaced %s", name)
		}
	}
	if err := os.Remove(filepath.Join(home, secretsDirName, "broker_key")); err != nil {
		t.Fatal(err)
	}
	if old, err := loadInstallation(home); err == nil {
		if _, err := saveInstallation(home, old, defaultPort, "dev", endpointRequest{}); err == nil {
			t.Fatal("lost broker key regenerated")
		}
	}
}

func TestM2InstalledConnectorPreflight(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.missingImages = []string{"fartex-connectors:dev"}
	if app.Execute(context.Background(), []string{"up", "--no-open"}) != 1 || runner.count("up") != 0 || !strings.Contains(output.String(), "build/connectors.Dockerfile") {
		t.Fatalf("missing connector image not caught: %s", output)
	}
}

func TestM2InstalledConnectorRegistrationSurvivesUpdate(t *testing.T) {
	f := updatedFixture(t)
	config := strings.Replace(connectorsConfig, `"ssh_users": {}`, `"ssh_users": {"fixture":"reader"}`, 1)
	config = strings.Replace(config, `"ssh_ordinary_sha256": {}`, `"ssh_ordinary_sha256": {"endpoint":{"journal":"`+strings.Repeat("a", 64)+`"}}`, 1)
	config = strings.Replace(config, "/data/collected", "/data/restricted", 1)
	if err := writeStateFile(f.home, connectorsFile, []byte(config), true); err != nil {
		t.Fatal(err)
	}
	if code := f.run("update", "--yes", "--no-open"); code != 0 {
		t.Fatalf("upgrade returned %d: %s", code, f.out)
	}
	data, err := os.ReadFile(filepath.Join(f.home, connectorsFile))
	var got struct {
		SSH      map[string]string            `json:"ssh_users"`
		Ordinary map[string]map[string]string `json:"ssh_ordinary_sha256"`
		Evidence string                       `json:"evidence_dir"`
	}
	if err != nil || json.Unmarshal(data, &got) != nil || got.SSH["fixture"] != "reader" || got.Evidence != "/data/collected" ||
		got.Ordinary["endpoint"]["journal"] != strings.Repeat("a", 64) {
		t.Fatal("update must preserve registrations and rebuild fixed storage paths")
	}
}

func TestM2InstalledConnectorRejectsWritableRegistration(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses an owner ACL")
	}
	home := t.TempDir()
	if err := saveConnectorsConfig(home); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, connectorsFile)
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o440 {
		t.Fatal("connector configuration needs mode 0440")
	}
	if err := os.Chmod(path, 0o660); err != nil {
		t.Fatal(err)
	}
	if saveConnectorsConfig(home) == nil {
		t.Fatal("accepted group-writable connector registrations")
	}
}

func TestM2InstalledConnectorLegacyUpgrade(t *testing.T) {
	f := updatedFixture(t)
	old := mustLoad(t, f.home)
	old.state.Images.Connectors = ""
	old.state.ImageConfigs[5] = ""
	old.state.ImageManifests[5] = ""
	body, err := json.Marshal(old.state)
	if err != nil || writeStateFile(f.home, "state.json", body, false) != nil {
		t.Fatal("could not stage pre-M2 state")
	}
	for _, name := range []string{"db_connectors", "db_custody", "broker_key", "custody_seed"} {
		if err := os.Remove(filepath.Join(f.home, secretsDirName, name)); err != nil {
			t.Fatal(err)
		}
	}
	delete(f.engine.images, "fartex-connectors:0.1.0")
	delete(f.engine.volumes, "fartex-collected")
	delete(f.engine.volumes, "fartex-restricted")
	if err := os.Remove(filepath.Join(f.home, connectorsFile)); err != nil {
		t.Fatal(err)
	}
	status, err := parseServices(healthyServices)
	if err != nil {
		t.Fatal(err)
	}
	delete(status, "connectors")
	if !kitHealthy(status, installedServices(f.home)) || allHealthy(status) {
		t.Fatal("legacy rollback and upgraded readiness must differ")
	}
	if code := f.run("update", "--yes", "--no-open"); code != 0 {
		t.Fatalf("upgrade returned %d: %s", code, f.out)
	}
	got := mustLoad(t, f.home)
	pin, ok := f.app.info.Image("connectors")
	if !ok || got.state.Images.Connectors != "fartex-connectors:0.2.0" || got.state.ImageConfigs[5] != pin.Config ||
		got.state.ImageManifests[5] != pin.Manifest || !secretsComplete(f.home) || got.password != old.password ||
		got.approvalKey != old.approvalKey || f.engine.db != "cases=3" {
		t.Fatal("upgrade lost legacy data or failed to install the pinned connector")
	}
}
