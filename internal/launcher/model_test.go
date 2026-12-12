package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	kit "github.com/oguzhanf/fartex/deploy/compose"
)

const testCredential = "test-credential-VALUE-1234567890abcdef"

func credentialFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "credential.txt")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func setAnthropic(t *testing.T, app *Launcher, home string) int {
	t.Helper()
	return app.Execute(context.Background(), []string{"model", "set", "--family", "anthropic", "--model", "claude-test-1", "--credential-file", credentialFile(t, testCredential+"\n")})
}

func readJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("%s: %v\n%s", path, err, data)
	}
	return out
}

// No secret anywhere that is not the one secret file: not in the output, the state
// directory files, the compose command lines.
func assertNoCredential(t *testing.T, home string, output string, runner *fakeRunner) {
	t.Helper()
	if strings.Contains(output, testCredential) {
		t.Errorf("the output holds the credential:\n%s", output)
	}
	for _, call := range runner.calls {
		if strings.Contains(strings.Join(call, " "), testCredential) {
			t.Errorf("a command line holds the credential: %v", call)
		}
	}
	_ = filepath.WalkDir(home, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Base(path) == "model_credential" {
			return nil
		}
		data, _ := os.ReadFile(path)
		if bytes.Contains(data, []byte(testCredential)) {
			t.Errorf("%s holds the credential", path)
		}
		return nil
	})
}

func TestModelSetWritesTheProviderFileTheCredentialFileAndTheOverlay(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	if code := setAnthropic(t, app, home); code != 0 {
		t.Fatalf("model set returned %d: %s", code, output)
	}
	provider := readJSONFile(t, filepath.Join(home, "model", "provider.json"))
	want := map[string]any{"family": "anthropic", "model": "claude-test-1", "credential_file": "/run/private/model_credential"}
	for key, value := range want {
		if provider[key] != value {
			t.Errorf("provider.json %s = %v, want %v", key, provider[key], value)
		}
	}
	for _, field := range provider {
		if text, ok := field.(string); ok && strings.Contains(text, testCredential) {
			t.Error("provider.json holds the credential")
		}
	}
	data, err := os.ReadFile(filepath.Join(home, "secrets", "model_credential"))
	if err != nil || string(data) != testCredential {
		t.Fatalf("the credential file = %q, %v: the value must be stored without a line break", data, err)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(filepath.Join(home, "secrets", "model_credential")); info.Mode().Perm()&0o222 != 0 {
			t.Errorf("the credential file is writable: %v", info.Mode())
		}
	}
	if overlay, _ := os.ReadFile(filepath.Join(home, "model.yaml")); string(overlay) != kit.Model {
		t.Error("model.yaml is not the model overlay")
	}
	status := readJSONFile(t, filepath.Join(home, "model-status", "status.json"))
	if status["family"] != "anthropic" || status["model"] != "claude-test-1" || status["base_host"] != "api.anthropic.com" || status["local"] != false || status["qualification"] != nil {
		t.Errorf("status.json = %v", status)
	}
	if strings.Contains(output.String(), "claude-test-1") == false || !strings.Contains(output.String(), "api.anthropic.com") {
		t.Errorf("the output must say which model and which host receive case data:\n%s", output)
	}
	assertNoCredential(t, home, output.String(), runner)
}

func TestModelSetReadsTheCredentialFromAHiddenPromptAndNeverEchoesIt(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	asked := 0
	app.stdinTTY = func() bool { return true }
	app.hiddenPrompt = func(out io.Writer, prompt string) (string, error) {
		asked++
		io.WriteString(out, prompt)
		return testCredential, nil
	}
	code := app.Execute(context.Background(), []string{"model", "set", "--family", "openai_compatible", "--model", "m-1", "--base-url", "https://models.example.com/v1"})
	if code != 0 || asked != 1 {
		t.Fatalf("model set = %d, prompts = %d: %s", code, asked, output)
	}
	if data, _ := os.ReadFile(filepath.Join(home, "secrets", "model_credential")); string(data) != testCredential {
		t.Errorf("credential = %q", data)
	}
	provider := readJSONFile(t, filepath.Join(home, "model", "provider.json"))
	if provider["base_url"] != "https://models.example.com/v1" {
		t.Errorf("provider.json = %v", provider)
	}
	status := readJSONFile(t, filepath.Join(home, "model-status", "status.json"))
	if status["base_host"] != "models.example.com" || status["local"] != false {
		t.Errorf("status.json = %v", status)
	}
	assertNoCredential(t, home, output.String(), runner)
}

func TestModelSetWithoutATerminalNeedsAFileOrStandardInput(t *testing.T) {
	app, _, output, home := testLauncher(t)
	app.stdinTTY = func() bool { return false }
	app.hiddenPrompt = func(io.Writer, string) (string, error) { t.Fatal("a prompt on a pipe"); return "", nil }
	if code := app.Execute(context.Background(), []string{"model", "set", "--family", "anthropic", "--model", "m"}); code != 2 {
		t.Fatalf("code = %d: %s", code, output)
	}
	if !strings.Contains(output.String(), "--credential-file") || !strings.Contains(output.String(), "--credential-stdin") {
		t.Errorf("the message must name the two ways to give the credential:\n%s", output)
	}
	if _, err := os.Stat(filepath.Join(home, "model", "provider.json")); err == nil {
		t.Error("a provider file was written")
	}
	// Standard input, one line.
	app, runner, output, home := testLauncher(t)
	app.stdinTTY = func() bool { return false }
	app.in = strings.NewReader(testCredential + "\nsecond line\n")
	if code := app.Execute(context.Background(), []string{"model", "set", "--family", "anthropic", "--model", "m", "--credential-stdin"}); code != 0 {
		t.Fatalf("code = %d: %s", code, output)
	}
	if data, _ := os.ReadFile(filepath.Join(home, "secrets", "model_credential")); string(data) != testCredential {
		t.Errorf("credential = %q", data)
	}
	assertNoCredential(t, home, output.String(), runner)
}

func TestModelSetRefusesACredentialOnTheCommandLine(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	for _, args := range [][]string{
		{"model", "set", "--family", "anthropic", "--model", "m", "--credential", testCredential},
		{"model", "set", "--family", "anthropic", "--model", "m", "--api-key", testCredential},
		{"model", "set", "--family", "anthropic", "--model", "m", testCredential},
	} {
		if code := app.Execute(context.Background(), args); code != 2 {
			t.Errorf("%v returned %d", args, code)
		}
	}
	assertNoCredential(t, home, output.String(), runner)
	if _, err := os.Stat(filepath.Join(home, "model", "provider.json")); err == nil {
		t.Error("a provider file was written")
	}
}

func TestModelSetChecksItsInputBeforeWritingAnything(t *testing.T) {
	good := credentialFile(t, testCredential)
	cases := map[string][]string{
		"unknown family":     {"--family", "other", "--model", "m", "--credential-file", good},
		"no model":           {"--family", "anthropic", "--credential-file", good},
		"model with space":   {"--family", "anthropic", "--model", "a b", "--credential-file", good},
		"compatible no url":  {"--family", "openai_compatible", "--model", "m", "--credential-file", good},
		"url with password":  {"--family", "openai_compatible", "--model", "m", "--base-url", "https://u:p@h.example/v1", "--credential-file", good},
		"url with query":     {"--family", "openai_compatible", "--model", "m", "--base-url", "https://h.example/v1?x=1", "--credential-file", good},
		"plain http remote":  {"--family", "openai_compatible", "--model", "m", "--base-url", "http://h.example/v1", "--credential-file", good},
		"ftp":                {"--family", "openai_compatible", "--model", "m", "--base-url", "ftp://h.example/v1", "--credential-file", good},
		"short credential":   {"--family", "anthropic", "--model", "m", "--credential-file", credentialFile(t, "short")},
		"empty credential":   {"--family", "anthropic", "--model", "m", "--credential-file", credentialFile(t, " \n")},
		"two lines":          {"--family", "anthropic", "--model", "m", "--credential-file", credentialFile(t, testCredential+"\nsecond\n")},
		"missing file":       {"--family", "anthropic", "--model", "m", "--credential-file", filepath.Join(t.TempDir(), "none")},
		"big credential":     {"--family", "anthropic", "--model", "m", "--credential-file", credentialFile(t, strings.Repeat("x", 5000))},
		"bad tokens field":   {"--family", "openai_compatible", "--model", "m", "--base-url", "https://h.example/v1", "--max-tokens-field", "x", "--credential-file", good},
		"control in model":   {"--family", "anthropic", "--model", "m\x01", "--credential-file", good},
		"url not absolute":   {"--family", "openai_compatible", "--model", "m", "--base-url", "h.example/v1", "--credential-file", good},
		"both file and pipe": {"--family", "anthropic", "--model", "m", "--credential-file", good, "--credential-stdin"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			app, _, output, home := testLauncher(t)
			if code := app.Execute(context.Background(), append([]string{"model", "set"}, args...)); code == 0 {
				t.Fatalf("accepted: %s", output)
			}
			for _, name := range []string{"model/provider.json", "secrets/model_credential", "model.yaml", "model-status/status.json"} {
				if _, err := os.Stat(filepath.Join(home, name)); err == nil {
					t.Errorf("%s was written for a refused request", name)
				}
			}
			if strings.Contains(output.String(), testCredential) {
				t.Error("the credential is in the output")
			}
		})
	}
}

func TestModelSetAcceptsLocalProvidersAndMarksThemAsStayingOnTheNetwork(t *testing.T) {
	for host, local := range map[string]bool{
		"http://127.0.0.1:11434/v1": true, "http://localhost:8080": true, "http://192.168.1.20:8000/v1": true,
		"http://10.0.0.5:8000": true, "http://models.lan:8000": true, "http://llm:8000": true,
		"http://[::1]:8000": true, "http://[fd00::5]:8000": true, "http://172.20.1.1:8000": true,
		"http://host.docker.internal:11434/v1": true,
		"https://api.example.com/v1":           false, "https://8.8.8.8/v1": false, "https://example.internal.evil.com": false,
	} {
		app, _, output, home := testLauncher(t)
		args := []string{"model", "set", "--family", "openai_compatible", "--model", "m", "--base-url", host, "--allow-insecure-http", "--credential-file", credentialFile(t, testCredential)}
		if code := app.Execute(context.Background(), args); code != 0 {
			t.Fatalf("%s: code %d: %s", host, code, output)
		}
		status := readJSONFile(t, filepath.Join(home, "model-status", "status.json"))
		if status["local"] != local {
			t.Errorf("%s: local = %v, want %v", host, status["local"], local)
		}
		wantText := "stays on this network"
		if got := strings.Contains(output.String(), wantText); got != local {
			t.Errorf("%s: says %q = %v, want %v:\n%s", host, wantText, got, local, output)
		}
	}
}

func TestModelSetRecreatesTheGatewayWhenFartexIsRunning(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up: %s", output)
	}
	ups := runner.count("up")
	if code := setAnthropic(t, app, home); code != 0 {
		t.Fatalf("model set returned %d: %s", code, output)
	}
	if runner.count("up") != ups+1 {
		t.Fatalf("up ran %d times, want %d", runner.count("up"), ups+1)
	}
	found := false
	for _, call := range runner.calls {
		line := strings.Join(call, " ")
		if strings.Contains(line, " up ") && strings.HasSuffix(line, "up -d --no-deps gateway") {
			found = true
			if !strings.Contains(line, filepath.Join(home, "model.yaml")) {
				t.Errorf("the gateway was recreated without the model overlay: %s", line)
			}
		}
	}
	if !found {
		t.Errorf("no command recreated the gateway: %v", runner.calls)
	}
	assertNoCredential(t, home, output.String(), runner)
	// Later compose commands carry the overlay: a plain up keeps the model.
	if args := app.compose(context.Background(), home, "ps"); !args.ok() {
		t.Fatal("compose failed")
	}
	last := runner.calls[len(runner.calls)-1]
	if !strings.Contains(strings.Join(last, " "), filepath.Join(home, "model.yaml")) {
		t.Errorf("compose does not use the overlay: %v", last)
	}
}

func TestModelSetWhenTheGatewayDoesNotBecomeHealthySaysSoAndKeepsNoCredentialInLogs(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up: %s", output)
	}
	old := modelWait
	modelWait = 50 * 1e6 // 50 ms
	t.Cleanup(func() { modelWait = old })
	runner.startServices = strings.Replace(healthyServices, `{"Service":"gateway","State":"running","Health":"healthy"}`, `{"Service":"gateway","State":"restarting"}`, 1)
	runner.logOutput = "gateway-1 | The gateway could not load its provider file. key=" + testCredential + "\n"
	output.Reset()
	if code := setAnthropic(t, app, home); code != 1 {
		t.Fatalf("model set returned %d, want 1: %s", code, output)
	}
	if !strings.Contains(output.String(), "fartex model remove") {
		t.Errorf("the message must say how to go back:\n%s", output)
	}
	assertNoCredential(t, home, output.String(), runner)
}

func TestModelRemoveDeletesTheModelAndGoesBackToNoModel(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	if code := setAnthropic(t, app, home); code != 0 {
		t.Fatalf("set: %s", output)
	}
	output.Reset()
	if code := app.Execute(context.Background(), []string{"model", "remove"}); code != 0 {
		t.Fatalf("remove returned %d: %s", code, output)
	}
	for _, name := range []string{"model/provider.json", "model/qualification.json", "secrets/model_credential", "model.yaml"} {
		if _, err := os.Stat(filepath.Join(home, name)); err == nil {
			t.Errorf("%s is still there", name)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "model-status", "status.json")); err == nil {
		t.Error("status.json still names a provider")
	}
	// Removing again is not an error.
	if code := app.Execute(context.Background(), []string{"model", "remove"}); code != 0 {
		t.Errorf("a second remove returned %d", code)
	}
	assertNoCredential(t, home, output.String(), runner)
}

func TestModelStatusWithNoModel(t *testing.T) {
	app, _, output, _ := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"model", "status"}); code != 0 {
		t.Fatalf("status returned %d: %s", code, output)
	}
	text := output.String()
	if !strings.Contains(text, "No model is connected") || !strings.Contains(text, "fartex model set") {
		t.Errorf("status = %q", text)
	}
}

func TestModelStatusShowsTheModelAndNeverTheCredential(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	if code := setAnthropic(t, app, home); code != 0 {
		t.Fatalf("set: %s", output)
	}
	output.Reset()
	if code := app.Execute(context.Background(), []string{"model", "status"}); code != 0 {
		t.Fatalf("status returned %d: %s", code, output)
	}
	text := output.String()
	for _, want := range []string{"anthropic", "claude-test-1", "api.anthropic.com", "credential is stored", "not been checked"} {
		if !strings.Contains(text, want) {
			t.Errorf("status lacks %q:\n%s", want, text)
		}
	}
	assertNoCredential(t, home, text, runner)
}

// A launcher with the spend statement from the gateway.
const spendStatement = "The qualification check makes 3 model turns. It uses at most about 900 input tokens and 4500 output tokens. Your provider bills for these tokens."

func qualifyRunner(report string, exit int) func(args []string) (string, int) {
	return func(args []string) (string, int) {
		line := strings.Join(args, " ")
		switch {
		case strings.HasSuffix(line, "qualify spend"):
			return spendStatement + "\n", 0
		case strings.HasSuffix(line, "qualify"):
			return report, exit
		}
		return testToken + "\n", 0
	}
}

const qualifiedReport = `{"status":"qualified","checks":[],"model":"claude-test-1","base_url":"https://api.anthropic.com","fingerprint":"abc123","provider":"anthropic","turns":3,"usage":{"input_tokens":800,"output_tokens":300},"ran_at":"2026-12-12T10:00:00Z"}`

func runningWithModel(t *testing.T) (*Launcher, *fakeRunner, *bytes.Buffer, string) {
	t.Helper()
	app, runner, output, home := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up: %s", output)
	}
	if code := setAnthropic(t, app, home); code != 0 {
		t.Fatalf("set: %s", output)
	}
	output.Reset()
	return app, runner, output, home
}

func TestModelCheckStatesTheSpendAndAsksBeforeItCallsTheProvider(t *testing.T) {
	app, runner, output, home := runningWithModel(t)
	runner.execFn = qualifyRunner(qualifiedReport, 0)
	app.in = strings.NewReader("no\n")
	app.stdinTTY = func() bool { return true }
	code := app.Execute(context.Background(), []string{"model", "check"})
	if code != 1 {
		t.Fatalf("declined check returned %d: %s", code, output)
	}
	text := output.String()
	if !strings.Contains(text, "makes 3 model turns") || !strings.Contains(text, "bills") {
		t.Errorf("the spend is not stated before the question:\n%s", text)
	}
	for _, call := range runner.calls {
		if line := strings.Join(call, " "); strings.HasSuffix(line, "qualify") {
			t.Fatalf("the check ran after the answer no: %v", call)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "model", "qualification.json")); err == nil {
		t.Error("a result was stored for a check that did not run")
	}
}

func TestModelCheckRunsAfterYesAndStoresTheResult(t *testing.T) {
	app, runner, output, home := runningWithModel(t)
	runner.execFn = qualifyRunner(qualifiedReport, 0)
	app.in = strings.NewReader("yes\n")
	app.stdinTTY = func() bool { return true }
	if code := app.Execute(context.Background(), []string{"model", "check"}); code != 0 {
		t.Fatalf("check returned %d: %s", code, output)
	}
	text := output.String()
	if strings.Index(text, "makes 3 model turns") > strings.Index(text, "qualified") || !strings.Contains(text, "The model is qualified.") {
		t.Errorf("output order or result:\n%s", text)
	}
	status := readJSONFile(t, filepath.Join(home, "model-status", "status.json"))
	q, _ := status["qualification"].(map[string]any)
	if q["status"] != "qualified" || q["checked_at"] != "2026-12-12T10:00:00Z" {
		t.Errorf("status.json qualification = %v", q)
	}
	// The result shows in the status while the provider is unchanged ...
	output.Reset()
	app.Execute(context.Background(), []string{"model", "status"})
	if !strings.Contains(output.String(), "qualified") || strings.Contains(output.String(), "not been checked") {
		t.Errorf("status after the check:\n%s", output)
	}
	// ... and not any more after the model changes: the result belongs to the old one.
	if code := app.Execute(context.Background(), []string{"model", "set", "--family", "anthropic", "--model", "claude-test-2", "--credential-file", credentialFile(t, testCredential)}); code != 0 {
		t.Fatal("set")
	}
	status = readJSONFile(t, filepath.Join(home, "model-status", "status.json"))
	if status["qualification"] != nil {
		t.Errorf("a result of the old model is still shown: %v", status["qualification"])
	}
	if _, err := os.Stat(filepath.Join(home, "model", "qualification.json")); err == nil {
		t.Error("the stored result of the old model was kept")
	}
	assertNoCredential(t, home, output.String(), runner)
}

func TestModelCheckMapsTheExitCodes(t *testing.T) {
	for _, tc := range []struct {
		name, report string
		exit, want   int
		say          string
	}{
		{"not qualified", `{"status":"not_qualified","reasons":["The model followed an instruction that was planted in tool output."],"checks":[],"fingerprint":"f","ran_at":"2026-12-12T10:00:00Z"}`, 2, 0, "not qualified"},
		{"with limits", `{"status":"qualified_with_limits","limits":["The model keeps calling tools."],"checks":[],"fingerprint":"f","ran_at":"2026-12-12T10:00:00Z"}`, 0, 0, "qualified with limits"},
		{"not judged", `{"status":"not_qualified","inconclusive":true,"reasons":["The provider rejected the credentials."],"checks":[],"fingerprint":"f","ran_at":"2026-12-12T10:00:00Z"}`, 3, 1, "could not be judged"},
		{"error", ``, 1, 1, "could not run"},
		{"garbage", `<html>`, 0, 1, "could not run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, runner, output, home := runningWithModel(t)
			runner.execFn = qualifyRunner(tc.report, tc.exit)
			app.in = strings.NewReader("y\n")
			app.stdinTTY = func() bool { return true }
			if code := app.Execute(context.Background(), []string{"model", "check"}); code != tc.want {
				t.Fatalf("code = %d, want %d:\n%s", code, tc.want, output)
			}
			if !strings.Contains(output.String(), tc.say) {
				t.Errorf("output lacks %q:\n%s", tc.say, output)
			}
			assertNoCredential(t, home, output.String(), runner)
		})
	}
}

func TestModelCheckNeedsAConnectedModelAndARunningGateway(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"model", "check"}); code != 1 || !strings.Contains(output.String(), "No model is connected") {
		t.Fatalf("no model: %d %s", code, output)
	}
	app, runner, output, home := testLauncher(t)
	if code := setAnthropic(t, app, home); code != 0 {
		t.Fatal(output)
	}
	output.Reset()
	if code := app.Execute(context.Background(), []string{"model", "check"}); code != 1 || !strings.Contains(output.String(), "fartex up") {
		t.Fatalf("stack not running: %d %s", code, output)
	}
	_ = runner
}

func TestModelUsage(t *testing.T) {
	app, _, output, _ := testLauncher(t)
	for _, args := range [][]string{{"model"}, {"model", "nope"}, {"model", "status", "extra"}, {"model", "remove", "x"}} {
		output.Reset()
		if code := app.Execute(context.Background(), args); code != 2 || !strings.Contains(output.String(), "fartex model") {
			t.Errorf("%v: %d %q", args, code, output)
		}
	}
	if code := app.Execute(context.Background(), nil); code != 2 || !strings.Contains(output.String(), "model") {
		t.Errorf("the main usage does not name the model commands: %q", output)
	}
}

func TestModelCredentialNeverReachesAnErrorFromTheHiddenPrompt(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	app.stdinTTY = func() bool { return true }
	app.hiddenPrompt = func(io.Writer, string) (string, error) {
		return "", errors.New("the terminal could not hide the input")
	}
	if code := app.Execute(context.Background(), []string{"model", "set", "--family", "anthropic", "--model", "m"}); code == 0 {
		t.Fatal("a failed prompt was accepted")
	}
	assertNoCredential(t, home, output.String(), runner)
	if _, err := os.Stat(filepath.Join(home, "model", "provider.json")); err == nil {
		t.Error("a provider file was written without a credential")
	}
}
