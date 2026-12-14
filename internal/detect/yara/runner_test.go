package yara

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
)

func TestM3YaraSandbox(t *testing.T) {
	marker := []byte("header fartex-m3-yara-fixture trailer")
	t.Run("positive_negative_and_credit", func(t *testing.T) {
		t.Setenv("FARTEX_YARA_FORBIDDEN_ENV", "fixture-only")
		runner := newTestRunner(t, "fixture")
		for _, data := range [][]byte{marker, []byte("ordinary synthetic file")} {
			ref := testFileRef(data)
			var matches []analysis.FindingMatch
			coverage, err := runner.Scan(t.Context(), ref, bytes.NewReader(data), func(match analysis.FindingMatch) error {
				matches = append(matches, match)
				return nil
			})
			if err != nil || coverage.Unknown || coverage.Parsed != 1 || coverage.Skipped != 0 {
				t.Fatalf("complete scan = %+v, %v", coverage, err)
			}
			if !bytes.Equal(data, marker) {
				if len(matches) != 0 {
					t.Fatalf("negative fixture produced %d matches", len(matches))
				}
				continue
			}
			if len(matches) != 1 {
				t.Fatalf("positive fixture produced %d matches", len(matches))
			}
			match := matches[0]
			if match.RuleID != "fartex_m3_fixture" || match.EngineVersion != "1.25.0" || len(match.RuleDigest) != 64 || match.RuleVersion != "1" || len(match.Authors) != 1 || match.Authors[0] != "fartex contributors" || match.Ref != ref || match.EventID != analysis.EventID(ref) {
				t.Fatalf("missing pinned attribution or custody: %+v", match)
			}
			if len(match.FileOffsets) != 1 || match.FileOffsets[0].Offset != 7 || match.FileOffsets[0].Length != 22 {
				t.Fatalf("incorrect evidence interval: %+v", match.FileOffsets)
			}
		}
	})
	for _, test := range []struct {
		name, worker, reason string
		id                   func(analysis.RawRef) analysis.RawRef
	}{
		{name: "timeout", worker: "sleep", reason: "scan_timeout"},
		{name: "malformed_response", worker: "malformed", reason: "malformed"},
		{name: "missing_offset", worker: "missing_offset", reason: "malformed"},
		{name: "foreign_rule", worker: "foreign", reason: "malformed"},
		{name: "invalid_byte_range", worker: "offset", reason: "malformed"},
		{name: "output_cap", worker: "output", reason: "limit"},
		{name: "worker_resource_failure", worker: "memory", reason: "scan_failed"},
		{name: "custody_mismatch", worker: "must_not_run", reason: "malformed", id: func(ref analysis.RawRef) analysis.RawRef {
			ref.SHA256 = strings.Repeat("0", 64)
			return ref
		}},
		{name: "input_cap", worker: "must_not_run", reason: "limit", id: func(ref analysis.RawRef) analysis.RawRef {
			ref.Size = 32 << 20
			return ref
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			runner := newTestRunner(t, test.worker)
			if test.worker == "sleep" {
				runner.Deadline = 100 * time.Millisecond
			}
			ref := testFileRef(marker)
			if test.id != nil {
				ref = test.id(ref)
			}
			coverage, err := runner.Scan(t.Context(), ref, bytes.NewReader(marker), func(analysis.FindingMatch) error {
				t.Error("failed scan emitted an uncommitted match")
				return nil
			})
			if err == nil || !coverage.Unknown || coverage.Parsed != 0 || coverage.Skipped != 1 || len(coverage.ReasonCodes) != 1 || string(coverage.ReasonCodes[0]) != test.reason {
				t.Fatalf("missing failure receipt (%s): %+v, %v", test.reason, coverage, err)
			}
			if len(coverage.Detection) != 1 || coverage.Detection[0].State != "failed" ||
				coverage.Detection[0].RuleID != FixtureRuleID || coverage.Detection[0].EvidenceID != ref.EvidenceID ||
				coverage.Detection[0].Reason != test.reason {
				t.Fatalf("incorrect per-rule failure receipt: %+v", coverage.Detection)
			}
		})
	}
	t.Run("one_active_request", func(t *testing.T) {
		runner := newTestRunner(t, "fixture")
		command := runner.command
		started, release := make(chan struct{}), make(chan struct{})
		runner.command = func(ctx context.Context) *exec.Cmd {
			select {
			case <-started:
			default:
				close(started)
				<-release
			}
			return command(ctx)
		}
		ref := testFileRef(marker)
		emit := func(analysis.FindingMatch) error { return nil }
		finished := make(chan error, 1)
		go func() {
			_, err := runner.Scan(t.Context(), ref, bytes.NewReader(marker), emit)
			finished <- err
		}()
		<-started
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		coverage, err := runner.Scan(ctx, ref, bytes.NewReader(marker), emit)
		cancel()
		close(release)
		if firstErr := <-finished; firstErr != nil {
			t.Fatalf("active scan failed: %v", firstErr)
		}
		if err == nil || !coverage.Unknown || len(coverage.ReasonCodes) != 1 || coverage.ReasonCodes[0] != scanTimeout {
			t.Fatalf("queued scan ignored deadline: %+v, %v", coverage, err)
		}
	})
	t.Run("native_scanner", func(t *testing.T) {
		binary := os.Getenv("FXM3_YARA_URL")
		if binary == "" {
			t.Skip("isolated YARA executable is not configured")
		}
		runner := Runner{Executable: binary, ScratchDir: t.TempDir()}
		for _, data := range [][]byte{marker, []byte("ordinary synthetic file")} {
			want := 0
			if bytes.Equal(data, marker) {
				want = 1
			}
			var got int
			coverage, err := runner.Scan(t.Context(), testFileRef(data), bytes.NewReader(data), func(match analysis.FindingMatch) error {
				got++
				if len(match.FileOffsets) != 1 || match.FileOffsets[0].Offset != 7 || match.FileOffsets[0].Length != 22 {
					t.Fatalf("native evidence interval = %+v", match.FileOffsets)
				}
				return nil
			})
			if err != nil || coverage.Unknown || coverage.Parsed != 1 || got != want {
				t.Fatalf("native scan got %d matches, want %d, coverage = %+v, error = %v", got, want, coverage, err)
			}
		}
		t.Run("offset_cap", func(t *testing.T) {
			synthetic := bytes.Repeat([]byte(FixtureMarker+" "), MaxOffsets+1)
			coverage, err := runner.Scan(t.Context(), testFileRef(synthetic), bytes.NewReader(synthetic), func(analysis.FindingMatch) error {
				t.Error("native scan returned matches past its offset cap")
				return nil
			})
			if err == nil || !coverage.Unknown || len(coverage.ReasonCodes) != 1 || coverage.ReasonCodes[0] != analysis.CoverageLimit {
				t.Fatalf("native offset cap returned %+v, %v", coverage, err)
			}
		})
		t.Run("read_deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			defer writer.Close()
			cmd := exec.CommandContext(ctx, binary)
			cmd.Stdin = reader
			result, err := cmd.Output()
			if err != nil {
				t.Fatalf("worker did not close the stalled request: %v", err)
			}
			response, err := decodeResponse(result, 1)
			if err != nil || response.Failure != scanTimeout {
				t.Fatalf("native stalled request returned %+v, %v", response, err)
			}
		})
		t.Run("malformed_request", func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), binary)
			result, err := cmd.Output()
			if err != nil {
				t.Fatalf("worker did not return an empty-input receipt: %v", err)
			}
			response, err := decodeResponse(result, 1)
			if err != nil || response.Failure != analysis.CoverageMalformed {
				t.Fatalf("native malformed request returned %+v, %v", response, err)
			}
		})
		t.Run("address_space_denial", func(t *testing.T) {
			wrapper := os.Getenv("FXM3_YARA_MEMORY_FAILURE_BIN")
			if wrapper == "" {
				t.Skip("isolated address-space limit launcher is not configured")
			}
			limited := Runner{Executable: wrapper, ScratchDir: t.TempDir()}
			ref := testFileRef(marker)
			coverage, err := limited.Scan(t.Context(), ref, bytes.NewReader(marker), func(analysis.FindingMatch) error {
				t.Error("memory-denied scanner emitted a match")
				return nil
			})
			if err == nil || !coverage.Unknown || len(coverage.Detection) != 1 ||
				coverage.Detection[0].State != "failed" || coverage.Detection[0].Reason != string(scanFailed) ||
				coverage.Detection[0].EvidenceID != ref.EvidenceID || coverage.Detection[0].RuleID != FixtureRuleID {
				t.Fatalf("native memory denial returned %+v, %v", coverage, err)
			}
		})
	})
}

func testFileRef(data []byte) analysis.RawRef {
	digest := sha256.Sum256(data)
	return analysis.RawRef{CaseID: "case", EvidenceID: "evidence", SHA256: hex.EncodeToString(digest[:]), Format: "file", Locator: "offset:0", Size: int64(len(data))}
}

func newTestRunner(t *testing.T, mode string) Runner {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Runner{ScratchDir: t.TempDir(), command: func(ctx context.Context) *exec.Cmd {
		if mode == "must_not_run" {
			t.Error("scanner started with unverified input")
		}
		return exec.CommandContext(ctx, binary, "-test.run=^TestYaraWorkerFixture$", "--", mode)
	}}
}

func TestYaraWorkerFixture(t *testing.T) {
	if len(os.Args) < 2 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		os.Exit(2)
	}
	switch os.Args[len(os.Args)-1] {
	case "fixture":
		if _, inherited := os.LookupEnv("FARTEX_YARA_FORBIDDEN_ENV"); inherited {
			os.Exit(2)
		}
		if bytes.Contains(data, []byte("fartex-m3-yara-fixture")) {
			fmt.Print(`{"matches":[{"rule_id":"fartex_m3_fixture","offsets":[{"offset":7,"length":22}]}]}`)
		} else {
			fmt.Print(`{"matches":[]}`)
		}
	case "sleep":
		time.Sleep(10 * time.Second)
	case "malformed":
		fmt.Print(`{"matches":[]}{"unexpected":"second reply"}`)
	case "missing_offset":
		fmt.Print(`{"matches":[{"rule_id":"fartex_m3_fixture","offsets":[{"length":22}]}]}`)
	case "foreign":
		fmt.Print(`{"matches":[{"rule_id":"foreign","offsets":[{"offset":7,"length":22}]}]}`)
	case "offset":
		fmt.Print(`{"matches":[{"rule_id":"fartex_m3_fixture","offsets":[{"offset":10000,"length":22}]}]}`)
	case "output":
		fmt.Print(strings.Repeat(" ", 1<<20) + `{"matches":[]}`)
	case "memory":
		os.Exit(137)
	default:
		os.Exit(2)
	}
	os.Exit(0)
}
