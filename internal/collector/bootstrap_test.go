package collector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	assets "github.com/oguzhanf/fartex/deploy/collector"
	"github.com/oguzhanf/fartex/internal/collector/vr"
)

// fakeVelociraptor stands in for the program. It keeps users and their policies
// in memory the way the datastore does, and records every argument list.
type fakeVelociraptor struct {
	mu        sync.Mutex
	calls     [][]string
	serverURL string
	users     map[string]string // name -> policy JSON
	noACLFor  map[string]bool   // users the datastore lost
}

const secretMarker = "-----BEGIN RSA PRIVATE KEY-----\nTOPSECRETKEYMATERIAL\n-----END RSA PRIVATE KEY-----\n"

func newFake() *fakeVelociraptor {
	return &fakeVelociraptor{users: map[string]string{}, noACLFor: map[string]bool{}}
}

func (f *fakeVelociraptor) Run(ctx context.Context, args []string, stdout io.Writer) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string(nil), args...))
	joined := strings.Join(args, " ")
	switch {
	case args[0] == "config" && args[1] == "generate":
		for i, a := range args {
			if a == "--merge" {
				var m map[string]map[string]any
				_ = json.Unmarshal([]byte(args[i+1]), &m)
				if urls, ok := m["Client"]["server_urls"].([]any); ok && len(urls) > 0 {
					f.serverURL, _ = urls[0].(string)
				}
			}
		}
		io.WriteString(stdout, "Client:\n  server_urls:\n  - "+f.serverURL+"\nCA:\n  private_key: |\n"+secretMarker)
		return "", nil
	case len(args) >= 4 && args[0] == "--config" && args[2] == "config" && args[3] == "show":
		if contains(args, "--json") {
			io.WriteString(stdout, `{"Client":{"server_urls":["`+f.serverURL+`"]}}`)
			return "", nil
		}
		for i, a := range args {
			if a == "--merge" {
				var m map[string]map[string][]string
				_ = json.Unmarshal([]byte(args[i+1]), &m)
				f.serverURL = m["Client"]["server_urls"][0]
			}
		}
		io.WriteString(stdout, "Client:\n  server_urls:\n  - "+f.serverURL+"\nCA:\n  private_key: |\n"+secretMarker)
		return "", nil
	case len(args) >= 4 && args[0] == "--config" && args[2] == "config" && args[3] == "client":
		io.WriteString(stdout, "Client:\n  server_urls:\n  - "+f.serverURL+"\n  nonce: abc\n")
		return "", nil
	case len(args) >= 4 && args[0] == "--config" && args[2] == "config" && args[3] == "api_client":
		name, out := "", args[len(args)-1]
		for i, a := range args {
			if a == "--name" {
				name = args[i+1]
			}
		}
		if err := os.WriteFile(out, []byte("name: "+name+"\nclient_private_key: |\n"+secretMarker), 0o644); err != nil {
			return err.Error(), err
		}
		f.users[name] = `{"roles":["api"]}`
		delete(f.noACLFor, name)
		return "Creating API client file on " + out + ".\n", nil
	case len(args) >= 5 && args[0] == "--config" && args[2] == "acl" && args[3] == "show":
		name := args[len(args)-1]
		policy, ok := f.users[name]
		if !ok || f.noACLFor[name] {
			return "velociraptor: error: acl show: Unable to load existing policy for '" + name + "': NotFoundError", errors.New("exit status 1")
		}
		io.WriteString(stdout, policy+"\n")
		return "", nil
	case len(args) >= 5 && args[0] == "--config" && args[2] == "acl" && args[3] == "grant":
		f.users[args[4]] = args[5]
		return "NOTE: This command changes the underlying data in the data store.\n", nil
	}
	return "unexpected: " + joined, errors.New("exit status 2")
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (f *fakeVelociraptor) callCount() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

func testBootstrap(t *testing.T, f *fakeVelociraptor) (Bootstrap, string, string) {
	t.Helper()
	root := t.TempDir()
	config, keys, client := filepath.Join(root, "vr-config"), filepath.Join(root, "vr-keys"), filepath.Join(root, "vr-client")
	for _, d := range []string{config, keys, client} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return Bootstrap{ConfigDir: config, KeyDir: keys, ClientDir: client, ServerURL: "https://velociraptor:8000/", Runner: f, Assets: assets.Files}, config, keys
}

func snapshot(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, dir := range dirs {
		filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				data, _ := os.ReadFile(path)
				info, _ := d.Info()
				sum := sha256.Sum256(data)
				out[path] = hex.EncodeToString(sum[:]) + " " + info.Mode().String()
			}
			return nil
		})
	}
	return out
}

func TestBootstrapCreatesEverythingOnce(t *testing.T) {
	f := newFake()
	b, config, keys := testBootstrap(t, f)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"server.config.yaml", "artifacts/Windows.Triage.Targets.yaml"} {
		if _, err := os.Stat(filepath.Join(config, name)); err != nil {
			t.Errorf("%s was not written: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(b.ClientDir, "client.config.yaml")); err != nil {
		t.Errorf("client.config.yaml was not written to the client directory: %v", err)
	}
	// The client configuration goes only to the client directory: the test client
	// must be able to mount that volume and nothing else.
	if _, err := os.Stat(filepath.Join(config, "client.config.yaml")); err == nil {
		t.Errorf("client.config.yaml was also written to the server configuration directory")
	}
	artifact, _ := os.ReadFile(filepath.Join(config, "artifacts", "Windows.Triage.Targets.yaml"))
	sum := sha256.Sum256(artifact)
	if hex.EncodeToString(sum[:]) != TriageArtifactSHA256 {
		t.Errorf("the written artifact does not match the pinned hash")
	}
	wantPolicies := map[string]string{
		"reader":    `{"any_query":true,"read_results":true}`,
		"collector": `{"any_query":true,"collect_client":true}`,
		"transfer":  `{"any_query":true,"read_results":true}`,
	}
	for name, want := range wantPolicies {
		if _, err := os.Stat(filepath.Join(keys, name+".yaml")); err != nil {
			t.Errorf("no key file for %s: %v", name, err)
		}
		if f.users[name] != want {
			t.Errorf("policy of %s = %s, want %s", name, f.users[name], want)
		}
	}
	if len(f.users) != 3 {
		t.Errorf("users = %v, want exactly reader, collector and transfer", f.users)
	}
}

// Review Focus: the second run changes no file and creates no identity.
func TestBootstrapIsIdempotent(t *testing.T) {
	f := newFake()
	b, config, keys := testBootstrap(t, f)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, config, keys)
	callsBefore := len(f.calls)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if after := snapshot(t, config, keys); !equalMaps(before, after) {
		t.Errorf("the second run changed files:\nbefore %v\nafter  %v", before, after)
	}
	for _, call := range f.calls[callsBefore:] {
		if contains(call, "api_client") || contains(call, "generate") || contains(call, "grant") {
			t.Errorf("the second run changed state: %v", call)
		}
	}
}

func equalMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestBootstrapKeepsIdentityFilesOwnerOnlyAndLogsNoSecret(t *testing.T) {
	var logs bytes.Buffer
	f := newFake()
	b, config, keys := testBootstrap(t, f)
	b.Log = func(format string, args ...any) { logs.WriteString(format + "\n") }
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		for _, path := range []string{
			filepath.Join(config, "server.config.yaml"), filepath.Join(b.ClientDir, "client.config.yaml"),
			filepath.Join(keys, "reader.yaml"), filepath.Join(keys, "collector.yaml"), filepath.Join(keys, "transfer.yaml"),
		} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Errorf("%s mode = %v, want 0600", filepath.Base(path), info.Mode().Perm())
			}
		}
	}
	if strings.Contains(logs.String(), "TOPSECRET") || strings.Contains(logs.String(), "PRIVATE KEY") {
		t.Errorf("a secret reached the log: %q", logs.String())
	}
	entries, _ := os.ReadDir(keys)
	for _, e := range entries {
		if strings.Contains(e.Name(), "tmp") || strings.HasPrefix(e.Name(), ".") {
			t.Errorf("a temporary file stayed in the key directory: %s", e.Name())
		}
	}
}

func TestBootstrapErrorsCarryNoKeyMaterial(t *testing.T) {
	failing := vr.RunnerFunc(func(ctx context.Context, args []string, stdout io.Writer) (string, error) {
		return "velociraptor: error: boom\n" + secretMarker, errors.New("exit status 1")
	})
	b, _, _ := testBootstrap(t, newFake())
	b.Runner = failing
	err := b.Run(context.Background())
	if err == nil {
		t.Fatal("a failing program must fail the bootstrap")
	}
	if strings.Contains(err.Error(), "TOPSECRET") || strings.Contains(err.Error(), "PRIVATE KEY") {
		t.Errorf("the error carries key material: %v", err)
	}
}

func TestBootstrapFollowsAChangedServerAddress(t *testing.T) {
	f := newFake()
	b, config, _ := testBootstrap(t, f)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.ServerURL = "https://edr.example.org:8000/"
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	client, _ := os.ReadFile(filepath.Join(b.ClientDir, "client.config.yaml"))
	if !strings.Contains(string(client), "https://edr.example.org:8000/") {
		t.Errorf("the client config still has the old address: %s", client)
	}
	server, _ := os.ReadFile(filepath.Join(config, "server.config.yaml"))
	if !strings.Contains(string(server), "https://edr.example.org:8000/") {
		t.Errorf("the server config still has the old address")
	}
}

func TestBootstrapRepairsAnIdentityWhoseUserIsGone(t *testing.T) {
	f := newFake()
	b, _, keys := testBootstrap(t, f)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.noACLFor["reader"] = true
	delete(f.users, "reader")
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.users["reader"] != `{"any_query":true,"read_results":true}` {
		t.Errorf("reader policy = %q after a repair", f.users["reader"])
	}
	if _, err := os.Stat(filepath.Join(keys, "reader.yaml")); err != nil {
		t.Error(err)
	}
}

func TestBootstrapRestoresATamperedArtifact(t *testing.T) {
	f := newFake()
	b, config, _ := testBootstrap(t, f)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config, "artifacts", "Windows.Triage.Targets.yaml")
	if err := os.WriteFile(path, []byte("name: Evil.Artifact\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != TriageArtifactSHA256 {
		t.Error("a changed artifact was not restored")
	}
}

func TestBootstrapRefusesAnAssetThatDoesNotMatchThePin(t *testing.T) {
	b, config, _ := testBootstrap(t, newFake())
	b.PinnedSHA256 = strings.Repeat("0", 64)
	if err := b.Run(context.Background()); err == nil {
		t.Fatal("an artifact that does not match the pin was accepted")
	}
	if _, err := os.Stat(filepath.Join(config, "artifacts", "Windows.Triage.Targets.yaml")); err == nil {
		t.Error("the artifact was written although it does not match the pin")
	}
}

func TestParseVersion(t *testing.T) {
	if v := parseVersion("name: velociraptor\nversion: 0.77.4\ncommit: f48c1eb\n"); v != "0.77.4" {
		t.Errorf("version = %q", v)
	}
	if v := parseVersion("garbage"); v != "" {
		t.Errorf("version = %q, want empty", v)
	}
}
