package yara

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
)

const (
	MaxInputBytes                          = 8 << 20
	MaxOutputBytes                         = 64 << 10
	MaxOffsets                             = analysis.MaxFileMatchOffsets
	EngineVersion                          = "1.25.0"
	FixtureRuleID                          = "fartex_m3_fixture"
	FixtureMarker                          = "fartex-m3-yara-fixture"
	fixtureDigest                          = "593fd7512a2585350da0c4567ed4ae0b424c75dcd7a6105692de942668e9a76e"
	scanTimeout    analysis.CoverageReason = "scan_timeout"
	scanFailed     analysis.CoverageReason = "scan_failed"
)

// Runner invokes one trusted isolated scanner per verified object over private pipes.
// Executable is an absolute deployment-owned path and can be an isolation launcher.
// ScratchDir belongs to the supervisor and must point to bounded private storage.
type Runner struct {
	Executable string
	ScratchDir string
	Deadline   time.Duration
	command    func(context.Context) *exec.Cmd
	initSlot   sync.Once
	slot       chan struct{}
}

// Match is the pinned scanner's response for one rule.
type Match struct {
	RuleID  string                     `json:"rule_id"`
	Offsets []analysis.FileMatchOffset `json:"offsets"`
}

// Response carries either validated match intervals or a bounded failure code.
type Response struct {
	Matches []Match                 `json:"matches"`
	Failure analysis.CoverageReason `json:"failure,omitempty"`
}

// Scan verifies the exact recorded input before launching the scanner. The caller
// supplies custody bytes from a current processing grant. Use a reader that
// honors ctx when its reads can block.
func (r *Runner) Scan(ctx context.Context, ref analysis.RawRef, src io.Reader, emit func(analysis.FindingMatch) error) (analysis.Coverage, error) {
	fail := func(reason analysis.CoverageReason) (analysis.Coverage, error) {
		coverage := analysis.Coverage{Unknown: true, Skipped: 1, ReasonCodes: []analysis.CoverageReason{reason}}
		coverage.Detection = []analysis.RuleSourceCoverage{{RuleID: FixtureRuleID, EvidenceID: ref.EvidenceID, State: "failed", Reason: string(reason)}}
		return coverage, errors.New("YARA scan incomplete")
	}
	if ref.Size > MaxInputBytes {
		return fail(analysis.CoverageLimit)
	}
	if src == nil || emit == nil || ref.Locator != "offset:0" || ref.Validate() != nil {
		return fail(analysis.CoverageMalformed)
	}
	if !filepath.IsAbs(r.ScratchDir) || (r.command == nil && !filepath.IsAbs(r.Executable)) {
		return fail(scanFailed)
	}
	timeout := r.Deadline
	if timeout <= 0 || timeout > 15*time.Second {
		timeout = 15 * time.Second
	}
	scan, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	r.initSlot.Do(func() { r.slot = make(chan struct{}, 1) })
	select {
	case r.slot <- struct{}{}:
		defer func() { <-r.slot }()
	case <-scan.Done():
		return fail(scanTimeout)
	}

	stage, err := os.CreateTemp(r.ScratchDir, ".yara-request-*")
	if err != nil {
		return fail(scanFailed)
	}
	defer os.Remove(stage.Name())
	defer stage.Close()
	digest := sha256.New()
	count, err := io.Copy(io.MultiWriter(stage, digest), io.LimitReader(contextReader{scan, src}, ref.Size+1))
	if scan.Err() != nil {
		return fail(scanTimeout)
	}
	if err != nil || count != ref.Size || hex.EncodeToString(digest.Sum(nil)) != ref.SHA256 {
		return fail(analysis.CoverageMalformed)
	}
	input, err := os.Open(stage.Name())
	if err != nil {
		return fail(scanFailed)
	}
	defer input.Close()
	if err := stage.Close(); err != nil {
		return fail(scanFailed)
	}

	var cmd *exec.Cmd
	if r.command == nil {
		cmd = exec.CommandContext(scan, r.Executable)
	} else {
		cmd = r.command(scan)
	}
	cmd.Stdin = input
	cmd.Env = []string{"HOME=/nonexistent", "LANG=C", "TZ=UTC", "TMPDIR=/tmp"}
	cmd.Dir = r.ScratchDir
	cmd.WaitDelay = 250 * time.Millisecond
	out := &limitBuffer{}
	cmd.Stdout = out
	err = cmd.Run()
	if scan.Err() != nil {
		return fail(scanTimeout)
	}
	if out.exceeded {
		return fail(analysis.CoverageLimit)
	}
	if err != nil {
		return fail(scanFailed)
	}

	response, err := decodeResponse(out.buffer.Bytes(), ref.Size)
	if err != nil {
		return fail(analysis.CoverageMalformed)
	}
	if response.Failure != "" {
		return fail(response.Failure)
	}
	for _, result := range response.Matches {
		match := analysis.FindingMatch{
			Engine: analysis.EngineYARA, EngineVersion: EngineVersion,
			RuleID: result.RuleID, RuleDigest: fixtureDigest, RuleVersion: "1",
			PackDigest: fixtureDigest, Authors: []string{"fartex contributors"},
			Ref: ref, EventID: analysis.EventID(ref), FileOffsets: result.Offsets,
		}
		if err := emit(match); err != nil {
			coverage, _ := fail(scanFailed)
			return coverage, err
		}
	}
	counts := uint64(len(response.Matches))
	return analysis.Coverage{Parsed: 1, Detection: []analysis.RuleSourceCoverage{{
		RuleID: FixtureRuleID, EvidenceID: ref.EvidenceID, State: "complete", Matched: counts, Emitted: counts,
	}}}, nil
}

func decodeResponse(raw []byte, size int64) (Response, error) {
	var wire struct {
		Matches []struct {
			RuleID  string `json:"rule_id"`
			Offsets []struct {
				Offset *int64
				Length int64
			}
		}
		Failure analysis.CoverageReason
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&wire) != nil || decoder.Decode(new(any)) != io.EOF || wire.Matches == nil || len(wire.Matches) > 1 {
		return Response{}, errors.New("invalid YARA response")
	}
	response := Response{Matches: []Match{}, Failure: wire.Failure}
	if response.Failure != "" {
		switch response.Failure {
		case scanFailed, scanTimeout, analysis.CoverageLimit, analysis.CoverageMalformed:
			if len(wire.Matches) == 0 {
				return response, nil
			}
		}
		return Response{}, errors.New("invalid YARA failure")
	}
	for _, match := range wire.Matches {
		if match.RuleID != FixtureRuleID || len(match.Offsets) == 0 || len(match.Offsets) > MaxOffsets {
			return Response{}, errors.New("invalid YARA rule match")
		}
		offsets := make([]analysis.FileMatchOffset, 0, len(match.Offsets))
		var previous int64 = -1
		for _, interval := range match.Offsets {
			if interval.Offset == nil || *interval.Offset <= previous || interval.Length != int64(len(FixtureMarker)) ||
				*interval.Offset > size-interval.Length {
				return Response{}, errors.New("invalid YARA match interval")
			}
			previous = *interval.Offset
			offsets = append(offsets, analysis.FileMatchOffset{Offset: *interval.Offset, Length: interval.Length})
		}
		response.Matches = append(response.Matches, Match{RuleID: match.RuleID, Offsets: offsets})
	}
	return response, nil
}

type contextReader struct {
	ctx context.Context
	src io.Reader
}

func (r contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(buffer)
}

type limitBuffer struct {
	buffer   bytes.Buffer
	exceeded bool
}

func (b *limitBuffer) Write(data []byte) (int, error) {
	if len(data) > MaxOutputBytes-b.buffer.Len() {
		b.exceeded = true
		return 0, errors.New("YARA response exceeds limit")
	}
	return b.buffer.Write(data)
}
