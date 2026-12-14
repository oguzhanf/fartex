package launcher

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type uninstallOptions struct {
	yes, removeData, keepLauncher bool
	confirmName                   string
}

const uninstallUsage = "Usage: fartex uninstall [--yes] [--remove-data --confirm-name fartex] [--keep-launcher]"

func (l *Launcher) cmdUninstall(ctx context.Context, args []string) int {
	var o uninstallOptions
	flags := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&o.yes, "yes", false, "")
	flags.BoolVar(&o.removeData, "remove-data", false, "")
	flags.BoolVar(&o.keepLauncher, "keep-launcher", false, "")
	flags.StringVar(&o.confirmName, "confirm-name", "", "")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		fmt.Fprintln(l.out, uninstallUsage)
		return 2
	}
	home, err := stateHome()
	if err != nil {
		fmt.Fprintln(l.out, "The Fartex state directory could not be located. Set FARTEX_HOME to a valid directory.")
		return 1
	}
	return l.uninstall(ctx, home, o)
}

// dataFiles stay in the state folder when the data is kept: they are needed to
// open the data again.
var dataFiles = []string{"secrets.env", "state.json", stateCreationFile, secretsDirName, modelDirName, modelStatusDirName, "backups"}

var uninstallFiles = []string{"kit.yaml", podmanFile, ownershipFile, "compose.env", endpointFile, modelFile, "answers.json", installJournalName, updateJournalName, connectorsFile, analysisFile, analysisPodmanFile}

func (l *Launcher) uninstall(ctx context.Context, home string, o uninstallOptions) int {
	if !dirExists(home) {
		fmt.Fprintln(l.out, "Nothing to uninstall. Fartex is not installed with this state folder.")
		return 0
	}
	lock, err := lockInstallation(home)
	if err != nil {
		return l.lockError()
	}
	defer lock.Close()
	j, err := openJournal(home, installJournalName)
	if err != nil {
		return l.stateError()
	}
	inst, err := loadInstallation(home)
	if err != nil {
		return l.stateError()
	}
	if _, err := l.configureRuntime(ctx, inst.state, j, ""); err != nil {
		return l.runtimeError(err)
	}
	if j.incomplete() {
		fmt.Fprintln(l.out, "An install did not finish here. Run fartex install --rollback to undo it, or fartex install to finish it.")
		return 1
	}
	if inst.state == nil && len(j.records) == 0 {
		fmt.Fprintln(l.out, "Nothing to uninstall. Fartex is not installed with this state folder.")
		return 0
	}
	if o.removeData && o.confirmName == "" && l.stdinTTY() && !o.yes {
		// The name is asked after the plan.
	} else if o.removeData && o.confirmName != projectName {
		if o.confirmName == "" {
			fmt.Fprintf(l.out, "To remove the data, give the deployment name: --confirm-name %s. This deletes the database and the evidence for good. Nothing was changed.\n", projectName)
		} else {
			fmt.Fprintf(l.out, "The deployment name must be %s. Nothing was changed.\n", projectName)
		}
		return 1
	}

	uj, err := openJournal(home, updateJournalName)
	if err != nil || uj.incomplete() {
		fmt.Fprintln(l.out, "The update journal needs recovery. Run fartex update first.")
		return 1
	}
	steps := append(j.all(), uj.all()...)
	var images []string
	preexisting := map[string]bool{}
	for _, step := range steps {
		switch step.Op {
		case "image":
			for _, ref := range []string{step.Data["local"], step.Data["pulled"]} {
				if ref == "" || !l.allowedJournalImage(step, ref) {
					continue
				}
				existed := step.Data["pulledExisted"] == "true"
				if ref == step.Data["local"] {
					existed = step.Data["localExisted"] == "true"
				}
				if existed && !slices.Contains(images, ref) {
					preexisting[ref] = true
				} else if !existed && !preexisting[ref] {
					images = append(images, ref)
				}
			}
		case "loaded":
			if l.allowedJournalImage(step, step.Key) && !preexisting[step.Key] {
				images = append(images, step.Key)
			}
		}
	}
	images = slices.DeleteFunc(uniqueStrings(images), func(ref string) bool {
		_, present := l.imageID(ctx, ref)
		return !present
	})
	self, selfErr := l.selfPath()
	removeSelf := !o.keepLauncher && selfErr == nil && l.hostOS() != "windows" && filepath.Base(self) == "fartex"

	fmt.Fprintln(l.out, "Fartex will be removed from this machine:")
	fmt.Fprintf(l.out, "  Stopped and removed: the containers and networks of the project %q (only these).\n", projectName)
	fmt.Fprintf(l.out, "  Removed: %d images that this install added. Images that were there before stay.\n", len(images))
	if removeSelf {
		fmt.Fprintf(l.out, "  Removed: the launcher %s, and the PATH line that the bootstrap added, if there is one.\n", self)
	}
	if o.removeData {
		fmt.Fprintln(l.out, "  DELETED FOR GOOD: the database and evidence volumes, Fartex state files and backups.")
	} else {
		fmt.Fprintln(l.out, "  Kept: the database, evidence, the files that open them, and backups.")
	}
	if !o.yes {
		if !l.stdinTTY() {
			fmt.Fprintln(l.out, "There is no terminal to ask you. Run again with --yes to uninstall without questions. Nothing was changed.")
			return 1
		}
		if !l.confirm(installOptions{}, "Continue?", false) {
			fmt.Fprintln(l.out, "Nothing was changed.")
			return 1
		}
	}
	if o.removeData && o.confirmName == "" {
		fmt.Fprintf(l.out, "Type the deployment name (%s) to delete the data for good: ", projectName)
		if l.inReader == nil {
			l.inReader = newLineReader(l.in)
		}
		line, _ := l.inReader.ReadString('\n')
		if strings.TrimSpace(line) != projectName {
			fmt.Fprintln(l.out, "\nThe name did not match. Nothing was changed.")
			return 1
		}
	}

	problems := 0
	volumes := []string(nil)
	if o.removeData {
		volumes = allFartexVolumes()
	}
	if err := l.removeProject(ctx, home, volumes); err != nil {
		fmt.Fprintf(l.out, "%v. Run: %s ps -a --filter label=%s\n", err, l.runtime.executable, composeProjectLabel)
		return 1
	}
	fmt.Fprintln(l.out, "Removed the containers and networks.")
	for _, ref := range images {
		if _, present := l.imageID(ctx, ref); !present {
			continue
		}
		if r := l.removeImage(ctx, ref); !r.ok() {
			fmt.Fprintf(l.out, "The image %s could not be removed. Run: %s image rm %s\n", ref, l.runtime.executable, ref)
			problems++
		}
	}
	if problems != 0 {
		return 1
	}
	j.close()
	uj.close()
	removeFiles := slices.Clone(uninstallFiles)
	if o.removeData {
		removeFiles = append(removeFiles, legacyOwnerFile, "state.json", "secrets.env")
		if recordedStateCreationID(home) != "" {
			removeFiles = append(removeFiles, stateCreationFile)
		}
		if err := removeStateData(home); err != nil {
			fmt.Fprintln(l.out, "Some Fartex data files could not be removed.")
			return 1
		}
	}
	for _, name := range removeFiles {
		err := os.Remove(filepath.Join(home, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(l.out, "Could not remove "+name+".")
			return 1
		}
	}
	var foreign []string
	for _, name := range listNames(home) {
		if name != ".lock" && (o.removeData || !slices.Contains(dataFiles, name)) {
			foreign = append(foreign, cleanLine(name, 200))
		}
	}
	if o.removeData {
		lock.Close()
		_ = os.Remove(filepath.Join(home, ".lock"))
		if len(foreign) == 0 {
			_ = os.Remove(home)
		}
	}
	if len(foreign) > 0 {
		fmt.Fprintf(l.out, "  Other files kept in %s: %s\n", home, strings.Join(foreign, ", "))
	}
	if removeSelf {
		l.removeLauncher(self)
	}

	fmt.Fprintln(l.out, "What remains on this machine:")
	if o.removeData {
		fmt.Fprintln(l.out, "  Nothing of Fartex's own, except images that were there before the install and any packages (such as Podman) that you installed yourself.")
	} else {
		fmt.Fprintf(l.out, "  Data volumes: %s\n", strings.Join(fartexVolumes, ", "))
		fmt.Fprintf(l.out, "  State folder %s with: %s\n", home, strings.Join(existingNames(home, dataFiles), ", "))
		fmt.Fprintln(l.out, "  To delete these for good, run: fartex uninstall --remove-data --confirm-name "+projectName+" (it needs the launcher: keep it with --keep-launcher, or install it again).")
	}
	if !removeSelf {
		if self != "" {
			fmt.Fprintf(l.out, "  The launcher %s. Delete it by hand when you no longer need it.\n", self)
		}
	}
	if l.hostOS() == "windows" {
		fmt.Fprintln(l.out, "  On Windows the launcher cannot delete itself while it runs. Delete %LOCALAPPDATA%\\Programs\\fartex after this command ends, and remove that folder from your user PATH in Settings if you added it.")
	}
	if problems > 0 {
		return 1
	}
	return 0
}

func removeStateData(home string) error {
	secretNames := append([]string{ownerSecret, credentialSecret, backupMACKeyFile, reachApprovalSecret}, allRoleSecretNames()...)
	for dir, names := range map[string][]string{
		secretsDirName:     secretNames,
		modelDirName:       {providerFileName, qualificationName},
		modelStatusDirName: {statusFileName},
		"backups":          {},
	} {
		path := filepath.Join(home, dir)
		if !journalPath(home, path) {
			return errors.New("a data folder points outside the installation")
		}
		entries, err := os.ReadDir(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if slices.Contains(names, entry.Name()) || dir == "backups" && entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), backupExtension) {
				if err := os.Remove(filepath.Join(path, entry.Name())); err != nil {
					return err
				}
			}
		}
		remaining, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		if len(remaining) == 0 {
			if err := os.Remove(path); err != nil {
				return err
			}
		}
	}
	return nil
}

func existingNames(home string, names []string) []string {
	var out []string
	for _, n := range names {
		if _, err := os.Stat(filepath.Join(home, n)); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// removeLauncher deletes the launcher file and the PATH line that the bootstrap
// wrote into the shell profile, nothing else.
func (l *Launcher) removeLauncher(self string) {
	if err := os.Remove(self); err != nil {
		fmt.Fprintf(l.out, "The launcher %s could not be removed: delete it by hand.\n", self)
		return
	}
	fmt.Fprintf(l.out, "Removed the launcher %s.\n", self)
	home := l.getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	for _, name := range []string{".profile", ".zprofile", ".bash_profile", ".bash_login", ".config/fish/config.fish"} {
		path := filepath.Join(home, name)
		data, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(data), "# fartex installer") {
			continue
		}
		var kept []string
		for _, line := range strings.Split(string(data), "\n") {
			if !strings.HasSuffix(strings.TrimSpace(line), "# fartex installer") {
				kept = append(kept, line)
			}
		}
		if os.WriteFile(path, []byte(strings.Join(kept, "\n")), 0o644) == nil {
			fmt.Fprintf(l.out, "Removed the PATH line from %s.\n", path)
		}
	}
}

// uniqueStrings drops repeated entries and keeps the order of the first of each.
func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	out := in[:0:0]
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
