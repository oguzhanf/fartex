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

// shareSecret gives a secret file the mode 0444. The file is in the secrets
// folder, which is closed to other users (0700). Compose bind-mounts a single
// file and ignores uid, gid and mode outside swarm, so the container user
// (uid 65532, or postgres) opens the file as "other": it must be readable by
// other. The folder keeps other users of the host out.
func shareSecret(file *os.File) error {
	return file.Chmod(0444)
}
