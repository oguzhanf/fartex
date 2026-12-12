package launcher

import (
	"context"
	"strings"
	"testing"
)

// Security review item 4: the one-shot init step. The launcher waits for it and
// says in plain words when it failed.

const initFinished = `{"Service":"collector-init","State":"exited","ExitCode":0}` + "\n"
const initFailedRow = `{"Service":"collector-init","State":"exited","ExitCode":1}` + "\n"

func TestComposeStatusCarriesTheExitCodeOfTheInitStep(t *testing.T) {
	services, err := parseServices(initFailedRow + `{"Service":"collector","State":"created"}`)
	if err != nil {
		t.Fatal(err)
	}
	init, ok := services["collector-init"]
	if !ok || !init.initFailed() || init.finished() {
		t.Fatalf("collector-init = %+v: an exit code of 1 is a failure", init)
	}
	services, _ = parseServices(initFinished)
	if init := services["collector-init"]; !init.finished() || init.initFailed() {
		t.Fatalf("collector-init = %+v: an exit code of 0 is a success", init)
	}
}

func TestUpWaitsForAFinishedInitStepAndSaysSo(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.startServices = initFinished + healthyServices
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output)
	}
	if !strings.Contains(output.String(), "The collector-init service finished.") {
		t.Errorf("the init step is not reported:\n%s", output)
	}
}

func TestUpReportsAFailedInitStepInPlainWords(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.upExit = 1
	runner.upError = `service "collector-init" didn't complete successfully: exit 1`
	runner.services = initFailedRow + `{"Service":"ledger","State":"running","Health":"healthy"}`
	runner.logOutput = "collector-init-1  | bootstrap: something failed\n"
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 {
		t.Fatalf("up returned %d", code)
	}
	text := output.String()
	if !strings.Contains(text, "The Velociraptor setup step (collector-init) failed") {
		t.Errorf("the message does not name the setup step in plain words:\n%s", text)
	}
	if strings.Contains(text, "The collector service did not start") {
		t.Errorf("the failure was blamed on the collector service:\n%s", text)
	}
	if !strings.Contains(text, "Recent logs for the collector-init service") {
		t.Errorf("the log of the init step is not shown:\n%s", text)
	}
}

func TestUpReportsAnInitStepThatFailsAfterComposeReturned(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.startServices = initFailedRow + healthyServices
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 {
		t.Fatalf("up returned %d although the init step failed: %s", code, output)
	}
	if !strings.Contains(output.String(), "The Velociraptor setup step (collector-init) failed") {
		t.Errorf("output:\n%s", output)
	}
}

func TestFailedServiceChecksTheInitStepBeforeTheCollector(t *testing.T) {
	line := `service "collector-init" didn't complete successfully: exit 1`
	if got := failedService(nil, line); got != "collector-init" {
		t.Errorf("failedService = %q, want collector-init", got)
	}
	if got := failedService(nil, "fartex-collector-init-1 exited with code 1: failed"); got != "collector-init" {
		t.Errorf("failedService = %q, want collector-init", got)
	}
	if got := failedService(nil, "fartex-collector-1 is unhealthy"); got != "collector" {
		t.Errorf("failedService = %q, want collector", got)
	}
}
