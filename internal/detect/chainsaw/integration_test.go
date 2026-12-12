//go:build !windows

package chainsaw_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/detect"
	"github.com/oguzhanf/fartex/internal/detect/chainsaw"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// These tests run the real Chainsaw on public sample logs. The Dockerfile test
// stage sets the variables below. Without them the tests skip.
//
//	FARTEX_CHAINSAW_BIN, FARTEX_CHAINSAW_MAPPING, FARTEX_SIGMA_RULES, FARTEX_SAMPLES_DIR
func realEngine(t *testing.T) (*chainsaw.Engine, string) {
	t.Helper()
	bin, mapping, rules, samples := os.Getenv("FARTEX_CHAINSAW_BIN"), os.Getenv("FARTEX_CHAINSAW_MAPPING"), os.Getenv("FARTEX_SIGMA_RULES"), os.Getenv("FARTEX_SAMPLES_DIR")
	if bin == "" || mapping == "" || rules == "" || samples == "" {
		t.Skip("FARTEX_CHAINSAW_BIN, FARTEX_CHAINSAW_MAPPING, FARTEX_SIGMA_RULES and FARTEX_SAMPLES_DIR are not set, so the real-engine tests are skipped")
	}
	return &chainsaw.Engine{Binary: bin, RulesDir: rules, MappingFile: mapping}, samples
}

// copySample puts a sample in a private folder under the name input.evtx, as the worker does.
func copySample(t *testing.T, samples, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(samples, name))
	if err != nil {
		t.Skipf("sample %s is not there: %v", name, err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "input.evtx")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func analyse(t *testing.T, e *chainsaw.Engine, path string) ([]detect.Match, detect.Stats, error) {
	t.Helper()
	var got []detect.Match
	started := time.Now()
	stats, err := e.Analyse(context.Background(), path, func(m detect.Match) error { got = append(got, m); return nil })
	t.Logf("%s: %d matches, %d events, %d rules loaded (%d not loaded), %d ms (wall %v)",
		filepath.Base(filepath.Dir(path)), len(got), stats.MatchedEvents, stats.RulesLoaded, stats.RulesNotLoaded, stats.DurationMS, time.Since(started).Round(time.Millisecond))
	return got, stats, err
}

func TestRealEngineVersion(t *testing.T) {
	e, _ := realEngine(t)
	version, err := e.Version(context.Background())
	if err != nil || version != "2.18.1" {
		t.Fatalf("version = %q, %v", version, err)
	}
}

func TestRealEngineOnProcessCreationLog(t *testing.T) {
	e, samples := realEngine(t)
	matches, stats, err := analyse(t, e, copySample(t, samples, "a_atexec.evtx"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) == 0 || stats.Skipped != 0 || stats.RulesLoaded < 1000 {
		t.Fatalf("matches = %d stats = %+v", len(matches), stats)
	}
	for _, m := range matches {
		if m.RuleID == "" || m.Title == "" || m.Channel != "Security" || m.EventID != 4688 || m.RecordID <= 0 || m.Time.IsZero() || m.Computer == "" {
			t.Fatalf("incomplete match: %+v", m)
		}
		dm := detect.ToLedger(m, "")
		if dm.Host == nil || len(dm.Edges) == 0 {
			t.Errorf("a 4688 event gave no host or edges: %+v", dm)
		}
	}
	t.Logf("first match: %s (%s) fields=%d", matches[0].Title, matches[0].Level, len(matches[0].Fields))
}

func TestRealEngineOnServiceInstallLogGivesManyMatchesOnFewEvents(t *testing.T) {
	e, samples := realEngine(t)
	matches, stats, err := analyse(t, e, copySample(t, samples, "c_tchopper_service.evtx"))
	if err != nil {
		t.Fatal(err)
	}
	if stats.MatchedEvents == 0 || len(matches) <= stats.MatchedEvents {
		t.Errorf("one event should match several rules: %d matches on %d events", len(matches), stats.MatchedEvents)
	}
	for _, m := range matches {
		if m.EventID != 7045 || m.Channel != "System" {
			t.Fatalf("unexpected event %s %d", m.Channel, m.EventID)
		}
		dm := detect.ToLedger(m, "")
		if dm.Host == nil || dm.Host.Kind != ledger.EntityHost || len(dm.Edges) != 0 {
			t.Fatalf("7045 gives the host and no edges: %+v", dm)
		}
	}
	// A service name with a huge value is bounded.
	for _, m := range matches {
		for name, value := range m.Fields {
			if len(value) > 4096 {
				t.Errorf("field %s holds %d bytes", name, len(value))
			}
		}
	}
}

func TestRealEngineOnLogsWithNoMatchGivesNoMatchAndNoError(t *testing.T) {
	e, samples := realEngine(t)
	for _, name := range []string{"b_wmiexec_sysmon.evtx", "f_petipotam_10mb.evtx"} {
		path := copySample(t, samples, name)
		matches, stats, err := analyse(t, e, path)
		if err != nil || len(matches) != 0 || stats.Detections != 0 {
			t.Errorf("%s: %d matches, %+v, %v", name, len(matches), stats, err)
		}
	}
}

func TestRealEngineOnSysmonFileCreation(t *testing.T) {
	e, samples := realEngine(t)
	matches, _, err := analyse(t, e, copySample(t, samples, "g_memssp_sysmon11.evtx"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range matches {
		dm := detect.ToLedger(m, "")
		if m.EventID == 11 && (len(dm.Edges) == 0 || len(dm.Links) == 0) {
			t.Errorf("a Sysmon 11 event gave no process-wrote-file edge: %+v", dm)
		}
	}
}

// A file that is cut off or is not a log never reaches the engine and gives a
// plain message. Chainsaw itself exits with 0 on a cut-off file.
func TestRealEngineBadInputs(t *testing.T) {
	e, samples := realEngine(t)
	good := copySample(t, samples, "c_tchopper_service.evtx")
	data, _ := os.ReadFile(good)
	cases := map[string][]byte{
		"cut off":  data[:500000],
		"header":   data[:4096],
		"text":     []byte("this is plain text, renamed to .evtx\n"),
		"magic":    append([]byte("ElfFile\x00"), make([]byte, 5000)...),
		"empty":    {},
		"one byte": {0x45},
	}
	for name, content := range cases {
		path := filepath.Join(t.TempDir(), "input.evtx")
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		matches, _, err := analyse(t, e, path)
		user, ok := detect.AsUserError(err)
		if !ok || len(matches) != 0 || strings.TrimSpace(user.Message) == "" {
			t.Errorf("%s: matches=%d err=%v", name, len(matches), err)
		}
	}
}
