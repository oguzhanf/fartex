package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	kit "github.com/oguzhanf/fartex/deploy/compose"
	"github.com/oguzhanf/fartex/internal/release"
)

// installerCommand handles the commands of the installer. It returns false for
// a command that it does not know.
func (l *Launcher) installerCommand(ctx context.Context, args []string) (int, bool) {
	if len(args) == 0 {
		return 0, false
	}
	switch args[0] {
	case "install":
		return l.cmdInstall(ctx, args[1:]), true
	case "update":
		return l.cmdUpdate(ctx, args[1:]), true
	case "backup":
		return l.cmdBackup(ctx, args[1:]), true
	case "restore":
		return l.cmdRestore(ctx, args[1:]), true
	case "uninstall":
		return l.cmdUninstall(ctx, args[1:]), true
	case "bundle":
		return l.cmdBundle(ctx, args[1:]), true
	case "connect":
		return l.cmdConnect(ctx, args[1:]), true
	case "doctor":
		return l.cmdDoctor(ctx, args[1:]), true
	}
	return 0, false
}

func (l *Launcher) versionString() string { return l.info.Version }

func (l *Launcher) cmdDoctor(ctx context.Context, args []string) int {
	options, ok := parseDoctorOptions(args)
	if !ok {
		fmt.Fprintln(l.out, "Usage: fartex doctor [--json] [--fix] [--check-update]")
		return 2
	}
	home, err := stateHomePath()
	if err != nil {
		fmt.Fprintln(l.out, "The Fartex state directory could not be located. Set FARTEX_HOME to a valid directory.")
		return 1
	}
	if options.fix && l.applyFixes(home) && !options.json {
		fmt.Fprintf(l.out, "Fixed: %s is now private.\n", home)
	}
	var inst installation
	stateErr := validateStateHome(home)
	if stateErr == nil {
		inst, stateErr = loadInstallation(home)
		if stateErr == nil {
			if err := l.chooseRuntime(ctx, home, inst); err != nil {
				return l.runtimeError(err)
			}
		}
	}
	return l.doctorReport(ctx, home, inst, stateErr, options)
}

// selectRuntime picks the container runtime: the one asked for, or Docker, or
// Podman, taking the first that answers. When none answers it keeps the first
// that is installed, so the messages name the engine that the person has.
func (l *Launcher) selectRuntime(ctx context.Context, wanted string) (installed bool) {
	candidates := []string{"docker", "podman"}
	if wanted != "" {
		if !validRuntime(wanted) {
			return false
		}
		candidates = []string{wanted}
	}
	var firstInstalled, firstPath string
	for _, name := range candidates {
		l.runtime = containerRuntime{executable: name, path: l.resolveExecutable(name)}
		if l.runtime.path == "" || !l.probeContainer(ctx, "--version").ok() {
			continue
		}
		if firstInstalled == "" {
			firstInstalled = name
			firstPath = l.runtime.path
		}
		if l.runtimeRunning(ctx) {
			l.pinCompose(ctx)
			return true
		}
	}
	if firstInstalled != "" {
		if l.runtime.executable != firstInstalled {
			l.runtime = containerRuntime{executable: firstInstalled, path: firstPath}
		}
		l.pinCompose(ctx)
		return true
	}
	l.runtime = containerRuntime{executable: candidates[0]}
	return false
}

func (l *Launcher) cmdInstall(ctx context.Context, args []string) int {
	opts, message := parseInstallOptions(args)
	if message != "" {
		fmt.Fprintln(l.out, message)
		return 2
	}
	if opts.host != "" {
		return l.installRemote(ctx, opts)
	}
	home, err := stateHome()
	if err != nil {
		var access *stateAccessError
		if errors.As(err, &access) {
			return l.statePermissionError(err)
		}
		fmt.Fprintln(l.out, "The Fartex state directory could not be located. Set FARTEX_HOME to a valid directory.")
		return 1
	}
	return l.install(ctx, home, opts)
}

// imageItem is one image that the install needs.
type imageItem struct {
	name     string // fartex-api, postgres, ...
	local    string // the name the kit file uses
	pullRef  string // what to pull (by digest)
	want     []string
	own      bool
	existed  bool
	archive  string // path of the verified archive, when installing from a bundle
	manifest release.Member
	optional bool
}

func (l *Launcher) imageItems(version string, registry string, analysis ...bool) []imageItem {
	var items []imageItem
	services := release.Services[:]
	if len(analysis) > 0 && analysis[0] {
		services = slices.Concat(services, analysisServices[:])
	}
	for _, service := range services {
		item := imageItem{name: "fartex-" + service, local: "fartex-" + service + ":" + version, own: true,
			optional: slices.Contains(analysisServices[:], service)}
		if image, ok := l.info.Image(service); ok {
			item.want = []string{image.Manifest, image.Config}
			path := l.info.Registry
			if registry != "" {
				path = registry
			}
			item.pullRef = path + "/fartex-" + service + "@" + image.Manifest
		}
		items = append(items, item)
	}
	for _, ref := range kitImages() {
		name, _, _ := strings.Cut(ref, ":")
		name = filepath.Base(name)
		items = append(items, imageItem{name: name, local: ref, pullRef: ref})
	}
	return items
}

var kitImagePattern = regexp.MustCompile(`image:\s*(\S+@sha256:[0-9a-f]{64})`)

// kitImages lists the images of other publishers that the kit file pins by digest.
func kitImages() []string {
	var refs []string
	for _, match := range kitImagePattern.FindAllStringSubmatch(kit.Kit+"\n"+kit.Model, -1) {
		if !slices.Contains(refs, match[1]) {
			refs = append(refs, match[1])
		}
	}
	return refs
}

func (item imageItem) accepts(id string) bool {
	if len(item.want) == 0 {
		return true
	}
	return slices.Contains(item.want, id)
}

func (l *Launcher) install(ctx context.Context, home string, opts installOptions) int {
	if opts.rollback {
		return l.installRollbackCommand(ctx, home)
	}
	version := l.info.Version
	if !validImageTag.MatchString(version) {
		fmt.Fprintln(l.out, "This fartex program has no valid version, so it cannot install. Use a release build.")
		return 1
	}
	if opts.bundle != "" && !l.info.HasDigests() && opts.sha256 == "" {
		fmt.Fprintln(l.out, "This is a development build. Give the bundle's checksum with --sha256 HEX.")
		return 1
	}
	inst, err := loadInstallation(home)
	if err != nil {
		return l.stateError()
	}
	j, err := readJournalSnapshot(home, installJournalName)
	if err != nil {
		return l.stateError()
	}
	found, err := l.configureRuntime(ctx, inst.state, j, opts.runtimeName)
	if err != nil {
		return l.runtimeError(err)
	}
	if !found {
		return l.noRuntime(ctx, home, opts)
	}
	analysis, err := l.analysisSelection(ctx, inst)
	if err != nil {
		fmt.Fprintln(l.out, err.Error())
		return 1
	}
	if inst.state != nil && inst.state.Images.API != apiImage+version {
		fmt.Fprintf(l.out, "Fartex %s is installed here, and this program is version %s. Run fartex update to change the version, or fartex uninstall to remove it.\n",
			strings.TrimPrefix(inst.state.Images.API, apiImage), version)
		return 1
	}
	if err := l.projectOwner(ctx, home, inst, false); errors.Is(err, errResourceOwner) {
		fmt.Fprintln(l.out, "The existing Fartex project does not belong to this state folder.")
		return 1
	}
	j.after = l.journalHook()
	resuming := j.incomplete()
	if resuming {
		fmt.Fprintln(l.out, "An earlier install did not finish. Fartex continues it. To undo it instead, run fartex install --rollback.")
	}
	// A finished install that is healthy needs nothing.
	if !resuming && inst.state != nil && inst.state.Analysis == analysis && len(j.records) > 0 {
		url := portalURL(inst.state.Port)
		if services, ok := l.services(ctx, home); ok && allHealthy(services) && secretsComplete(home) && l.ready(ctx, url) &&
			(!analysis || analysisInstallReady(home, inst, services)) &&
			(opts.port == 0 || opts.port == inst.state.Port) {
			fmt.Fprintf(l.out, "Fartex is already installed and running at %s.\n", url)
			l.signIn(ctx, home, url, opts.noOpen)
			return 0
		}
	}

	port := opts.port
	if port == 0 {
		port = inst.port()
	}
	items := l.imageItems(version, opts.registry, analysis)
	needPull := false
	for _, item := range items {
		if item.optional {
			continue
		}
		if id, present := l.imageID(ctx, item.local); !present || !item.accepts(id) {
			needPull = true
		}
	}
	checkOpts := checkOptions{offline: opts.bundle != "" || !needPull, registry: opts.registry, inspect: inst.state != nil, resuming: resuming}
	result := l.fullChecks(ctx, home, port, checkOpts)

	// Alternatives that the installer can take by itself, with a yes.
	for i, check := range result.checks {
		if check.ID == "port-free" && !check.OK && opts.port == 0 && inst.state == nil {
			if alt, ok := l.nextFreePort(port); ok {
				fmt.Fprintf(l.out, "Port %d is in use on this machine.\n", port)
				if l.confirm(opts, fmt.Sprintf("Use port %d instead?", alt), true) {
					port = alt
					result.checks[i] = Check{ID: "port-free", OK: true, Detail: fmt.Sprintf("using port %d", alt)}
					fmt.Fprintf(l.out, "Fartex will use port %d. The portal will be at %s.\n", alt, portalURL(alt))
				}
			}
		}
	}
	blocked := !result.passes()
	var registryDown bool
	for _, check := range result.checks {
		if check.ID == "registry" && !check.OK && needPull {
			registryDown = true
		}
	}
	if blocked || registryDown {
		for _, check := range result.checks {
			if check.OK || (check.Warn && !(check.ID == "registry" && registryDown)) {
				continue
			}
			fmt.Fprintln(l.out, check.Problem, check.Fix)
		}
		l.printAlternatives(result, registryDown)
		fmt.Fprintln(l.out, "Nothing was changed on this machine.")
		return 1
	}
	if !l.info.HasDigests() && opts.bundle == "" {
		for _, item := range items {
			if !item.own || item.optional {
				continue
			}
			if _, present := l.imageID(ctx, item.local); !present {
				fmt.Fprintf(l.out, "This is a development build, so it has no image digests to download. The image %s is not on this machine. Build it from the source (see docker build -f build/*.Dockerfile), or install a release build. Nothing was changed on this machine.\n", item.local)
				return 1
			}
		}
	}
	if opts.bundle != "" {
		if err := l.checkBundleFile(&opts); err != nil {
			fmt.Fprintln(l.out, err.Error(), "Nothing was changed on this machine.")
			return 1
		}
	}

	l.printPlan(ctx, home, port, version, items, opts, result, inst.state != nil)
	if opts.dryRun {
		fmt.Fprintln(l.out, "This was a dry run. Nothing was changed.")
		return 0
	}
	if !l.confirm(opts, "Install Fartex now?", false) {
		if !opts.yes && !l.stdinTTY() {
			fmt.Fprintln(l.out, "There is no terminal to ask you. Run again with --yes to install without questions, or --dry-run to see the plan.")
		}
		fmt.Fprintln(l.out, "Nothing was changed on this machine.")
		return 1
	}

	homeExisted := dirExists(home)
	if err := ensureStateHome(home); err != nil {
		fmt.Fprintln(l.out, "The Fartex state directory could not be created. Check write access or set FARTEX_HOME to a writable directory. Nothing was changed on this machine.")
		return 1
	}
	lock, err := lockInstallation(home)
	if err != nil {
		if !homeExisted {
			_ = os.Remove(home)
		}
		return l.lockError()
	}
	defer lock.Close()
	j, err = openJournal(home, installJournalName)
	if err != nil {
		return l.stateError()
	}
	inst, err = loadInstallation(home)
	if err != nil {
		return l.stateError()
	}
	if err := l.checkRuntime(inst.state, j); err != nil {
		return l.runtimeError(err)
	}
	if inst.state != nil && inst.state.Images.API != apiImage+version {
		fmt.Fprintln(l.out, "The installed version changed while the plan was open. Run the install again.")
		return 1
	}
	if err := l.projectOwner(ctx, home, inst, false); err != nil {
		fmt.Fprintln(l.out, "Fartex could not verify ownership of the project.")
		return 1
	}
	if selected, err := l.analysisSelection(ctx, inst); err != nil || selected != analysis {
		fmt.Fprintln(l.out, "The analysis configuration changed while the install plan was open. Run the install again.")
		return 1
	}
	if !analysis && inst.state != nil && inst.state.Analysis {
		if err := l.stopAnalysis(ctx, home); err != nil {
			fmt.Fprintln(l.out, err.Error())
			return 1
		}
	}
	inst.useAnalysis = &analysis
	j.after = l.journalHook()
	run := &installRun{l: l, opts: opts, home: home, j: j, port: port, version: version, items: items, homeExisted: homeExisted, startedAt: time.Now()}
	defer run.cleanupTemp()
	if err := run.execute(ctx, inst); err != nil {
		return run.fail(ctx, err)
	}
	return run.succeed(ctx)
}

func analysisInstallReady(home string, inst installation, services map[string]serviceStatus) bool {
	if !analysisConfigured(home) {
		return false
	}
	for _, name := range analysisSecretNames {
		if inst.roleSecrets[name] == "" {
			return false
		}
	}
	for _, name := range analysisServices {
		status := services[name]
		if status.State != "running" || (status.Health != "" && status.Health != "healthy") {
			return false
		}
	}
	return true
}

func (l *Launcher) journalHook() func(int, string) {
	if l.journalAfter != nil {
		return l.journalAfter
	}
	return journalAfterHook
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (l *Launcher) nextFreePort(from int) (int, bool) {
	for p := from + 1; p <= from+20 && p <= 65535; p++ {
		if l.portFree(p) {
			return p, true
		}
	}
	return 0, false
}

// confirm asks a yes or no question. With --yes the answer is yes. Without a
// terminal and without --yes the answer is no.
func (l *Launcher) confirm(opts installOptions, question string, defaultYes bool) bool {
	if opts.yes {
		return true
	}
	if !l.stdinTTY() {
		return false
	}
	if l.inReader == nil {
		l.inReader = newLineReader(l.in)
	}
	suffix := " [y/N] "
	if defaultYes {
		suffix = " [Y/n] "
	}
	fmt.Fprint(l.out, question+suffix)
	line, err := l.inReader.ReadString('\n')
	if err != nil && line == "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	case "n", "no":
		return false
	}
	return defaultYes
}

type installAnswers struct {
	Runtime  string `json:"runtime"`
	Port     int    `json:"port"`
	Registry string `json:"registry,omitempty"`
	Bundle   string `json:"bundle,omitempty"`
	Version  string `json:"version"`
}

func (l *Launcher) printPlan(ctx context.Context, home string, port int, version string, items []imageItem, opts installOptions, result preflightResult, existing bool) {
	var missing []string
	for _, item := range items {
		if id, present := l.imageID(ctx, item.local); !present || !item.accepts(id) {
			missing = append(missing, item.name)
		}
	}
	fmt.Fprintf(l.out, "Fartex %s will install on this machine as follows.\n", version)
	engine := l.rtName()
	if result.dockerVersion != "" {
		engine = result.dockerVersion
	}
	fmt.Fprintf(l.out, "  Container engine: %s\n", engine)
	fmt.Fprintf(l.out, "  State folder: %s (secrets, kit file, install journal)\n", home)
	fmt.Fprintf(l.out, "  Portal: %s, reachable from this machine only\n", portalURL(port))
	switch {
	case len(missing) == 0:
		fmt.Fprintln(l.out, "  Images: all present on this machine, nothing to download")
	case opts.bundle != "":
		fmt.Fprintf(l.out, "  Images: %d to load from the bundle %s (checked first)\n", len(missing), opts.bundle)
	default:
		path := l.info.Registry
		if opts.registry != "" {
			path = opts.registry
		}
		fmt.Fprintf(l.out, "  Images: %d to download by digest from %s and the publishers of the database and Velociraptor images\n", len(missing), path)
	}
	fmt.Fprintf(l.out, "  Disk: about 4 GB for the images, plus your case data. At least 20 GB must be free.\n")
	if opts.bundle == "" && len(missing) > 0 {
		fmt.Fprintf(l.out, "  Network: contacts %s only. No telemetry.\n", strings.Join(l.registryHostNames(opts), ", "))
	} else {
		fmt.Fprintln(l.out, "  Network: none needed. No telemetry.")
	}
	fmt.Fprintf(l.out, "  It creates: the state folder, %s containers, networks and volumes of the project %q. A journal records every step, so a failed install is undone.\n", l.rtName(), projectName)
	fmt.Fprintln(l.out, "  It does not change: your PATH, firewall, proxy, security software, or any system setting.")
	if existing {
		fmt.Fprintln(l.out, "  An earlier installation is here and is reused. Its data is kept.")
	}
}

func (l *Launcher) registryHostNames(opts installOptions) []string {
	var names []string
	for _, base := range l.registryHosts(checkOptions{registry: opts.registry}) {
		names = append(names, strings.TrimPrefix(strings.TrimPrefix(base, "https://"), "http://"))
	}
	return names
}

// installRun is one attempt to install. Each step is written to the journal
// before it runs and after it ran.
type installRun struct {
	l           *Launcher
	opts        installOptions
	home        string
	j           *journal
	port        int
	version     string
	items       []imageItem
	homeExisted bool
	startedAt   time.Time
	bundleDir   string
	undone      []string
}

// step writes the begin record, runs fn, and writes the done record.
func (r *installRun) step(op, key string, data map[string]string, fn func(map[string]string) error) error {
	id, err := r.j.begin(op, key, data)
	if err != nil {
		return fmt.Errorf("the install journal could not be written: %w", err)
	}
	// A resumed step keeps the facts of its first attempt.
	for _, s := range r.j.pending() {
		if s.ID == id {
			data = s.Data
		}
	}
	if err := fn(data); err != nil {
		return err
	}
	return r.j.done(id)
}

var stateNames = []string{"state.json", "kit.yaml", "podman.yaml", ownershipFile, "compose.env", "secrets.env", "endpoint.yaml", "model.yaml", "answers.json", connectorsFile, analysisFile, analysisPodmanFile}

func listNames(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func (r *installRun) execute(ctx context.Context, inst installation) error {
	l := r.l
	if err := r.step("home", r.home, map[string]string{
		"existed": fmt.Sprint(r.homeExisted), "runtime": l.runtime.executable, "runtimePath": l.runtime.path,
	}, func(map[string]string) error { return nil }); err != nil {
		return err
	}
	pre := strings.Join(filterNames(listNames(r.home)), ",")
	err := r.step("state", "files", map[string]string{"pre": pre}, func(map[string]string) error {
		local := r.opts.bundle != ""
		inst.useLocalImages = &local
		inst.useRuntime = l.runtime
		inst.imagePins = l.releaseImagePins()
		saved, err := l.saveInstallation(ctx, r.home, inst, r.port, r.version, endpointRequest{})
		if err != nil {
			return errors.New("the Fartex state files could not be written. Check that you have write access to the state directory")
		}
		inst = saved
		answers, _ := json.MarshalIndent(installAnswers{Runtime: l.runtime.executable, Port: r.port, Registry: r.opts.registry, Bundle: r.opts.bundle, Version: r.version}, "", "  ")
		return writeStateFile(r.home, "answers.json", append(answers, '\n'), false)
	})
	if err != nil {
		return err
	}
	if r.opts.bundle != "" {
		if err := r.prepareBundle(ctx); err != nil {
			return err
		}
	}
	if r.opts.bundle != "" {
		if refs, ok := l.listImageRefs(ctx); ok {
			names := make([]string, 0, len(refs))
			for ref := range refs {
				names = append(names, ref)
			}
			if err := r.step("images", "snapshot", map[string]string{"refs": strings.Join(names, "\n")}, func(map[string]string) error { return nil }); err != nil {
				return err
			}
		}
	}
	for i := range r.items {
		item := &r.items[i]
		data := map[string]string{"local": item.local, "pulled": item.pullRef, "want": strings.Join(item.want, ",")}
		if _, ok := l.imageID(ctx, item.local); ok {
			data["localExisted"] = "true"
		}
		if _, ok := l.imageID(ctx, item.pullRef); ok || item.pullRef == "" {
			data["pulledExisted"] = "true"
		}
		if err := r.step("image", item.local, data, func(map[string]string) error { return r.ensureSelectedImage(ctx, item) }); err != nil {
			return err
		}
	}
	return r.startStack(ctx, inst)
}

func (r *installRun) ensureSelectedImage(ctx context.Context, item *imageItem) error {
	if item.optional && r.opts.bundle != "" && item.archive == "" {
		if id, present := r.l.imageID(ctx, item.local); !present || !item.accepts(id) {
			fmt.Fprintf(r.l.out, "The optional image %s is absent from the bundle. Case and custody installation continues.\n", item.name)
		}
		return nil
	}
	err := r.ensureImage(ctx, item)
	if err != nil && item.optional && ctx.Err() == nil {
		fmt.Fprintf(r.l.out, "The optional image %s could not be prepared. Case and custody installation continues.\n", item.name)
		return nil
	}
	return err
}

// filterNames drops names that are not state: the lock and the journal.
func filterNames(names []string) []string {
	var out []string
	for _, name := range names {
		if name == ".lock" || name == installJournalName || strings.HasPrefix(name, "bundle-") || strings.HasPrefix(name, "signin-") {
			continue
		}
		out = append(out, name)
	}
	return out
}

func (r *installRun) startStack(ctx context.Context, inst installation) error {
	l := r.l
	_, _, volumes, _ := l.projectResources(ctx)
	return r.step("stack", projectName, map[string]string{"volumes": strings.Join(volumes, ",")}, func(map[string]string) error {
		if !l.checkResources(ctx, r.home, inst) {
			return errors.New("an engine resource that Fartex needs belongs to another project")
		}
		startup, cancel := context.WithTimeout(ctx, 5*startupTimeout/3)
		defer cancel()
		result := l.compose(startup, r.home, "up", "-d")
		if !result.ok() {
			l.showComposeError(result.stderr, inst.secrets())
			l.showFailureLogs(ctx, r.home, "", inst.secrets(), result)
			return fmt.Errorf("the Fartex services could not be started by %s Compose", l.rtName())
		}
		ready, failed := l.waitReady(startup, r.home, portalURL(r.port), r.port)
		if !ready {
			l.showFailureLogs(ctx, r.home, failed, inst.secrets(), result)
			return fmt.Errorf("the %s service did not start or become ready", failed)
		}
		return nil
	})
}

// showFailureLogs prints the recent logs of the service that failed.
func (l *Launcher) showFailureLogs(ctx context.Context, home, failed string, secrets []string, result commandResult) {
	cleanup := context.WithoutCancel(ctx)
	diagnostics, cancel := context.WithTimeout(cleanup, commandTimeout)
	defer cancel()
	if failed == "" {
		services, _ := l.services(diagnostics, home)
		failed = failedService(services, result.stdout+"\n"+result.stderr)
	}
	for _, service := range append(slices.Clone(initServices[:]), serviceNames[:]...) {
		if failed == "" || service == failed {
			l.showLogs(diagnostics, home, service, secrets)
		}
	}
}

func (r *installRun) succeed(ctx context.Context) int {
	l := r.l
	if err := r.j.complete(); err != nil {
		fmt.Fprintln(l.out, "The install finished, but its journal could not be closed. Run fartex install again to check.")
		return 1
	}
	r.j.close()
	url := portalURL(r.port)
	fmt.Fprintf(l.out, "Fartex is installed and running. It took %s. Open %s.\n", time.Since(r.startedAt).Round(time.Second), url)
	l.signIn(ctx, r.home, url, r.opts.noOpen)
	return 0
}

// ensureImage makes sure that the image of the item is on the machine and is the
// right one. It pulls by digest or loads from the verified bundle.
func (r *installRun) ensureImage(ctx context.Context, item *imageItem) error {
	l := r.l
	if id, present := l.imageID(ctx, item.local); present {
		if item.accepts(id) {
			return nil
		}
		return fmt.Errorf("the image name %s is already used by a different image on this machine, so Fartex did not replace it. Remove or rename that image, then run Fartex again", item.local)
	}
	if item.archive != "" {
		fmt.Fprintf(l.out, "Loading %s from the bundle.\n", item.name)
		return r.loadBundleImage(ctx, item)
	}
	if item.pullRef == "" {
		return fmt.Errorf("no way to get the image %s", item.local)
	}
	if err := r.pull(ctx, item); err != nil {
		return err
	}
	if item.pullRef != item.local {
		if result := l.tagImage(ctx, item.pullRef, item.local); !result.ok() {
			return fmt.Errorf("the image %s could not be named: %s", item.name, firstLine(result.stderr))
		}
	}
	return r.verify(ctx, item)
}

func (r *installRun) verify(ctx context.Context, item *imageItem) error {
	id, ok := r.l.imageID(ctx, item.local)
	if !ok || !item.accepts(id) {
		_ = r.l.removeImage(ctx, item.local)
		return fmt.Errorf("the image %s does not match the digest of this release, so Fartex refused it", item.name)
	}
	return nil
}

// tagLoaded names an image that was loaded from a bundle. The bundle says the
// digests that the image must have; an image with any other digest is refused.
func (r *installRun) tagLoaded(ctx context.Context, item *imageItem) error {
	l := r.l
	if _, ok := l.imageID(ctx, item.local); ok {
		return r.verify(ctx, item)
	}
	for _, id := range append(slices.Clone(item.want), item.manifest.Manifest, item.manifest.Config) {
		if id == "" {
			continue
		}
		if l.tagImage(ctx, id, item.local).ok() {
			return r.verify(ctx, item)
		}
	}
	return fmt.Errorf("the bundle did not give the image %s that this release needs", item.name)
}

const (
	pullAttempts = 4
	pullTimeout  = 20 * time.Minute
)

// pull downloads one image by digest. It tries again, with a growing wait, when
// the failure is the kind that goes away (a cut connection, a busy registry).
func (r *installRun) pull(ctx context.Context, item *imageItem) error {
	l := r.l
	wait := 2 * time.Second
	for attempt := 1; ; attempt++ {
		fmt.Fprintf(l.out, "Downloading %s (attempt %d of %d).\n", item.name, attempt, pullAttempts)
		pullCtx, cancel := context.WithTimeout(ctx, pullTimeout)
		result := l.pullImage(pullCtx, item.pullRef)
		cancel()
		if result.ok() {
			return nil
		}
		text := redact(result.stderr + "\n" + result.stdout)
		explain := explainPull(text, item.name)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !explain.transient || attempt == pullAttempts {
			return errors.New(explain.message)
		}
		fmt.Fprintf(l.out, "%s Trying again in %s. Downloaded layers are kept, so the download continues.\n", explain.short, wait)
		l.sleep(wait)
		wait *= 2
	}
}

type pullExplanation struct {
	transient bool
	short     string
	message   string
}

func explainPull(text, name string) pullExplanation {
	lower := strings.ToLower(text)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(lower, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("no space left", "disk quota"):
		return pullExplanation{message: fmt.Sprintf("the disk of the container engine is full, so the image %s could not be stored. Free disk space for the engine's storage, then run Fartex again", name)}
	case has("x509", "certificate", "tls: "):
		return pullExplanation{message: fmt.Sprintf("the image %s could not be downloaded because the secure connection was refused (a certificate problem). A firewall that inspects TLS traffic is the usual cause. Ask your network team for its root certificate and install it in the container engine's trust store. Fartex does not turn off certificate checks", name)}
	case has("toomanyrequests", "too many requests", "rate limit"):
		return pullExplanation{transient: true, short: "The registry says there are too many requests.",
			message: fmt.Sprintf("the image %s could not be downloaded because the registry limits requests from this address. Wait a while, or sign in to the registry with the engine's login command, or use an offline bundle", name)}
	case has("denied", "unauthorized", "authentication required", "not allowed"):
		return pullExplanation{message: fmt.Sprintf("this machine is not allowed to download the image %s (pull access denied). The release may not be published yet, or the registry needs a login", name)}
	case has("manifest unknown", "not found", "name unknown"):
		return pullExplanation{message: fmt.Sprintf("the registry does not have the image %s with the digest of this release. The release may not be published yet", name)}
	case has("digest", "invalid reference"):
		return pullExplanation{message: fmt.Sprintf("the image %s did not match its digest, so Fartex refused it", name)}
	case has("timeout", "timed out", "deadline", "connection reset", "connection refused", "eof", "temporary failure", "no such host", "broken pipe", "unreachable", "500", "502", "503", "504", "handshake"):
		return pullExplanation{transient: true, short: "The download was cut or the registry did not answer.",
			message: fmt.Sprintf("Fartex could not download the image %s. The network or the registry did not answer after several tries. Check your internet connection, proxy and firewall. Without internet, use an offline bundle: fartex install --bundle FILE --sha256 HEX. Or install on another machine with fartex install --host user@server", name)}
	}
	return pullExplanation{message: fmt.Sprintf("the image %s could not be downloaded: %s", name, firstLine(text))}
}

func (r *installRun) loadBundleImage(ctx context.Context, item *imageItem) error {
	l := r.l
	tags, err := release.ArchiveTags(item.archive)
	if err != nil {
		return err
	}
	for _, tag := range tags {
		if normalImageRef(tag) != normalImageRef(item.local) && normalImageRef(tag) != normalImageRef(item.pullRef) {
			return errors.New("the bundle declares an unexpected image name")
		}
	}
	before, ok := l.listImageRefs(ctx)
	if !ok {
		return errors.New("the engine could not list image names before loading the bundle")
	}
	result := l.loadArchive(ctx, item.archive)
	cleanup := context.WithoutCancel(ctx)
	after, ok := l.listImageRefs(cleanup)
	if !ok {
		return errors.New("the engine could not verify the loaded image names")
	}
	var loaded []string
	unexpected := false
	revertFailed := false
	for ref, id := range after {
		old, existed := before[ref]
		if existed && old == id {
			continue
		}
		isID := imageDigestPattern.MatchString(ref)
		if !existed && (normalImageRef(ref) == normalImageRef(item.local) || isID && item.accepts(id)) {
			loaded = append(loaded, ref)
			continue
		}
		unexpected = true
		if !imageRefPattern.MatchString(ref) {
			revertFailed = true
		} else if existed {
			revertFailed = !l.tagImage(cleanup, old, ref).ok() || revertFailed
		} else {
			revertFailed = !l.removeImage(cleanup, ref).ok() || revertFailed
		}
	}
	for _, ref := range loaded {
		id, err := r.j.begin("loaded", ref, map[string]string{"created": "true", "digest": after[ref], "local": item.local})
		if err != nil {
			return err
		}
		if err := r.j.done(id); err != nil {
			return err
		}
	}
	if unexpected {
		if revertFailed {
			return errors.New("the bundle loaded an unexpected image name and the engine could not revert all changes")
		}
		return errors.New("the bundle loaded an unexpected image name; Fartex reverted the unexpected tags")
	}
	if !result.ok() {
		return fmt.Errorf("the image %s could not be loaded from the bundle: %s", item.name, firstLine(result.stderr))
	}
	if err := r.tagLoaded(ctx, item); err != nil {
		return err
	}
	if pin := item.pullRef; pin != item.local && !item.own {
		// Some engines preserve RepoDigests after load. Confirm the kit reference
		// resolves to the same image wherever this metadata is available.
		if pinnedID, found := l.imageID(ctx, pin); found {
			localID, found := l.imageID(ctx, item.local)
			if !found || pinnedID != localID {
				return fmt.Errorf("the image %s does not match the digest pinned in the kit", item.name)
			}
		}
	}
	return nil
}
