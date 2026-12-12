package chainsaw

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/detect"
	"github.com/oguzhanf/fartex/internal/detect/evtx"
)

// Messages for the analyst. None of them holds text from evidence or from the
// engine: the engine's own text goes to the service log only.
const (
	msgNotEventLog = "This file is not a Windows event log, so it was not analysed."
	msgTruncated   = "This event log is cut off: the file is shorter than its header says. It was not analysed."
	msgDamaged     = "This event log is damaged: some of its parts are not valid. It was not analysed."
	msgEngineError = "The analysis engine could not read this file. The file is kept as evidence and was not analysed."
	msgIncomplete  = "The output of the analysis engine was incomplete, so this analysis cannot be trusted. Nothing more was kept."
	msgMemory      = "The analysis used more memory than the limit of 2 GiB and was stopped."
	msgKilled      = "The analysis engine was stopped by the system, most likely because it ran out of memory. The file is kept as evidence and was not analysed."
	msgNoSummary   = "The analysis engine did not report a result summary, so this analysis may be incomplete."
	msgLiveDetail  = " The log was probably still in use when it was collected, so this is expected and is not a sign of tampering."
)

// msgSignal is the message for an engine that a signal other than a kill ended.
func msgSignal(n int) string {
	return fmt.Sprintf("The analysis engine was stopped by the system (signal %d) and the analysis did not finish.", n)
}

// msgSkippedParts is the message for a log of which some parts were left out.
func msgSkippedParts(bad, total int, live bool) string {
	text := fmt.Sprintf("%d of %d parts of this log could not be read and were skipped.", bad, total)
	if live {
		text += msgLiveDetail
	}
	return text
}

// Engine runs Chainsaw. The zero value of every limit means the default.
type Engine struct {
	// Binary is the path of the chainsaw executable.
	Binary string
	// RulesDir holds the Sigma rules (-s). MappingFile is the mapping for them
	// (--mapping): Chainsaw's own sigma-event-logs-all.yml, unmodified.
	RulesDir    string
	MappingFile string

	Timeout      time.Duration
	MaxEvents    int
	MaxLineBytes int
	MaxRSS       int64
	// MemoryPoll is how often the memory of the engine is read.
	MemoryPoll time.Duration
	// WaitDelay is how long to wait for the engine's output to close after it was killed.
	WaitDelay time.Duration
}

var _ detect.Engine = (*Engine)(nil)

func (e *Engine) Name() string { return "chainsaw" }

var versionPattern = regexp.MustCompile(`^chainsaw (\d+\.\d+\.\d+[0-9A-Za-z.+-]*)$`)

// Version runs `chainsaw --version`, which prints "chainsaw 2.18.1".
func (e *Engine) Version(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.Binary, "--version")
	cmd.Env = minimalEnv(os.TempDir())
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("chainsaw --version: %w", err)
	}
	match := versionPattern.FindStringSubmatch(strings.TrimSpace(out.String()))
	if match == nil {
		return "", errors.New("chainsaw --version printed an unexpected text")
	}
	return match[1], nil
}

// minimalEnv is all the environment the engine gets. The environment of the
// service holds the database password; it never passes through.
func minimalEnv(home string) []string {
	return []string{"PATH=/usr/bin:/bin", "HOME=" + home, "LANG=C.UTF-8", "RUST_BACKTRACE=0"}
}

var (
	ansiPattern     = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	rulesPattern    = regexp.MustCompile(`Loaded (\d+) detection rules(?: \((\d+) not loaded\))?`)
	detectedPattern = regexp.MustCompile(`(\d+) Detections found on (\d+) documents`)
)

// The engine's own text on stderr is kept as its first and its last bytes, so
// that the line at the end (the summary) survives a noisy engine. What lies
// between is counted and dropped.
const (
	stderrHead = 32 << 10
	stderrTail = 32 << 10
)

// ringWriter keeps the first stderrHead bytes and the last stderrTail bytes.
type ringWriter struct {
	mu      sync.Mutex
	head    []byte
	tail    []byte // a ring of stderrTail bytes once it is full
	tailPos int
	total   int64
}

func (c *ringWriter) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	c.total += int64(n)
	if room := stderrHead - len(c.head); room > 0 {
		k := min(room, len(p))
		c.head = append(c.head, p[:k]...)
		p = p[k:]
	}
	if len(p) > stderrTail {
		p = p[len(p)-stderrTail:]
		c.tail, c.tailPos = append(c.tail[:0], p...), 0
		return n, nil
	}
	for len(p) > 0 {
		if len(c.tail) < stderrTail {
			k := min(stderrTail-len(c.tail), len(p))
			c.tail = append(c.tail, p[:k]...)
			p = p[k:]
			continue
		}
		k := min(stderrTail-c.tailPos, len(p))
		copy(c.tail[c.tailPos:], p[:k])
		c.tailPos = (c.tailPos + k) % stderrTail
		p = p[k:]
	}
	return n, nil
}

func (c *ringWriter) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	tail := c.tail
	if len(c.tail) == stderrTail && c.tailPos != 0 {
		tail = append(append([]byte(nil), c.tail[c.tailPos:]...), c.tail[:c.tailPos]...)
	}
	text := string(c.head)
	if omitted := c.total - int64(len(c.head)) - int64(len(tail)); omitted > 0 {
		text += fmt.Sprintf("\n... %d bytes omitted ...\n", omitted)
	}
	return scrub(text + string(tail))
}

// scrub removes colour codes and control characters from engine text.
func scrub(s string) string {
	s = ansiPattern.ReplaceAllString(strings.ToValidUTF8(s, "�"), "")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

func (e *Engine) timeout() time.Duration {
	if e.Timeout > 0 {
		return e.Timeout
	}
	return detect.EngineTimeout
}

func (e *Engine) maxEvents() int {
	if e.MaxEvents > 0 {
		return e.MaxEvents
	}
	return detect.MaxMatchedEvents
}

func (e *Engine) maxLine() int {
	if e.MaxLineBytes > 0 {
		return e.MaxLineBytes
	}
	return detect.MaxLineBytes
}

func (e *Engine) maxRSS() int64 {
	if e.MaxRSS > 0 {
		return e.MaxRSS
	}
	return detect.EngineMemoryBytes
}

func orDuration(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}

// Analyse runs `chainsaw --no-banner hunt <path> -s <rules> --mapping <mapping>
// --jsonl` and emits what it prints. The command line has no -q (that flag hides
// the error text) and no --skip-errors (a file that cannot be read must fail, not
// give a short answer that looks complete).
func (e *Engine) Analyse(ctx context.Context, path string, emit func(detect.Match) error) (detect.Stats, error) {
	var stats detect.Stats
	if err := checkFile(path, &stats); err != nil {
		return stats, err
	}
	selector := detect.NewSelector(e.maxEvents(), 0, 0)

	runCtx, cancelRun := context.WithTimeout(ctx, e.timeout())
	defer cancelRun()
	cmd := exec.CommandContext(runCtx, e.Binary, "--no-banner", "hunt", path, "-s", e.RulesDir, "--mapping", e.MappingFile, "--jsonl")
	cmd.Dir = filepath.Dir(path)
	cmd.Env = minimalEnv(filepath.Dir(path))
	cmd.WaitDelay = orDuration(e.WaitDelay, 5*time.Second)
	configureProcess(cmd)
	stdoutR, stdoutW := io.Pipe()
	stderr := &ringWriter{}
	cmd.Stdout, cmd.Stderr = stdoutW, stderr

	started := time.Now()
	if err := cmd.Start(); err != nil {
		return stats, fmt.Errorf("starting the engine: %w", err)
	}
	waited := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		stdoutW.CloseWithError(err) // the reader sees the end of the output
		waited <- err
	}()

	var memoryKilled atomic.Bool
	stopWatch := make(chan struct{})
	var watch sync.WaitGroup
	watch.Add(1)
	go func() {
		defer watch.Done()
		e.watchMemory(cmd, e.maxRSS(), &memoryKilled, stopWatch)
	}()

	// The engine is read to its end: its output has no useful order, so the
	// selector decides afterwards what is kept.
	e.readOutput(stdoutR, &stats, selector)
	stdoutR.Close()
	waitErr := <-waited
	close(stopWatch)
	watch.Wait()
	stats.DurationMS = time.Since(started).Milliseconds()
	log := stderr.text()
	stats.EngineLog = log
	if m := rulesPattern.FindStringSubmatch(log); m != nil {
		stats.RulesLoaded, _ = strconv.Atoi(m[1])
		if m[2] != "" {
			stats.RulesNotLoaded, _ = strconv.Atoi(m[2])
		}
	}

	switch {
	case ctx.Err() != nil:
		return stats, ctx.Err()
	case memoryKilled.Load():
		return stats, &detect.UserError{Message: msgMemory}
	case runCtx.Err() != nil:
		return stats, &detect.UserError{Message: fmt.Sprintf("The analysis did not finish within %s and was stopped.", describe(e.timeout()))}
	}
	var exit *exec.ExitError
	if waitErr != nil && !errors.As(waitErr, &exit) && !errors.Is(waitErr, io.ErrClosedPipe) {
		return stats, fmt.Errorf("running the engine: %w", waitErr)
	}
	if signal, ok := exitSignal(waitErr); ok {
		// Not our own kill (the memory watchdog and the timeout were handled above).
		// A kill from outside is, in a container, most often the memory limit.
		if signal == 9 {
			return stats, &detect.UserError{Message: msgKilled, Cause: fmt.Errorf("the engine stopped: %v", waitErr)}
		}
		return stats, &detect.UserError{Message: msgSignal(signal), Cause: fmt.Errorf("the engine stopped: %v", waitErr)}
	}
	if waitErr != nil {
		return stats, &detect.UserError{Message: msgEngineError, Cause: fmt.Errorf("the engine stopped: %v", waitErr)}
	}
	if m := detectedPattern.FindStringSubmatch(log); m != nil {
		if reported, _ := strconv.Atoi(m[1]); reported != stats.Detections {
			return stats, &detect.UserError{Message: msgIncomplete,
				Cause: fmt.Errorf("the engine reported %d detections and %d lines were read", reported, stats.Detections)}
		}
	} else {
		// Without the summary line nothing says that the output is whole. The
		// matches that were read are kept, and the run says it may be incomplete.
		stats.Partial = append(stats.Partial, msgNoSummary)
	}
	// What was kept, most severe first.
	stats.MatchedEvents = selector.Events()
	stats.Kept = selector.Kept()
	if dropped := selector.Dropped(); len(dropped) > 0 {
		stats.Limited = true
		stats.DroppedBySeverity = dropped
	}
	if n := selector.DroppedPerEvent(); n > 0 {
		stats.DroppedPerEvent = n
		stats.Partial = append(stats.Partial, detect.PerEventMessage(n))
	}
	if err := selector.Emit(emit); err != nil {
		return stats, err
	}
	return stats, nil
}

func describe(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		n := int(d / time.Minute)
		if n == 1 {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", n)
	}
	return d.Round(time.Millisecond).String()
}

// checkFile makes sure the file is a whole event log before the engine sees it.
func checkFile(path string, stats *detect.Stats) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("opening the event log: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	report, err := checkEvtx(file, info.Size())
	stats.Chunks = report.DeclaredChunks
	switch {
	case err == nil:
		if report.BadChunks > 0 {
			// Some parts are not sound. The engine gets a copy without them (the file
			// is the private scratch copy, never the stored evidence), and the run says
			// how many parts were left out.
			file.Close()
			if rerr := repackEvtx(path, report); rerr != nil {
				return &detect.UserError{Message: msgDamaged, Cause: fmt.Errorf("the copy could not be repaired: %w", rerr)}
			}
			stats.BadChunks = report.BadChunks
			stats.Partial = append(stats.Partial, msgSkippedParts(report.BadChunks, report.DeclaredChunks, report.LiveLikely))
		}
		return nil
	case errors.Is(err, evtx.ErrNotEventLog):
		return &detect.UserError{Message: msgNotEventLog, Cause: err}
	case errors.Is(err, evtx.ErrTruncated):
		return &detect.UserError{Message: msgTruncated, Cause: err}
	case errors.Is(err, evtx.ErrDamaged):
		return &detect.UserError{Message: msgDamaged, Cause: err}
	}
	return err
}

// readOutput reads all the lines of the engine's output and gives the matches to
// the selector. A line that cannot be read is counted as skipped.
func (e *Engine) readOutput(r io.Reader, stats *detect.Stats, selector *detect.Selector) {
	reader := bufio.NewReaderSize(r, 64<<10)
	for {
		text, tooLong, err := readLine(reader, e.maxLine())
		if len(text) > 0 || tooLong {
			stats.Detections++
			if tooLong {
				stats.Skipped++
			} else if matches, perr := ParseLine(text); perr != nil {
				stats.Skipped++
			} else {
				for _, m := range matches {
					selector.Add(m)
				}
			}
		}
		if err != nil {
			// The end, or the pipe closed with the engine's own exit error, which
			// Analyse reads from Wait.
			return
		}
	}
}

// readLine reads one line of at most max bytes. A longer line is read to its end
// and dropped, and reported as tooLong. The text has no line break.
func readLine(r *bufio.Reader, max int) (line []byte, tooLong bool, err error) {
	var acc []byte
	for {
		part, perr := r.ReadSlice('\n')
		if !tooLong {
			if len(acc)+len(part) > max+1 {
				tooLong, acc = true, nil
			} else {
				acc = append(acc, part...)
			}
		}
		switch {
		case perr == nil:
			return bytes.TrimRight(acc, "\r\n"), tooLong, nil
		case errors.Is(perr, bufio.ErrBufferFull):
			continue
		default:
			return bytes.TrimRight(acc, "\r\n"), tooLong, perr
		}
	}
}

// watchMemory reads the resident memory of the engine and kills it above the
// limit. Linux only; elsewhere readRSS says it cannot read.
func (e *Engine) watchMemory(cmd *exec.Cmd, limit int64, killed *atomic.Bool, stop <-chan struct{}) {
	ticker := time.NewTicker(orDuration(e.MemoryPoll, 250*time.Millisecond))
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if cmd.Process == nil {
				continue
			}
			if rss, ok := readRSS(cmd.Process.Pid); ok && rss > limit {
				killed.Store(true)
				killProcess(cmd)
				return
			}
		}
	}
}

var _ = utf8.RuneError

// checkEvtx and repackEvtx are the structure check and the repair of a scratch
// copy. They are variables so that a test can stand in for them.
var (
	checkEvtx  = evtx.Check
	repackEvtx = evtx.Repack
)
