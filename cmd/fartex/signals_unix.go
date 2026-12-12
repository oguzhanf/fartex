//go:build !windows

package main

import (
	"os"
	"syscall"
)

// shutdownSignals lists the signals that cancel a running command so that a
// failed or interrupted start still reaches the rollback.
func shutdownSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}
}
