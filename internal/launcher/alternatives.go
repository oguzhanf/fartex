package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oguzhanf/fartex/internal/release"
)

// podmanCommand returns the command that installs Podman and a Compose provider
// from the packages of the distribution, from the text of /etc/os-release.
func podmanCommand(osRelease string) (string, bool) {
	ids := osIDs(osRelease)
	for _, id := range ids {
		switch id {
		case "ubuntu":
			return "apt-get update && apt-get install -y podman docker-compose-v2", true
		case "debian", "raspbian":
			return "apt-get update && apt-get install -y podman docker-compose", true
		case "fedora", "rhel", "centos", "rocky", "almalinux":
			return "dnf install -y podman docker-compose", true
		case "alpine":
			return "apk add podman docker-cli-compose", true
		case "opensuse", "opensuse-leap", "opensuse-tumbleweed", "suse", "sles":
			return "zypper install -y podman docker-compose", true
		case "arch", "manjaro":
			return "pacman -S --noconfirm podman docker-compose", true
		}
	}
	return "", false
}

// noRuntime is the answer when no container engine is installed. It shows the
// ways forward and, only when asked with --install-podman, takes the Linux one.
func (l *Launcher) noRuntime(ctx context.Context, home string, opts installOptions) int {
	fmt.Fprintln(l.out, "No container engine (Docker or Podman) was found on this machine.")
	switch l.hostOS() {
	case "linux":
		data, _ := l.readFile("/etc/os-release")
		command, known := podmanCommand(string(data))
		sudo := "sudo "
		if os.Geteuid() == 0 {
			sudo = ""
		}
		if known {
			fmt.Fprintf(l.out, "Fartex can use Podman, from the packages of your distribution. This is the command (it needs administrator rights): %s%s\n", sudo, command)
			if opts.installPodman {
				return l.installPodmanThenContinue(ctx, home, opts, command)
			}
			fmt.Fprintln(l.out, "To let Fartex run that command for you, add --install-podman to the command. Fartex does not do it without that.")
		} else {
			fmt.Fprintln(l.out, "Install Docker Engine or Podman with its Compose support from your distribution, then run Fartex again.")
		}
	case "windows":
		fmt.Fprintln(l.out, "On Windows, Fartex needs Docker Desktop or Podman with WSL 2. To set up Podman: open PowerShell as administrator, run wsl --install, restart, then install Podman from https://podman.io. Fartex does not do this for you because it needs administrator rights and a restart.")
	case "darwin":
		fmt.Fprintln(l.out, "On macOS, install Podman or Colima with Homebrew: brew install podman docker-compose, then podman machine init and podman machine start. Then run Fartex again.")
	}
	fmt.Fprintln(l.out, "Another way: install Fartex on a Linux server from this machine with fartex install --host user@server.")
	fmt.Fprintln(l.out, "Nothing was changed on this machine.")
	return 1
}

func (l *Launcher) installPodmanThenContinue(ctx context.Context, home string, opts installOptions, command string) int {
	fmt.Fprintf(l.out, "Running: %s\n", command)
	shell := []string{"-c", command}
	name := "sh"
	if os.Geteuid() != 0 {
		shell = append([]string{"sh", "-c", command}, shell[:0]...)
		name = "sudo"
	}
	result := runCommand(ctx, l.runner, name, shell...)
	if !result.ok() {
		fmt.Fprintf(l.out, "The package manager failed: %s\nNothing else was changed.\n", firstLine(redact(result.stderr)))
		return 1
	}
	fmt.Fprintln(l.out, "Podman is installed. It stays installed if Fartex later undoes its own steps, because a package change is not part of the Fartex journal. To remove it, use your package manager.")
	opts.installPodman = false
	opts.runtimeName = "podman"
	return l.install(ctx, home, opts)
}

// printAlternatives says what else the person can do, for the failed checks.
func (l *Launcher) printAlternatives(result preflightResult, registryDown bool) {
	var advice []string
	for _, check := range result.checks {
		if check.OK && !(check.ID == "registry" && registryDown) {
			continue
		}
		switch check.ID {
		case "runtime-running":
			advice = append(advice, "If you cannot start the engine, use the other one if it is installed (--runtime podman or --runtime docker), or install on a Linux server with --host user@server.")
		case "registry":
			advice = append(advice,
				"Another way, with no internet on this machine: copy the offline bundle fartex-bundle-"+l.info.Version+"-"+l.hostArch()+".tar and run fartex install --bundle FILE --sha256 HEX (the checksum is in SHA256SUMS).",
				"Another way: install on a Linux server that has internet, with fartex install --host user@server.")
			if l.getenv("HTTPS_PROXY") == "" && l.getenv("https_proxy") == "" {
				advice = append(advice, "If your network needs a proxy, set HTTPS_PROXY and set the same proxy for the container engine.")
			}
		case "memory", "wsl2", "virtualization", "cpu-arch":
			advice = append(advice, "Another way: install on a Linux server with fartex install --host user@server.")
		case "disk-space":
			advice = append(advice, "Another way: keep the state on a larger drive by setting FARTEX_HOME to a folder there.")
		}
	}
	seen := map[string]bool{}
	for _, line := range advice {
		if !seen[line] {
			seen[line] = true
			fmt.Fprintln(l.out, line)
		}
	}
}

// checkBundleFile makes sure that a checksum for the bundle is known, from
// --sha256 or from the release, and that the bundle is for this machine.
func (l *Launcher) checkBundleFile(opts *installOptions) error {
	if _, err := os.Stat(opts.bundle); err != nil {
		return fmt.Errorf("The bundle %s cannot be read: %v.", opts.bundle, pathError(err))
	}
	sum, err := l.bundleChecksum(l.hostArch(), opts.sha256)
	opts.sha256 = sum
	return err
}

func (l *Launcher) bundleChecksum(arch, supplied string) (string, error) {
	if want := l.info.Bundles[arch]; want != "" {
		if supplied != "" && !strings.EqualFold(supplied, want) {
			return "", errors.New("The --sha256 checksum differs from the checksum compiled into this release.")
		}
		return want, nil
	}
	if supplied == "" {
		return "", errors.New("There is no compiled-in bundle checksum. Give the expected checksum with --sha256 HEX.")
	}
	fmt.Fprintln(l.out, "Warning: Fartex is trusting this bundle on your word using the checksum you supplied.")
	return strings.ToLower(supplied), nil
}

func pathError(err error) string {
	if pe, ok := err.(*os.PathError); ok {
		return pe.Err.Error()
	}
	return err.Error()
}

// prepareBundle reads the bundle once. It checks the checksum of the whole file
// and of every member, and writes the members to a private temporary folder.
// Nothing is loaded into the engine before all checks passed.
func (r *installRun) prepareBundle(ctx context.Context) error {
	l := r.l
	dir := filepath.Join(r.home, "bundle-"+randomSuffix())
	if err := r.step("tmp", dir, nil, func(map[string]string) error {
		manifest, err := release.ReadBundle(r.opts.bundle, r.opts.sha256, dir)
		if err != nil {
			return fmt.Errorf("%s", capitalFirst(err.Error()))
		}
		r.bundleDir = dir
		engineArch := l.engineArch(ctx)
		if engineArch == "" {
			engineArch = l.hostArch()
		}
		if manifest.Arch != engineArch {
			_ = os.RemoveAll(dir)
			return fmt.Errorf("the bundle is for %s processors, but this machine's container engine is %s. Use the bundle for %s", manifest.Arch, engineArch, engineArch)
		}
		if manifest.Version != r.version {
			_ = os.RemoveAll(dir)
			return fmt.Errorf("the bundle is for Fartex %s, but this program is version %s", manifest.Version, r.version)
		}
		members := make(map[string]release.Member, len(manifest.Images))
		for _, member := range manifest.Images {
			if _, repeated := members[member.Ref]; repeated {
				return errors.New("the bundle contains a repeated image reference")
			}
			members[member.Ref] = member
		}
		// A full amd64 bundle can also install an ordinary kit. Leave its
		// verified, unselected analysis images outside the container engine.
		for ref, member := range members {
			if slices.ContainsFunc(r.items, func(item imageItem) bool { return item.local == ref }) {
				continue
			}
			service, _, _ := strings.Cut(ref, ":")
			service = strings.TrimPrefix(service, "fartex-")
			pin, known := l.info.Image(service)
			if ref != "fartex-"+service+":"+r.version || !slices.Contains(analysisServices[:], service) || !known || pin.Config != member.Config || pin.Manifest != member.Manifest {
				return errors.New("the bundle does not contain the expected set of images")
			}
		}
		for i := range r.items {
			item := &r.items[i]
			member, ok := members[item.local]
			if !ok {
				if item.optional {
					continue
				}
				return fmt.Errorf("the bundle is missing the expected image %s", item.name)
			}
			if item.own {
				service := strings.TrimPrefix(item.name, "fartex-")
				if pin, ok := l.info.Image(service); ok && (member.Manifest != pin.Manifest || member.Config != pin.Config) {
					return fmt.Errorf("the bundle image %s does not match the digests compiled into this release", item.name)
				}
			}
			item.archive = release.MemberPath(dir, member)
			item.manifest = member
			if tagRef, digest, pinned := strings.Cut(item.local, "@"); pinned && !item.own {
				// Older engines expose the imported image by tag and config ID.
				item.local = tagRef
				item.want = nil
				manifestDigest, config, err := release.ArchiveImageDigests(item.archive, "linux", engineArch)
				if err != nil || config != member.Config || manifestDigest != "" && manifestDigest != member.Manifest {
					return fmt.Errorf("the bundle image %s does not match its manifest metadata", item.name)
				}
				for _, id := range []string{digest, manifestDigest, config} {
					if id != "" {
						item.want = append(item.want, id)
					}
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return nil
}

func capitalFirst(text string) string {
	if text == "" {
		return text
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

// osIDs returns the ID and the ID_LIKE words of the text of /etc/os-release.
func osIDs(osRelease string) []string {
	fields := map[string]string{}
	for _, line := range strings.Split(osRelease, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok {
			fields[key] = strings.Trim(value, `"'`)
		}
	}
	return append([]string{fields["ID"]}, strings.Fields(fields["ID_LIKE"])...)
}

// composeCommand returns the command that installs Compose v2 (the Compose provider that Fartex supports with
// Podman) from the packages of the distribution.
func composeCommand(osRelease string) (string, bool) {
	for _, id := range osIDs(osRelease) {
		switch id {
		case "ubuntu":
			return "apt-get update && apt-get install -y docker-compose-v2", true
		case "debian", "raspbian":
			return "apt-get update && apt-get install -y docker-compose", true
		case "fedora", "rhel", "centos", "rocky", "almalinux":
			return "dnf install -y docker-compose", true
		case "alpine":
			return "apk add docker-cli-compose", true
		case "opensuse", "opensuse-leap", "opensuse-tumbleweed", "suse", "sles":
			return "zypper install -y docker-compose", true
		case "arch", "manjaro":
			return "pacman -S --noconfirm docker-compose", true
		}
	}
	return "", false
}
