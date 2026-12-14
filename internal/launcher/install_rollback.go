package launcher

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func newLineReader(in io.Reader) *bufio.Reader { return bufio.NewReader(in) }

var fartexVolumes = []string{"fartex-ledger", "fartex-evidence", "fartex-vr-config", "fartex-vr-data", "fartex-collector-keys", "fartex-vr-client", "fartex-broker", "fartex-collected", "fartex-restricted", "fartex-import"}

func (r *installRun) cleanupTemp() {
	if r.bundleDir != "" {
		_ = os.RemoveAll(r.bundleDir)
	}
}

// fail explains the error, undoes the journal and says what is left.
func (r *installRun) fail(ctx context.Context, cause error) int {
	l := r.l
	inst, _ := loadInstallation(r.home)
	secrets := inst.secrets()
	if credential, ok := readCredentialFile(filepath.Join(r.home, secretsDirName, credentialSecret)); ok {
		secrets = append(secrets, credential)
	}
	text := redact(cause.Error(), secrets...)
	if ctx.Err() != nil {
		text = "the install was stopped before it finished"
	}
	fmt.Fprintf(l.out, "The install did not finish: %s.\n", strings.TrimSuffix(text, "."))
	fmt.Fprintln(l.out, "Fartex now undoes what it did, so the machine is left as it was.")
	left := r.rollback(ctx)
	r.logFailure(text, left, secrets)
	if len(left) > 0 {
		fmt.Fprintln(l.out, "Fartex could not undo everything. What is left:")
		for _, item := range left {
			fmt.Fprintln(l.out, "  "+redact(item, secrets...))
		}
		fmt.Fprintln(l.out, "Run fartex install --rollback to try again once the cause is fixed.")
		return 1
	}
	r.finishClean()
	fmt.Fprintln(l.out, "Everything was undone. The machine is left as it was.")
	return 1
}

// finishClean closes and deletes the journal, the lock and the state folder
// when the install made it.
func (r *installRun) finishClean() {
	_ = r.j.rolledBack()
	r.j.remove()
	_ = os.Remove(filepath.Join(r.home, ".lock"))
	if !r.homeExisted {
		if recordedStateCreationID(r.home) != "" {
			_ = os.Remove(filepath.Join(r.home, stateCreationFile))
		}
		_ = os.Remove(r.home)
	}
}

// rollback undoes the pending steps of the journal, newest first. It returns
// what it could not undo, each with the command that does it by hand.
func (r *installRun) rollback(ctx context.Context) []string {
	return rollbackJournal(ctx, r.l, r.j, r.home, r.l.out)
}

func rollbackJournal(ctx context.Context, l *Launcher, j *journal, home string, out io.Writer) []string {
	var left []string
	steps := j.pending()
	inst, _ := loadInstallation(home) // A partial state step may leave files for the rollback to remove.
	if err := l.checkRuntime(inst.state, j); err != nil {
		return []string{err.Error()}
	}
	snapshot := map[string]bool{}
	for _, step := range steps {
		if step.Op == "images" {
			for _, ref := range strings.Split(step.Data["refs"], "\n") {
				snapshot[ref] = true
			}
		}
	}
	for i := len(steps) - 1; i >= 0; i-- {
		step := steps[i]
		if undone, problems := l.undoStep(ctx, home, step, snapshot); undone {
			fmt.Fprintf(out, "Undone: %s\n", describeStep(step))
			if err := j.undone(step.ID); err != nil {
				return append(left, "The rollback could not record the completed step.")
			}
		} else {
			left = append(left, problems...)
			break
		}
	}
	return left
}

func describeStep(step journalStep) string {
	switch step.Op {
	case "home":
		return "the state folder"
	case "state":
		return "the state files and secrets"
	case "image":
		return "the image " + step.Data["local"]
	case "stack":
		return "the containers, networks and new volumes of the project " + projectName
	case "tmp":
		return "a temporary folder"
	}
	return step.Op
}

// undoStep undoes one step. It returns true when the step is undone, and
// otherwise what remains.
func (l *Launcher) undoStep(ctx context.Context, home string, step journalStep, snapshot map[string]bool) (bool, []string) {
	ctx = context.WithoutCancel(ctx)
	switch step.Op {
	case "home":
		// The folder is removed last, by finishClean, when it is empty.
		return true, nil
	case "loaded":
		if !l.allowedJournalImage(step, step.Key) {
			return false, []string{"The journal names an image outside this installation."}
		}
		if !snapshot[step.Key] {
			if _, present := l.imageID(ctx, step.Key); present {
				if r := l.removeImage(ctx, step.Key); !r.ok() {
					return false, []string{"The image " + step.Key + " could not be removed. Run: " + l.runtime.executable + " image rm " + step.Key}
				}
			}
		}
		return true, nil
	case "tmp":
		if !journalPath(home, step.Key) || filepath.Dir(step.Key) != filepath.Clean(home) ||
			!(filepath.Base(step.Key) == "update-prev" || strings.HasPrefix(filepath.Base(step.Key), "bundle-")) {
			return false, []string{"The journal names a temporary folder outside the installation's paths."}
		}
		if err := os.RemoveAll(step.Key); err != nil {
			return false, []string{"The temporary folder could not be removed."}
		}
		return true, nil
	case "backup", "down":
		// The backup file is kept. A stopped stack is started again by the caller.
		return true, nil
	case "ustate":
		prev := step.Data["prev"]
		if prev != filepath.Join(home, "update-prev") || !journalPath(home, prev) {
			return false, []string{"The journal names an invalid previous state folder."}
		}
		for _, name := range updateFiles {
			from := filepath.Join(prev, name)
			if !journalPath(home, from) {
				return false, []string{"A previous state file points outside the installation."}
			}
			data, err := os.ReadFile(from)
			switch {
			case err == nil:
				if werr := writeStateFile(home, name, data, false); werr != nil {
					return false, []string{"The file " + name + " could not be put back. Copy it from " + prev}
				}
			case errors.Is(err, os.ErrNotExist):
				_ = os.Remove(filepath.Join(home, name))
			default:
				return false, []string{"A previous state file could not be read."}
			}
		}
		return true, nil
	case "state":
		pre := map[string]bool{}
		for _, name := range strings.Split(step.Data["pre"], ",") {
			pre[name] = true
		}
		for _, name := range stateNames {
			if !pre[name] {
				_ = os.Remove(filepath.Join(home, name))
			}
		}
		if !pre["secrets"] {
			for _, name := range append([]string{ownerSecret, reachApprovalSecret}, allRoleSecretNames()...) {
				_ = os.Remove(filepath.Join(home, secretsDirName, name))
			}
			removeDotTemp(filepath.Join(home, secretsDirName))
			_ = os.Remove(filepath.Join(home, secretsDirName))
		}
		for _, name := range []string{modelDirName, modelStatusDirName} {
			if !pre[name] {
				_ = os.Remove(filepath.Join(home, name))
			}
		}
		removeDotTemp(home)
		return true, nil
	case "image":
		var problems []string
		rm := func(ref string) {
			if ref == "" {
				return
			}
			if !l.allowedJournalImage(step, ref) {
				problems = append(problems, "The journal names an image outside this installation.")
				return
			}
			if _, present := l.imageID(ctx, ref); !present {
				return
			}
			if r := l.removeImage(ctx, ref); !r.ok() {
				problems = append(problems, fmt.Sprintf("The image %s could not be removed. Run: %s image rm %s", ref, l.runtime.executable, ref))
			}
		}
		if step.Data["localExisted"] != "true" {
			rm(step.Data["local"])
		}
		if step.Data["pulledExisted"] != "true" && step.Data["pulled"] != step.Data["local"] {
			rm(step.Data["pulled"])
		}
		return len(problems) == 0, problems
	case "stack":
		pre := strings.Split(step.Data["volumes"], ",")
		var ours []string
		for _, v := range allFartexVolumes() {
			if !slices.Contains(pre, v) {
				ours = append(ours, v)
			}
		}
		if err := l.removeProject(ctx, home, ours); err != nil {
			return false, []string{err.Error() + ". Run: " + l.runtime.executable + " ps -a --filter label=" + composeProjectLabel}
		}
		return true, nil
	}
	return true, nil
}

// removeDotTemp removes the temporary files that an interrupted write leaves.
func removeDotTemp(dir string) {
	entries, _ := os.ReadDir(dir)
	known := append(slices.Clone(stateNames), ownerSecret, reachApprovalSecret)
	known = append(known, allRoleSecretNames()...)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		for _, name := range known {
			if strings.HasPrefix(e.Name(), "."+name+"-") {
				_ = os.Remove(filepath.Join(dir, e.Name()))
				break
			}
		}
	}
}

// logFailure writes the text of a failed install to a file in the temporary
// folder of the system and says where. It is the one file that a failed install
// leaves, and it holds no secret.
func (r *installRun) logFailure(text string, left, secrets []string) {
	var b strings.Builder
	fmt.Fprintf(&b, "fartex install failed at %s\n%s\n", time.Now().UTC().Format(time.RFC3339), text)
	for _, record := range r.j.records {
		fmt.Fprintf(&b, "%s %s %s %s\n", record.Time.Format(time.RFC3339), record.Event, record.Op, record.Key)
	}
	for _, item := range left {
		fmt.Fprintf(&b, "left: %s\n", item)
	}
	file, err := os.CreateTemp(os.TempDir(), "fartex-install-failed-*.log")
	if err != nil {
		return
	}
	err = protectSecret(file)
	if err == nil {
		_, err = io.WriteString(file, redact(b.String(), secrets...))
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(file.Name())
	} else {
		fmt.Fprintf(r.l.out, "The log of this failed install is in %s. It holds no secret.\n", file.Name())
	}
}

// installRollbackCommand undoes an unfinished install: fartex install --rollback.
func (l *Launcher) installRollbackCommand(ctx context.Context, home string) int {
	if !dirExists(home) {
		fmt.Fprintln(l.out, "Nothing to undo. There is no unfinished install here.")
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
	if len(j.records) == 0 {
		fmt.Fprintln(l.out, "Nothing to undo. There is no unfinished install here.")
		return 0
	}
	if !j.incomplete() {
		fmt.Fprintln(l.out, "The install here finished, so there is nothing to roll back. To remove Fartex, run fartex uninstall.")
		return 1
	}
	inst, _ := loadInstallation(home)
	if _, err := l.configureRuntime(ctx, inst.state, j, ""); err != nil {
		return l.runtimeError(err)
	}
	j.after = l.journalHook()
	existed := true
	for _, step := range j.pending() {
		if step.Op == "home" {
			existed = step.Data["existed"] == "true"
		}
	}
	run := &installRun{l: l, home: home, j: j, homeExisted: existed}
	fmt.Fprintln(l.out, "Fartex undoes the unfinished install.")
	left := run.rollback(ctx)
	if len(left) > 0 {
		fmt.Fprintln(l.out, "Fartex could not undo everything. What is left:")
		for _, item := range left {
			fmt.Fprintln(l.out, "  "+item)
		}
		return 1
	}
	run.finishClean()
	fmt.Fprintln(l.out, "Everything was undone. The machine is left as it was.")
	return 0
}
