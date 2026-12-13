//go:build linux || darwin

package launcher

import (
	"os/exec"
	"syscall"
)

type processTree int

func startProcessTree(cmd *exec.Cmd) (processTree, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	return processTree(cmd.Process.Pid), nil
}

func (tree processTree) kill() error {
	return syscall.Kill(-int(tree), syscall.SIGKILL)
}

func (processTree) close() {}
