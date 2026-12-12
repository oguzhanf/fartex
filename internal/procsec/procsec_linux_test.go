//go:build linux

package procsec

import (
	"os"
	"syscall"
	"testing"
)

const prGetDumpable = 3

func dumpable(t *testing.T) uintptr {
	t.Helper()
	r, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prGetDumpable, 0, 0)
	if errno != 0 {
		t.Fatal(errno)
	}
	return r
}

func TestSetNonDumpableTurnsTheProcessIntoOneThatCannotBeRead(t *testing.T) {
	if dumpable(t) != 1 {
		t.Skip("the test process is not dumpable at the start")
	}
	if err := SetNonDumpable(); err != nil {
		t.Fatal(err)
	}
	if got := dumpable(t); got != 0 {
		t.Fatalf("PR_GET_DUMPABLE = %d, want 0", got)
	}
	// A non-dumpable process hides its memory and environment from other processes
	// of the same user: the files of /proc/<pid> belong to root.
	info, err := os.Stat("/proc/self/environ")
	if err != nil {
		t.Skip("no /proc")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Uid != 0 && os.Getuid() != 0 {
		t.Errorf("/proc/self/environ belongs to uid %d, want 0", stat.Uid)
	}
}

// A child process does not inherit the flag it must not rely on: the check is
// that the parent calls SetNonDumpable before it starts a child. See
// cmd/fartex-detect for the order.
