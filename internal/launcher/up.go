package launcher

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/version"
)

const startupTimeout = 180 * time.Second

// pollInterval is a variable so tests can shorten it.
var pollInterval = time.Second

type Launcher struct {
	runner   Runner
	out      io.Writer
	runtime  containerRuntime
	portFree func(int) bool
	diskFree func(string) (uint64, error)
	internet func(context.Context) bool
	ready    func(context.Context, string) bool
	// writePage writes the owner-only redirect page for a sign-in link in the
	// state directory and returns its path.
	writePage func(home, link string) (string, error)
}

func New(runner Runner, out io.Writer) *Launcher {
	return &Launcher{
		runner: runner, out: out, runtime: dockerRuntime, portFree: canBind,
		diskFree: freeAtStateHome, internet: registryReachable, ready: portalReady,
		writePage: writeSignInPage,
	}
}

func (l *Launcher) Execute(ctx context.Context, args []string) int {
	if len(args) == 0 || (args[0] != "up" && args[0] != "preflight" && len(args) != 1) {
		return l.usage()
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(l.out, version.Version)
		return 0
	case "preflight", "up", "down", "status", "doctor", "login-link":
	default:
		return l.usage()
	}

	var options upOptions
	if args[0] == "up" || args[0] == "preflight" {
		var ok bool
		var message string
		options, ok, message = parseUpOptions(args[1:])
		if !ok {
			if message != "" {
				fmt.Fprintln(l.out, message)
				return 2
			}
			return l.usage()
		}
	}
	home, err := stateHome()
	if err != nil {
		fmt.Fprintln(l.out, "The Fartex state directory could not be located. Set FARTEX_HOME to a valid directory.")
		return 1
	}
	removeStaleSignInPages(home)
	inst, err := loadInstallation(home)
	if err != nil && args[0] != "doctor" {
		return l.stateError()
	}
	switch args[0] {
	case "up":
		return l.up(ctx, home, inst, options)
	case "down":
		return l.down(ctx, home, inst)
	case "status":
		return l.status(ctx, home, inst)
	case "preflight":
		result := l.preflight(ctx, home, options.portFor(inst), inst.state != nil)
		if !l.showChecks(result) {
			return 1
		}
		fmt.Fprintln(l.out, "Preflight passed.")
		return 0
	case "doctor":
		return l.doctor(ctx, home, inst, err)
	case "login-link":
		return l.loginLink(ctx, home, inst)
	}
	return l.usage()
}

func (l *Launcher) usage() int {
	fmt.Fprintln(l.out, "Usage: fartex preflight [--port N] | up [--port N] [--no-open] | down | status | doctor | login-link | version")
	return 2
}

type upOptions struct {
	port   int
	noOpen bool
}

const invalidPortMessage = "The port is not valid. Use a whole number from 1 to 65535, for example fartex up --port 7781."

// parseUpOptions returns the options, whether they are valid, and a plain
// message to show instead of the usage line when one applies.
func parseUpOptions(args []string) (upOptions, bool, string) {
	var options upOptions
	var portText string
	flags := flag.NewFlagSet("up", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&portText, "port", "", "portal port")
	flags.BoolVar(&options.noOpen, "no-open", false, "skip opening the browser")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return options, false, ""
	}
	given := false
	flags.Visit(func(f *flag.Flag) { given = given || f.Name == "port" })
	if given {
		port, err := strconv.Atoi(portText)
		if err != nil || !validPort(port) {
			return options, false, invalidPortMessage
		}
		options.port = port
	}
	return options, true, ""
}

func (inst installation) port() int {
	if inst.state != nil {
		return inst.state.Port
	}
	return defaultPort
}

func (options upOptions) portFor(inst installation) int {
	if options.port != 0 {
		return options.port
	}
	return inst.port()
}

func (l *Launcher) showChecks(result preflightResult) bool {
	for _, check := range result.checks {
		if check.OK {
			continue
		}
		if check.ID == "internet" {
			fmt.Fprint(l.out, "Warning. ")
		}
		fmt.Fprintln(l.out, check.Problem, check.Fix)
	}
	return result.passes()
}

func (l *Launcher) stateError() int {
	fmt.Fprintln(l.out, "The Fartex installation files could not be read. Check access to the state directory and restore any missing or damaged files from backup.")
	return 1
}

func (l *Launcher) up(ctx context.Context, home string, inst installation, options upOptions) int {
	started := time.Now()
	if !l.showChecks(l.preflight(ctx, home, options.portFor(inst), inst.state != nil)) {
		return 1
	}
	if err := os.MkdirAll(home, 0700); err != nil {
		fmt.Fprintln(l.out, "The Fartex state directory could not be created. Check write access or set FARTEX_HOME to a writable directory.")
		return 1
	}
	lock, err := lockInstallation(home)
	if err != nil {
		return l.lockError()
	}
	defer lock.Close()

	inst, err = loadInstallation(home)
	if err != nil {
		return l.stateError()
	}
	port := options.portFor(inst)
	url := portalURL(port)
	var services map[string]serviceStatus
	if inst.state != nil {
		var ok bool
		services, ok = l.services(ctx, home)
		if !ok {
			return l.statusError()
		}
	}
	apiPort := services["api"].publishedPort()
	if apiPort != 0 && apiPort != port {
		fmt.Fprintf(l.out, "Fartex is using port %d. Run fartex down, then run fartex up --port %d.\n", apiPort, port)
		return 1
	}
	if check := l.checkPort(port, apiPort); !check.OK {
		fmt.Fprintln(l.out, check.Problem, check.Fix)
		return 1
	}
	if services["ledger"].healthy() && services["api"].healthy() && apiPort == port && l.ready(ctx, url) {
		fmt.Fprintf(l.out, "Fartex is already running at %s.\n", url)
		l.signIn(ctx, home, url, options.noOpen)
		return 0
	}
	if !l.checkResources(ctx, inst) {
		return 1
	}
	if !l.checkImage(ctx, inst) {
		return 1
	}
	inst, err = saveInstallation(home, inst, port, version.Version)
	if err != nil {
		fmt.Fprintln(l.out, "The Fartex installation files could not be saved. Check that you have write access to the state directory and can protect its files.")
		return 1
	}

	startup, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	result := l.compose(startup, home, "up", "-d")
	if !result.ok() {
		l.showComposeError(result.stderr, inst.password)
		return l.rollback(ctx, home, inst.password, "", result)
	}
	ready, failed := l.waitReady(startup, home, url, port)
	if !ready {
		return l.rollback(ctx, home, inst.password, failed, result)
	}
	fmt.Fprintf(l.out, "Fartex started in %s. Open %s.\n", time.Since(started).Round(time.Second), url)
	l.signIn(ctx, home, url, options.noOpen)
	return 0
}

func (l *Launcher) checkImage(ctx context.Context, inst installation) bool {
	tag := apiImage + version.Version
	if inst.state != nil {
		tag = inst.state.Images.API
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	if l.containerCommand(ctx, "image", "inspect", tag).ok() {
		return true
	}
	fmt.Fprintf(l.out, "The Fartex image %s is not present on this machine. Build it with: docker build -f build/api.Dockerfile --target runtime -t %s .\n", tag, tag)
	return false
}

func (l *Launcher) checkResources(ctx context.Context, inst installation) bool {
	resources := []struct{ kind, name string }{
		{"volume", "fartex-ledger"},
		{"volume", "fartex-evidence"},
		{"network", "fartex_default"},
	}
	for _, resource := range resources {
		exists, err := l.checkResource(ctx, resource.kind, resource.name)
		switch {
		case errors.Is(err, errResourceOwner):
			fmt.Fprintf(l.out, "The Docker %s %s belongs to another project or has no project label. Choose a Docker engine where the name is available.\n", resource.kind, resource.name)
			return false
		case err != nil:
			fmt.Fprintf(l.out, "Fartex could not check its Docker %s. Check that Docker is running and try again.\n", resource.kind)
			return false
		case exists && resource.name == "fartex-ledger" && inst.password == "":
			fmt.Fprintln(l.out, "Fartex found an existing database volume without its password file. Set FARTEX_HOME to the original state directory or restore its secrets.env from backup.")
			return false
		}
	}
	return true
}

// showComposeError prints the last lines of the Compose error output, with
// the generated password removed.
func (l *Launcher) showComposeError(stderr, password string) {
	text := strings.TrimSpace(strings.ReplaceAll(redact(stderr, password), "\r\n", "\n"))
	if text == "" {
		return
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	fmt.Fprintf(l.out, "Docker Compose reported this error:\n%s\n", strings.Join(lines, "\n"))
}

func (l *Launcher) waitReady(ctx context.Context, home, url string, port int) (bool, string) {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	var latest map[string]serviceStatus
	waiting := map[string]bool{}
	announced := map[string]bool{}
	for ctx.Err() == nil {
		if services, ok := l.services(ctx, home); ok {
			latest = services
			for _, service := range serviceNames {
				if services[service].failed() {
					return false, service
				}
				switch {
				case services[service].healthy() && !announced[service]:
					announced[service] = true
					fmt.Fprintf(l.out, "The %s service is healthy.\n", service)
				case !services[service].healthy() && !waiting[service]:
					waiting[service] = true
					fmt.Fprintf(l.out, "Waiting for the %s service to become healthy.\n", service)
				}
			}
			if services["ledger"].healthy() && services["api"].healthy() &&
				services["api"].publishedPort() == port && l.ready(ctx, url) {
				return true, ""
			}
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	if latest != nil && !latest["ledger"].healthy() {
		return false, "ledger"
	}
	return false, "api"
}

func (l *Launcher) rollback(ctx context.Context, home, password, failed string, result commandResult) int {
	cleanup := context.WithoutCancel(ctx)
	diagnostics, cancel := context.WithTimeout(cleanup, commandTimeout)
	if failed == "" {
		services, _ := l.services(diagnostics, home)
		failed = failedService(services, result.stdout+"\n"+result.stderr)
	}
	if failed == "" {
		fmt.Fprintln(l.out, "Fartex could not start. Review the service logs below.")
	} else {
		fmt.Fprintf(l.out, "The %s service did not start or become ready. Review its logs below.\n", failed)
	}
	for _, service := range serviceNames {
		if failed == "" || service == failed {
			l.showLogs(diagnostics, home, service, password)
		}
	}
	cancel()

	down, stop := context.WithTimeout(cleanup, 30*time.Second)
	defer stop()
	if l.compose(down, home, "down").ok() {
		fmt.Fprintln(l.out, "Fartex stopped its containers and kept the database data. Fix the service problem, then run fartex up again.")
	} else {
		fmt.Fprintln(l.out, "Fartex could not stop all its containers. Start Docker if needed, then run fartex down.")
	}
	return 1
}

func failedService(services map[string]serviceStatus, output string) string {
	for _, service := range serviceNames {
		if services[service].failed() {
			return service
		}
	}
	lines := strings.Split(strings.ToLower(output), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.Contains(line, "error") && !strings.Contains(line, "failed") &&
			!strings.Contains(line, "unhealthy") && !strings.Contains(line, "denied") {
			continue
		}
		for _, service := range serviceNames {
			if strings.Contains(line, "fartex-"+service) || strings.HasPrefix(line, service+" ") ||
				strings.Contains(line, "service \""+service+"\"") {
				return service
			}
		}
	}
	return ""
}

func (l *Launcher) showLogs(ctx context.Context, home, service, password string) {
	logs := l.compose(ctx, home, "logs", "--no-color", "--tail", "20", service)
	output := strings.TrimRight(redact(logs.stdout, password), "\r\n")
	if output == "" {
		fmt.Fprintf(l.out, "No logs are available for the %s service.\n", service)
		return
	}
	lines := strings.Split(output, "\n")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	fmt.Fprintf(l.out, "Recent logs for the %s service\n%s\n", service, strings.Join(lines, "\n"))
}

func redact(text, password string) string {
	if password == "" {
		return text
	}
	return strings.ReplaceAll(text, password, "[redacted]")
}

func (l *Launcher) down(ctx context.Context, home string, inst installation) int {
	if inst.state == nil {
		fmt.Fprintln(l.out, "Fartex has no saved installation to stop.")
		return 0
	}
	lock, err := lockInstallation(home)
	if err != nil {
		return l.lockError()
	}
	defer lock.Close()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if !l.compose(ctx, home, "down").ok() {
		fmt.Fprintln(l.out, "Fartex could not stop its containers. Check that Docker is running, then run fartex down again.")
		return 1
	}
	fmt.Fprintln(l.out, "Fartex stopped. The database data is kept.")
	return 0
}

func (l *Launcher) lockError() int {
	fmt.Fprintln(l.out, "The Fartex state directory could not be locked. Wait for any other Fartex command to finish and check that the directory is writable.")
	return 1
}

func (l *Launcher) status(ctx context.Context, home string, inst installation) int {
	var services map[string]serviceStatus
	if inst.state != nil {
		var ok bool
		services, ok = l.services(ctx, home)
		if !ok {
			return l.statusError()
		}
	}
	for _, service := range serviceNames {
		fmt.Fprintf(l.out, "%s is %s.\n", service, services[service].description())
	}
	return 0
}

func (l *Launcher) statusError() int {
	fmt.Fprintln(l.out, "Fartex could not get its service status. Check that Docker is running and the Fartex state directory contains its Compose files.")
	return 1
}

func (l *Launcher) doctor(ctx context.Context, home string, inst installation, stateErr error) int {
	result := l.preflight(ctx, home, inst.port(), stateErr == nil && inst.state != nil)
	passed := l.showChecks(result)
	var status int
	if stateErr != nil {
		status = l.stateError()
	} else {
		status = l.status(ctx, home, inst)
	}
	fmt.Fprintf(l.out, "Fartex version %s\n", version.Version)
	if result.dockerVersion != "" {
		fmt.Fprintln(l.out, redact(result.dockerVersion, inst.password))
	}
	if result.composeVersion != "" {
		fmt.Fprintf(l.out, "Docker Compose version %s\n", redact(result.composeVersion, inst.password))
	}
	if !passed || status != 0 {
		return 1
	}
	return 0
}

func portalURL(port int) string {
	return fmt.Sprintf("http://127.0.0.1:%d", port)
}

// maybeOpen opens a plain portal address, one that holds no token, in the browser.
func (l *Launcher) maybeOpen(ctx context.Context, url string, skip bool) {
	if skip {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	if !openBrowser(ctx, l.runner, url) {
		fmt.Fprintf(l.out, "Fartex could not open your browser. Open %s in a browser.\n", url)
	}
}

// signInPageDelay is how long the redirect page stays on disk after the browser
// was asked to open it. It is a variable so tests can shorten it.
var signInPageDelay = 8 * time.Second

// signInPageAge is the age at which a redirect page that an earlier run left
// behind (for example after Ctrl-C) is removed at the start of the next run.
const signInPageAge = 30 * time.Second

const signInPagePattern = "signin-*.html"

// openSignIn opens a sign-in link in the browser without putting the token on a
// command line. A command line is visible to every process of the user, and
// the browser, the shell and monitoring tools often log it. The launcher writes
// an owner-only page that redirects to the link, asks the browser to open that
// file, and removes it again after a short delay. When the page cannot be
// written, nothing is opened: the link was already printed.
func (l *Launcher) openSignIn(ctx context.Context, home, link string, skip bool) {
	if skip {
		return
	}
	page, err := l.writePage(home, link)
	if err != nil {
		fmt.Fprintln(l.out, "Fartex could not open your browser. Use the sign-in link above.")
		return
	}
	defer os.Remove(page)
	openCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	if !openBrowser(openCtx, l.runner, page) {
		fmt.Fprintln(l.out, "Fartex could not open your browser. Use the sign-in link above.")
		return
	}
	// The browser reads the file a moment after it starts. Keep it until then.
	select {
	case <-time.After(signInPageDelay):
	case <-ctx.Done():
	}
}

// writeSignInPage writes the redirect page in the state directory. The file is
// readable by its owner only, and its name holds no token.
func writeSignInPage(home, link string) (string, error) {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", err
	}
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	path := filepath.Join(home, "signin-"+hex.EncodeToString(raw[:])+".html")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	fail := func(err error) (string, error) {
		file.Close()
		os.Remove(path)
		return "", err
	}
	if err := protectSecret(file); err != nil {
		return fail(err)
	}
	target := html.EscapeString(link)
	page := "<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\">\n" +
		"<meta name=\"referrer\" content=\"no-referrer\">\n" +
		"<meta http-equiv=\"refresh\" content=\"0;url=" + target + "\">\n" +
		"<title>Fartex sign-in</title></head>\n" +
		"<body><p>Opening Fartex. If nothing happens, <a href=\"" + target + "\" rel=\"noreferrer\">continue to sign in</a>.</p></body></html>\n"
	if _, err := file.WriteString(page); err != nil {
		return fail(err)
	}
	if err := file.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

// removeStaleSignInPages removes redirect pages that an earlier run left behind.
func removeStaleSignInPages(home string) {
	matches, _ := filepath.Glob(filepath.Join(home, signInPagePattern))
	for _, match := range matches {
		if info, err := os.Lstat(match); err == nil && time.Since(info.ModTime()) > signInPageAge {
			_ = os.Remove(match)
		}
	}
}

var readyClient = &http.Client{
	Transport: &http.Transport{},
	Timeout:   2 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func portalReady(ctx context.Context, url string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/readyz", nil)
	if err != nil {
		return false
	}
	resp, err := readyClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// loginTokenShape is what fartex-api login-link prints: 32 random bytes in
// unpadded base64url. Anything else is an error message, and is never shown.
var loginTokenShape = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

const loginLinkTimeout = 30 * time.Second

// loginURL asks the api container for a sign-in link and builds the URL. The
// token goes in the fragment, so no request line or proxy log holds it. The
// token is not written to any file. When the command fails, none of its output
// is printed.
func (l *Launcher) loginURL(ctx context.Context, home string, port int) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, loginLinkTimeout)
	defer cancel()
	result := l.compose(ctx, home, "exec", "-T", "api", "/app/fartex-api", "login-link")
	token := strings.TrimSpace(result.stdout)
	if !result.ok() || !loginTokenShape.MatchString(token) {
		return "", false
	}
	return fmt.Sprintf("%s/login#token=%s", portalURL(port), token), true
}

// signIn prints the sign-in link and opens it, or opens the plain portal
// address when no link could be made.
func (l *Launcher) signIn(ctx context.Context, home, url string, skipOpen bool) {
	port := portFromURL(url)
	link, ok := l.loginURL(ctx, home, port)
	if !ok {
		fmt.Fprintln(l.out, "Fartex is running, but it could not create a sign-in link. Run: fartex login-link")
		l.maybeOpen(ctx, url, skipOpen)
		return
	}
	fmt.Fprintf(l.out, "Sign in: %s\n", link)
	l.openSignIn(ctx, home, link, skipOpen)
}

func portFromURL(url string) int {
	_, text, _ := strings.Cut(strings.TrimPrefix(url, "http://"), ":")
	port, _ := strconv.Atoi(text)
	return port
}

func (l *Launcher) loginLink(ctx context.Context, home string, inst installation) int {
	if inst.state == nil {
		fmt.Fprintln(l.out, "Fartex is not set up here yet. Run: fartex up")
		return 1
	}
	services, ok := l.services(ctx, home)
	if !ok {
		return l.statusError()
	}
	if !services["api"].healthy() {
		fmt.Fprintln(l.out, "Fartex is not running. Run: fartex up")
		return 1
	}
	port := services["api"].publishedPort()
	if port == 0 {
		port = inst.port()
	}
	link, ok := l.loginURL(ctx, home, port)
	if !ok {
		fmt.Fprintln(l.out, "Fartex could not create a sign-in link. Check that Fartex is ready with: fartex status. Then try again.")
		return 1
	}
	fmt.Fprintf(l.out, "Sign in: %s\nThis link works once and expires in 10 minutes.\n", link)
	return 0
}
