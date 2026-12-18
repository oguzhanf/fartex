package launcher

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"
)

const updateUsage = "Usage: fartex update [--yes] [--allow-downgrade] [--bundle FILE [--sha256 HEX]] [--registry PATH] [--check]"
const restoreMarkerName = "restore-pending.json"

type restoreMarker struct {
	Backup string `json:"backup"`
	Data   bool   `json:"data"`
}

func pendingRestore(home string) bool {
	_, err := os.Lstat(filepath.Join(home, restoreMarkerName))
	return !errors.Is(err, os.ErrNotExist)
}

// updateFiles are the state files that an update changes and that rollback puts back.
var updateFiles = []string{"state.json", "compose.env", "kit.yaml", "podman.yaml", ownershipFile, "endpoint.yaml", "model.yaml", connectorsFile, analysisFile, analysisPodmanFile}

func (l *Launcher) cmdUpdate(ctx context.Context, args []string) int {
	var o installOptions
	var check bool
	flags := flag.NewFlagSet("update", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&o.allowDowngrade, "allow-downgrade", false, "")
	flags.BoolVar(&o.yes, "yes", false, "")
	flags.BoolVar(&check, "check", false, "")
	flags.BoolVar(&o.noOpen, "no-open", false, "")
	flags.StringVar(&o.bundle, "bundle", "", "")
	flags.StringVar(&o.sha256, "sha256", "", "")
	flags.StringVar(&o.registry, "registry", "", "")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		fmt.Fprintln(l.out, updateUsage)
		return 2
	}
	if check {
		l.reportUpdate(ctx)
		return 0
	}
	if o.sha256 != "" && o.bundle == "" {
		fmt.Fprintln(l.out, "--sha256 is for --bundle. "+updateUsage)
		return 2
	}
	if o.registry != "" && !validRegistryPath(o.registry) {
		fmt.Fprintln(l.out, "The registry path is not valid.")
		return 2
	}
	return l.update(ctx, o)
}

// compareVersions orders numeric versions and SemVer prerelease identifiers.
func compareVersions(a, b string) int {
	split := func(v string) ([]string, string) {
		version, _, _ := strings.Cut(strings.TrimPrefix(v, "v"), "+")
		core, pre, _ := strings.Cut(version, "-")
		return strings.Split(core, "."), pre
	}
	x, preA := split(a)
	y, preB := split(b)
	numeric := func(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }
	compareNumber := func(a, b string) int {
		a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		if len(a) < len(b) {
			return -1
		}
		if len(a) > len(b) {
			return 1
		}
		return strings.Compare(a, b)
	}
	for i := 0; i < 3; i++ {
		var left, right string
		if i < len(x) && numeric(x[i]) {
			left = x[i]
		}
		if i < len(y) && numeric(y[i]) {
			right = y[i]
		}
		if cmp := compareNumber(left, right); cmp != 0 {
			return cmp
		}
	}
	if preA == preB {
		return 0
	}
	if preA == "" {
		return 1
	}
	if preB == "" {
		return -1
	}
	partsA, partsB := strings.Split(preA, "."), strings.Split(preB, ".")
	for i := 0; i < min(len(partsA), len(partsB)); i++ {
		left, right := partsA[i], partsB[i]
		var cmp int
		switch leftNumeric, rightNumeric := numeric(left), numeric(right); {
		case leftNumeric && rightNumeric:
			cmp = compareNumber(left, right)
		case leftNumeric:
			cmp = -1
		case rightNumeric:
			cmp = 1
		default:
			cmp = strings.Compare(left, right)
		}
		if cmp != 0 {
			return cmp
		}
	}
	if len(partsA) < len(partsB) {
		return -1
	}
	if len(partsA) > len(partsB) {
		return 1
	}
	return 0
}

type updateRun struct {
	*installRun
	old        string
	backup     string
	prev       string
	oldInst    installation
	downDone   bool
	startedNew bool
}

func (l *Launcher) update(ctx context.Context, o installOptions) int {
	target := l.info.Version
	home, inst, ok := l.installedHome(ctx)
	if !ok {
		return 1
	}
	if !validImageTag.MatchString(target) || !releaseVersionPattern.MatchString(target) || !l.info.HasDigests() {
		fmt.Fprintln(l.out, "This is a development build. It cannot update an installation. Use a release build.")
		return 1
	}

	lock, err := lockState(home, true)
	if err != nil {
		return l.lockError()
	}
	defer lock.Close()
	inst, err = loadInstallation(home)
	if err != nil || inst.state == nil {
		return l.stateError()
	}
	j, err := openJournal(home, updateJournalName)
	if err != nil {
		return l.stateError()
	}
	j.after = l.journalHook()
	run := &updateRun{installRun: &installRun{l: l, opts: o, home: home, j: j, version: target, startedAt: time.Now()}}
	run.prev = filepath.Join(home, "update-prev")
	// An update that was cut off is undone first, whatever version the state names.
	if j.incomplete() || pendingRestore(home) {
		fmt.Fprintln(l.out, "An earlier update did not finish. Fartex undoes it first, so that the installation is back at the version it was.")
		ok := run.rollbackAll(ctx)
		if !ok {
			return 1
		}
		j, err = openJournal(home, updateJournalName)
		if err != nil {
			return l.stateError()
		}
		j.after = l.journalHook()
		run.j = j
		inst, err = loadInstallation(home)
		if err != nil || inst.state == nil {
			return l.stateError()
		}
	}
	old := strings.TrimPrefix(inst.state.Images.API, apiImage)
	if !releaseVersionPattern.MatchString(old) {
		fmt.Fprintln(l.out, "The installed version cannot be compared safely.")
		return 1
	}
	rollback := compareVersions(target, old) <= 0
	if rollback && !o.allowDowngrade {
		fmt.Fprintf(l.out, "Refused an older or equal version (%s installed, %s requested). An operator must explicitly use --allow-downgrade. Older versions may be incompatible with your data.\n", old, target)
		return 1
	}
	items := l.imageItems(target, o.registry, inst.state.Analysis)
	run.items, run.port, run.old, run.oldInst = items, inst.port(), old, inst

	needPull := false
	for _, item := range items {
		if item.optional {
			continue
		}
		if id, present := l.imageID(ctx, item.local); !present || !item.accepts(id) {
			needPull = true
		}
	}
	checks := l.fullChecks(ctx, home, inst.port(), checkOptions{offline: o.bundle != "" || !needPull, registry: o.registry, inspect: true, journalLocked: true})
	registryDown := false
	for _, c := range checks.checks {
		if c.ID == "registry" && !c.OK && needPull {
			registryDown = true
		}
	}
	if !checks.passes() || registryDown {
		for _, c := range checks.checks {
			if !c.OK && (!c.Warn || (c.ID == "registry" && registryDown)) {
				fmt.Fprintln(l.out, c.Problem, c.Fix)
			}
		}
		l.printAlternatives(checks, registryDown)
		fmt.Fprintln(l.out, "Nothing was changed. Fartex "+old+" is still installed.")
		return 1
	}
	if o.bundle != "" {
		if err := l.checkBundleFile(&o); err != nil {
			fmt.Fprintln(l.out, err.Error(), "Nothing was changed.")
			return 1
		}
		run.opts = o
	}
	fmt.Fprintf(l.out, "Fartex will be updated from %s to %s.\n", old, target)
	fmt.Fprintln(l.out, "  First it saves a backup of the database and the evidence. Then it gets the new images and checks them, stops Fartex, starts the new version (the database is migrated at that point) and waits until it is healthy.")
	fmt.Fprintf(l.out, "  If the new version does not become healthy, Fartex puts back version %s and the data from the backup. Downtime: a few minutes.\n", old)
	if !o.yes {
		if !l.stdinTTY() {
			fmt.Fprintln(l.out, "There is no terminal to ask you. Run again with --yes. Nothing was changed.")
			return 1
		}
		if !l.confirm(installOptions{}, "Update now?", false) {
			fmt.Fprintln(l.out, "Nothing was changed.")
			return 1
		}
	}
	if rollback {
		if err := logDowngrade(home, old, target); err != nil {
			fmt.Fprintln(l.out, "Cannot log --allow-downgrade. Update refused.")
			return 1
		}
		fmt.Fprintf(l.out, "WARNING: Operator used --allow-downgrade %s -> %s. Recorded in downgrade.log.\n", old, target)
	}
	defer run.cleanupTemp()
	if err := run.execute(ctx); err != nil {
		return run.fail(ctx, err)
	}
	return run.succeed(ctx)
}

const maxDowngradeRecord = 4096

// Check every link before appending. This detects inconsistent history, but
// a writer with access to the whole log can still replace or truncate it.
func downgradeChain(r io.Reader) (string, error) {
	prev := strings.Repeat("0", sha256.Size*2)
	reader := bufio.NewReaderSize(r, maxDowngradeRecord)
	for {
		line, err := reader.ReadSlice('\n')
		if err == io.EOF && len(line) == 0 {
			return prev, nil
		}
		if err != nil {
			return "", errors.New("incomplete or unreadable downgrade record")
		}
		body, digest, ok := strings.Cut(string(line[:len(line)-1]), " hash=")
		fields := strings.Split(body, " ")
		if !ok || len(fields) != 7 || fields[2] != "--allow-downgrade" || fields[4] != "->" ||
			!releaseVersionPattern.MatchString(fields[3]) || !releaseVersionPattern.MatchString(fields[5]) ||
			fields[6] != "prev="+prev || digest != fmt.Sprintf("%x", sha256.Sum256([]byte(body))) {
			return "", errors.New("invalid downgrade chain")
		}
		stamp, err := time.Parse(time.RFC3339, fields[0])
		if err != nil || stamp.UTC().Format(time.RFC3339) != fields[0] {
			return "", errors.New("invalid downgrade timestamp")
		}
		name, err := url.QueryUnescape(strings.TrimPrefix(fields[1], "operator="))
		if err != nil || name == "" || "operator="+url.QueryEscape(name) != fields[1] {
			return "", errors.New("invalid downgrade operator")
		}
		prev = digest
	}
}

// The installation lock serializes overrides. Persist the operator decision
// before starting an update, independently of its rollback journal.
func logDowngrade(home, old, target string) error {
	operator, err := user.Current()
	if err != nil || operator.Username == "" || !releaseVersionPattern.MatchString(old) || !releaseVersionPattern.MatchString(target) {
		return errors.New("invalid downgrade identity or version")
	}
	prefix := fmt.Sprintf("%s operator=%s --allow-downgrade %s -> %s prev=",
		time.Now().UTC().Format(time.RFC3339), url.QueryEscape(operator.Username), old, target)
	if len(prefix)+4*sha256.Size+len(" hash=\n") > maxDowngradeRecord {
		return errors.New("oversized downgrade record")
	}
	path := filepath.Join(home, "downgrade.log")
	flags := os.O_RDWR | os.O_APPEND
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		flags |= os.O_CREATE | os.O_EXCL
	} else if err != nil {
		return err
	} else if !info.Mode().IsRegular() || info.Size() == 0 {
		return errors.New("invalid downgrade log")
	}
	f, err := os.OpenFile(path, flags, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || info != nil && (!os.SameFile(info, opened) || info.Size() != opened.Size()) {
		return errors.New("downgrade log changed while opening")
	}
	prev, err := downgradeChain(f)
	if err != nil {
		return err
	}
	body := prefix + prev
	if _, err := fmt.Fprintf(f, "%s hash=%x\n", body, sha256.Sum256([]byte(body))); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return syncStateDir(home)
}

func (u *updateRun) execute(ctx context.Context) error {
	l, home := u.l, u.home
	inst := u.oldInst
	// 1. A backup. Without it nothing else happens.
	u.backup = filepath.Join(home, "backups", "pre-update-"+u.old+"-"+time.Now().UTC().Format("20060102T150405Z")+backupExtension)
	if err := u.step("backup", u.backup, nil, func(map[string]string) error {
		fmt.Fprintln(l.out, "Saving a backup first.")
		if err := l.createBackup(ctx, home, inst, u.backup, ""); err != nil {
			return fmt.Errorf("the backup before the update failed (%s), so Fartex did not change anything", redact(err.Error(), inst.secrets()...))
		}
		return nil
	}); err != nil {
		return err
	}
	// 2. A copy of the files that the update changes.
	if err := u.step("tmp", u.prev, nil, func(map[string]string) error {
		if err := os.MkdirAll(u.prev, 0o700); err != nil {
			return err
		}
		for _, name := range updateFiles {
			data, err := os.ReadFile(filepath.Join(home, name))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if err := writeStateFile(u.prev, name, data, false); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	// 3. The new images, checked.
	if u.opts.bundle != "" {
		if err := u.prepareBundle(ctx); err != nil {
			return err
		}
	}
	if u.opts.bundle != "" {
		if refs, ok := l.listImageRefs(ctx); ok {
			names := make([]string, 0, len(refs))
			for ref := range refs {
				names = append(names, ref)
			}
			if err := u.step("images", "snapshot", map[string]string{"refs": strings.Join(names, "\n")}, func(map[string]string) error { return nil }); err != nil {
				return err
			}
		}
	}
	for i := range u.items {
		item := &u.items[i]
		data := map[string]string{"local": item.local, "pulled": item.pullRef, "want": strings.Join(item.want, ",")}
		if _, ok := l.imageID(ctx, item.local); ok {
			data["localExisted"] = "true"
		}
		if _, ok := l.imageID(ctx, item.pullRef); ok || item.pullRef == "" {
			data["pulledExisted"] = "true"
		}
		if err := u.step("image", item.local, data, func(map[string]string) error { return u.ensureSelectedImage(ctx, item) }); err != nil {
			return err
		}
	}
	// 4. Stop the old version. From here on the data is in the hands of the new version.
	if err := u.step("down", projectName, nil, func(map[string]string) error {
		fmt.Fprintln(l.out, "Stopping Fartex.")
		if r := l.compose(ctx, home, "down", "--remove-orphans"); !r.ok() {
			return fmt.Errorf("the old version could not be stopped: %s", firstLine(r.stderr))
		}
		return nil
	}); err != nil {
		return err
	}
	// 5. Switch the state files to the new version.
	if err := u.step("ustate", home, map[string]string{"prev": u.prev}, func(map[string]string) error {
		next := u.oldInst
		st := *next.state
		st.Images = imageTags{Ledger: ledgerImage, API: apiImage + u.version, Collector: collectorImage + u.version, Detect: detectImage + u.version,
			Gateway: gatewayImage + u.version, Agents: agentsImage + u.version, Connectors: connectorsImage + u.version}
		next.state = &st
		st.LocalImages = u.opts.bundle != ""
		if pins := l.releaseImagePins(); pins != nil {
			st.ImageConfigs = pins.configs
			st.ImageManifests = pins.manifests
			st.AnalysisConfigs = pins.analysisConfigs
			st.AnalysisManifests = pins.analysisManifests
		}
		local := u.opts.bundle != ""
		next.useLocalImages = &local
		saved, err := l.saveInstallation(ctx, home, next, st.Port, u.version, endpointRequest{})
		if err != nil {
			return errors.New("the state files for the new version could not be written")
		}
		// saveInstallation sees no change in the state it was given, so it does not
		// write state.json. Write it here.
		data, err := json.MarshalIndent(st, "", "  ")
		if err != nil || writeStateFile(home, "state.json", append(data, '\n'), false) != nil {
			return errors.New("the state files for the new version could not be written")
		}
		u.oldInst = saved
		return nil
	}); err != nil {
		return err
	}
	inst = u.oldInst
	// 6. Start the new version and wait for it.
	u.startedNew = true
	_, _, volumes, _ := l.projectResources(ctx)
	return u.step("stack", projectName, map[string]string{"volumes": strings.Join(volumes, ",")}, func(map[string]string) error {
		fmt.Fprintln(l.out, "Starting the new version. The database is migrated now.")
		startup, cancel := context.WithTimeout(ctx, 5*startupTimeout/3)
		defer cancel()
		result := l.compose(startup, home, "up", "-d")
		if !result.ok() {
			l.showComposeError(result.stderr, inst.secrets())
			l.showFailureLogs(ctx, home, "", inst.secrets(), result)
			return fmt.Errorf("the new version could not be started by %s Compose", l.rtName())
		}
		ready, failed := l.waitReady(startup, home, portalURL(u.port), u.port)
		if !ready {
			l.showFailureLogs(ctx, home, failed, inst.secrets(), result)
			return fmt.Errorf("the %s service of the new version did not start or become healthy", failed)
		}
		return nil
	})
}

func (u *updateRun) succeed(ctx context.Context) int {
	l := u.l
	if err := u.j.complete(); err != nil {
		fmt.Fprintln(l.out, "The update finished, but its journal could not be closed.")
		return 1
	}
	u.j.close()
	_ = os.RemoveAll(u.prev)
	// Remove the old own images that this machine got from a Fartex install.
	if inst, err := openJournal(u.home, installJournalName); err == nil && u.old != u.version {
		for _, step := range inst.all() {
			if step.Op == "image" && step.Data["localExisted"] != "true" && strings.HasSuffix(step.Data["local"], ":"+u.old) &&
				l.allowedJournalImage(step, step.Data["local"]) {
				if _, present := l.imageID(ctx, step.Data["local"]); present {
					_ = l.removeImage(ctx, step.Data["local"])
				}
				// Podman keeps the name that the pull gave the image, so the image stays after its tag is gone. Docker has no such name.
				if pulled := step.Data["pulled"]; pulled != "" && pulled != step.Data["local"] && step.Data["pulledExisted"] != "true" && l.allowedJournalImage(step, pulled) {
					if _, present := l.imageID(ctx, pulled); present {
						_ = l.removeImage(ctx, pulled)
					}
				}
			}
		}
	}
	url := portalURL(u.port)
	fmt.Fprintf(l.out, "Fartex is updated from %s to %s and running. It took %s. The backup from before the update is %s.\n", u.old, u.version, time.Since(u.startedAt).Round(time.Second), u.backup)
	l.signIn(ctx, u.home, url, u.opts.noOpen)
	return 0
}

// fail explains the error and goes back to the old version.
func (u *updateRun) fail(ctx context.Context, cause error) int {
	l := u.l
	text := redact(cause.Error(), u.oldInst.secrets()...)
	if ctx.Err() != nil {
		text = "the update was stopped before it finished"
	}
	fmt.Fprintf(l.out, "The update did not finish: %s.\n", strings.TrimSuffix(text, "."))
	if u.startedNew {
		fmt.Fprintf(l.out, "Fartex goes back to version %s and puts back the data from the backup.\n", u.old)
	} else {
		fmt.Fprintf(l.out, "Fartex undoes what it did. Version %s stays.\n", u.old)
	}
	if !u.rollbackAll(ctx) {
		fmt.Fprintf(l.out, "Fartex could not go back by itself. Your data is safe in the backup %s. To restore it: fartex restore %s --yes\n", u.backup, u.backup)
		return 1
	}
	fmt.Fprintf(l.out, "Fartex %s is running again, with your data from before the update. The update was not applied.\n", u.old)
	return 1
}

// rollbackAll undoes the journal, then makes the old version run again. It
// returns true when the old version is running.
func (u *updateRun) rollbackAll(ctx context.Context) bool {
	ctx = context.WithoutCancel(ctx)
	l, home := u.l, u.home
	steps := u.j.pending()
	var downDone, newStarted bool
	var backup string
	for _, s := range steps {
		switch s.Op {
		case "down":
			downDone = true
		case "stack":
			newStarted = true
		case "backup":
			backup = s.Key
		}
	}
	if backup != "" {
		u.backup = backup
	}
	markerPath := filepath.Join(home, restoreMarkerName)
	marker := restoreMarker{Backup: u.backup, Data: newStarted}
	if data, err := os.ReadFile(markerPath); err == nil {
		if json.Unmarshal(data, &marker) != nil {
			fmt.Fprintln(l.out, "The pending restore marker is damaged. Fartex stopped before changing anything else.")
			return false
		}
		downDone = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return false
	} else if downDone || newStarted {
		data, _ := json.Marshal(marker)
		if err := writeStateFile(home, restoreMarkerName, data, false); err != nil || syncStateDir(home) != nil {
			fmt.Fprintln(l.out, "Fartex could not record the pending restore. Run fartex update again.")
			return false
		}
	}
	if marker.Data && (filepath.Dir(marker.Backup) != filepath.Join(home, "backups") ||
		!strings.HasSuffix(marker.Backup, backupExtension) || !journalPath(home, marker.Backup)) {
		fmt.Fprintln(l.out, "The pending restore names a backup outside the installation's backup folder.")
		return false
	}
	left := rollbackJournal(ctx, l, u.j, home, l.out)
	if len(left) > 0 {
		for _, item := range left {
			fmt.Fprintln(l.out, "  "+item)
		}
		return false
	}
	inst, err := loadInstallation(home)
	if err != nil || inst.state == nil {
		return false
	}
	switch {
	case marker.Data:
		// The new version may have migrated the database. Put the old data back.
		work, err := os.MkdirTemp(home, "restore-")
		if err != nil {
			return false
		}
		defer os.RemoveAll(work)
		parts := filepath.Join(work, "parts")
		meta, err := readBackup(marker.Backup, parts)
		if err != nil || !verifyBackupMAC(home, meta, "") {
			fmt.Fprintf(l.out, "The backup could not be read: %v\n", err)
			return false
		}
		if meta.Version != strings.TrimPrefix(inst.state.Images.API, apiImage) {
			fmt.Fprintln(l.out, "The rollback backup is from a different Fartex version. Restore requires the same version.")
			return false
		}
		if err := l.restoreData(ctx, home, inst, parts, true); err != nil {
			fmt.Fprintf(l.out, "The old version could not be started again: %s\n", redact(err.Error(), inst.secrets()...))
			return false
		}
	case downDone:
		result := l.compose(ctx, home, "up", "-d")
		if !result.ok() {
			return false
		}
		if ready, _ := l.waitReady(ctx, home, portalURL(inst.port()), inst.port()); !ready {
			return false
		}
	}
	if err := u.j.rolledBack(); err != nil {
		return false
	}
	if err := os.Remove(markerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err := syncStateDir(home); err != nil {
		return false
	}
	u.j.remove()
	return true
}
