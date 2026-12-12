package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGatewayURLAcceptsOnlyAPlainHTTPAddress(t *testing.T) {
	good := map[string]string{
		"http://fartex-gateway:7790":  "http://fartex-gateway:7790",
		"http://127.0.0.1:7790/":      "http://127.0.0.1:7790",
		"https://gateway.example.org": "https://gateway.example.org",
	}
	for in, want := range good {
		if got, err := gatewayURL(in); err != nil || got != want {
			t.Errorf("gatewayURL(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "fartex-gateway:7790", "ftp://host", "http://user:pass@host", "http://host/path", "http://host?x=1", "http://host#f", "http://", "file:///etc/passwd"} {
		if got, err := gatewayURL(in); err == nil {
			t.Errorf("gatewayURL(%q) = %q, want an error", in, got)
		}
	}
}

func TestHealthcheckNeedsAFreshFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alive")
	t.Setenv("FARTEX_HEALTH_FILE", path)
	if err := healthcheck(); err == nil {
		t.Error("a missing file passed")
	}
	if err := os.WriteFile(path, []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := healthcheck(); err != nil {
		t.Errorf("a fresh file failed: %v", err)
	}
	old := time.Now().Add(-2 * healthMaxAge)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if err := healthcheck(); err == nil {
		t.Error("a stale file passed")
	}
}

func TestEffortComesFromAKnownList(t *testing.T) {
	t.Setenv("FARTEX_AGENTS_EFFORT", "")
	if e, err := effortFromEnv(); err != nil || e != "medium" {
		t.Errorf("default = %q, %v", e, err)
	}
	t.Setenv("FARTEX_AGENTS_EFFORT", "max")
	if _, err := effortFromEnv(); err == nil {
		t.Error("an unknown effort was accepted")
	}
}
