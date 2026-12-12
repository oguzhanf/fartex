//go:build linux || darwin

package launcher

import (
	"errors"
	"os"
	"os/exec"
	"strings"
)

// disableEcho turns the echo of the terminal off with stty and returns the function
// that puts the saved settings back. stty is part of every Linux and macOS system.
func disableEcho() (func(), error) {
	saved := exec.Command("stty", "-g")
	saved.Stdin = os.Stdin
	state, err := saved.Output()
	if err != nil {
		return nil, errors.New("the terminal settings could not be read")
	}
	off := exec.Command("stty", "-echo")
	off.Stdin = os.Stdin
	if err := off.Run(); err != nil {
		return nil, errors.New("the echo of the terminal could not be turned off")
	}
	setting := strings.TrimSpace(string(state))
	return func() {
		on := exec.Command("stty", setting)
		on.Stdin = os.Stdin
		_ = on.Run()
	}, nil
}
