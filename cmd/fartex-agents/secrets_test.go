package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/oguzhanf/fartex/internal/gateway"
)

// The gateway key is mounted readable by everyone. The agents service copies it
// into its private tmpfs at mode 0400 and reads the copy with the gateway's own
// check.
func TestInstallGatewayKeyMakesAFileTheGatewayCheckAccepts(t *testing.T) {
	src := filepath.Join(t.TempDir(), "gateway_key")
	if err := os.WriteFile(src, []byte("0123456789abcdef0123456789abcdef0123456789abcdef\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(src, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dst := filepath.Join(t.TempDir(), "private", "gateway_key")
	t.Setenv("FARTEX_GATEWAY_KEY_SOURCE", src)
	t.Setenv("FARTEX_GATEWAY_KEY_FILE", dst)
	if err := installGatewayKey(); err != nil {
		t.Fatalf("installGatewayKey: %v", err)
	}
	if _, err := gateway.ReadKeyFile(dst); err != nil {
		t.Fatalf("the gateway check refuses the copy: %v", err)
	}
}

func TestInstallGatewayKeyDoesNothingWithoutASource(t *testing.T) {
	t.Setenv("FARTEX_GATEWAY_KEY_SOURCE", "")
	if err := installGatewayKey(); err != nil {
		t.Errorf("no source: %v", err)
	}
	t.Setenv("FARTEX_GATEWAY_KEY_SOURCE", "/nonexistent/x")
	t.Setenv("FARTEX_GATEWAY_KEY_FILE", "")
	if err := installGatewayKey(); err == nil {
		t.Error("a source with no target was accepted")
	}
}
