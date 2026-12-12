//go:build !windows

package main

import (
	"syscall"
	"testing"
)

func TestShutdownSignalsIncludeHangupOnUnix(t *testing.T) {
	if !hasSignal(shutdownSignals(), syscall.SIGHUP) {
		t.Fatal("SIGHUP must start the rollback on Unix")
	}
}
