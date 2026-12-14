package launcher

import (
	"bytes"
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

var roleSecretFiles = []string{"db_api", "db_collector", "db_detect", "db_agents", "gateway_key"}

func readSecret(t *testing.T, home, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, "secrets", name))
	if err != nil {
		t.Fatalf("secrets/%s: %v", name, err)
	}
	return string(data)
}

func secretsSnapshot(t *testing.T, home string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, name := range append([]string{"db_owner"}, roleSecretFiles...) {
		out[name] = readSecret(t, home, name)
	}
	env, err := os.ReadFile(filepath.Join(home, "secrets.env"))
	if err != nil {
		t.Fatal(err)
	}
	out["secrets.env"] = string(env)
	return out
}

func TestNewInstallationMakesOneSecretFilePerDatabaseAccount(t *testing.T) {
	home := t.TempDir()
	inst, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, name := range append([]string{"db_owner"}, roleSecretFiles...) {
		value := readSecret(t, home, name)
		if decoded, err := hex.DecodeString(value); err != nil || len(decoded) != 32 {
			t.Errorf("secrets/%s is not 64 hex characters (length %d)", name, len(value))
		}
		if other, dup := seen[value]; dup {
			t.Errorf("secrets/%s has the same value as secrets/%s", name, other)
		}
		seen[value] = name
	}
	if readSecret(t, home, "db_owner") != inst.password {
		t.Error("db_owner is not the owner password of secrets.env")
	}
	// No other file of the state directory holds a role password.
	for name, value := range secretsSnapshot(t, home) {
		if name == "secrets.env" || strings.HasPrefix(name, "db_") {
			continue
		}
		_ = value
	}
	for _, name := range []string{"state.json", "compose.env", "kit.yaml", "secrets.env"} {
		data, _ := os.ReadFile(filepath.Join(home, name))
		for _, role := range roleSecretFiles {
			if bytes.Contains(data, []byte(readSecret(t, home, role))) {
				t.Errorf("the password of %s is in %s", role, name)
			}
		}
	}
}

func TestSecretFilesCanBeReadByTheContainersAndNotByOtherHostUsers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses an owner-only ACL on the files; see protectSecret")
	}
	home := t.TempDir()
	if _, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{}); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Stat(filepath.Join(home, "secrets"))
	if err != nil || dir.Mode().Perm() != 0o700 {
		t.Fatalf("secrets directory: %v, %v: want mode 0700", dir, err)
	}
	// Compose bind-mounts a single file and ignores uid, gid and mode outside swarm,
	// so the container user (uid 65532, or postgres) reads the file as "other".
	// The directory at 0700 keeps other users of the host out.
	for _, name := range append([]string{"db_owner"}, roleSecretFiles...) {
		info, err := os.Stat(filepath.Join(home, "secrets", name))
		if err != nil || info.Mode().Perm() != 0o444 {
			t.Errorf("secrets/%s: %v, %v: want mode 0444", name, info, err)
		}
	}
}

// An installation made before the database roles has secrets.env, a state file and
// an old kit file. The next start adds the secrets and keeps everything else.
func TestInstallationFromBeforeTheRolesIsUpgradedWithoutLosingAnything(t *testing.T) {
	home := t.TempDir()
	old := strings.Repeat("ab", 32)
	files := map[string]string{
		"secrets.env": "FARTEX_DB_PASSWORD=" + old + "\n",
		"kit.yaml":    "name: fartex\nservices: {}\n",
		"compose.env": "FARTEX_VERSION=0.9.1\nFARTEX_PORT=7791\n",
		"state.json": "{\n  \"port\": 7791,\n  \"createdAt\": \"2026-12-12T07:58:11.3825279Z\",\n  \"images\": {\n    \"ledger\": \"postgres:17.12\",\n" +
			"    \"api\": \"fartex-api:0.9.1\",\n    \"collector\": \"fartex-collector:0.9.1\",\n    \"detect\": \"fartex-detect:0.9.1\"\n  }\n}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(home, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	loaded, err := loadInstallation(home)
	if err != nil || loaded.state == nil || loaded.password != old {
		t.Fatalf("the old installation did not load: %v", err)
	}
	if len(loaded.roleSecrets) != 0 {
		t.Fatalf("the old installation has role secrets: %d", len(loaded.roleSecrets))
	}
	saved, err := saveInstallation(home, loaded, 7791, "0.9.2", endpointRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if saved.password != old {
		t.Fatal("the owner password changed")
	}
	if got := readSecret(t, home, "db_owner"); got != old {
		t.Errorf("db_owner is not the old owner password")
	}
	if env, _ := os.ReadFile(filepath.Join(home, "secrets.env")); string(env) != files["secrets.env"] {
		t.Errorf("secrets.env changed: %q", env)
	}
	for _, role := range roleSecretFiles {
		if len(readSecret(t, home, role)) != 64 {
			t.Errorf("secrets/%s was not made", role)
		}
	}
	// The images of the saved state are kept; the new files are written.
	state, _ := os.ReadFile(filepath.Join(home, "state.json"))
	for _, tag := range []string{"fartex-api:0.9.1", "fartex-collector:0.9.1", "fartex-detect:0.9.1"} {
		if !bytes.Contains(state, []byte(tag)) {
			t.Errorf("state.json lost %s:\n%s", tag, state)
		}
	}
	if kitFile, _ := os.ReadFile(filepath.Join(home, "kit.yaml")); !bytes.Contains(kitFile, []byte("ledger-init")) {
		t.Error("kit.yaml was not upgraded to the kit with the database setup step")
	}
	// A second save changes no secret.
	before := secretsSnapshot(t, home)
	again, err := loadInstallation(home)
	if err != nil || len(again.roleSecrets) != len(roleSecretNames) {
		t.Fatalf("reload: %v, %d role secrets", err, len(again.roleSecrets))
	}
	if _, err := saveInstallation(home, again, 7791, "0.9.2", endpointRequest{}); err != nil {
		t.Fatal(err)
	}
	if after := secretsSnapshot(t, home); !equalMaps(before, after) {
		t.Error("a second save changed a secret")
	}
}

func equalMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestUpAfterUpgradeAndUpTwiceKeepEverySecret(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	old := strings.Repeat("cd", 32)
	if err := os.WriteFile(filepath.Join(home, "secrets.env"), []byte("FARTEX_DB_PASSWORD="+old+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := "{\n  \"port\": 7780,\n  \"createdAt\": \"2026-12-12T07:58:11.3825279Z\",\n  \"images\": {\n    \"ledger\": \"postgres:17.12\",\n    \"api\": \"fartex-api:dev\"\n  }\n}\n"
	if err := os.WriteFile(filepath.Join(home, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	// The old stack is running and healthy: "already running" must not hide the upgrade.
	runner.services = healthyServices
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output)
	}
	if runner.count("up") != 1 {
		t.Fatalf("the old stack was left running: %d compose up calls", runner.count("up"))
	}
	first := secretsSnapshot(t, home)
	if first["db_owner"] != old {
		t.Fatal("the owner password changed")
	}
	if code := app.Execute(context.Background(), []string{"down"}); code != 0 {
		t.Fatal("down failed")
	}
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("second up returned %d", code)
	}
	if !equalMaps(first, secretsSnapshot(t, home)) {
		t.Fatal("up, down, up changed a secret")
	}
	if strings.Contains(output.String(), old) {
		t.Fatal("the owner password was printed")
	}
	for _, role := range roleSecretFiles {
		if strings.Contains(output.String(), first[role]) {
			t.Fatalf("the password of %s was printed", role)
		}
	}
}

func TestACorruptRoleSecretStopsUpInsteadOfBeingReplaced(t *testing.T) {
	home := t.TempDir()
	if _, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "secrets", "db_detect"), []byte("not a secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadInstallation(home); err == nil {
		t.Fatal("a corrupt role secret was accepted: the next save would replace it and lock the role out")
	}
}

func TestEveryDatabasePasswordIsRedacted(t *testing.T) {
	home := t.TempDir()
	inst, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{})
	if err != nil {
		t.Fatal(err)
	}
	text := "a " + inst.password
	for _, role := range roleSecretFiles {
		text += " b " + readSecret(t, home, role)
	}
	got := redact(text, inst.secrets()...)
	if strings.Contains(got, inst.password) {
		t.Error("the owner password is not redacted")
	}
	for _, role := range roleSecretFiles {
		if strings.Contains(got, readSecret(t, home, role)) {
			t.Errorf("the password of %s is not redacted", role)
		}
	}
	if strings.Count(got, "[redacted]") != 6 {
		t.Errorf("redacted text: %s", got)
	}
}

func TestComposeEnvLimitsTheDetectCPUs(t *testing.T) {
	home := t.TempDir()
	if _, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{}); err != nil {
		t.Fatal(err)
	}
	env, _ := os.ReadFile(filepath.Join(home, "compose.env"))
	if !strings.Contains(string(env), "FARTEX_DETECT_CPUS=4\n") || defaultDetectCPUs != 4 {
		t.Errorf("compose.env = %q", env)
	}
}

const ledgerInitFinished = `{"Service":"ledger-init","State":"exited","ExitCode":0}` + "\n"
const ledgerInitFailed = `{"Service":"ledger-init","State":"exited","ExitCode":1}` + "\n"

func TestComposeStatusKnowsTheLedgerInitStep(t *testing.T) {
	services, err := parseServices(ledgerInitFailed + `{"Service":"ledger","State":"running","Health":"healthy"}`)
	if err != nil {
		t.Fatal(err)
	}
	if init, ok := services["ledger-init"]; !ok || !init.initFailed() {
		t.Fatalf("ledger-init = %+v", init)
	}
	if !services["ledger"].healthy() {
		t.Fatal("the ledger service was lost")
	}
}

func TestUpWaitsForTheLedgerInitStepAndSaysSo(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.startServices = ledgerInitFinished + initFinished + healthyServices
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output)
	}
	if !strings.Contains(output.String(), "The ledger-init service finished.") {
		t.Errorf("the ledger-init step is not reported:\n%s", output)
	}
}

func TestUpReportsAFailedLedgerInitInPlainWords(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.upExit = 1
	runner.upError = `service "ledger-init" didn't complete successfully: exit 1`
	runner.services = ledgerInitFailed + `{"Service":"ledger","State":"running","Health":"healthy"}`
	runner.logOutput = "ledger-init-1  | Fartex could not apply the ledger migrations.\n"
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 {
		t.Fatalf("up returned %d", code)
	}
	text := output.String()
	if !strings.Contains(text, "The database setup step (ledger-init) failed, so Fartex did not start.") {
		t.Errorf("the message is not plain:\n%s", text)
	}
	if strings.Contains(text, "The ledger service did not start") {
		t.Errorf("the failure was blamed on the ledger service:\n%s", text)
	}
	if !strings.Contains(text, "Recent logs for the ledger-init service") {
		t.Errorf("the log of the step is not shown:\n%s", text)
	}
}

func TestUpReportsALedgerInitThatFailsAfterComposeReturned(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.startServices = ledgerInitFailed + healthyServices
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 {
		t.Fatalf("up returned %d although ledger-init failed: %s", code, output)
	}
	if !strings.Contains(output.String(), "The database setup step (ledger-init) failed") {
		t.Errorf("output:\n%s", output)
	}
}

func TestFailedServiceChecksLedgerInitBeforeTheLedger(t *testing.T) {
	// "fartex-ledger-" is the start of "fartex-ledger-init-1".
	for _, line := range []string{
		`service "ledger-init" didn't complete successfully: exit 1`,
		"fartex-ledger-init-1 exited with code 1: failed",
	} {
		if got := failedService(nil, line); got != "ledger-init" {
			t.Errorf("failedService(%q) = %q, want ledger-init", line, got)
		}
	}
	if got := failedService(nil, "fartex-ledger-1 is unhealthy"); got != "ledger" {
		t.Errorf("failedService = %q, want ledger", got)
	}
	services, _ := parseServices(ledgerInitFailed + `{"Service":"ledger","State":"exited","ExitCode":1}`)
	if got := failedService(services, ""); got != "ledger-init" {
		t.Errorf("failedService = %q, want ledger-init", got)
	}
}
