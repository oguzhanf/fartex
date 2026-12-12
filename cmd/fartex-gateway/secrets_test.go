package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/gateway"
)

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

// The compose file bind-mounts the secret files, which are readable by everyone
// inside the container. The gateway copies each into its private tmpfs at mode
// 0400, and opens the copy: the mode check of the gateway then passes.
func TestInstallPrivateSecretsCopiesTheKeyAndTheCredential(t *testing.T) {
	srcKey := writeFile(t, "gateway_key", "0123456789abcdef0123456789abcdef0123456789abcdef\n")
	srcCred := writeFile(t, "model_credential", "provider-credential-value-1234567890\n")
	if runtime.GOOS != "windows" {
		for _, p := range []string{srcKey, srcCred} {
			if err := os.Chmod(p, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	private := t.TempDir()
	get := env(map[string]string{
		"FARTEX_GATEWAY_KEY_SOURCE":        srcKey,
		"FARTEX_GATEWAY_KEY_FILE":          filepath.Join(private, "gateway_key"),
		"FARTEX_GATEWAY_CREDENTIAL_SOURCE": srcCred,
		"FARTEX_GATEWAY_CREDENTIAL_FILE":   filepath.Join(private, "model_credential"),
	})
	if err := installPrivateSecrets(get); err != nil {
		t.Fatalf("installPrivateSecrets: %v", err)
	}
	key, err := gateway.ReadKeyFile(filepath.Join(private, "gateway_key"))
	if err != nil || len(key) < gateway.MinGatewayKeyBytes {
		t.Fatalf("the copied key does not pass the gateway's own check: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(private, "model_credential")); !strings.HasPrefix(string(data), "provider-credential") {
		t.Errorf("credential copy = %q", data)
	}
}

func TestInstallPrivateSecretsDoesNothingWithoutASourceAndNeedsATarget(t *testing.T) {
	if err := installPrivateSecrets(env(nil)); err != nil {
		t.Errorf("no source set: %v", err)
	}
	src := writeFile(t, "k", "0123456789abcdef0123456789abcdef0123456789abcdef\n")
	err := installPrivateSecrets(env(map[string]string{"FARTEX_GATEWAY_KEY_SOURCE": src}))
	if err == nil {
		t.Error("a source with no target file was accepted")
	}
	err = installPrivateSecrets(env(map[string]string{
		"FARTEX_GATEWAY_KEY_SOURCE": filepath.Join(t.TempDir(), "none"),
		"FARTEX_GATEWAY_KEY_FILE":   filepath.Join(t.TempDir(), "k"),
	}))
	if err == nil || strings.Contains(err.Error(), "none") {
		t.Errorf("missing source: err = %v (it must be plain and name no path)", err)
	}
}
