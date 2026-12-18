package launcher

import (
	"flag"
	"io"
	"strings"

	"github.com/oguzhanf/fartex/internal/release"
)

type installOptions struct {
	yes, dryRun, rollback, noOpen, installPodman bool
	allowDowngrade                               bool
	port                                         int
	bundle, sha256, registry, runtimeName        string
	host, identity, hostKey, remoteHome          string
	remoteLauncher, remoteLauncherSum            string
}

const installUsage = "Usage: fartex install [--yes] [--dry-run] [--port N] [--engine docker|podman] [--bundle FILE [--sha256 HEX]] [--registry PATH] [--host USER@SERVER [--identity FILE] [--host-key-fingerprint SHA256:...] [--remote-launcher FILE [--remote-launcher-sha256 HEX]]] [--rollback] [--no-open] [--install-podman]"

func parseInstallOptions(args []string) (installOptions, string) {
	var o installOptions
	var portText, legacyRuntime string
	flags := flag.NewFlagSet("install", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&o.yes, "yes", false, "")
	flags.BoolVar(&o.dryRun, "dry-run", false, "")
	flags.BoolVar(&o.rollback, "rollback", false, "")
	flags.BoolVar(&o.noOpen, "no-open", false, "")
	flags.BoolVar(&o.installPodman, "install-podman", false, "")
	flags.StringVar(&portText, "port", "", "")
	flags.StringVar(&o.bundle, "bundle", "", "")
	flags.StringVar(&o.sha256, "sha256", "", "")
	flags.StringVar(&o.registry, "registry", "", "")
	flags.StringVar(&o.runtimeName, "engine", "", "")
	flags.StringVar(&legacyRuntime, "runtime", "", "")
	flags.StringVar(&o.host, "host", "", "")
	flags.StringVar(&o.identity, "identity", "", "")
	flags.StringVar(&o.hostKey, "host-key-fingerprint", "", "")
	flags.StringVar(&o.remoteHome, "remote-home", "", "")
	flags.StringVar(&o.remoteLauncher, "remote-launcher", "", "")
	flags.StringVar(&o.remoteLauncherSum, "remote-launcher-sha256", "", "")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return o, installUsage
	}
	if portText != "" {
		port, ok := parsePort(portText)
		if !ok {
			return o, invalidPortMessage
		}
		o.port = port
	}
	if o.runtimeName == "" {
		o.runtimeName = legacyRuntime
	} else if legacyRuntime != "" && o.runtimeName != legacyRuntime {
		return o, "--engine and --runtime specify different engines."
	}
	switch o.runtimeName {
	case "", "docker", "podman":
	default:
		return o, "The engine must be docker or podman. " + installUsage
	}
	if o.registry != "" && !validRegistryPath(o.registry) {
		return o, "The registry path is not valid. Give a host and a path, for example registry.example.com/fartex."
	}
	if o.sha256 != "" && !validSHA256(o.sha256) {
		return o, "The SHA-256 must be 64 hexadecimal digits, as in the release's SHA256SUMS file."
	}
	if o.remoteLauncherSum != "" && (!validSHA256(o.remoteLauncherSum) || o.host == "" || o.remoteLauncher == "") {
		return o, "--remote-launcher-sha256 needs a 64-digit checksum, --host and --remote-launcher."
	}
	if o.sha256 != "" && o.bundle == "" {
		if o.host == "" || o.remoteLauncher == "" || o.remoteLauncherSum != "" {
			return o, "--sha256 needs a bundle or a remote launcher. " + installUsage
		}
		o.remoteLauncherSum, o.sha256 = o.sha256, ""
	}
	return o, ""
}

func parsePort(text string) (int, bool) {
	port := 0
	for _, r := range text {
		if r < '0' || r > '9' || port > 65535 {
			return 0, false
		}
		port = port*10 + int(r-'0')
	}
	return port, validPort(port)
}

func validSHA256(text string) bool {
	if len(text) != 64 {
		return false
	}
	for _, r := range strings.ToLower(text) {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func validRegistryPath(path string) bool { return release.ValidRegistryPath(path) }
