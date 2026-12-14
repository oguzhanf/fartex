//go:build linux || darwin

package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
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

func protectStateHome(path string) error { return os.Chmod(path, 0o700) }

func moveStateFile(from, to string) error { return os.Rename(from, to) }

func syncStateDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func openStateHomeForRepair(path string) (*os.File, error) { return os.Open(path) }

func openStateCreationRecord(name string) (*os.File, error) {
	fd, err := syscall.Open(name, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func repairStateHome(dir *os.File) error { return dir.Chmod(0o700) }

func stateFileIdentity(file *os.File) (string, error) {
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.New("could not identify the state folder")
	}
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino), nil
}

func checkStateFileOwner(file *os.File, info os.FileInfo) error {
	return checkStateOwner(file.Name(), info, true)
}

func checkStateOwner(path string, info os.FileInfo, private bool) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return errors.New("the state folder is not owned by the current user")
	}
	mask := os.FileMode(0o022)
	if private {
		mask = 0o077
	}
	mode := info.Mode().Perm() & mask
	var grants []string
	if mode&0o070 != 0 {
		right := "access"
		if mode&0o020 != 0 {
			right = "write access"
		}
		grants = append(grants, fmt.Sprintf("group with GID %d has %s", stat.Gid, right))
	}
	if mode&0o007 != 0 {
		right := "access"
		if mode&0o002 != 0 {
			right = "write access"
		}
		grants = append(grants, "all other users have "+right)
	}
	if len(grants) != 0 {
		return &stateAccessError{problem: "The state folder grants access beyond the owner. " + strings.Join(grants, "; ") + ".",
			fix: "Run: chmod 700 '" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'"}
	}
	return nil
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

// Compose preserves the permissions of file-backed secrets. Only the API has
// the key mount and the supplemental group needed to open its 0440 file.
func protectReachApprovalKey(file *os.File) error {
	if err := file.Chown(-1, os.Getegid()); err != nil {
		return err
	}
	return file.Chmod(0o440)
}

func reachApprovalGroup(rootless bool) int {
	if rootless {
		return 0 // The rootless engine maps the host primary GID to container GID 0.
	}
	return os.Getegid()
}
