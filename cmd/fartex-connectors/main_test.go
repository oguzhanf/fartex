package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestCommandRejectsCredentialArgumentsWithoutEcho(t *testing.T) {
	var output bytes.Buffer
	err := run(t.Context(), "", []string{"put", "fixture-binding", "2099-01-01T00:00:00Z", "synthetic-secret-canary"}, bytes.NewReader(nil), &output)
	if err == nil || bytes.Contains([]byte(err.Error()), []byte("synthetic-secret-canary")) || output.Len() != 0 {
		t.Fatal("credential argument was accepted or echoed")
	}
}

func TestConfigRejectsUnknownFieldWithoutEcho(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(config, []byte(`{"synthetic_unknown":"synthetic-secret-canary"}`), 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	err := run(t.Context(), config, []string{"serve"}, bytes.NewReader(nil), &output)
	if err == nil || bytes.Contains([]byte(err.Error()), []byte("synthetic-secret-canary")) || output.Len() != 0 {
		t.Fatal("invalid configuration was accepted or echoed")
	}
}
