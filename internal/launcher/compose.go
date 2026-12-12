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
	if name == "docker" {
		environ := os.Environ()
		cmd.Env = make([]string, 0, len(environ))
		for _, entry := range environ {
			key, _, _ := strings.Cut(entry, "=")
			key = strings.ToUpper(key)
			if key == "FARTEX_PORT" || key == "FARTEX_VERSION" || key == "FARTEX_DB_PASSWORD" ||
				key == "FARTEX_ENDPOINT_ADDRESS" || key == "FARTEX_ENDPOINT_BIND" ||
				strings.HasPrefix(key, "COMPOSE_") {
				continue
			}
			cmd.Env = append(cmd.Env, entry)
		}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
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
}

var dockerRuntime = containerRuntime{executable: "docker"}

func (l *Launcher) containerCommand(ctx context.Context, args ...string) commandResult {
	return runCommand(ctx, l.runner, l.runtime.executable, args...)
}

func (l *Launcher) compose(ctx context.Context, home string, args ...string) commandResult {
	project := []string{
		"compose", "--project-name", projectName, "--project-directory", home,
		"--file", filepath.Join(home, "kit.yaml"),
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
	project = append(project,
		"--env-file", filepath.Join(home, "compose.env"),
		"--env-file", filepath.Join(home, "secrets.env"),
	)
	return l.containerCommand(ctx, append(project, args...)...)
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
	result := l.containerCommand(ctx, kind, "ls", "--filter", "name="+name,
		"--format", "{{.Name}}\t{{.Label \"com.docker.compose.project\"}}")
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
