package detect_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/detect"
)

// The ledger stops making entities at its limit; the run goes on, records the
// findings, and ends partial with the plain message.
func TestWorkerGraphLimitKeepsFindingsAndEndsPartial(t *testing.T) {
	r := newRig(t)
	item := r.addLog("graph.evtx", logBytes("graphlimit"))
	w := r.worker(&fakeEngine{run: func(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
		var stats detect.Stats
		for i := int64(1); i <= 20600; i++ {
			m := ev("r1", i)
			m.Fields = map[string]string{"NewProcessName": `C:\Windows\System32\cmd.exe`, "SubjectUserName": fmt.Sprintf("user%d", i), "SubjectDomainName": "CORP", "CommandLine": fmt.Sprintf("cmd /c %d", i)}
			if err := emit(m); err != nil {
				return stats, err
			}
		}
		return stats, nil
	}})
	w.BatchSize = 500
	if _, err := w.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	status, message := r.run(item.ID)
	if status != "partial" || !strings.Contains(message, "Analysis stopped at the limit of 20,000 graph items. Findings were kept.") {
		t.Fatalf("run = %q %q", status, message)
	}
	if n := r.count(`SELECT occurrence_count FROM findings`); n != 20600 {
		t.Errorf("the finding stopped counting at the graph limit: %d", n)
	}
	if n := r.count(`SELECT count(*) FROM entities`); n > 20000 {
		t.Errorf("entities = %d, over the limit", n)
	}
}

func TestWorkerFindingLimitEndsPartialAndKeepsWhatWasRecorded(t *testing.T) {
	r := newRig(t)
	item := r.addLog("findings.evtx", logBytes("findinglimit"))
	w := r.worker(&fakeEngine{run: func(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
		var stats detect.Stats
		for i := int64(1); i <= 5300; i++ {
			if err := emit(ev(fmt.Sprintf("rule-%05d", i), i)); err != nil {
				return stats, err
			}
		}
		return stats, nil
	}})
	w.BatchSize = 500
	if _, err := w.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	status, message := r.run(item.ID)
	if status != "partial" || !strings.Contains(message, "Analysis stopped at the limit of 5,000 findings. Findings were kept.") {
		t.Fatalf("run = %q %q", status, message)
	}
	if n := r.count(`SELECT count(*) FROM findings`); n != 5000 {
		t.Errorf("findings = %d, want 5000", n)
	}
}
