package main

import (
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestM6EndpointGuardBinaryDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guard")
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	build := exec.CommandContext(t.Context(), "go", "build", "-o", path, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build guard: %v %s", err, out)
	}
	token := strings.Repeat("a", 64)
	for name, args := range map[string][]string{
		"no arguments":                nil,
		"invitation":                  {"--invitation", token},
		"arbitrary flags":             {"--enable", "--action", "isolate", "--invitation=" + token},
		"environment only":            nil,
		"invitation with environment": {"--invitation", token},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), path, args...)
			if strings.Contains(name, "environment") {
				cmd.Env = []string{"FARTEX_CONTAINMENT_ENABLED=1", "FARTEX_INVITATION=" + token, "FARTEX_ENDPOINT_GUARD=enabled"}
			}
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || string(out) != "endpoint containment disabled\n" {
				t.Fatalf("guard did not refuse with the fixed message: %v %q", err, out)
			}
		})
	}
}

func TestM6EndpointRecordedPeerExcludedFromCommands(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", ".", "../fartex-collector")
	deps, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("list runtime dependencies: %v %s", err, deps)
	}
	if strings.Contains(string(deps), "/internal/vrtest") {
		t.Fatal("runtime command imports the recorded endpoint peer")
	}
}
