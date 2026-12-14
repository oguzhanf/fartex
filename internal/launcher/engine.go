package launcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/release"
)

const composeProjectLabel = "com.docker.compose.project=" + projectName

// rtName is the name of the container runtime as the user knows it.
func (l *Launcher) rtName() string {
	if l.isPodman() {
		return "Podman"
	}
	return "Docker"
}

func (l *Launcher) isPodman() bool { return l.runtime.executable == "podman" }

func validRuntime(name string) bool { return name == "docker" || name == "podman" }

var imageRefPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/@-]{0,511}$`)
var imageDigestPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

func normalImageRef(ref string) string {
	ref = strings.TrimPrefix(ref, "docker.io/library/")
	if strings.HasPrefix(ref, "localhost/fartex-") {
		ref = strings.TrimPrefix(ref, "localhost/")
	}
	return ref
}

func localFartexService(ref string) string {
	for _, service := range slices.Concat(release.Services[:], analysisServices[:]) {
		if tag, ok := strings.CutPrefix(ref, "fartex-"+service+":"); ok && validImageTag.MatchString(tag) {
			return service
		}
	}
	return ""
}

func (l *Launcher) allowedJournalImage(step journalStep, ref string) bool {
	if !imageRefPattern.MatchString(ref) {
		return false
	}
	ref = normalImageRef(ref)
	for _, pinned := range kitImages() {
		tag, _, _ := strings.Cut(pinned, "@")
		if ref == normalImageRef(pinned) || ref == normalImageRef(tag) {
			return true
		}
	}
	if localFartexService(ref) != "" && (step.Op == "loaded" && step.Data["created"] == "true" || step.Op == "image" && ref == step.Key) {
		return true
	}
	if step.Op == "loaded" {
		return step.Data["created"] == "true" && imageDigestPattern.MatchString(ref) && ref == step.Data["digest"]
	}
	service := localFartexService(step.Key)
	if service == "" || ref != step.Data["pulled"] {
		return false
	}
	repo, digest, _ := strings.Cut(ref, "@")
	registry, name, ok := strings.Cut(repo, "/fartex-"+service)
	return ok && name == "" && release.ValidRegistryPath(registry) &&
		imageDigestPattern.MatchString(digest) && slices.Contains(strings.Split(step.Data["want"], ","), digest)
}

// infoFormat is the format string for a field of "info". Docker and Podman
// name the fields differently.
func (l *Launcher) infoFormat(field string) string {
	if l.isPodman() {
		switch field {
		case "memory":
			return "{{.Host.MemTotal}}"
		case "arch":
			return "{{.Host.Arch}}"
		case "rootless":
			return "{{.Host.Security.Rootless}}"
		}
	}
	switch field {
	case "memory":
		return "{{.MemTotal}}"
	case "arch":
		return "{{.Architecture}}"
	case "rootless":
		return "{{range .SecurityOptions}}{{.}} {{end}}"
	}
	return ""
}

// labelFormat prints the name and the compose project of a volume or network. Docker only: Podman does not read
// labels through a template (see checkResourcePodman).
func (l *Launcher) labelFormat() string {
	return "{{.Name}}\t{{.Label \"com.docker.compose.project\"}}"
}

// normalizeArch turns the architecture names that engines report into the Go names.
func normalizeArch(arch string) string {
	switch strings.ToLower(strings.TrimSpace(arch)) {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	}
	return strings.ToLower(strings.TrimSpace(arch))
}

func (l *Launcher) engineArch(ctx context.Context) string {
	result := l.probeContainer(ctx, "info", "--format", l.infoFormat("arch"))
	if !result.ok() {
		return ""
	}
	arch := normalizeArch(result.stdout)
	if arch != "amd64" && arch != "arm64" {
		return ""
	}
	return arch
}

func (l *Launcher) saveInstallation(ctx context.Context, home string, inst installation, port int, release string, endpoint endpointRequest) (installation, error) {
	result := l.probeContainer(ctx, "info", "--format", l.infoFormat("rootless"))
	inst.approvalRootless = result.ok() && (strings.TrimSpace(result.stdout) == "true" || slices.Contains(strings.Fields(result.stdout), "name=rootless"))
	return saveInstallation(home, inst, port, release, endpoint)
}

// imageID returns the ID the engine reports for an image reference, always with
// the sha256: prefix (Podman prints the bare hexadecimal digest).
func (l *Launcher) imageID(ctx context.Context, ref string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	result := l.containerCommand(ctx, "image", "inspect", "--format", "{{.Id}}", ref)
	if !result.ok() {
		return "", false
	}
	id := strings.TrimSpace(result.stdout)
	if id == "" {
		return "", false
	}
	if !strings.HasPrefix(id, "sha256:") {
		id = "sha256:" + id
	}
	return id, true
}

func (l *Launcher) pullImage(ctx context.Context, ref string) commandResult {
	if l.isPodman() {
		ref = qualifiedImageName(ref)
	}
	return l.containerCommand(ctx, "pull", "--quiet", ref)
}

// qualifiedImageName gives the full name of an image that has no registry host in
// it. Docker reads such a name as Docker Hub. Podman reads it through the
// unqualified-search registries of the machine, and some machines (Debian) have
// none, so the pull fails. A name with a host is left as it is.
func qualifiedImageName(ref string) string {
	first, _, found := strings.Cut(ref, "/")
	switch {
	case !found:
		return "docker.io/library/" + ref
	case strings.ContainsAny(first, ".:") || first == "localhost":
		return ref
	default:
		return "docker.io/" + ref
	}
}

func (l *Launcher) tagImage(ctx context.Context, source, target string) commandResult {
	return l.containerCommand(ctx, "tag", source, target)
}

func (l *Launcher) removeImage(ctx context.Context, ref string) commandResult {
	return l.containerCommand(ctx, "image", "rm", ref)
}

func (l *Launcher) loadArchive(ctx context.Context, path string) commandResult {
	return l.containerCommand(ctx, "load", "-i", path)
}

// projectResources lists the containers, networks and volumes that carry the
// Fartex compose project label. Only these are ever removed.
func (l *Launcher) projectResources(ctx context.Context, identity ...string) (containers, networks, volumes []string, ok bool) {
	list := func(args ...string) ([]string, bool) {
		ctx, cancel := context.WithTimeout(ctx, commandTimeout)
		defer cancel()
		result := l.containerCommand(ctx, args...)
		if !result.ok() {
			return nil, false
		}
		var out []string
		for _, line := range strings.Split(result.stdout, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				out = append(out, line)
			}
		}
		return out, true
	}
	label := composeProjectLabel
	if len(identity) > 0 {
		label = identity[0]
	}
	var ok1, ok2, ok3 bool
	containers, ok1 = list("ps", "-a", "-q", "--filter", "label="+label)
	networks, ok2 = list("network", "ls", "--format", "{{.Name}}", "--filter", "label="+label)
	volumes, ok3 = list("volume", "ls", "-q", "--filter", "label="+label)
	return containers, networks, volumes, ok1 && ok2 && ok3
}

// removeProject removes the containers and networks of the Fartex project, and
// the volumes named in volumes (the ones this install made). It works without
// the compose files, so it also cleans up after a half-written state.
func (l *Launcher) removeProject(ctx context.Context, home string, volumes []string) error {
	ctx = context.WithoutCancel(ctx)
	inst, err := loadInstallation(home)
	if err != nil {
		return err
	}
	if err := l.projectOwner(ctx, home, inst, true); err != nil {
		return err
	}
	var filter []string
	if inst.state != nil && inst.state.InstallID != "" {
		filter = []string{installOwnerLabel + "=" + inst.state.InstallID}
	}
	containers, networks, existing, ok := l.projectResources(ctx, filter...)
	if !ok {
		return fmt.Errorf("%s could not list the Fartex resources", l.rtName())
	}
	var firstErr error
	note := func(r commandResult) {
		if !r.ok() && firstErr == nil {
			firstErr = fmt.Errorf("%s could not remove a resource: %s", l.rtName(), firstLine(r.stderr))
		}
	}
	for _, id := range containers {
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		note(l.containerCommand(c, "rm", "-f", "-v", id))
		cancel()
	}
	for _, name := range networks {
		c, cancel := context.WithTimeout(ctx, commandTimeout)
		note(l.containerCommand(c, "network", "rm", name))
		cancel()
	}
	for _, name := range volumes {
		for _, have := range existing {
			if have == name {
				c, cancel := context.WithTimeout(ctx, commandTimeout)
				note(l.containerCommand(c, "volume", "rm", name))
				cancel()
			}
		}
	}
	return firstErr
}

var versionPattern = regexp.MustCompile(`(\d+)\.(\d+)(?:\.(\d+))?`)

// parseVersion returns the first version number in text.
func parseVersion(text string) (major, minor int, ok bool) {
	m := versionPattern.FindStringSubmatch(text)
	if m == nil {
		return 0, 0, false
	}
	major, _ = strconv.Atoi(m[1])
	minor, _ = strconv.Atoi(m[2])
	return major, minor, true
}

func versionAtLeast(text string, major, minor int) bool {
	a, b, ok := parseVersion(text)
	return ok && (a > major || (a == major && b >= minor))
}

// Minimum versions. Compose 2.20 is the first with the long form of depends_on
// that the kit file uses reliably.
const (
	minDocker  = "24.0"
	minPodman  = "4.9" // the oldest Podman that was tried (4.9.3); the tmpfs option U of the Podman overlay works there
	minCompose = "2.20"
)

// hostArch is the architecture of the launcher itself.
func (l *Launcher) hostArch() string {
	if l.goarch != "" {
		return l.goarch
	}
	return runtime.GOARCH
}

func (l *Launcher) hostOS() string {
	if l.goos != "" {
		return l.goos
	}
	return runtime.GOOS
}

// listImageRefs returns every named image on the machine: reference to ID. A
// reference without a name (<none>) is left out.
func (l *Launcher) listImageRefs(ctx context.Context) (map[string]string, bool) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result := l.containerCommand(ctx, "image", "ls", "--no-trunc", "--format", "{{.Repository}}:{{.Tag}} {{.ID}}")
	if !result.ok() {
		return nil, false
	}
	refs := map[string]string{}
	for _, line := range strings.Split(result.stdout, "\n") {
		ref, id, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		if !strings.HasPrefix(id, "sha256:") {
			id = "sha256:" + id
		}
		if strings.Contains(ref, "<none>") {
			// An image without a name is listed under its ID.
			ref = id
		}
		refs[ref] = id
	}
	return refs, true
}

func (l *Launcher) resolveExecutable(name string) string {
	path, err := l.lookPath(name)
	if err != nil || !filepath.IsAbs(path) {
		return ""
	}
	// Canonicalize the trusted lookup result. On Fedora, login and local
	// shells may find the same binary through the linked bin and sbin.
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

func (l *Launcher) pinCompose(ctx context.Context) {
	if !l.isPodman() || l.runtime.path == "" {
		return
	}
	candidates := []string{"docker-compose"}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".docker", "cli-plugins", "docker-compose"))
	}
	switch runtime.GOOS {
	case "linux":
		for _, dir := range []string{"/usr/local/lib/docker", "/usr/local/libexec/docker", "/usr/lib/docker", "/usr/libexec/docker"} {
			candidates = append(candidates, filepath.Join(dir, "cli-plugins", "docker-compose"))
		}
	case "darwin":
		candidates = append(candidates, "/Applications/Docker.app/Contents/Resources/cli-plugins/docker-compose")
	case "windows":
		if dir := os.Getenv("ProgramFiles"); filepath.IsAbs(dir) {
			candidates = append(candidates, filepath.Join(dir, "Docker", "Docker", "resources", "cli-plugins", "docker-compose.exe"))
		}
	}
	for _, candidate := range candidates {
		provider := l.resolveExecutable(candidate)
		if provider == "" {
			continue
		}
		probeCtx, cancel := context.WithTimeout(ctx, commandTimeout)
		result := runCommand(l.runtime.context(probeCtx), l.runner, provider, "version")
		cancel()
		if result.ok() && strings.HasPrefix(firstLine(result.stdout), "Docker Compose ") &&
			versionAtLeast(result.stdout, mustInt(minCompose, 0), mustInt(minCompose, 1)) {
			l.runtime.provider = provider
			return
		}
	}
}

func (l *Launcher) runtimeRunning(ctx context.Context) bool {
	info := l.probeContainer(ctx, "info", "--format", l.infoFormat("memory"))
	return info.ok() && isPositiveNumber(info.stdout)
}
func sameExecutablePath(a, b string) bool {
	return a == b || (runtime.GOOS == "windows" && strings.EqualFold(a, b))
}

func savedEngine(state *savedState, j *journal) (name, path string, err error) {
	if state != nil {
		name, path = state.Runtime, state.RuntimePath
	}
	valid := func(name, path string) bool {
		return (validRuntime(name) || (name == "" && path == "")) && (path == "" || filepath.IsAbs(path))
	}
	if !valid(name, path) {
		return "", "", fmt.Errorf("the state names an invalid container engine")
	}
	for _, step := range j.stepsFrom(0) {
		if step.Op != "home" {
			continue
		}
		jName, jPath := step.Data["runtime"], step.Data["runtimePath"]
		if !valid(jName, jPath) {
			return "", "", fmt.Errorf("the journal names an invalid container engine")
		}
		if (name != "" && jName != "" && name != jName) ||
			(path != "" && jPath != "" && !sameExecutablePath(path, jPath)) {
			return "", "", fmt.Errorf("the state and journal name different container engines")
		}
		if name == "" {
			name = jName
		}
		if path == "" {
			path = jPath
		}
	}
	if state != nil && name == "" {
		name = "docker" // Legacy state predates Podman support.
	}
	return name, path, nil
}

func (l *Launcher) configureRuntime(ctx context.Context, state *savedState, j *journal, wanted string) (bool, error) {
	name, recorded, err := savedEngine(state, j)
	if err != nil {
		return false, err
	}
	if name == "" {
		return l.selectRuntime(ctx, wanted), nil
	}
	if wanted != "" && wanted != name {
		return false, fmt.Errorf("this installation uses the %s engine. Use --engine %s", name, name)
	}
	path := l.resolveExecutable(name)
	if path == "" || (recorded != "" && !sameExecutablePath(path, recorded)) {
		return false, fmt.Errorf("the saved %s engine cannot be found at its original path. Restore that engine and its PATH entry, then try again", name)
	}
	l.runtime = containerRuntime{executable: name, path: path}
	l.pinCompose(ctx)
	return true, nil
}

func (l *Launcher) checkRuntime(state *savedState, j *journal) error {
	name, path, err := savedEngine(state, j)
	if err != nil {
		return err
	}
	if (name != "" && name != l.runtime.executable) || (path != "" && !sameExecutablePath(path, l.runtime.path)) {
		return fmt.Errorf("the saved container engine differs from the engine selected earlier. Run the command again with the original engine on PATH")
	}
	return nil
}

func (l *Launcher) chooseRuntime(ctx context.Context, home string, inst installation) error {
	j, err := readJournalState(home, installJournalName, true)
	if err != nil {
		return fmt.Errorf("the install journal could not be read while checking the saved engine")
	}
	_, err = l.configureRuntime(ctx, inst.state, j, "")
	return err
}

func (l *Launcher) runtimeError(err error) int {
	fmt.Fprintf(l.out, "Fartex could not select a container engine: %s.\n", err)
	return 1
}
