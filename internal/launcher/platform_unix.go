//go:build linux || darwin

package launcher

import (
	"context"
	"os"
	"runtime"
	"syscall"
)

func diskFree(path string) (uint64, error) {
	var status syscall.Statfs_t
	if err := syscall.Statfs(path, &status); err != nil {
		return 0, err
	}
	return uint64(status.Bavail) * uint64(status.Bsize), nil
}

func protectSecret(file *os.File) error {
	return file.Chmod(0600)
}

func lockFile(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

func openBrowser(ctx context.Context, runner Runner, url string) bool {
	program := "xdg-open"
	if runtime.GOOS == "darwin" {
		program = "open"
	}
	return runCommand(ctx, runner, program, url).ok()
}
