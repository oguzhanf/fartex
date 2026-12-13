package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

const projectName = "fartex"

var serviceNames = [...]string{"ledger", "api", "velociraptor", "collector", "detect", "gateway", "agents"}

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
				if !l.checkImage(ctx, inst) {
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
	return l.containerCommand(ctx, l.composeArgs(home, args...)...)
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
		if !(slices.Contains(serviceNames[:], row.Service) || isInitService(row.Service)) ||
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
