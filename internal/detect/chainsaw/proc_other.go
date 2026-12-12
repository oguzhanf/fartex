//go:build !unix

package chainsaw

import "os/exec"

func configureProcess(cmd *exec.Cmd) {}

func killProcess(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// exitSignal is not available here: the generic message is used.
func exitSignal(error) (int, bool) { return 0, false }
