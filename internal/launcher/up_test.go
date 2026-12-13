package launcher

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const healthyServices = `{"Service":"ledger","State":"running","Health":"healthy"}
{"Service":"velociraptor","State":"running","Health":"healthy"}
{"Service":"collector","State":"running","Health":"healthy"}
{"Service":"detect","State":"running","Health":"healthy"}
{"Service":"gateway","State":"running","Health":"healthy"}
{"Service":"agents","State":"running","Health":"healthy"}
{"Service":"api","State":"running","Health":"healthy","Publishers":[{"URL":"127.0.0.1","TargetPort":7780,"PublishedPort":7780,"Protocol":"tcp"}]}`

type fakeRunner struct {
	calls          [][]string
	dockerInfoExit int
	imageExit      int
	// missingImages are image tags that inspect reports as absent; inspected records every tag asked for.
	missingImages []string
	inspected     []string
	upExit        int
	upError       string
	services      string
	startServices string
	logOutput     string
	dockerVersion string
	infoStderr    string
	volumeOut     string
	networkOut    string
	startQueue    []string
	started       bool
	execOut       string
	execExit      int
	// execFn, when set, answers a compose exec: it gets the arguments from "exec" on.
	execFn func(args []string) (string, int)
	// Commands that are not docker are browser launches. onOpen sees their
	// arguments while the command runs.
	onOpen   func(args []string)
	openExit int
}

const testToken = "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789_-aBcDe"

func (r *fakeRunner) Run(_ context.Context, name string, args ...string) (string, string, int, error) {
	if filepath.Base(name) == "docker" {
		name = "docker"
	}
	r.calls = append(r.calls, append([]string{name}, args...))
	if name != "docker" && len(args) > 0 {
		if r.onOpen != nil {
			r.onOpen(args)
		}
		if r.openExit != 0 {
			return "", "", r.openExit, errors.New("the browser did not start")
		}
		return "", "", 0, nil
	}
	if name != "docker" || len(args) == 0 {
		return "", "", -1, errors.New("unexpected command")
	}
	switch args[0] {
	case "--version":
		return r.dockerVersion, "", 0, nil
	case "info":
		return "17179869184", r.infoStderr, r.dockerInfoExit, nil
	case "ps":
		return "", "", 0, nil
	case "volume":
		return r.volumeOut, "", 0, nil
	case "network":
		return r.networkOut, "", 0, nil
	case "image":
		if len(args) > 2 {
			r.inspected = append(r.inspected, args[2])
			if slices.Contains(r.missingImages, args[2]) {
				return "", "", 1, errors.New("no such image")
			}
		}
		return "", "", r.imageExit, nil
	case "compose":
		if slices.Equal(args[1:], []string{"version", "--short"}) {
			return "2.40.0", "", 0, nil
		}
		if action := composeAction(args); action != "" {
			switch action {
			case "ps":
				if r.started && len(r.startQueue) > 0 {
					next := r.startQueue[0]
					r.startQueue = r.startQueue[1:]
					return next, "", 0, nil
				}
				return r.services, "", 0, nil
			case "up":
				if r.upExit == 0 {
					r.services = r.startServices
					r.started = true
				}
				return "", r.upError, r.upExit, nil
			case "exec":
				if r.execFn != nil {
					last := 0
					for i, arg := range args {
						if arg == "--env-file" {
							last = i
						}
					}
					out, exit := r.execFn(args[last+3:])
					var err error
					if exit != 0 {
						err = errors.New("exit status")
					}
					return out, "", exit, err
				}
				return r.execOut, "", r.execExit, nil
			case "logs":
				return r.logOutput, "", 0, nil
			case "down":
				r.services = ""
				r.started = false
				return "", "", 0, nil
			}
		}
	}
	return "", "", -1, errors.New("unexpected Docker arguments")
}

// composeAction returns the compose subcommand: the first argument after the
// last --env-file pair. args start with "compose".
func composeAction(args []string) string {
	last := -1
	for i, arg := range args {
		if arg == "--env-file" {
			last = i
		}
	}
	if last < 0 || last+2 >= len(args) {
		return ""
	}
	return args[last+2]
}

func (r *fakeRunner) count(action string) int {
	count := 0
	for _, call := range r.calls {
		if len(call) > 1 && call[1] == "compose" && composeAction(call[1:]) == action {
			count++
		}
	}
	return count
}

func testLauncher(t *testing.T) (*Launcher, *fakeRunner, *bytes.Buffer, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("FARTEX_HOME", home)
	var output bytes.Buffer
	runner := &fakeRunner{dockerVersion: "Docker version 28.0.0", startServices: healthyServices, execOut: testToken + "\n"}
	app := New(runner, &output)
	app.lookPath = func(name string) (string, error) {
		if name == "docker" {
			return filepath.Join(home, name), nil
		}
		return "", errors.New("not found")
	}
	app.runtime.path = filepath.Join(home, "docker")
	app.portFree = func(int) bool { return true }
	app.diskFree = func(string) (uint64, error) { return 30 * gibibyte, nil }
	app.internet = func(context.Context) bool { return true }
	app.ready = func(context.Context, string) bool { return true }
	old := signInPageDelay
	signInPageDelay = time.Millisecond
	t.Cleanup(func() { signInPageDelay = old })
	return app, runner, &output, home
}

func TestUpStopsBeforeStartWhenPreflightFails(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.dockerInfoExit = 1
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 || runner.count("up") != 0 {
		t.Fatalf("up returned %d or tried to start the stack: %s", code, output)
	}
}

func TestUpRollsBackOnFailure(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.upExit = 1
	runner.upError = "Error response from daemon: pull access denied for fartex-api"
	runner.logOutput = "api stopped while starting"
	code := app.Execute(context.Background(), []string{"up", "--no-open"})
	if code != 1 || runner.count("down") != 1 {
		t.Fatalf("up returned %d and called down %d times", code, runner.count("down"))
	}
	if !strings.Contains(output.String(), "api service") || !strings.Contains(output.String(), runner.logOutput) {
		t.Fatalf("missing service diagnostics: %s", output)
	}
}

func TestUpRollsBackWhenLedgerIsUnhealthy(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.startServices = strings.Replace(healthyServices, "\"healthy\"", "\"unhealthy\"", 1)
	runner.logOutput = "ledger failed its healthcheck"
	code := app.Execute(context.Background(), []string{"up", "--no-open"})
	if code != 1 || runner.count("down") != 1 {
		t.Fatalf("up returned %d and called down %d times", code, runner.count("down"))
	}
	if !strings.Contains(output.String(), "ledger service") || !strings.Contains(output.String(), runner.logOutput) {
		t.Fatalf("missing ledger diagnostics: %s", output)
	}
}

func TestSecondUpReusesSecrets(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	args := []string{"up", "--no-open"}
	if code := app.Execute(context.Background(), args); code != 0 {
		t.Fatalf("first up returned %d: %s", code, output)
	}
	path := filepath.Join(home, "secrets.env")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	app.portFree = func(int) bool { return false }
	if code := app.Execute(context.Background(), args); code != 0 {
		t.Fatalf("second up returned %d: %s", code, output)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || runner.count("up") != 1 || !strings.Contains(output.String(), "already running") {
		t.Fatal("the second up did not reuse the running installation")
	}
}

func TestUpDownUpKeepsSecretsByteIdentical(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	args := []string{"up", "--no-open"}
	if code := app.Execute(context.Background(), args); code != 0 {
		t.Fatalf("first up returned %d: %s", code, output)
	}
	path := filepath.Join(home, "secrets.env")
	before, err := os.ReadFile(path)
	if err != nil || len(before) == 0 {
		t.Fatalf("secrets.env missing after first up: %v", err)
	}
	if code := app.Execute(context.Background(), []string{"down"}); code != 0 {
		t.Fatalf("down returned %d: %s", code, output)
	}
	if code := app.Execute(context.Background(), args); code != 0 {
		t.Fatalf("second up returned %d: %s", code, output)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("secrets.env changed across up, down, up")
	}
	if runner.count("up") != 2 || runner.count("down") != 1 {
		t.Fatalf("expected two real starts and one down, got up=%d down=%d", runner.count("up"), runner.count("down"))
	}
}

func TestUpRefusesVolumeOwnedByAnotherProject(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.volumeOut = "fartex-ledger\tsomeone-else\n"
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 || runner.count("up") != 0 {
		t.Fatalf("up returned %d or tried to start the stack: %s", code, output)
	}
	if !strings.Contains(output.String(), "belongs to another project") {
		t.Fatalf("missing owner message: %s", output)
	}
}

func TestUpRefusesVolumeWithoutPasswordFile(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.volumeOut = "fartex-ledger\tfartex\n"
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 || runner.count("up") != 0 {
		t.Fatalf("up returned %d or tried to start the stack: %s", code, output)
	}
	if !strings.Contains(output.String(), "without its password file") {
		t.Fatalf("missing password-file message: %s", output)
	}
}

func TestInvalidPortStatesRange(t *testing.T) {
	for _, command := range []string{"up", "preflight"} {
		for _, value := range []string{"0", "99999", "-1", "abc"} {
			app, runner, output, _ := testLauncher(t)
			code := app.Execute(context.Background(), []string{command, "--port", value})
			if code != 2 || runner.count("up") != 0 {
				t.Fatalf("%s --port %s returned %d", command, value, code)
			}
			if !strings.Contains(output.String(), "1 to 65535") {
				t.Fatalf("%s --port %s: message must state the valid range: %s", command, value, output)
			}
		}
	}
}

func TestUpShowsComposeErrorTailRedacted(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	args := []string{"up", "--no-open"}
	if code := app.Execute(context.Background(), args); code != 0 {
		t.Fatalf("initial up returned %d", code)
	}
	inst, err := loadInstallation(home)
	if err != nil {
		t.Fatal(err)
	}
	output.Reset()
	runner.services = ""
	runner.started = false
	runner.upExit = 1
	var lines []string
	for i := 0; i < 30; i++ {
		lines = append(lines, "pull noise line "+strconv.Itoa(i))
	}
	lines = append(lines, "Bind for 127.0.0.1:7780 failed: port is already allocated", "dsn password="+inst.password)
	runner.upError = strings.Join(lines, "\n")
	if code := app.Execute(context.Background(), args); code != 1 {
		t.Fatalf("failing up returned %d", code)
	}
	text := output.String()
	if !strings.Contains(text, "port is already allocated") {
		t.Fatalf("compose error is not shown: %s", text)
	}
	if strings.Contains(text, inst.password) || !strings.Contains(text, "[redacted]") {
		t.Fatal("password leaked or not redacted in compose stderr")
	}
	if strings.Contains(text, "pull noise line 5\n") || !strings.Contains(text, "pull noise line 29") {
		t.Fatalf("only the last 20 lines must be shown: %s", text)
	}
}

func TestUpPrintsOneProgressLinePerStateChange(t *testing.T) {
	old := pollInterval
	pollInterval = time.Millisecond
	defer func() { pollInterval = old }()
	app, runner, output, _ := testLauncher(t)
	ledgerStarting := strings.Replace(healthyServices, "\"healthy\"", "\"starting\"", 1)
	apiStarting := strings.Replace(healthyServices, "\"Health\":\"healthy\",\"Publishers\"", "\"Health\":\"starting\",\"Publishers\"", 1)
	runner.startQueue = []string{ledgerStarting, ledgerStarting, apiStarting, apiStarting, apiStarting}
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output)
	}
	text := output.String()
	for _, service := range []string{"ledger", "api"} {
		for _, line := range []string{
			"Waiting for the " + service + " service to become healthy.",
			"The " + service + " service is healthy.",
		} {
			if n := strings.Count(text, line); n != 1 {
				t.Errorf("%q printed %d times, want 1: %s", line, n, text)
			}
		}
	}
	if strings.Index(text, "Waiting for the ledger") > strings.Index(text, "The ledger service is healthy.") {
		t.Errorf("waiting line must come before the healthy line: %s", text)
	}
}

func TestSecretsNeverPrinted(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	args := []string{"up", "--no-open"}
	if code := app.Execute(context.Background(), args); code != 0 {
		t.Fatalf("initial up returned %d", code)
	}
	inst, err := loadInstallation(home)
	if err != nil || inst.password == "" {
		t.Fatal("could not load the generated password")
	}
	runner.services = ""
	runner.upExit = 1
	runner.upError = "fartex-api failed with password " + inst.password
	runner.logOutput = "failed with password " + inst.password
	runner.dockerVersion += " " + inst.password
	if code := app.Execute(context.Background(), args); code != 1 {
		t.Fatalf("failing up returned %d", code)
	}
	if code := app.Execute(context.Background(), []string{"doctor"}); code != 0 {
		t.Fatalf("doctor returned %d: %s", code, output)
	}
	if strings.Contains(output.String(), inst.password) || !strings.Contains(output.String(), "[redacted]") {
		t.Fatal("launcher output did not redact the generated password")
	}
}

func TestUpStopsBeforeStartWhenImageMissing(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.imageExit = 1
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 || runner.count("up") != 0 {
		t.Fatalf("up returned %d or tried to start the stack: %s", code, output)
	}
	text := output.String()
	if !strings.Contains(text, "fartex-api:") || !strings.Contains(text, "docker build -f build/api.Dockerfile") {
		t.Fatalf("message must name the image and the build command: %s", text)
	}
}

func TestUpPrintsSignInLink(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output)
	}
	want := "Sign in: http://127.0.0.1:7780/login#token=" + testToken
	if !strings.Contains(output.String(), want) {
		t.Fatalf("output has no sign-in link: %s", output)
	}
	if runner.count("exec") != 1 {
		t.Fatalf("exec ran %d times, want 1", runner.count("exec"))
	}
	for _, call := range runner.calls {
		if len(call) > 1 && call[1] == "compose" && composeAction(call[1:]) == "exec" {
			if got := strings.Join(composeTail(call[1:]), " "); got != "exec -T api /app/fartex-api login-link" {
				t.Fatalf("exec command = %q", got)
			}
		}
	}
}

func TestUpNeverPrintsLinkWhenExecFails(t *testing.T) {
	for name, set := range map[string]func(*fakeRunner){
		"exit code":  func(r *fakeRunner) { r.execExit = 1; r.execOut = testToken },
		"error text": func(r *fakeRunner) { r.execOut = "Error: the database is down " + testToken },
		"short":      func(r *fakeRunner) { r.execOut = "abc" },
		"empty":      func(r *fakeRunner) { r.execOut = "" },
		"two lines":  func(r *fakeRunner) { r.execOut = testToken + "\nextra" },
	} {
		app, runner, output, _ := testLauncher(t)
		set(runner)
		code := app.Execute(context.Background(), []string{"up", "--no-open"})
		text := output.String()
		if code != 0 || strings.Contains(text, "Sign in:") || strings.Contains(text, "token=") || strings.Contains(text, testToken) {
			t.Errorf("%s: code %d, output must hold no link: %s", name, code, text)
		}
		if !strings.Contains(text, "fartex login-link") {
			t.Errorf("%s: output must say how to get a link: %s", name, text)
		}
		if strings.Contains(text, "database is down") {
			t.Errorf("%s: command output must not be shown: %s", name, text)
		}
	}
}

func TestLoginLinkCommand(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"login-link"}); code != 1 || runner.count("exec") != 0 {
		t.Fatalf("login-link before up returned %d: %s", code, output)
	}
	if !strings.Contains(output.String(), "fartex up") {
		t.Fatalf("message must say to run fartex up: %s", output)
	}
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatal(output)
	}
	output.Reset()
	runner.execOut = "ZyXwVuTsRqPoNmLkJiHgFeDcBa9876543210_-ZyXwV\r\n" // Windows line end
	if code := app.Execute(context.Background(), []string{"login-link"}); code != 0 {
		t.Fatalf("login-link returned %d: %s", code, output)
	}
	if !strings.Contains(output.String(), "Sign in: http://127.0.0.1:7780/login#token=ZyXwVuTsRqPoNmLkJiHgFeDcBa9876543210_-ZyXwV\n") ||
		!strings.Contains(output.String(), "10 minutes") {
		t.Fatalf("output = %q", output)
	}
	output.Reset()
	runner.execExit = 1
	if code := app.Execute(context.Background(), []string{"login-link"}); code != 1 || strings.Contains(output.String(), "token=") {
		t.Fatalf("a failing exec returned %d: %s", code, output)
	}
	if code := app.Execute(context.Background(), []string{"login-link", "extra"}); code != 2 {
		t.Fatalf("login-link with an argument returned %d, want 2 (usage)", code)
	}
}

func TestLoginLinkWhenStackIsStopped(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatal(output)
	}
	app.Execute(context.Background(), []string{"down"})
	execBefore := runner.count("exec")
	output.Reset()
	if code := app.Execute(context.Background(), []string{"login-link"}); code != 1 || runner.count("exec") != execBefore {
		t.Fatalf("login-link on a stopped stack returned %d: %s", code, output)
	}
	if !strings.Contains(output.String(), "fartex up") {
		t.Fatalf("message must say to run fartex up: %s", output)
	}
}

func homeFilesHoldingToken(t *testing.T, home string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(home, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte(testToken)) || strings.Contains(filepath.Base(path), testToken) {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// TestSignInTokenIsNeverLeftInFiles: the redirect page holds the token while
// the browser reads it. When the launcher returns, no file in the state
// directory holds the token, and no file name does.
func TestSignInTokenIsNeverLeftInFiles(t *testing.T) {
	app, _, output, home := testLauncher(t)
	if code := app.Execute(context.Background(), []string{"up"}); code != 0 {
		t.Fatal(output)
	}
	app.Execute(context.Background(), []string{"login-link"})
	if !strings.Contains(output.String(), testToken) {
		t.Fatal("the link must be printed to the terminal")
	}
	if found := homeFilesHoldingToken(t, home); len(found) != 0 {
		t.Errorf("the token is left in %v", found)
	}
}

// TestUpOpensTheSignInLink: the token never goes on a command line. The browser
// is asked to open an owner-only page in the state directory that redirects to
// the link. The page is removed after the delay.
func TestUpOpensTheSignInLink(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	var page string
	var mode os.FileMode
	var content []byte
	runner.onOpen = func(args []string) {
		page = args[len(args)-1]
		if info, err := os.Stat(page); err == nil {
			mode = info.Mode().Perm()
		}
		content, _ = os.ReadFile(page)
	}
	if code := app.Execute(context.Background(), []string{"up"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output)
	}
	if page == "" {
		t.Fatalf("the browser was not asked to open anything: %v", runner.calls)
	}
	// No argument of any command holds the token or a token parameter.
	for _, call := range runner.calls {
		for _, arg := range call {
			if strings.Contains(arg, testToken) || strings.Contains(arg, "token=") {
				t.Fatalf("a command line holds the sign-in token: %v", call)
			}
		}
	}
	// The browser got the path of a page in the state directory, named without the token.
	if filepath.Dir(page) != home || !strings.HasPrefix(filepath.Base(page), "signin-") || !strings.HasSuffix(page, ".html") {
		t.Fatalf("opened %q, want a signin-*.html page in %s", page, home)
	}
	if runtime.GOOS != "windows" && mode != 0o600 {
		t.Errorf("the page has mode %v, want 0600 (owner only)", mode)
	}
	text := string(content)
	if !strings.Contains(text, "http://127.0.0.1:7780/login#token="+testToken) || !strings.Contains(text, "http-equiv=\"refresh\"") {
		t.Errorf("the page does not redirect to the link: %s", text)
	}
	if strings.Contains(text, "<script") {
		t.Errorf("the page must hold no script: %s", text)
	}
	// It is removed once the launcher is done.
	if _, err := os.Stat(page); !os.IsNotExist(err) {
		t.Errorf("the page was not removed: %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(home, "signin-*")); len(matches) != 0 {
		t.Errorf("sign-in pages left behind: %v", matches)
	}
}

func TestSignInPageIsRemovedWhenTheBrowserDoesNotStart(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	runner.openExit = 1
	if code := app.Execute(context.Background(), []string{"up"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output)
	}
	if matches, _ := filepath.Glob(filepath.Join(home, "signin-*")); len(matches) != 0 {
		t.Errorf("sign-in pages left behind: %v", matches)
	}
	text := output.String()
	if !strings.Contains(text, "could not open your browser") || !strings.Contains(text, "Sign in: http://127.0.0.1:7780/login#token=") {
		t.Errorf("the message and the link must be printed: %s", text)
	}
}

// TestSignInWithoutAPageStillPrintsTheLink: when the page cannot be written,
// nothing is opened and the link is printed, never put on a command line.
func TestSignInWithoutAPageStillPrintsTheLink(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	app.writePage = func(string, string) (string, error) { return "", errors.New("read-only") }
	if code := app.Execute(context.Background(), []string{"up"}); code != 0 {
		t.Fatalf("up returned %d: %s", code, output)
	}
	for _, call := range runner.calls {
		if call[0] != "docker" {
			t.Fatalf("a browser command ran although no page was written: %v", call)
		}
	}
	if !strings.Contains(output.String(), "Sign in: http://127.0.0.1:7780/login#token="+testToken) {
		t.Fatalf("the link must be printed: %s", output)
	}
}

func TestStaleSignInPagesAreRemovedOnTheNextRun(t *testing.T) {
	app, _, output, home := testLauncher(t)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(home, "signin-00112233.html")
	other := filepath.Join(home, "notes.html")
	for _, path := range []string{stale, other} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	app.Execute(context.Background(), []string{"status"})
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("the stale sign-in page was not removed (%v): %s", err, output)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("a file that is not a sign-in page was removed: %v", err)
	}
}

func TestUpPrintsLinkWhenAlreadyRunning(t *testing.T) {
	app, _, output, _ := testLauncher(t)
	app.Execute(context.Background(), []string{"up", "--no-open"})
	output.Reset()
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatal(output)
	}
	if !strings.Contains(output.String(), "already running") || !strings.Contains(output.String(), "Sign in: ") {
		t.Fatalf("a second up must still give a sign-in link: %s", output)
	}
}

func TestUpRefusesEvidenceVolumeOwnedByAnotherProject(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	runner.volumeOut = "fartex-evidence\tsomeone-else\n"
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 1 || runner.count("up") != 0 {
		t.Fatalf("up returned %d or tried to start the stack: %s", code, output)
	}
	if !strings.Contains(output.String(), "fartex-evidence") || !strings.Contains(output.String(), "belongs to another project") {
		t.Fatalf("missing owner message for the evidence volume: %s", output)
	}
}

func TestEvidenceVolumeOfThisProjectDoesNotStopUp(t *testing.T) {
	app, _, output, home := testLauncher(t)
	if _, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{}); err != nil {
		t.Fatal(err)
	}
	app.runner.(*fakeRunner).volumeOut = "fartex-evidence\tfartex\n"
	if code := app.Execute(context.Background(), []string{"up", "--no-open"}); code != 0 {
		t.Fatalf("an existing evidence volume of this project must not stop up: %s", output)
	}
}

func TestUsageMentionsLoginLink(t *testing.T) {
	app, _, output, _ := testLauncher(t)
	if code := app.Execute(context.Background(), nil); code != 2 || !strings.Contains(output.String(), "login-link") {
		t.Fatalf("usage = %d %q", code, output)
	}
}
