package main

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestM2ConnectorKeyFormats(t *testing.T) {
	file := filepath.Join(t.TempDir(), "key")
	want := bytes.Repeat([]byte{0x1f}, 32)
	for _, data := range [][]byte{want, []byte(hex.EncodeToString(want)), bytes.Repeat([]byte("!"), 64), want[:31]} {
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		key, err := readConnectorKey(file)
		if valid := data[0] == '1' || len(data) == 32; valid != (err == nil) || valid && !bytes.Equal(key, want) {
			t.Fatal("unexpected key validation result")
		}
	}
}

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
