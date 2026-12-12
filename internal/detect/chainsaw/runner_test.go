//go:build !windows

package chainsaw

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/detect"
)

// validLog writes a small file that passes the structure check.
func validLog(t *testing.T, dir string) string {
	t.Helper()
	data := make([]byte, 4096+65536)
	copy(data, "ElfFile\x00")
	binary.LittleEndian.PutUint32(data[32:], 128)
	binary.LittleEndian.PutUint16(data[40:], 4096)
	binary.LittleEndian.PutUint16(data[42:], 1)
	binary.LittleEndian.PutUint32(data[124:], crc32.ChecksumIEEE(data[:120]))
	chunk := data[4096:]
	copy(chunk, "ElfChnk\x00")
	binary.LittleEndian.PutUint32(chunk[40:], 128)
	binary.LittleEndian.PutUint32(chunk[48:], 512) // no records: free space starts after the header
	binary.LittleEndian.PutUint32(chunk[124:], crc32.Update(crc32.ChecksumIEEE(chunk[:120]), crc32.IEEETable, chunk[128:512]))
	path := filepath.Join(dir, "input.evtx")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func line(record, rule int) string {
	return fmt.Sprintf(`{"group":"Sigma","kind":"individual","document":{"kind":"evtx","data":{"Event":{"EventData":{},"System":{"EventID":1,"EventRecordID":%d,"Channel":"Security","Computer":"h"}}}},"name":"rule %d","id":"rule-%d","level":"low","timestamp":"2022-01-01T00:00:00Z"}`, record, rule, rule)
}

// rig is a fake engine binary and the engine that runs it.
type rig struct {
	t       *testing.T
	dir     string
	engine  *Engine
	logPath string
}

// newRig writes a shell script as the engine binary. body is the script after
// the first line. The script's files live next to it.
func newRig(t *testing.T, body string) *rig {
	t.Helper()
	dir := t.TempDir()
	binary := filepath.Join(dir, "chainsaw")
	script := "#!/bin/bash\n" + body + "\n"
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(dir, "scratch")
	if err := os.Mkdir(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, dir: dir, logPath: validLog(t, scratch)}
	r.engine = &Engine{Binary: binary, RulesDir: "/rules/windows", MappingFile: "/map/sigma.yml", Timeout: 20 * time.Second, WaitDelay: time.Second}
	return r
}

func (r *rig) write(name, content string) string {
	r.t.Helper()
	p := filepath.Join(r.dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return p
}

func (r *rig) run(ctx context.Context) ([]detect.Match, detect.Stats, error) {
	var got []detect.Match
	stats, err := r.engine.Analyse(ctx, r.logPath, func(m detect.Match) error { got = append(got, m); return nil })
	return got, stats, err
}

func TestVersion(t *testing.T) {
	r := newRig(t, `echo "chainsaw 2.18.1"`)
	version, err := r.engine.Version(context.Background())
	if err != nil || version != "2.18.1" {
		t.Fatalf("version = %q err = %v", version, err)
	}
	if r.engine.Name() != "chainsaw" {
		t.Errorf("name = %q", r.engine.Name())
	}
	bad := newRig(t, `echo "something else"`)
	if v, err := bad.engine.Version(context.Background()); err == nil {
		t.Errorf("an unknown version text was accepted: %q", v)
	}
}

func TestAnalyseReadsMatchesAndStats(t *testing.T) {
	r := newRig(t, `
printf '\033[38;5;11m[!] Loaded 2373 detection rules (30 not loaded)\033[0m\n[+] 3 Detections found on 2 documents\n' >&2
cat "$(dirname "$0")/out.jsonl"`)
	r.write("out.jsonl", line(1, 1)+"\n"+line(1, 2)+"\n"+line(2, 1)+"\n")
	matches, stats, err := r.run(context.Background())
	if err != nil || len(matches) != 3 {
		t.Fatalf("matches = %d err = %v", len(matches), err)
	}
	if stats.Detections != 3 || stats.MatchedEvents != 2 || stats.Limited || stats.Skipped != 0 {
		t.Errorf("stats = %+v", stats)
	}
	if stats.RulesLoaded != 2373 || stats.RulesNotLoaded != 30 {
		t.Errorf("rules = %d loaded, %d not loaded", stats.RulesLoaded, stats.RulesNotLoaded)
	}
	if strings.Contains(stats.EngineLog, "\x1b") || !strings.Contains(stats.EngineLog, "Loaded 2373") {
		t.Errorf("engine log = %q", stats.EngineLog)
	}
}

// The command line is part of the contract: no shell, no -q (it hides error
// text), no --skip-errors (a file that cannot be read must fail), a name that
// fartex chose, and nothing from the environment of the service.
func TestAnalyseCommandLineAndEnvironment(t *testing.T) {
	t.Setenv("FARTEX_DB_URL", "postgresql://fartex:SECRETPASSWORD@ledger/fartex")
	r := newRig(t, `
printf '%s\n' "$@" > "$(dirname "$0")/args.txt"
env > "$(dirname "$0")/env.txt"
pwd > "$(dirname "$0")/pwd.txt"
exit 0`)
	if _, _, err := r.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(filepath.Join(r.dir, "args.txt"))
	want := strings.Join([]string{"--no-banner", "hunt", r.logPath, "-s", "/rules/windows", "--mapping", "/map/sigma.yml", "--jsonl"}, "\n") + "\n"
	if string(args) != want {
		t.Errorf("arguments =\n%s\nwant\n%s", args, want)
	}
	env, _ := os.ReadFile(filepath.Join(r.dir, "env.txt"))
	if strings.Contains(string(env), "SECRETPASSWORD") || strings.Contains(string(env), "FARTEX_DB_URL") {
		t.Errorf("the environment of the service reached the engine:\n%s", env)
	}
	pwd, _ := os.ReadFile(filepath.Join(r.dir, "pwd.txt"))
	if strings.TrimSpace(string(pwd)) != filepath.Dir(r.logPath) {
		t.Errorf("working directory = %q, want the scratch directory", pwd)
	}
}

func TestAnalyseFailureGivesAPlainMessageWithoutEngineText(t *testing.T) {
	r := newRig(t, `echo "[x] Failed to hunt through file '/scratch/ATTACKER-CONTROLLED-NAME' - SECRETTEXT" >&2; exit 1`)
	_, stats, err := r.run(context.Background())
	user, ok := detect.AsUserError(err)
	if !ok {
		t.Fatalf("err = %v, want a user error", err)
	}
	if strings.Contains(user.Message, "SECRETTEXT") || strings.Contains(user.Message, "ATTACKER") {
		t.Errorf("engine text reached the message: %q", user.Message)
	}
	if !strings.Contains(stats.EngineLog, "SECRETTEXT") {
		t.Errorf("the engine log is kept for the service log: %q", stats.EngineLog)
	}
	if !strings.Contains(user.Message, "could not read") {
		t.Errorf("message = %q", user.Message)
	}
}

// Review Focus 7: a file that is not an event log never reaches the engine.
func TestNonEventLogAndCutOffLogNeverReachTheEngine(t *testing.T) {
	r := newRig(t, `touch "$(dirname "$0")/ran"`)
	for name, content := range map[string][]byte{
		"text":      []byte("this is not an event log"),
		"empty":     {},
		"truncated": append([]byte("ElfFile\x00"), make([]byte, 100)...),
	} {
		if err := os.WriteFile(r.logPath, content, 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, err := r.run(context.Background())
		user, ok := detect.AsUserError(err)
		if !ok {
			t.Errorf("%s: err = %v, want a user error", name, err)
			continue
		}
		if name == "text" || name == "empty" {
			if !strings.Contains(user.Message, "not a Windows event log") {
				t.Errorf("%s: message = %q", name, user.Message)
			}
		} else if !strings.Contains(user.Message, "cut off") {
			t.Errorf("%s: message = %q", name, user.Message)
		}
	}
	if _, err := os.Stat(filepath.Join(r.dir, "ran")); err == nil {
		t.Error("the engine ran on a file that is not a complete event log")
	}
}

func TestAnalyseTimeout(t *testing.T) {
	r := newRig(t, `sleep 60`)
	r.engine.Timeout = 300 * time.Millisecond
	started := time.Now()
	_, _, err := r.run(context.Background())
	user, ok := detect.AsUserError(err)
	if !ok || !strings.Contains(user.Message, "did not finish") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(started) > 8*time.Second {
		t.Errorf("the timeout took %v", time.Since(started))
	}
}

func TestAnalyseStopsWhenTheContextEnds(t *testing.T) {
	r := newRig(t, `sleep 60`)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	started := time.Now()
	_, _, err := r.run(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the context error, so the job is tried again", err)
	}
	if _, isUser := detect.AsUserError(err); isUser {
		t.Error("a cancel must not end the run as failed")
	}
	if time.Since(started) > 8*time.Second {
		t.Errorf("cancel took %v", time.Since(started))
	}
}

// The limit counts distinct events: three rules on one event are one event.
func TestLimitCountsDistinctEvents(t *testing.T) {
	r := newRig(t, `cat "$(dirname "$0")/out.jsonl"`)
	var b strings.Builder
	for event := 1; event <= 2; event++ {
		for rule := 1; rule <= 3; rule++ {
			b.WriteString(line(event, rule) + "\n")
		}
	}
	r.write("out.jsonl", b.String())
	r.engine.MaxEvents = 2
	matches, stats, err := r.run(context.Background())
	if err != nil || stats.Limited || stats.MatchedEvents != 2 || len(matches) != 6 {
		t.Fatalf("matches = %d stats = %+v err = %v", len(matches), stats, err)
	}
}

// The engine is read to its end at the limit (the order of its output is not
// useful), and the events with the lowest record ids of one severity are kept.
func TestLimitReadsTheWholeOutput(t *testing.T) {
	r := newRig(t, `
for i in $(seq 1 20); do
  cat "$(dirname "$0")/line$i.json"
done`)
	for i := 1; i <= 20; i++ {
		r.write(fmt.Sprintf("line%d.json", i), line(i, 1)+"\n")
	}
	r.engine.MaxEvents = 5
	matches, stats, err := r.run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !stats.Limited || stats.MatchedEvents != 5 || len(matches) != 5 || stats.Detections != 20 || stats.DroppedBySeverity["low"] != 15 {
		t.Errorf("matches = %d stats = %+v", len(matches), stats)
	}
	for i, m := range matches {
		if m.RecordID != uint64(i+1) {
			t.Errorf("match %d is record %d: the kept set must not depend on the order of the output", i, m.RecordID)
		}
	}
}

func TestOversizeAndInvalidLinesAreSkippedAndCounted(t *testing.T) {
	r := newRig(t, `cat "$(dirname "$0")/out.jsonl"`)
	r.write("out.jsonl", line(1, 1)+"\n"+strings.Repeat("x", 5000)+"\n"+"{not json}\n"+line(2, 1)+"\n")
	r.engine.MaxLineBytes = 2048
	matches, stats, err := r.run(context.Background())
	if err != nil || len(matches) != 2 || stats.Skipped != 2 || stats.Detections != 4 {
		t.Fatalf("matches = %d stats = %+v err = %v", len(matches), stats, err)
	}
}

func TestMemoryWatchdogStopsAnEngineThatUsesTooMuch(t *testing.T) {
	r := newRig(t, `x=$(head -c 120000000 /dev/zero | tr '\0' 'a'); sleep 30`)
	r.engine.MaxRSS = 40 << 20
	r.engine.MemoryPoll = 50 * time.Millisecond
	started := time.Now()
	_, _, err := r.run(context.Background())
	user, ok := detect.AsUserError(err)
	if !ok || !strings.Contains(user.Message, "memory") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(started) > 15*time.Second {
		t.Errorf("the watchdog took %v", time.Since(started))
	}
}

// The engine counts its detections on stderr. Fewer lines than that means the
// output was cut, and a run that looks complete must not be reported as complete.
func TestCutOutputIsNotReportedAsComplete(t *testing.T) {
	r := newRig(t, `
echo "[+] 5 Detections found on 3 documents" >&2
cat "$(dirname "$0")/out.jsonl"`)
	r.write("out.jsonl", line(1, 1)+"\n"+line(2, 1)+"\n"+line(3, 1)+"\n")
	_, _, err := r.run(context.Background())
	user, ok := detect.AsUserError(err)
	if !ok || !strings.Contains(user.Message, "incomplete") {
		t.Fatalf("err = %v", err)
	}
}

func TestEmitErrorStopsTheEngine(t *testing.T) {
	r := newRig(t, `cat "$(dirname "$0")/out.jsonl"`)
	r.write("out.jsonl", line(1, 1)+"\n"+line(2, 1)+"\n")
	boom := errors.New("the ledger is gone")
	started := time.Now()
	_, err := r.engine.Analyse(context.Background(), r.logPath, func(detect.Match) error { return boom })
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(started) > 8*time.Second {
		t.Errorf("took %v", time.Since(started))
	}
}
