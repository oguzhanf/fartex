package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	kit "github.com/oguzhanf/fartex/deploy/compose"
	"github.com/oguzhanf/fartex/internal/release"
)

const projectName = "fartex"

var serviceNames = [...]string{"ledger", "api", "velociraptor", "collector", "detect", "gateway", "agents", "connectors"}

// During rollback Compose uses the saved kit. A pre-M2 kit has neither
// a connector service nor a corresponding image to inspect.
func installedServices(home string) []string {
	if inst, err := loadInstallation(home); err == nil && inst.state != nil && inst.state.Images.Connectors == "" {
		return slices.DeleteFunc(slices.Clone(serviceNames[:]), func(name string) bool { return name == "connectors" })
	}
	return serviceNames[:]
}

const (
	analysisFile       = "analysis.yaml"
	analysisPodmanFile = "analysis-podman.yaml"
	lakeVolume         = "fartex-lake"
	lakeIPCVolume      = "fartex-lake-ipc"
)

var analysisServices = release.AnalysisServices

func allFartexVolumes() []string {
	return slices.Concat(fartexVolumes, []string{lakeVolume, lakeIPCVolume})
}

// analysisOverlay promotes the optional Compose extension to a plain overlay.
func analysisOverlay(source string) ([]byte, error) {
	source = strings.ReplaceAll(source, "\r\n", "\n")
	_, body, ok := strings.Cut(source, "\nx-fartex-analysis:\n")
	if !ok {
		return nil, errors.New("the kit lacks its analysis overlay")
	}
	var result strings.Builder
	for _, line := range strings.Split(body, "\n") {
		if line != "" && !strings.HasPrefix(line, "  ") {
			return nil, errors.New("invalid analysis overlay indentation")
		}
		result.WriteString(strings.TrimPrefix(line, "  "))
		result.WriteByte('\n')
	}
	return []byte(result.String()), nil
}

func saveAnalysisOverlay(home string, enabled bool, id string) error {
	for name, source := range map[string]string{analysisFile: kit.Kit, analysisPodmanFile: kit.Podman} {
		if !enabled {
			if err := os.Remove(filepath.Join(home, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		body, err := analysisOverlay(source)
		if err != nil {
			return err
		}
		if name == analysisFile && id != "" {
			labeled, err := labelAnalysisOverlay(string(body), id)
			if err != nil {
				return err
			}
			body = []byte(labeled)
		}
		if err := writeStateFile(home, name, body, false); err != nil {
			return err
		}
	}
	return nil
}

func analysisConfigured(home string) bool {
	_, err := os.Stat(filepath.Join(home, analysisFile))
	return err == nil
}

func (l *Launcher) analysisSelection(ctx context.Context, inst installation) (bool, error) {
	enabled := inst.state != nil && inst.state.Analysis
	switch l.getenv("FARTEX_ANALYSIS") {
	case "":
	case "1":
		enabled = true
	case "0":
		enabled = false
	default:
		return false, errors.New("Set FARTEX_ANALYSIS to 1 to enable analysis or 0 to disable it.")
	}
	if enabled && l.engineArch(ctx) != "amd64" {
		return false, errors.New("Analysis requires a Linux amd64 container engine. The arm64 analysis images were not built or verified. Set FARTEX_ANALYSIS=0 to use case and custody services without analysis.")
	}
	if enabled {
		for _, name := range []string{lakeVolume, lakeIPCVolume} {
			if _, err := l.checkResource(ctx, "volume", name); err != nil {
				return false, fmt.Errorf("The analysis volume %s could not be verified. Case and custody can start with FARTEX_ANALYSIS=0.", name)
			}
		}
	}
	return enabled, nil
}

func (l *Launcher) stopAnalysis(ctx context.Context, home string) error {
	if !analysisConfigured(home) {
		return nil
	}
	args := append([]string{"stop"}, analysisServices[:]...)
	if result := l.compose(ctx, home, args...); !result.ok() {
		return errors.New("Fartex could not stop analysis services safely")
	}
	return nil
}

// initServices are the one-shot steps. They exit when they are done, so they are
// not services that must be healthy. ledger-init migrates the ledger and sets the
// passwords of its database accounts; the api, collector and detect services start
// after it has ended with success. collector-init prepares Velociraptor; the
// Velociraptor server and the collector start after it.
var initServices = [...]string{"ledger-init", "collector-init"}

func isInitService(name string) bool { return slices.Contains(initServices[:], name) }

type Runner interface {
	Run(ctx context.Context, name string, args ...string) (stdout, stderr string, exitCode int, err error)
}

type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, name string, args ...string) (string, string, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = engineEnv(ctx)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := runProcessTree(ctx, cmd)
	if err == nil {
		return stdout.String(), stderr.String(), 0, nil
	}
	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		return stdout.String(), stderr.String(), exitError.ExitCode(), err
	}
	return stdout.String(), stderr.String(), -1, err
}

type commandResult struct {
	stdout   string
	stderr   string
	exitCode int
	err      error
}

func (result commandResult) ok() bool {
	return result.err == nil && result.exitCode == 0
}

func runCommand(ctx context.Context, runner Runner, name string, args ...string) commandResult {
	stdout, stderr, exitCode, err := runner.Run(ctx, name, args...)
	return commandResult{stdout: stdout, stderr: stderr, exitCode: exitCode, err: err}
}

type containerRuntime struct {
	executable string
	path       string
	provider   string
}

var dockerRuntime = containerRuntime{executable: "docker"}

func (l *Launcher) containerCommand(ctx context.Context, args ...string) commandResult {
	if l.runtime.path == "" {
		return commandResult{err: errors.New("the container engine is unavailable"), exitCode: 1}
	}
	if l.isPodman() && len(args) > 0 && args[0] == "compose" && l.runtime.provider == "" {
		return commandResult{stderr: "Podman requires Docker Compose v2", exitCode: 1}
	}
	return runCommand(l.runtime.context(ctx), l.runner, l.runtime.path, args...)
}

// composeArgs is the argument list of a compose command for the state folder.
func (l *Launcher) composeArgs(home string, args ...string) []string {
	project := []string{
		"compose", "--project-name", projectName, "--project-directory", home,
		"--file", filepath.Join(home, "kit.yaml"),
	}
	// The Podman overlay replaces the tmpfs owner options that Podman refuses. Docker never reads it. A
	// state folder from before the overlay has no such file; the next start writes it.
	if l.isPodman() {
		if _, err := os.Stat(filepath.Join(home, podmanFile)); err == nil {
			project = append(project, "--file", filepath.Join(home, podmanFile))
		}
	}
	if analysisConfigured(home) {
		project = append(project, "--file", filepath.Join(home, analysisFile), "--profile", "analysis")
		if l.isPodman() {
			project = append(project, "--file", filepath.Join(home, analysisPodmanFile))
		}
	}
	// The endpoint overlay exists only while an endpoint address is saved. It
	// is the one thing that publishes the Velociraptor frontend port.
	if _, err := os.Stat(filepath.Join(home, endpointFile)); err == nil {
		project = append(project, "--file", filepath.Join(home, endpointFile))
	}
	// The model overlay exists only while a model provider is configured. It gives
	// the gateway the provider file, the credential file and the one network with a
	// route out.
	if _, err := os.Stat(filepath.Join(home, modelFile)); err == nil {
		project = append(project, "--file", filepath.Join(home, modelFile))
	}
	if _, err := os.Stat(filepath.Join(home, ownershipFile)); err == nil {
		project = append(project, "--file", filepath.Join(home, ownershipFile))
	}
	project = append(project,
		"--env-file", filepath.Join(home, "compose.env"),
		"--env-file", filepath.Join(home, "secrets.env"),
	)
	return append(project, args...)
}

func (l *Launcher) compose(ctx context.Context, home string, args ...string) commandResult {
	if len(args) > 0 {
		switch args[0] {
		case "up", "down", "stop", "exec":
			inst, err := loadInstallation(home)
			if err == nil {
				err = l.projectOwner(ctx, home, inst, args[0] == "down")
			}
			if err != nil {
				return commandResult{stderr: err.Error(), err: err, exitCode: 1}
			}
			if args[0] == "up" && inst.state != nil {
				if !l.checkResources(ctx, home, inst) {
					return commandResult{stderr: "an engine resource failed verification before start", exitCode: 1}
				}
				if !l.checkKitImages(ctx, inst, inst.state.Images.Connectors != "") {
					return commandResult{stderr: "a service image failed verification before start", exitCode: 1}
				}
				if _, bounded := ctx.Deadline(); !bounded {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, 5*startupTimeout/3)
					defer cancel()
				}
				stopProbes := l.startPodmanHealthChecks(ctx, inst)
				defer stopProbes()
			}
		}
	}
	if len(args) == 2 && args[0] == "up" && args[1] == "-d" && analysisConfigured(home) {
		// Compose otherwise treats a failure in an optional worker as a failure of
		// the case and custody stack. Bring up the ordinary services first.
		base := append(slices.Clone(args), installedServices(home)...)
		result := l.containerCommand(ctx, l.composeArgs(home, base...)...)
		if result.ok() {
			l.startAnalysis(ctx, home)
		}
		return result
	}
	return l.containerCommand(ctx, l.composeArgs(home, args...)...)
}

func (l *Launcher) startAnalysis(ctx context.Context, home string) bool {
	inst, err := loadInstallation(home)
	if err != nil || inst.state == nil || !inst.state.Analysis {
		return false
	}
	if l.engineArch(ctx) != "amd64" {
		fmt.Fprintln(l.out, "Analysis services require an amd64 container engine. Case and custody services remain available.")
		return false
	}
	if !l.checkAnalysisImages(ctx, inst) {
		fmt.Fprintln(l.out, "Analysis services are unavailable. Case and custody services are running.")
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	args := append([]string{"up", "-d", "--pull", "never"}, analysisServices[:]...)
	if result := l.containerCommand(ctx, l.composeArgs(home, args...)...); !result.ok() {
		fmt.Fprintln(l.out, "Analysis services could not start. Case and custody services are running.")
		l.showComposeError(result.stderr, inst.secrets())
		return false
	}
	return true
}

func (l *Launcher) analysisCommand(ctx context.Context, args []string) int {
	if len(args) != 1 || (args[0] != "start" && args[0] != "stop") {
		fmt.Fprintln(l.out, "Usage: fartex analysis start|stop")
		return 2
	}
	home, inst, ok := l.installedHome(ctx)
	if !ok {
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
	if inst.state == nil || !inst.state.Analysis || !analysisConfigured(home) {
		fmt.Fprintln(l.out, "Analysis is disabled. Set FARTEX_ANALYSIS=1 and start Fartex on an amd64 engine with the fleet images installed.")
		return 1
	}
	if args[0] == "stop" {
		if err := l.stopAnalysis(ctx, home); err != nil {
			fmt.Fprintln(l.out, err.Error())
			return 1
		}
		fmt.Fprintln(l.out, "Analysis stopped. Case and custody services are still available.")
		return 0
	}
	services, ok := l.services(ctx, home)
	if !ok || !allHealthy(services) {
		fmt.Fprintln(l.out, "Start Fartex before starting analysis services.")
		return 1
	}
	if err := l.projectOwner(ctx, home, inst, false); err != nil || !l.startAnalysis(ctx, home) {
		return 1
	}
	fmt.Fprintln(l.out, "Analysis services started.")
	return 0
}

type serviceStatus struct {
	Name       string
	Service    string
	State      string
	Health     string
	ExitCode   int
	Publishers []struct {
		URL           string
		TargetPort    int
		PublishedPort int
		Protocol      string
	}
}

func (s serviceStatus) publishedPort() int {
	if s.State == "running" {
		for _, port := range s.Publishers {
			if port.URL == "127.0.0.1" && port.TargetPort == defaultPort && port.Protocol == "tcp" {
				return port.PublishedPort
			}
		}
	}
	return 0
}

// finished is true for a one-shot step that ended with success.
func (s serviceStatus) finished() bool {
	return s.State == "exited" && s.ExitCode == 0
}

// initFailed is true for a one-shot step that ended with an error.
func (s serviceStatus) initFailed() bool {
	return (s.State == "exited" && s.ExitCode != 0) || s.State == "dead"
}

func (s serviceStatus) healthy() bool {
	return s.State == "running" && s.Health == "healthy"
}

func (s serviceStatus) failed() bool {
	return s.Health == "unhealthy" || s.State == "exited" || s.State == "dead" || s.State == "restarting"
}

func (s serviceStatus) description() string {
	switch s.State {
	case "", "exited":
		return "stopped"
	case "running":
		switch s.Health {
		case "healthy", "unhealthy":
			return s.Health
		case "starting":
			return "starting"
		}
		return "running"
	case "created":
		return "created"
	case "dead", "restarting", "paused", "removing":
		return s.State
	default:
		return "in an unknown state"
	}
}

func (l *Launcher) services(ctx context.Context, home string) (map[string]serviceStatus, bool) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	result := l.compose(ctx, home, "ps", "--all", "--format", "json")
	if !result.ok() {
		return nil, false
	}
	services, err := parseServices(result.stdout)
	return services, err == nil
}

func parseServices(output string) (map[string]serviceStatus, error) {
	var rows []serviceStatus
	output = strings.TrimSpace(output)
	if strings.HasPrefix(output, "[") {
		if err := json.Unmarshal([]byte(output), &rows); err != nil {
			return nil, err
		}
	} else {
		decoder := json.NewDecoder(strings.NewReader(output))
		for {
			var row serviceStatus
			err := decoder.Decode(&row)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, err
			}
			rows = append(rows, row)
		}
	}
	services := make(map[string]serviceStatus, len(rows))
	for _, row := range rows {
		if !(slices.Contains(serviceNames[:], row.Service) || slices.Contains(analysisServices[:], row.Service) || isInitService(row.Service)) ||
			strings.HasPrefix(row.Name, "fartex-"+row.Service+"-run-") ||
			strings.HasPrefix(row.Name, "fartex_"+row.Service+"_run_") {
			continue
		}
		services[row.Service] = row
	}
	return services, nil
}

var errResourceOwner = errors.New("Docker resource belongs to another project")

func (l *Launcher) checkResource(ctx context.Context, kind, name string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	if l.isPodman() {
		return l.checkResourcePodman(ctx, kind, name)
	}
	result := l.containerCommand(ctx, kind, "ls", "--filter", "name="+name,
		"--format", l.labelFormat())
	if !result.ok() {
		return false, errors.New("could not list Docker resources")
	}
	for _, line := range strings.Split(result.stdout, "\n") {
		resource, owner, _ := strings.Cut(strings.TrimRight(line, "\r"), "\t")
		if resource == name {
			if owner != projectName {
				return true, errResourceOwner
			}
			return true, nil
		}
	}
	return false, nil
}

// checkResourcePodman asks in two steps, with no template that reads the labels. In Podman, the labels of `network
// ls` are a string in some versions (5.4) and a map in others, so a template that indexes them fails on a network that
// exists (and works on a machine that has none, which hides the fault). The name filter is a pattern, so each answer
// is compared with the name.
func (l *Launcher) checkResourcePodman(ctx context.Context, kind, name string) (bool, error) {
	names := func(extra ...string) (bool, error) {
		args := append([]string{kind, "ls", "--filter", "name=" + name}, extra...)
		result := l.containerCommand(ctx, append(args, "--format", "{{.Name}}")...)
		if !result.ok() {
			return false, errors.New("could not list Podman resources")
		}
		for _, line := range strings.Split(result.stdout, "\n") {
			if resource, _, _ := strings.Cut(strings.TrimRight(line, "\r"), "\t"); resource == name {
				return true, nil
			}
		}
		return false, nil
	}
	exists, err := names()
	if err != nil || !exists {
		return false, err
	}
	ours, err := names("--filter", "label="+composeProjectLabel)
	if err != nil {
		return true, err
	}
	if !ours {
		return true, errResourceOwner
	}
	return true, nil
}
