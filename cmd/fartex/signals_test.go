package main

import (
	"os"
	"syscall"
	"testing"
)

func hasSignal(list []os.Signal, want os.Signal) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestShutdownSignalsIncludeInterruptAndTerminate(t *testing.T) {
	list := shutdownSignals()
	if !hasSignal(list, os.Interrupt) || !hasSignal(list, syscall.SIGTERM) {
		t.Fatalf("shutdown signals = %v, want interrupt and SIGTERM", list)
	}
}
