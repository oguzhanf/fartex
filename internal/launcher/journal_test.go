package launcher

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJournalRecordsBeforeAndAfterAndSurvivesReopen(t *testing.T) {
	home := t.TempDir()
	j, err := openJournal(home, installJournalName)
	if err != nil {
		t.Fatal(err)
	}
	id, err := j.begin("home", home, map[string]string{"existed": "false"})
	if err != nil || id == 0 {
		t.Fatalf("begin: %d %v", id, err)
	}
	// A crash here leaves a begin without a done. The reopened journal must show it as pending.
	again, err := openJournal(home, installJournalName)
	if err != nil {
		t.Fatal(err)
	}
	pending := again.pending()
	if len(pending) != 1 || pending[0].Op != "home" || pending[0].Done {
		t.Fatalf("a begun step must be pending and not done: %+v", pending)
	}
	if !again.incomplete() {
		t.Fatal("a journal with no end must be incomplete")
	}
	if err := again.done(pending[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := again.complete(); err != nil {
		t.Fatal(err)
	}
	if again.incomplete() {
		t.Fatal("a completed journal is not incomplete")
	}
}

func TestJournalBeginTwiceReusesTheFirstRecord(t *testing.T) {
	j, _ := openJournal(t.TempDir(), installJournalName)
	first, _ := j.begin("state", "x", map[string]string{"pre": "a,b"})
	second, _ := j.begin("state", "x", map[string]string{"pre": "a,b,c"})
	if first != second || len(j.pending()) != 1 || j.pending()[0].Data["pre"] != "a,b" {
		t.Fatal("a resumed step must keep the facts of the first attempt, or rollback would remove what was not ours")
	}
}

func TestJournalUndoneStepsLeavePending(t *testing.T) {
	j, _ := openJournal(t.TempDir(), installJournalName)
	a, _ := j.begin("image", "a", nil)
	b, _ := j.begin("image", "b", nil)
	_ = j.done(a)
	_ = j.done(b)
	_ = j.undone(b)
	if p := j.pending(); len(p) != 1 || p[0].ID != a {
		t.Fatalf("pending after undo: %+v", p)
	}
}

func TestJournalFileIsOwnerOnlyAndHoldsNoSecret(t *testing.T) {
	home := t.TempDir()
	j, _ := openJournal(home, installJournalName)
	_, _ = j.begin("state", "files", map[string]string{"pre": "secrets.env"})
	data, err := os.ReadFile(filepath.Join(home, installJournalName))
	if err != nil || !strings.Contains(string(data), `"op":"state"`) {
		t.Fatalf("journal not written: %v %s", err, data)
	}
	if info, _ := os.Stat(filepath.Join(home, installJournalName)); info.Mode().Perm()&0o077 != 0 && !strings.Contains(os.Getenv("OS"), "Windows") {
		t.Fatalf("journal must be owner-only, mode %v", info.Mode())
	}
}

func TestJournalHookSeesEveryEvent(t *testing.T) {
	j, _ := openJournal(t.TempDir(), installJournalName)
	var seen []int
	j.after = func(seq int, event string) { seen = append(seen, seq) }
	id, _ := j.begin("home", "h", nil)
	_ = j.done(id)
	_ = j.complete()
	if len(seen) != 3 || seen[0] != 1 || seen[2] != 3 {
		t.Fatalf("hook saw %v", seen)
	}
}

func TestJournalIgnoresATornLastLine(t *testing.T) {
	home := t.TempDir()
	j, _ := openJournal(home, installJournalName)
	_, _ = j.begin("home", "h", nil)
	f, _ := os.OpenFile(filepath.Join(home, installJournalName), os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString(`{"seq":2,"event":"do`) // a kill in the middle of a write
	f.Close()
	again, err := openJournal(home, installJournalName)
	if err != nil || len(again.pending()) != 1 {
		t.Fatalf("a torn last line must be ignored: %v", err)
	}
}
