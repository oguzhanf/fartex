//go:build linux && amd64 && cgo && duckdb_use_static_lib

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	duckdb "github.com/duckdb/duckdb-go/v2"
	"golang.org/x/sys/unix"

	"github.com/oguzhanf/fartex/internal/lakequery"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if os.Geteuid() == 0 || os.Getegid() == 0 {
		return fmt.Errorf("the lake query worker requires a nonroot UID and GID")
	}
	syscall.Umask(0077)
	runner := lakequery.SQLRunner{Open: openDuckDB}
	switch {
	case len(os.Args) == 2 && os.Args[1] == "--self-test":
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		report, err := runner.SelfTest(ctx, os.TempDir())
		if err != nil {
			return fmt.Errorf("DuckDB self-test: %w", err)
		}
		if err := probeConfinement(ctx); err != nil {
			return fmt.Errorf("OS confinement self-test: %w", err)
		}
		report["os_denied"] = map[string]bool{"outside_file": true, "socket": true}
		report["confined_duckdb"] = true
		return json.NewEncoder(os.Stdout).Encode(report)
	case len(os.Args) == 2 && os.Args[1] == "--scan":
		return enterStage("--scan-confined")
	case len(os.Args) == 2 && os.Args[1] == "--scan-confined":
		dir, err := os.Getwd()
		if err != nil || !strings.HasPrefix(filepath.Base(dir), "query-") {
			return lakequery.ErrUnavailable
		}
		if err := verifyConfinement(); err != nil {
			return err
		}
		return lakequery.ServeChild(context.Background(), os.Stdin, os.Stdout, dir, runner.Search)
	case len(os.Args) == 2 && os.Args[1] == "--sandbox-probe":
		return enterStage("--sandbox-probe-confined")
	case len(os.Args) == 2 && os.Args[1] == "--sandbox-probe-confined":
		if err := verifyConfinement(); err != nil {
			return err
		}
		if err := checkProbeFiles(); err != nil {
			return err
		}
		// Exercise DuckDB startup, configuration locking and a Parquet read
		// after re-exec with both OS restrictions active. Only spill is writable.
		dir, err := os.Getwd()
		if err != nil {
			return lakequery.ErrUnavailable
		}
		_, err = runner.SelfTest(context.Background(), filepath.Join(dir, "spill"))
		return err
	case len(os.Args) == 3 && os.Args[1] == "--socket":
		return serveSocket(os.Args[2], os.Stdin)
	case len(os.Args) == 5 && os.Args[1] == "--socket" && os.Args[3] == "--key-file":
		key, err := os.Open(os.Args[4])
		if err != nil {
			return lakequery.ErrUnavailable
		}
		defer key.Close()
		return serveSocket(os.Args[2], key)
	default:
		return fmt.Errorf("usage: fartex-lake-query --self-test | --socket /run/lake/query.sock [--key-file FILE]")
	}
}

// Install before re-exec so all threads in the new runtime inherit the same
// filesystem rules, including the threads created by the native driver.
func enterStage(mode string) error {
	dir, err := os.Getwd()
	if err != nil || !strings.HasPrefix(filepath.Base(dir), "query-") {
		return lakequery.ErrUnavailable
	}
	spill := filepath.Join(dir, "spill")
	if err := os.Mkdir(spill, 0700); err != nil {
		return lakequery.ErrUnavailable
	}
	binary, err := filepath.Abs(os.Args[0])
	if err != nil {
		return lakequery.ErrUnavailable
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != nil || restrictStage(dir, spill, binary) != nil {
		return lakequery.ErrUnavailable
	}
	if err := unix.Exec(binary, []string{binary, mode}, os.Environ()); err != nil {
		return lakequery.ErrUnavailable
	}
	return nil
}

func restrictStage(dir, spill, binary string) error {
	const read = unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR
	const spillAccess = read | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_TRUNCATE |
		unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
		unix.LANDLOCK_ACCESS_FS_REMOVE_FILE | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR
	const library = unix.LANDLOCK_ACCESS_FS_READ_FILE
	const executable = library | unix.LANDLOCK_ACCESS_FS_EXECUTE
	abi, _, errno := unix.RawSyscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 || abi < 3 {
		return lakequery.ErrUnavailable
	}
	handled := uint64(spillAccess | unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_REFER |
		unix.LANDLOCK_ACCESS_FS_MAKE_SYM | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO |
		unix.LANDLOCK_ACCESS_FS_MAKE_SOCK | unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK)
	rules, _, errno := unix.RawSyscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&handled)), unsafe.Sizeof(handled), 0)
	if errno != 0 {
		return lakequery.ErrUnavailable
	}
	defer unix.Close(int(rules))
	if allowStagePath(rules, dir, read) != nil || allowStagePath(rules, spill, spillAccess) != nil ||
		allowStagePath(rules, binary, executable) != nil ||
		allowStagePath(rules, "/lib64/ld-linux-x86-64.so.2", executable) != nil {
		return lakequery.ErrUnavailable
	}
	// DuckDB reads its own resource limits during startup. In the private
	// cgroup v2 namespace these files are at the mount root. The chroot
	// fixture omits both mounts. Grant no directory access or writes.
	for _, path := range []string{"/proc/self/cgroup", "/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/cpu.max"} {
		if err := allowStagePath(rules, path, unix.LANDLOCK_ACCESS_FS_READ_FILE); err != nil && err != unix.ENOENT {
			return lakequery.ErrUnavailable
		}
	}
	for _, libDir := range []string{"/lib/x86_64-linux-gnu", "/usr/lib/x86_64-linux-gnu", "/lib64", "/usr/lib64"} {
		for _, name := range []string{"libc.so.6", "libm.so.6", "libpthread.so.0", "libdl.so.2",
			"librt.so.1", "libgcc_s.so.1", "libstdc++.so.6"} {
			err := allowStagePath(rules, filepath.Join(libDir, name), library)
			if err != nil && err != unix.ENOENT {
				return lakequery.ErrUnavailable
			}
		}
	}
	_, _, errno = unix.RawSyscall(unix.SYS_LANDLOCK_RESTRICT_SELF, rules, 0, 0)
	if errno != 0 {
		return lakequery.ErrUnavailable
	}
	return nil
}

func allowStagePath(rules uintptr, path string, access uint64) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	rule := struct {
		Access uint64
		FD     int32
	}{access, int32(fd)}
	_, _, errno := unix.RawSyscall6(unix.SYS_LANDLOCK_ADD_RULE, rules, unix.LANDLOCK_RULE_PATH_BENEATH,
		uintptr(unsafe.Pointer(&rule)), 0, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func probeConfinement(ctx context.Context) error {
	root, err := os.MkdirTemp(os.TempDir(), "query-self-probe-")
	if err != nil {
		return lakequery.ErrUnavailable
	}
	defer os.RemoveAll(root)
	dir := filepath.Join(root, "query-stage")
	if os.Mkdir(dir, 0700) != nil || os.WriteFile(filepath.Join(dir, "allowed"), []byte("fixture"), 0600) != nil ||
		os.WriteFile(filepath.Join(root, "unlisted"), []byte("fixture"), 0600) != nil {
		return lakequery.ErrUnavailable
	}
	binary, err := filepath.Abs(os.Args[0])
	if err != nil {
		return lakequery.ErrUnavailable
	}
	cmd := exec.CommandContext(ctx, binary, "--sandbox-probe")
	cmd.Dir = dir
	cmd.Env = []string{"TMPDIR=" + dir, "HOME=" + dir, "LC_ALL=C", "TZ=UTC", "GOMAXPROCS=2"}
	cmd.Stdout = io.Discard
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return lakequery.ErrUnavailable
	}
	return nil
}

func checkProbeFiles() error {
	outside, err := os.Open("../unlisted")
	if err == nil {
		outside.Close()
	}
	if !os.IsPermission(err) {
		return lakequery.ErrUnavailable
	}
	// Where mounted, unrelated procfs and cgroup files must remain unreadable.
	for _, path := range []string{"/proc/self/status", "/sys/fs/cgroup/memory.current"} {
		fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err == nil {
			unix.Close(fd)
			return lakequery.ErrUnavailable
		}
		if err != unix.EACCES && err != unix.ENOENT {
			return lakequery.ErrUnavailable
		}
	}
	body, err := os.ReadFile("allowed")
	if err != nil || string(body) != "fixture" {
		return lakequery.ErrUnavailable
	}
	return nil
}

func verifyConfinement() error {
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err == nil {
		unix.Close(fd)
	}
	if err != unix.EACCES {
		return lakequery.ErrUnavailable
	}
	return denySockets()
}

// Synchronize a socket-denial filter across all child threads before DuckDB
// opens data. The child inherits pipes and has no socket descriptors.
func denySockets() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != nil {
		return lakequery.ErrUnavailable
	}
	const deny = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
	filter := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 4}, // seccomp_data.arch
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.AUDIT_ARCH_X86_64, Jt: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: deny},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0}, // seccomp_data.nr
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
		return lakequery.ErrUnavailable
	}
	for _, domain := range []int{unix.AF_UNIX, unix.AF_INET} {
		fd, err := unix.Socket(domain, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if err == nil {
			unix.Close(fd)
		}
		if err != unix.EPERM {
			return lakequery.ErrUnavailable
		}
	}
	return nil
}

func openDuckDB() (*sql.DB, error) {
	connector, err := duckdb.NewConnector("?threads=1", nil)
	if err != nil {
		return nil, lakequery.ErrUnavailable
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	return db, nil
}

func serveSocket(path string, input io.Reader) error {
	if !filepath.IsAbs(path) || !filepath.IsAbs(os.TempDir()) {
		return lakequery.ErrUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(input, 67))
	if err != nil || len(raw) >= 67 {
		return lakequery.ErrUnavailable
	}
	defer clear(raw)
	var key [32]byte
	encoded := bytes.TrimSpace(raw)
	if len(encoded) != hex.EncodedLen(len(key)) {
		return lakequery.ErrUnavailable
	}
	n, err := hex.Decode(key[:], encoded)
	clear(raw)
	if err != nil || n != len(key) {
		clear(key[:])
		return lakequery.ErrUnavailable
	}
	defer clear(key[:])

	tempRoot, err := os.MkdirTemp(os.TempDir(), "fartex-lake-query-")
	if err != nil {
		return lakequery.ErrUnavailable
	}
	defer os.RemoveAll(tempRoot)
	addr := &net.UnixAddr{Name: path, Net: "unix"}
	if old, err := os.Lstat(path); err == nil {
		if old.Mode().Type() != os.ModeSocket {
			return lakequery.ErrUnavailable
		}
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			conn.Close()
			return lakequery.ErrUnavailable
		}
		if !errors.Is(err, syscall.ECONNREFUSED) || os.Remove(path) != nil {
			return lakequery.ErrUnavailable
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return lakequery.ErrUnavailable
	}
	listener, err := net.ListenUnix("unix", addr)
	if err != nil {
		return lakequery.ErrUnavailable
	}
	defer listener.Close()
	if os.Chown(path, -1, os.Getegid()) != nil || os.Chmod(path, 0660) != nil {
		return lakequery.ErrUnavailable
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	return lakequery.Serve(ctx, listener, key[:], tempRoot, lakequery.ScanInChild)
}
