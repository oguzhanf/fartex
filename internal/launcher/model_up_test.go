package launcher

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestUpChecksTheGatewayAndAgentsImagesAndTheirNetworks(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output)
	}
	for _, tag := range []string{"fartex-gateway:", "fartex-agents:"} {
		found := false
		for _, inspected := range runner.inspected {
			found = found || strings.HasPrefix(inspected, tag)
		}
		if !found {
			t.Errorf("up did not check that the image %s exists: %v", tag, runner.inspected)
		}
	}
	// A missing image is named with the command that builds it.
	app, runner, output, _ = testLauncher(t)
	runner.missingImages = []string{"fartex-gateway:dev"}
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 || runner.count("up") != 0 {
		t.Fatalf("up with a missing gateway image returned %d: %s", code, output)
	}
	if !strings.Contains(output.String(), "build/gateway.Dockerfile") {
		t.Errorf("the message does not say how to build the image:\n%s", output)
	}
	// The networks are checked for an owner, like the volumes.
	app, runner, output, _ = testLauncher(t)
	runner.networkOut = "fartex_gateway\tsomeone-else\n"
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 || runner.count("up") != 0 || !strings.Contains(output.String(), "fartex_gateway") {
		t.Fatalf("a network of another project: %d %s", code, output)
	}
}

func TestStateFromBeforeM1dLoadsAndGetsTheNewImageTags(t *testing.T) {
	home := t.TempDir()
	old := strings.Repeat("ab", 32)
	files := map[string]string{
		"secrets.env": "FARTEX_DB_PASSWORD=" + old + "\n",
		"compose.env": "FARTEX_VERSION=dev\nFARTEX_PORT=7780\n",
		"state.json": "{\n  \"port\": 7780,\n  \"createdAt\": \"2026-12-12T07:58:11.3825279Z\",\n  \"images\": {\n    \"ledger\": \"postgres:17.12\",\n" +
			"    \"api\": \"fartex-api:dev\",\n    \"collector\": \"fartex-collector:dev\",\n    \"detect\": \"fartex-detect:dev\"\n  }\n}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(home, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	inst, err := loadInstallation(home)
	if err != nil || inst.state == nil {
		t.Fatalf("the state of an earlier version did not load: %v", err)
	}
	saved, err := saveInstallation(home, inst, 7780, "dev", endpointRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if saved.state.Images.Gateway != "fartex-gateway:dev" || saved.state.Images.Agents != "fartex-agents:dev" {
		t.Errorf("images = %+v", saved.state.Images)
	}
	// The saved state loads again.
	if _, err := loadInstallation(home); err != nil {
		t.Errorf("the new state does not load: %v", err)
	}
	// The folders of the model files exist and no model overlay was written.
	for _, dir := range []string{"model", "model-status"} {
		if info, err := os.Stat(filepath.Join(home, dir)); err != nil || !info.IsDir() {
			t.Errorf("%s was not made", dir)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "model.yaml")); err == nil {
		t.Error("a model overlay was written with no model")
	}
	// A bad tag is refused, like the other tags.
	bad := strings.Replace(files["state.json"], "\"detect\": \"fartex-detect:dev\"", "\"detect\": \"fartex-detect:dev\", \"gateway\": \"evil:1\"", 1)
	if err := os.WriteFile(filepath.Join(home, "state.json"), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadInstallation(home); err == nil {
		t.Error("a gateway image tag of another image was accepted")
	}
}

func TestUpKeepsTheModelOverlayAndRemovesAStaleOne(t *testing.T) {
	app, _, output, home := testLauncher(t)
	if code := setAnthropic(t, app, home); code != 0 {
		t.Fatalf("set: %s", output)
	}
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up: %s", output)
	}
	inst, err := loadInstallation(home)
	if err != nil || inst.state == nil {
		t.Fatal("installed state was not saved")
	}
	if data, err := os.ReadFile(filepath.Join(home, "model.yaml")); err != nil || string(data) != modelComposeText(inst.state.InstallID) {
		t.Errorf("up lost the model overlay: %v", err)
	}
	// An overlay with no model behind it would stop Compose on a missing secret file.
	if err := os.Remove(filepath.Join(home, "secrets", "model_credential")); err != nil {
		t.Fatal(err)
	}
	if code := app.Execute(context.Background(), []string{"down"}); code != 0 {
		t.Fatalf("down: %s", output)
	}
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up: %s", output)
	}
	if _, err := os.Stat(filepath.Join(home, "model.yaml")); err == nil {
		t.Error("a stale model overlay was kept")
	}
}

func TestUpAfterTheUpgradeMakesTheNewSecretFilesAndNoModel(t *testing.T) {
	app, _, output, home := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up: %s", output)
	}
	// Take away what an installation from before M1d lacks.
	for _, name := range []string{"db_agents", "gateway_key"} {
		if err := os.Remove(filepath.Join(home, "secrets", name)); err != nil {
			t.Fatal(err)
		}
	}
	if secretsComplete(home) {
		t.Fatal("secretsComplete does not need db_agents and gateway_key")
	}
	if code := app.Execute(context.Background(), []string{"down"}); code != 0 {
		t.Fatalf("down: %s", output)
	}
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up: %s", output)
	}
	if !secretsComplete(home) {
		t.Error("the new secret files were not made")
	}
	if app.status(context.Background(), home, mustLoad(t, home)) != 0 || !strings.Contains(output.String(), "gateway is healthy") || !strings.Contains(output.String(), "agents is healthy") {
		t.Errorf("status does not name the gateway and the agents service:\n%s", output)
	}
	if !slices.Contains(serviceNames[:], "gateway") || !slices.Contains(serviceNames[:], "agents") {
		t.Error("serviceNames lacks the new services")
	}
}

func mustLoad(t *testing.T, home string) installation {
	t.Helper()
	inst, err := loadInstallation(home)
	if err != nil {
		t.Fatal(err)
	}
	return inst
}
