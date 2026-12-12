//go:build !windows

package chainsaw

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/detect"
	"github.com/oguzhanf/fartex/internal/detect/evtx"
)

func levelLine(record int, level, rule string) string {
	return fmt.Sprintf(`{"group":"Sigma","kind":"individual","document":{"kind":"evtx","data":{"Event":{"EventData":{},"System":{"EventID":1,"EventRecordID":%d,"Channel":"Security","Computer":"h"}}}},"name":"rule %s","id":"%s","level":"%s","timestamp":"2022-01-01T00:00:00Z"}`, record, rule, rule, level)
}

// Item 3: noisy stderr over the cap must not push the summary line out.
func TestNoisyStderrKeepsHeadAndTailAndTheSummary(t *testing.T) {
	r := newRig(t, `
echo "[+] Loading detection rules from: /app/rules" >&2
head -c 400000 /dev/zero | tr '\0' 'n' | fold -w 100 >&2
echo "[+] 2 Detections found on 2 documents" >&2
cat "$(dirname "$0")/out.jsonl"`)
	r.write("out.jsonl", line(1, 1)+"\n"+line(2, 1)+"\n")
	matches, stats, err := r.run(context.Background())
	if err != nil || len(matches) != 2 {
		t.Fatalf("matches = %d err = %v", len(matches), err)
	}
	if len(stats.Partial) != 0 {
		t.Errorf("the summary was found, so nothing is partial: %v", stats.Partial)
	}
	if !strings.Contains(stats.EngineLog, "Loading detection rules") || !strings.Contains(stats.EngineLog, "2 Detections found") {
		t.Errorf("head or tail lost: %d bytes", len(stats.EngineLog))
	}
	if !strings.Contains(stats.EngineLog, "bytes omitted") || len(stats.EngineLog) > 70<<10 {
		t.Errorf("no marker or not bounded: %d bytes", len(stats.EngineLog))
	}
}

// Item 3: exit 0 without a summary line is not a complete analysis.
func TestNoSummaryLineIsPartialNotDone(t *testing.T) {
	r := newRig(t, `
echo "[+] Found 2 detections on 2 documents (new format)" >&2
cat "$(dirname "$0")/out.jsonl"`)
	r.write("out.jsonl", line(1, 1)+"\n"+line(2, 1)+"\n")
	matches, stats, err := r.run(context.Background())
	if err != nil || len(matches) != 2 {
		t.Fatalf("matches = %d err = %v", len(matches), err)
	}
	if len(stats.Partial) != 1 || !strings.Contains(stats.Partial[0], "did not report a result summary") {
		t.Errorf("partial = %v", stats.Partial)
	}
}

// Item 5: the engine is read to the end and the most severe events are kept.
func TestLimitKeepsTheMostSevereEventsAndReadsToTheEnd(t *testing.T) {
	r := newRig(t, `cat "$(dirname "$0")/out.jsonl"`)
	var b strings.Builder
	for i := 1; i <= 20; i++ {
		b.WriteString(levelLine(i, "low", "lowrule") + "\n")
	}
	b.WriteString(levelLine(100, "critical", "crit") + "\n")
	b.WriteString(levelLine(101, "high", "high") + "\n")
	b.WriteString(levelLine(102, "informational", "info") + "\n")
	r.write("out.jsonl", b.String())
	r.engine.MaxEvents = 5
	matches, stats, err := r.run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !stats.Limited || stats.Kept != 5 || len(matches) != 5 || stats.MatchedEvents != 5 {
		t.Fatalf("matches = %d stats = %+v", len(matches), stats)
	}
	if matches[0].Level != "critical" || matches[1].Level != "high" {
		t.Errorf("order = %s %s", matches[0].Level, matches[1].Level)
	}
	if stats.DroppedBySeverity["low"] != 17 || stats.DroppedBySeverity["info"] != 1 || stats.Detections != 23 {
		t.Errorf("dropped = %v detections = %d", stats.DroppedBySeverity, stats.Detections)
	}
}

// Item 7: a child that the system killed is reported as a stop by the system.
func TestKilledBySignalGetsItsOwnMessage(t *testing.T) {
	for name, tc := range map[string]struct{ script, want string }{
		"sigkill": {`kill -9 $$`, "most likely because it ran out of memory"},
		"sigsegv": {`kill -SEGV $$`, "(signal 11)"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, tc.script)
			_, _, err := r.run(context.Background())
			user, ok := detect.AsUserError(err)
			if !ok || !strings.Contains(user.Message, "stopped by the system") || !strings.Contains(user.Message, tc.want) {
				t.Fatalf("err = %v", err)
			}
			if strings.Contains(user.Message, "could not read") {
				t.Errorf("a kill must not say the file could not be read: %q", user.Message)
			}
		})
	}
}

// Item 4 wiring: a log with some bad parts is repacked on the scratch copy, the
// engine runs on what is left, and the run says how many parts were skipped.
func TestBadChunksAreSkippedAndReported(t *testing.T) {
	for name, live := range map[string]bool{"damaged": false, "live": true} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, `printf '%s\n' "[+] 1 Detections found on 1 documents" >&2; cat "$(dirname "$0")/out.jsonl"`)
			r.write("out.jsonl", line(1, 1)+"\n")
			repacked := false
			oldCheck, oldRepack := checkEvtx, repackEvtx
			checkEvtx = func(io.ReaderAt, int64) (evtx.Report, error) {
				return evtx.Report{DeclaredChunks: 12, GoodChunks: 9, BadChunks: 3, LiveLikely: live}, nil
			}
			repackEvtx = func(path string, report evtx.Report) error {
				repacked = path == r.logPath && report.BadChunks == 3
				return nil
			}
			t.Cleanup(func() { checkEvtx, repackEvtx = oldCheck, oldRepack })
			matches, stats, err := r.run(context.Background())
			if err != nil || len(matches) != 1 || !repacked {
				t.Fatalf("matches = %d repacked = %v err = %v", len(matches), repacked, err)
			}
			if len(stats.Partial) != 1 || !strings.HasPrefix(stats.Partial[0], "3 of 12 parts of this log could not be read and were skipped.") {
				t.Fatalf("partial = %v", stats.Partial)
			}
			if live != strings.Contains(stats.Partial[0], "still in use when it was collected") || strings.Contains(stats.Partial[0], "tamper") && !strings.Contains(stats.Partial[0], "not a sign of tampering") {
				t.Errorf("message = %q", stats.Partial[0])
			}
		})
	}
}

func TestZeroReadableChunksFails(t *testing.T) {
	r := newRig(t, `touch "$(dirname "$0")/ran"`)
	oldCheck := checkEvtx
	checkEvtx = func(io.ReaderAt, int64) (evtx.Report, error) {
		return evtx.Report{DeclaredChunks: 4, BadChunks: 4}, evtx.ErrDamaged
	}
	t.Cleanup(func() { checkEvtx = oldCheck })
	_, _, err := r.run(context.Background())
	user, ok := detect.AsUserError(err)
	if !ok || !strings.Contains(user.Message, "damaged") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(r.dir + "/ran"); err == nil {
		t.Error("the engine ran")
	}
}

func TestRepackFailureFailsTheRunWithAPlainMessage(t *testing.T) {
	r := newRig(t, `exit 0`)
	oldCheck, oldRepack := checkEvtx, repackEvtx
	checkEvtx = func(io.ReaderAt, int64) (evtx.Report, error) {
		return evtx.Report{DeclaredChunks: 2, GoodChunks: 1, BadChunks: 1}, nil
	}
	repackEvtx = func(string, evtx.Report) error { return fmt.Errorf("disk full") }
	t.Cleanup(func() { checkEvtx, repackEvtx = oldCheck, oldRepack })
	_, _, err := r.run(context.Background())
	user, ok := detect.AsUserError(err)
	if !ok || !strings.Contains(user.Message, "damaged") {
		t.Fatalf("err = %v", err)
	}
	_ = time.Second
}
