//go:build !windows

package chainsaw_test

import (
	"os"
	"strings"
	"testing"
)

// The real engine on a real log of which one part is damaged. A flipped byte in
// the records of one 64 KiB chunk must not make the whole analysis fail (Chainsaw
// alone exits 1 for some damage, and ignores checksums for the rest), and must not
// pass as complete: the run keeps the matches of the other chunks and says, in
// plain words, that N of M parts were skipped.
func TestRealEngineSkipsADamagedPartAndSaysSo(t *testing.T) {
	e, samples := realEngine(t)
	clean := copySample(t, samples, "c_tchopper_service.evtx")
	baseline, baseStats, err := analyse(t, e, clean)
	if err != nil || len(baseline) == 0 || len(baseStats.Partial) != 0 {
		t.Fatalf("baseline: %d matches, stats %+v, err %v", len(baseline), baseStats, err)
	}

	data, _ := os.ReadFile(clean)
	const header, chunk = 4096, 65536
	if len(data) < header+4*chunk {
		t.Skip("the sample has fewer than four chunks")
	}
	// Flip a byte in the record area of the third chunk.
	data[header+2*chunk+chunk/2] ^= 0xFF
	damaged := copySample(t, samples, "c_tchopper_service.evtx")
	if err := os.WriteFile(damaged, data, 0o600); err != nil {
		t.Fatal(err)
	}
	matches, stats, err := analyse(t, e, damaged)
	if err != nil {
		t.Fatalf("a log with one damaged part failed as a whole: %v", err)
	}
	if len(stats.Partial) == 0 || !strings.Contains(strings.Join(stats.Partial, " "), "1 of ") || !strings.Contains(strings.Join(stats.Partial, " "), "parts of this log could not be read and were skipped") {
		t.Fatalf("no plain partial message: %q", stats.Partial)
	}
	if len(matches) == 0 || len(matches) >= len(baseline) {
		t.Errorf("matches = %d, baseline %d: want some, and fewer than the baseline", len(matches), len(baseline))
	}
}
