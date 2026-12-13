//go:build fartextest && !windows

package launcher

import "syscall"

func killSelf() { _ = syscall.Kill(syscall.Getpid(), syscall.SIGKILL) }
