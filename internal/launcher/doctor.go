package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// maxClockSkew is the largest difference to a registry's clock that fartex
// accepts. Registry token requests and TLS fail with a bigger one.
const maxClockSkew = 5 * time.Minute

// checkOptions tells fullChecks what the install is going to use.
type checkOptions struct {
	// offline is true when images come from a bundle: no registry is needed.
	offline bool
	// registry overrides the compiled-in registry path (a mirror).
	registry string
	// inspect asks the running stack for the published port.
	inspect bool
	// resuming is true when this run continues an unfinished install, so the
	// unfinished journal is expected.
	resuming      bool
	journalLocked bool
}

func (l *Launcher) registryHosts(o checkOptions) []string {
	if o.offline {
		return nil
	}
	var bases []string
	add := func(base string) {
		for _, have := range bases {
			if have == base {
				return
			}
		}
		bases = append(bases, base)
	}
	path := o.registry
	if path == "" {
		path = l.info.Registry
	}
	if path != "" {
		add(registryBase(path))
	}
	// The ledger image and the Velociraptor image come from their publishers.
	add("https://registry-1.docker.io")
	add("https://ghcr.io")
	return bases
}

// fullChecks is the preflight of fartex up, plus the checks that doctor and
// install need.
func (l *Launcher) fullChecks(ctx context.Context, home string, port int, o checkOptions) preflightResult {
	result := l.preflight(ctx, home, port, o.inspect)
	// The plain "internet" check is replaced by the registry checks below.
	kept := result.checks[:0]
	for _, check := range result.checks {
		if check.ID != "internet" {
			kept = append(kept, check)
		}
	}
	result.checks = kept
	installed := result.dockerVersion != ""
	add := func(c Check) { result.checks = append(result.checks, c) }

	if installed {
		minimum := minDocker
		if l.isPodman() {
			minimum = minPodman
		}
		add(Check{
			ID: "runtime-version", OK: versionAtLeast(result.dockerVersion, mustInt(minimum, 0), mustInt(minimum, 1)),
			Problem: fmt.Sprintf("%s is too old (%s). Fartex needs %s %s or newer.", l.rtName(), result.dockerVersion, l.rtName(), minimum),
			Fix:     "Update " + l.rtName() + " with your package manager or installer, then run Fartex again.",
			Detail:  result.dockerVersion,
		})
	}
	if result.composeVersion != "" && result.composeProvider != "podman-compose" {
		add(Check{
			ID: "compose-version", OK: versionAtLeast(result.composeVersion, mustInt(minCompose, 0), mustInt(minCompose, 1)),
			Problem: fmt.Sprintf("Compose %s is too old. Fartex needs Compose %s or newer.", result.composeVersion, minCompose),
			Fix:     "Update the Compose plugin (docker-compose-plugin) or the docker-compose program, then run Fartex again.",
			Detail:  result.composeVersion,
		})
	}
	// CPU architecture of this machine and of the engine.
	arch := l.hostArch()
	archOK := arch == "amd64" || arch == "arm64"
	archCheck := Check{ID: "cpu-arch", OK: archOK, Detail: arch,
		Problem: fmt.Sprintf("Fartex does not support the %s processor. It supports amd64 and arm64.", arch),
		Fix:     "Use a machine with an amd64 or arm64 processor, or install on one with fartex install --host user@server."}
	if archOK && installed {
		if engine := l.engineArch(ctx); engine != "" && engine != arch {
			archCheck.OK, archCheck.Warn = false, true
			archCheck.Problem = fmt.Sprintf("The container engine runs %s images, but this machine is %s. Images run under emulation, which is slow.", engine, arch)
			archCheck.Fix = "Use an engine for this processor if you can."
		}
	}
	add(archCheck)

	// Proxy.
	proxy := l.getenv("HTTPS_PROXY")
	if proxy == "" {
		proxy = l.getenv("https_proxy")
	}
	host, set := proxyHost(proxy)
	proxyCheck := Check{ID: "proxy", OK: !set || host != "", Detail: "no proxy set"}
	if set && host != "" {
		proxyCheck.Detail = "HTTPS proxy " + host
	}
	proxyCheck.Problem = "The HTTPS_PROXY setting is not a valid address."
	proxyCheck.Fix = "Set HTTPS_PROXY to a value like http://proxy.example.com:3128, or remove it."
	add(proxyCheck)

	// Registries and clock.
	var skew time.Duration
	var skewKnown bool
	reachable := true
	var unreachable []string
	for _, base := range l.registryHosts(o) {
		probe, cancel := context.WithTimeout(ctx, registryClient.Timeout+time.Second)
		ok, date := l.probeHost(probe, base)
		cancel()
		if !ok {
			reachable = false
			unreachable = append(unreachable, strings.TrimPrefix(strings.TrimPrefix(base, "https://"), "http://"))
			continue
		}
		if !date.IsZero() && !skewKnown {
			skew, skewKnown = l.now().Sub(date), true
		}
	}
	registry := Check{ID: "registry", OK: reachable, Warn: true, Detail: "images come from a bundle"}
	if !o.offline {
		registry.Detail = "registries reachable"
		if !reachable {
			registry.Problem = "These image sources could not be reached: " + strings.Join(unreachable, ", ") + "."
			registry.Fix = "Check your internet connection, proxy and firewall. Without internet, use an offline bundle: fartex install --bundle FILE with signed release files. Or install on another machine with fartex install --host user@server."
		}
	}
	add(registry)
	if skewKnown {
		if skew < 0 {
			skew = -skew
		}
		add(Check{ID: "clock", OK: skew <= maxClockSkew, Detail: fmt.Sprintf("clock differs by %s", skew.Round(time.Second)),
			Problem: fmt.Sprintf("The clock of this machine differs from the registry's clock by %s. Image downloads and TLS fail when the clock is wrong.", skew.Round(time.Second)),
			Fix:     "Set the date, time and time zone of this machine correctly, or turn on automatic time, then run Fartex again."})
	}

	permissions := l.permissionCheck(home)
	if permissions.OK || permissions.Warn {
		// Leftovers of an earlier install.
		leftover := l.leftoverCheck(ctx, home, installed && result.checks != nil, o.journalLocked)
		if o.resuming && !leftover.OK {
			leftover.Warn = true
		}
		add(leftover)
	}
	add(permissions)

	// Windows: WSL 2 and virtualisation matter only when there is no engine yet.
	if l.hostOS() == "windows" {
		for _, c := range l.windowsChecks(ctx, installed) {
			add(c)
		}
	}
	return result
}

func mustInt(version string, field int) int {
	major, minor, _ := parseVersion(version)
	if field == 0 {
		return major
	}
	return minor
}

// leftoverCheck finds what an earlier install left behind: an unfinished
// journal, or Fartex containers without state.
func (l *Launcher) leftoverCheck(ctx context.Context, home string, engine, locked bool) Check {
	check := Check{ID: "leftovers", OK: true, Detail: "no earlier install found"}
	read := readJournalSnapshot
	if locked {
		read = openJournal
	}
	j, err := read(home, installJournalName)
	if err != nil {
		return Check{ID: "leftovers", OK: false, Problem: "The install journal could not be checked.", Fix: "Check the state directory and wait for any other Fartex command to finish."}
	}
	if j.incomplete() {
		check.OK = false
		check.Problem = "An earlier fartex install did not finish."
		check.Fix = "Run fartex install again to continue it, or fartex install --rollback to undo it."
		return check
	}
	if engine {
		if containers, _, _, ok := l.projectResources(ctx); ok && len(containers) > 0 {
			if _, err := os.Stat(filepath.Join(home, "state.json")); err != nil {
				check.OK, check.Warn = false, true
				check.Problem = "This engine already has containers of a Fartex project, but this state folder has no installation."
				check.Fix = "Set FARTEX_HOME to the folder of that installation, or remove those containers if they are not needed."
			}
		}
	}
	return check
}

func (l *Launcher) permissionCheck(home string) Check {
	check := Check{ID: "state-permissions", OK: true, Detail: "state folder is private"}
	info, err := os.Lstat(home)
	if os.IsNotExist(err) {
		return check
	}
	if err != nil {
		return Check{ID: check.ID, Problem: "The state folder could not be checked.", Fix: "Check access to the state folder."}
	}
	if err := validateStateHome(home); err != nil {
		check.OK = false
		check.Problem = err.Error()
		check.Fix = stateHomeFix(err)
	} else if err := checkStateOwner(home, info, true); err != nil {
		check.OK, check.Warn = false, true
		check.Problem = err.Error()
		check.Fix = stateHomeFix(err)
	}
	return check
}

// windowsChecks reads the state of WSL 2 and of virtualisation. It runs two
// read-only commands and changes nothing.
func (l *Launcher) windowsChecks(ctx context.Context, hasEngine bool) []Check {
	var checks []Check
	wsl := l.probeCommand(ctx, "wsl.exe", "--status")
	wslCheck := Check{ID: "wsl2", OK: wsl.ok() || hasEngine, Warn: hasEngine, Detail: "WSL is available",
		Problem: "WSL 2 is not set up on this machine.",
		Fix:     "Open PowerShell as administrator, run: wsl --install. Restart the computer when it asks. Fartex does not do this for you because it needs administrator rights and a restart."}
	if !wsl.ok() {
		wslCheck.Detail = "WSL is not available"
	}
	checks = append(checks, wslCheck)
	hv := l.probeCommand(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "(Get-CimInstance Win32_ComputerSystem).HypervisorPresent")
	present := strings.EqualFold(strings.TrimSpace(hv.stdout), "true")
	checks = append(checks, Check{ID: "virtualization", OK: present || hasEngine, Warn: hasEngine, Detail: "hypervisor present: " + fmt.Sprint(present),
		Problem: "Virtualisation is not turned on, so Windows cannot run containers.",
		Fix:     "Turn on virtualisation (Intel VT-x or AMD-V) in the BIOS or UEFI settings, and turn on the Windows feature Virtual Machine Platform. Fartex does not change these settings. If you cannot, install on another machine with fartex install --host user@server."})
	return checks
}

func (l *Launcher) probeCommand(ctx context.Context, name string, args ...string) commandResult {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	return runCommand(ctx, l.runner, name, args...)
}

type doctorOptions struct {
	json, fix, checkUpdate bool
}

func parseDoctorOptions(args []string) (doctorOptions, bool) {
	var o doctorOptions
	for _, arg := range args {
		switch arg {
		case "--json":
			o.json = true
		case "--fix":
			o.fix = true
		case "--check-update":
			o.checkUpdate = true
		default:
			return o, false
		}
	}
	return o, true
}

// doctorJSON is the machine-readable report.
type doctorJSON struct {
	Version string       `json:"version"`
	Runtime string       `json:"runtime"`
	OK      bool         `json:"ok"`
	Checks  []Check      `json:"checks"`
	Steps   []doctorStep `json:"steps"`
}

// Steps describe only the checks doctor ran. Their codes link to the detailed
// checks, which use the same manual guidance.
type doctorStep struct {
	Code   string `json:"code"`
	Status string `json:"status"`
	Fix    string `json:"fix,omitempty"`
}

func doctorSteps(checks []Check) []doctorStep {
	steps := make([]doctorStep, 0, len(checks))
	for _, c := range checks {
		step := doctorStep{Code: c.ID, Status: "passed"}
		if !c.OK {
			step.Status = "blocked"
			if c.Warn {
				step.Status = "warning"
			}
			step.Fix = doctorStepFix(c)
		}
		steps = append(steps, step)
	}
	return steps
}

// Offer manual guidance only. Do not forward arbitrary commands, elevated
// privileges, cleanup instructions or checksum-only installation advice.
func doctorStepFix(c Check) string {
	switch c.ID {
	case "runtime-running":
		if c.Fix == runtimeFix("linux", "") {
			return c.Fix
		}
		return "Check that your approved container engine is running and accessible to your account, or use an approved rootless engine."
	case "compose-provider":
		return "Use a Podman environment with Docker Compose v2 as its provider."
	case "port-free":
		return "Choose an unused port with fartex up --port N."
	case "disk-space":
		return "Check access to the state drive and ensure it has at least 20 GiB free."
	case "registry":
		return "Check registry connectivity and proxy settings, or use an independently verified offline bundle."
	case "leftovers":
		return "Confirm the installation's state folder and journal with its owner before continuing."
	case "state-permissions":
		return "Have the installation owner verify ownership and private access to the state folder."
	case "installation-state":
		return "Have the installation owner verify the state folder and installation files."
	case "wsl2", "virtualization":
		return "Ask the system administrator to verify WSL 2 and virtualization, or use an approved Linux host."
	case "cpu-arch":
		return "Use an amd64 or arm64 host with a matching engine architecture."
	case "runtime-installed", "runtime-version", "compose-available", "compose-version", "memory", "proxy", "clock":
		return c.Fix
	default:
		return "Review this check with the system administrator before continuing."
	}
}

// doctorReport prints every check, one line each, with the fix under a failed one.
func (l *Launcher) doctorReport(ctx context.Context, home string, inst installation, stateErr error, o doctorOptions) int {
	result := l.fullChecks(ctx, home, inst.port(), checkOptions{inspect: stateErr == nil && inst.state != nil})
	for i := range result.checks {
		result.checks[i].Problem = redact(result.checks[i].Problem, inst.secrets()...)
		result.checks[i].Detail = redact(result.checks[i].Detail, inst.secrets()...)
		result.checks[i].Fix = redact(result.checks[i].Fix, inst.secrets()...)
	}
	passed := result.passes()
	if o.json {
		if stateErr != nil {
			result.checks = append(result.checks, Check{ID: "installation-state", Problem: "The installation state could not be read."})
			passed = false
		}
		steps := doctorSteps(result.checks)
		for i := range result.checks {
			c := &result.checks[i]
			c.Fix = steps[i].Fix
			if c.ID == "disk-space" {
				c.Problem = strings.ReplaceAll(c.Problem, " GB", " GiB")
			}
		}
		report := doctorJSON{Version: l.versionString(), Runtime: strings.ToLower(l.rtName()), OK: passed, Checks: result.checks, Steps: steps}
		enc := json.NewEncoder(l.out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil || !passed {
			return 1
		}
		return 0
	}
	for _, c := range result.checks {
		switch {
		case c.OK:
			fmt.Fprintf(l.out, "ok       %s: %s\n", c.ID, c.Detail)
		case c.Warn || c.ID == "internet":
			fmt.Fprintf(l.out, "warning  %s: %s\n         What to do: %s\n", c.ID, c.Problem, c.Fix)
		default:
			fmt.Fprintf(l.out, "FAILED   %s: %s\n         What to do: %s\n", c.ID, c.Problem, c.Fix)
		}
	}
	var status int
	if stateErr != nil {
		status = l.stateError()
	} else {
		status = l.status(ctx, home, inst)
	}
	fmt.Fprintf(l.out, "Fartex version %s\n", l.versionString())
	if result.dockerVersion != "" {
		fmt.Fprintln(l.out, redact(result.dockerVersion, inst.secrets()...))
	}
	if result.composeVersion != "" {
		fmt.Fprintf(l.out, "%s Compose version %s\n", l.rtName(), redact(result.composeVersion, inst.secrets()...))
	}
	if o.checkUpdate {
		l.reportUpdate(ctx)
	}
	if !passed || status != 0 {
		return 1
	}
	return 0
}

// applyFixes changes permissions only when the creation record proves that
// Fartex made the folder. Every other fix is a command that the person runs.
func (l *Launcher) applyFixes(home string) bool {
	return !l.permissionCheck(home).OK && repairStatePermissions(home) == nil
}
