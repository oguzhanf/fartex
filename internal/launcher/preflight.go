package launcher

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	defaultPort    = 7780
	gibibyte       = 1 << 30
	requiredDisk   = 20 * gibibyte
	// Engines report slightly less than the nominal 8 GB they were given.
	minimumMemory  = 15 * gibibyte / 2
	commandTimeout = 10 * time.Second
)

type Check struct {
	ID      string
	OK      bool
	Problem string
	Fix     string
}

type preflightResult struct {
	checks         []Check
	dockerVersion  string
	composeVersion string
}

func (result preflightResult) passes() bool {
	for _, check := range result.checks {
		if !check.OK && check.ID != "internet" {
			return false
		}
	}
	return true
}

func (l *Launcher) preflight(ctx context.Context, home string, port int, inspect bool) preflightResult {
	var result preflightResult
	docker := l.probeContainer(ctx, "--version")
	installed := docker.ok()
	result.checks = append(result.checks, Check{
		ID: "runtime-installed", OK: installed, Problem: "Docker could not be found.",
		Fix: "Install Docker with the Compose plugin, then run Fartex again.",
	})
	var apiPort int
	if installed {
		result.dockerVersion = firstLine(docker.stdout)
		info := l.probeContainer(ctx, "info", "--format", "{{.MemTotal}}")
		running := info.ok()
		result.checks = append(result.checks, Check{
			ID: "runtime-running", OK: running, Problem: "Docker is installed, but its engine could not be reached.",
			Fix: runtimeFix(runtime.GOOS, info.stderr),
		})
		compose := l.probeContainer(ctx, "compose", "version", "--short")
		result.checks = append(result.checks, Check{
			ID: "compose-available", OK: compose.ok(), Problem: "Docker Compose could not be found.",
			Fix: "Install or update the Docker Compose plugin, then run Fartex again.",
		})
		if compose.ok() {
			result.composeVersion = firstLine(compose.stdout)
			if running && inspect {
				services, _ := l.services(ctx, home)
				apiPort = services["api"].publishedPort()
			}
		}
		if running {
			result.checks = append(result.checks, memoryCheck(info.stdout))
		}
	}
	result.checks = append(result.checks, l.checkPort(port, apiPort))
	free, err := l.diskFree(home)
	disk := Check{
		ID: "disk-space", OK: err == nil && free >= requiredDisk,
		Problem: fmt.Sprintf("The Fartex state drive has %d GB free. Fartex needs at least 20 GB.", free/gibibyte),
		Fix:     "Free up space or set FARTEX_HOME to a location on a drive with at least 20 GB free.",
	}
	if err != nil {
		disk.Problem = "Free space at the Fartex state directory could not be checked."
		disk.Fix = "Check that you can access the directory or set FARTEX_HOME to an accessible location."
	}
	result.checks = append(result.checks, disk, Check{
		ID: "internet", OK: l.internet(ctx), Problem: "The Docker image registry could not be reached.",
		Fix: "Check your internet connection if Docker needs to download images.",
	})
	return result
}

// runtimeFix returns the fix text for an engine that cannot be reached.
func runtimeFix(goos, stderr string) string {
	switch {
	case goos == "windows" || goos == "darwin":
		return "Start Docker Desktop, wait for it to finish starting, then run Fartex again."
	case strings.Contains(strings.ToLower(stderr), "permission denied"):
		return "Your user may not use the Docker socket. Add your user to the docker group, then log out and log in again. Or use rootless Docker, or run Fartex with sudo."
	default:
		return "Start the Docker service, then run Fartex again."
	}
}

func memoryCheck(output string) Check {
	memory, err := strconv.ParseUint(strings.TrimSpace(output), 10, 64)
	check := Check{
		ID: "memory", OK: err == nil && memory >= minimumMemory,
		Problem: fmt.Sprintf("Docker has %.1f GB of memory available. Fartex needs 8 GB. Docker reports a little less than it is given, so 7.5 GB or more is accepted.", float64(memory)/gibibyte),
		Fix:     "Give Docker at least 8 GB of memory in Docker Desktop or on the machine running Docker.",
	}
	if err != nil {
		check.Problem = "Docker did not report how much memory is available."
	}
	return check
}

func (l *Launcher) checkPort(port, runningPort int) Check {
	return Check{
		ID: "port-free", OK: runningPort == port || l.portFree(port),
		Problem: fmt.Sprintf("Port %d is already in use.", port),
		Fix:     "Free that port or choose another one with fartex up --port N.",
	}
}

func validPort(port int) bool {
	return port > 0 && port <= 65535
}

func canBind(port int) bool {
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	listener.Close()
	return true
}

func freeAtStateHome(path string) (uint64, error) {
	for {
		info, err := os.Stat(path)
		if err == nil {
			if !info.IsDir() {
				return 0, errors.New("state path is not a directory")
			}
			return diskFree(path)
		}
		parent := filepath.Dir(path)
		if !errors.Is(err, os.ErrNotExist) || parent == path {
			return 0, err
		}
		path = parent
	}
}

func (l *Launcher) probeContainer(ctx context.Context, args ...string) commandResult {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	return l.containerCommand(ctx, args...)
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return strings.TrimSpace(line)
}

var registryClient = &http.Client{Timeout: 3 * time.Second}

func registryReachable(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://registry-1.docker.io/v2/", nil)
	if err != nil {
		return false
	}
	resp, err := registryClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode < 400 || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusTooManyRequests
}
