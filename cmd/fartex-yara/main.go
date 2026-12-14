//go:build linux && amd64

// fartex-yara scans one artifact from a private stdin pipe and replies on stdout.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"slices"
	"strconv"
	"syscall"
	"time"
	"unsafe"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/detect/yara"
	"golang.org/x/sys/unix"
)

const (
	enginePath    = "/app/yr"
	rulesPath     = "/app/qualification.yarc"
	inputPath     = "/proc/self/fd/3"
	workerTimeout = 12 * time.Second
)

func main() {
	os.Clearenv()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, workerTimeout)
	defer cancel()

	reply := yara.Response{Matches: []yara.Match{}}
	if len(os.Args) != 1 || checkSandbox() != nil {
		reply.Failure = "scan_failed"
	} else {
		reply = readRequest(ctx)
	}
	if err := json.NewEncoder(os.Stdout).Encode(reply); err != nil {
		os.Exit(1)
	}
}

func readRequest(ctx context.Context) yara.Response {
	response := yara.Response{Matches: []yara.Match{}, Failure: "scan_failed"}
	fd, err := unix.FcntlInt(os.Stdin.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return response
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return response
	}
	input := os.NewFile(uintptr(fd), "private-request")
	defer input.Close()
	stop := context.AfterFunc(ctx, func() { input.Close() })
	defer stop()
	return scan(ctx, input)
}

func scan(ctx context.Context, src io.Reader) yara.Response {
	reply := yara.Response{Matches: []yara.Match{}}
	input, size, failure := stageInput(src)
	if failure != "" {
		reply.Failure = failure
		if ctx.Err() != nil {
			reply.Failure = "scan_timeout"
		}
		return reply
	}
	defer input.Close()

	args := []string{"scan", "--compiled-rules", "--no-mmap", "--disable-console-logs",
		"--output-format", "ndjson", "--print-strings=0", "--threads", "1", "--timeout", "10",
		"--max-matches-per-pattern", strconv.Itoa(yara.MaxOffsets + 1), rulesPath, inputPath}
	cmd := exec.CommandContext(ctx, enginePath, args...)
	cmd.Dir = "/app"
	cmd.Env = []string{"HOME=/nonexistent", "LANG=C", "TZ=UTC", "TMPDIR=/tmp", "RAYON_NUM_THREADS=1"}
	cmd.Stdin = input
	cmd.ExtraFiles = []*os.File{input}
	cmd.Stdout = &boundedOutput{}
	cmd.Stderr = &boundedOutput{}
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	// Both Pdeathsig and the inherited Landlock domain follow the OS thread
	// that starts the scanner. This one-shot process exits after the reply.
	runtime.LockOSThread()
	if err := confineEngineFiles(); err != nil {
		return reply
	}
	err := cmd.Run()
	if ctx.Err() != nil {
		reply.Failure = "scan_timeout"
		return reply
	}
	out, stderr := cmd.Stdout.(*boundedOutput), cmd.Stderr.(*boundedOutput)
	if out.exceeded || stderr.exceeded {
		reply.Failure = analysis.CoverageLimit
		return reply
	}
	if err != nil || stderr.buffer.Len() != 0 {
		reply.Failure = "scan_failed"
		return reply
	}
	reply.Matches, reply.Failure = decodeEngine(out.buffer.Bytes(), size)
	return reply
}

// The native parser shares a container with the trusted Go scan scheduler.
// Confine its filesystem before exec so it cannot read originals, other
// derived data or role credentials. The sealed anonymous input is inherited.
func confineEngineFiles() error {
	const abi1 = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR |
		unix.LANDLOCK_ACCESS_FS_REMOVE_FILE | unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
		unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_SOCK | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO |
		unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK | unix.LANDLOCK_ACCESS_FS_MAKE_SYM
	abi, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return errno
	}
	if abi < 3 {
		return errors.New("YARA filesystem isolation requires Landlock ABI 3")
	}
	access := uint64(abi1 | unix.LANDLOCK_ACCESS_FS_REFER | unix.LANDLOCK_ACCESS_FS_TRUNCATE)
	rules, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&access)), unsafe.Sizeof(access), 0)
	runtime.KeepAlive(&access)
	if errno != 0 {
		return errno
	}
	defer unix.Close(int(rules))
	const read = unix.LANDLOCK_ACCESS_FS_READ_FILE
	const executable = read | unix.LANDLOCK_ACCESS_FS_EXECUTE
	for _, rule := range []struct {
		path   string
		access uint64
	}{{enginePath, executable}, {rulesPath, read}, {"/lib", executable}, {"/lib64", executable}} {
		if err := allowEnginePath(rules, rule.path, rule.access); err != nil {
			return err
		}
	}
	_, _, errno = unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, rules, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func allowEnginePath(rules uintptr, path string, access uint64) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	attr := unix.LandlockPathBeneathAttr{Allowed_access: access, Parent_fd: int32(fd)}
	_, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, rules, unix.LANDLOCK_RULE_PATH_BENEATH,
		uintptr(unsafe.Pointer(&attr)), 0, 0, 0)
	runtime.KeepAlive(&attr)
	if errno != 0 {
		return errno
	}
	return nil
}

func stageInput(src io.Reader) (*os.File, int64, analysis.CoverageReason) {
	name := "fartex-yara-" + rand.Text()
	fd, err := unix.MemfdCreate(name, unix.MFD_ALLOW_SEALING|unix.MFD_CLOEXEC|unix.MFD_NOEXEC_SEAL)
	if err != nil {
		return nil, 0, "scan_failed"
	}
	writable := os.NewFile(uintptr(fd), name)
	defer writable.Close()
	size, err := io.Copy(writable, io.LimitReader(src, yara.MaxInputBytes+1))
	switch {
	case size > yara.MaxInputBytes:
		return nil, 0, analysis.CoverageLimit
	case err != nil || size == 0:
		return nil, 0, analysis.CoverageMalformed
	}
	if err := writable.Chmod(0400); err != nil {
		return nil, 0, "scan_failed"
	}
	seals := unix.F_SEAL_WRITE | unix.F_SEAL_SHRINK | unix.F_SEAL_GROW | unix.F_SEAL_SEAL
	if _, err = unix.FcntlInt(writable.Fd(), unix.F_ADD_SEALS, seals); err != nil {
		return nil, 0, "scan_failed"
	}
	input, err := os.Open("/proc/self/fd/" + strconv.Itoa(fd))
	if err != nil {
		return nil, 0, "scan_failed"
	}
	return input, size, ""
}

type engineReply struct {
	Path  string `json:"path"`
	Rules []struct {
		Identifier string `json:"identifier"`
		Strings    []struct {
			Identifier string `json:"identifier"`
			Offset     *int64 `json:"offset"`
			Match      string `json:"match"`
		} `json:"strings"`
	} `json:"rules"`
}

func decodeEngine(raw []byte, size int64) ([]yara.Match, analysis.CoverageReason) {
	matches := []yara.Match{}
	if len(bytes.TrimSpace(raw)) == 0 {
		return matches, ""
	}
	var report engineReply
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&report) != nil || decoder.Decode(new(any)) != io.EOF || report.Path != inputPath ||
		len(report.Rules) != 1 || report.Rules[0].Identifier != yara.FixtureRuleID {
		return matches, analysis.CoverageMalformed
	}
	rule := report.Rules[0]
	if len(rule.Strings) > yara.MaxOffsets {
		return matches, analysis.CoverageLimit
	}
	if len(rule.Strings) == 0 {
		return matches, analysis.CoverageMalformed
	}
	length := int64(len(yara.FixtureMarker))
	offsets := make([]analysis.FileMatchOffset, 0, len(rule.Strings))
	for _, pattern := range rule.Strings {
		if pattern.Identifier != "$marker" || pattern.Match != " ... "+strconv.FormatInt(length, 10)+" more bytes" ||
			pattern.Offset == nil || *pattern.Offset < 0 || *pattern.Offset > size-length {
			return matches, analysis.CoverageMalformed
		}
		offsets = append(offsets, analysis.FileMatchOffset{Offset: *pattern.Offset, Length: length})
	}
	slices.SortFunc(offsets, func(a, b analysis.FileMatchOffset) int { return int(a.Offset - b.Offset) })
	matches = append(matches, yara.Match{RuleID: rule.Identifier, Offsets: offsets})
	return matches, ""
}

type boundedOutput struct {
	buffer   bytes.Buffer
	exceeded bool
}

func (b *boundedOutput) Write(data []byte) (int, error) {
	if len(data) > yara.MaxOutputBytes-b.buffer.Len() {
		b.exceeded = true
		return 0, errors.New("scanner output exceeds limit")
	}
	return b.buffer.Write(data)
}

func checkSandbox() error {
	errSandbox := errors.New("YARA sandbox is unavailable")
	var root unix.Statfs_t
	if os.Geteuid() == 0 || unix.Statfs("/", &root) != nil || root.Flags&unix.ST_RDONLY == 0 {
		return errSandbox
	}
	for _, path := range []string{"/run/docker.sock", "/var/run/docker.sock"} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return errSandbox
		}
	}
	if err := denySockets(); err != nil {
		return errSandbox
	}
	for _, domain := range []int{unix.AF_UNIX, unix.AF_INET, unix.AF_INET6} {
		fd, err := unix.Socket(domain, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if err == nil {
			unix.Close(fd)
		}
		if err != unix.EPERM {
			return errSandbox
		}
	}
	return nil
}

// Synchronize the deny filter across all scanner supervisor threads before
// accepting evidence. The only input and output channels are inherited pipes.
func denySockets() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	const deny = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
	filter := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 4},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.AUDIT_ARCH_X86_64, Jt: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: deny},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
		{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, K: 1 << 30, Jf: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: deny},
	}
	for _, number := range []uint32{unix.SYS_SOCKET, unix.SYS_CONNECT, unix.SYS_SOCKETPAIR,
		unix.SYS_BIND, unix.SYS_LISTEN, unix.SYS_ACCEPT, unix.SYS_ACCEPT4,
		unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER,
		unix.SYS_PTRACE, unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV, unix.SYS_PIDFD_GETFD} {
		filter = append(filter,
			unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: number, Jf: 1},
			unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: deny})
	}
	filter = append(filter, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW})
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	result, _, errno := unix.RawSyscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER,
		unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&program)))
	runtime.KeepAlive(filter)
	if errno != 0 || result != 0 {
		return errors.New("scanner filter unavailable")
	}
	return nil
}
