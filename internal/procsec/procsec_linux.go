//go:build linux

package procsec

import (
	"os"
	"syscall"
)

const prSetDumpable = 4

// SetNonDumpable clears the dumpable flag of this process (prctl PR_SET_DUMPABLE,
// 0). It needs no capability. A child that this process starts later with
// execve gets a flag of its own; this process keeps 0.
func SetNonDumpable() error {
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetDumpable, 0, 0); errno != 0 {
		return os.NewSyscallError("prctl(PR_SET_DUMPABLE)", errno)
	}
	return nil
}
