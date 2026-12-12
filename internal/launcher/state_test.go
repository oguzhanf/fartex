package launcher

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestStateStoresPasswordOnlyInSecretsFile(t *testing.T) {
	home := t.TempDir()
	inst, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"state.json", "compose.env", "kit.yaml"} {
		data, err := os.ReadFile(filepath.Join(home, name))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(inst.password)) {
			t.Fatalf("password was written to %s", name)
		}
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(home, "secrets.env"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("secret file has permissions %o", info.Mode().Perm())
		}
	}
	loaded, err := loadInstallation(home)
	if err != nil || loaded.state == nil || loaded.state.Port != defaultPort || loaded.password != inst.password {
		t.Fatal("could not reload the saved port and password")
	}
}

func TestStateRejectsMissingPasswordForExistingInstallation(t *testing.T) {
	home := t.TempDir()
	if _, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(home, "secrets.env")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadInstallation(home); err == nil {
		t.Fatal("loading an existing installation with no password succeeded")
	}
}

// TestStateFromBeforeThePinStillLoadsAndIsUpgraded: an installation saved when
// the ledger image was the floating postgres:17 must still load; saving again
// records the pinned image.
func TestStateFromBeforeThePinStillLoadsAndIsUpgraded(t *testing.T) {
	home := t.TempDir()
	inst, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if inst.state.Images.Ledger != ledgerImage || ledgerImage == "postgres:17" {
		t.Fatalf("a new installation records %q, want a pinned minor version", inst.state.Images.Ledger)
	}
	old := []byte("{\n  \"port\": 7780,\n  \"createdAt\": \"2026-12-12T07:58:11.3825279Z\",\n  \"images\": {\n    \"ledger\": \"postgres:17\",\n    \"api\": \"fartex-api:dev\"\n  }\n}\n")
	if err := os.WriteFile(filepath.Join(home, "state.json"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadInstallation(home)
	if err != nil || loaded.state == nil {
		t.Fatalf("the earlier state did not load: %v", err)
	}
	saved, err := saveInstallation(home, loaded, defaultPort, "dev", endpointRequest{})
	if err != nil || saved.state.Images.Ledger != ledgerImage {
		t.Fatalf("saving did not record the pinned image: %+v, %v", saved.state, err)
	}
	data, _ := os.ReadFile(filepath.Join(home, "state.json"))
	if !bytes.Contains(data, []byte(ledgerImage)) {
		t.Fatalf("state.json still names the floating image: %s", data)
	}
}
