package launcher

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	defaultPort  = 7780
	gibibyte     = 1 << 30
	requiredDisk = 20 * gibibyte
	// Engines report slightly less than the nominal 8 GB they were given.
	minimumMemory  = 15 * gibibyte / 2
	commandTimeout = 10 * time.Second
)

type Check struct {
	ID string `json:"id"`
	OK bool   `json:"ok"`
	// Warn marks a failed check that does not stop an install (it is shown as a warning).
	Warn    bool   `json:"warn,omitempty"`
	Problem string `json:"problem,omitempty"`
	Fix     string `json:"fix,omitempty"`
	// Detail says what was found, for a check that passed.
	Detail string `json:"detail,omitempty"`
}

type preflightResult struct {
	checks         []Check
	dockerVersion  string
	composeVersion string
	// composeProvider is "podman-compose" when Podman hands Compose commands to podman-compose, and empty for
	// Compose v2 or when it was not asked (Docker).
	composeProvider string
}

func (result preflightResult) passes() bool {
	for _, check := range result.checks {
		if !check.OK && !check.Warn && check.ID != "internet" {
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
		ID: "runtime-installed", OK: installed, Problem: l.rtName() + " could not be found.",
		Fix: "Install " + l.rtName() + " with Compose support, then run Fartex again.",
	})
	var apiPort int
	if installed {
		result.dockerVersion = firstLine(docker.stdout)
		info := l.probeContainer(ctx, "info", "--format", l.infoFormat("memory"))
		// Docker 26 prints the connection error and still exits 0 for info --format,
		// so the answer must also be a number.
		running := info.ok() && isPositiveNumber(info.stdout)
		result.checks = append(result.checks, Check{
			ID: "runtime-running", OK: running, Problem: l.rtName() + " is installed, but its engine could not be reached.",
			Fix: runtimeFixFor(l.rtName(), l.hostOS(), info.stderr),
		})
		compose := l.probeContainer(ctx, "compose", "version", "--short")
		composeCheck := Check{
			ID: "compose-available", OK: compose.ok(), Problem: l.rtName() + " Compose could not be found.",
			Fix: composeFix(l.rtName()),
		}
		if l.isPodman() && l.runtime.provider == "" {
			composeCheck = l.podmanComposeCheck("")
		}
		result.checks = append(result.checks, composeCheck)
		if compose.ok() {
			result.composeVersion = firstLine(compose.stdout)
			if l.isPodman() {
				full := l.probeContainer(ctx, "compose", "version")
				if full.ok() && strings.Contains(strings.ToLower(full.stdout), "podman-compose") {
					result.composeProvider = "podman-compose"
					result.checks = append(result.checks, l.podmanComposeCheck(result.composeVersion))
				}
			}
			if running && inspect {
				services, _ := l.services(ctx, home)
				apiPort = services["api"].publishedPort()
			}
		}
		if running {
			result.checks = append(result.checks, memoryCheckFor(l.rtName(), info.stdout))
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

// runtimeFixFor is runtimeFix for a named runtime. Docker keeps its own text.
func runtimeFixFor(name, goos, stderr string) string {
	if name == "Docker" {
		return runtimeFix(goos, stderr)
	}
	switch {
	case goos == "windows" || goos == "darwin":
		return "Start the Podman machine with: podman machine start. Then run Fartex again."
	case strings.Contains(strings.ToLower(stderr), "permission denied"):
		return "Your user cannot use the Podman socket. Use rootless Podman as your own user, or run Fartex with sudo."
	default:
		return "Start the Podman socket with: systemctl --user start podman.socket (or sudo systemctl start podman.socket for the system service). Then run Fartex again."
	}
}

func composeFix(name string) string {
	if name == "Podman" {
		return "Install the Docker Compose plugin or the docker-compose program (Podman uses it as its compose provider), then run Fartex again."
	}
	return "Install or update the Docker Compose plugin, then run Fartex again."
}

// memoryCheckFor is memoryCheck with the name of the runtime in the text.
func memoryCheckFor(name, output string) Check {
	check := memoryCheck(output)
	check.Problem = strings.ReplaceAll(check.Problem, "Docker", name)
	check.Fix = strings.ReplaceAll(check.Fix, "Docker Desktop", name)
	check.Fix = strings.ReplaceAll(check.Fix, "Docker", name)
	return check
}

// isPositiveNumber says whether a command printed a number above zero. Docker 26
// prints "0" and exits 0 for info --format when it cannot reach the engine.
func isPositiveNumber(text string) bool {
	n, err := strconv.ParseUint(strings.TrimSpace(text), 10, 64)
	return err == nil && n > 0
}

// podmanComposeCheck is the failed check for a Podman whose Compose provider is podman-compose. Fartex does not
// support it: podman-compose adds the tmpfs lines of an overlay to those of the kit file instead of replacing
// the line of the same path, so the Podman overlay gives two mounts at one path and Podman refuses the start.
// The fix is Compose v2, which Podman uses before podman-compose when both are installed.
func (l *Launcher) podmanComposeCheck(version string) Check {
	fix := "Install Compose v2 (docker-compose, or the docker-compose-plugin package). Podman uses it before podman-compose when both are installed, so podman-compose can stay. Check with: podman compose version (it must say Docker Compose). Then run Fartex again."
	if l.hostOS() == "linux" {
		data, _ := l.readFile("/etc/os-release")
		if command, ok := composeCommand(string(data)); ok {
			sudo := "sudo "
			if os.Geteuid() == 0 {
				sudo = ""
			}
			fix = "Install Compose v2 with: " + sudo + command + ". Podman uses it before podman-compose when both are installed, so podman-compose can stay. Check with: podman compose version (it must say Docker Compose). Then run Fartex again."
		}
	}
	return Check{
		ID: "compose-provider", OK: false, Detail: "podman-compose " + version,
		Problem: "Fartex could not find Docker Compose v2 for Podman. Fartex does not support podman-compose because it cannot merge the Podman mounts.",
		Fix:     fix,
	}
}
