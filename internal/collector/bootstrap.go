package collector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/oguzhanf/fartex/internal/collector/vr"
)

const triageArtifactFile = "Windows.Triage.Targets.yaml"

// Identity names and the narrowest rights each one needs (checked by experiment
// against Velociraptor 0.77.4; see docs/decisions/M1b-velociraptor-commands.md).
var identityPolicies = []struct {
	Name   string
	Policy string
}{
	{"reader", `{"any_query":true,"read_results":true}`},
	{"collector", `{"any_query":true,"collect_client":true}`},
	{"transfer", `{"any_query":true,"read_results":true}`},
}

// Bootstrap prepares what Velociraptor needs before its first start: the pinned
// artifact, the server and client configuration and the three API identities.
// Every step checks first and changes only what is wrong, so a second run writes
// nothing. It must finish before the server starts, because the server reads its
// users when it starts.
type Bootstrap struct {
	// ConfigDir is the volume with server.config.yaml and artifacts/. The server
	// configuration holds the keys of the server; only this step and the server mount it.
	ConfigDir string
	// ClientDir is the volume that gets client.config.yaml and nothing else. It is
	// the only volume a test client mounts. Empty means ConfigDir (tests only).
	ClientDir string
	// KeyDir holds the identity files. Only the collector mounts it.
	KeyDir string
	// ServerURL is the address clients use to reach the frontend.
	ServerURL string
	// Runner runs the velociraptor program.
	Runner vr.Runner
	// Assets holds artifacts/Windows.Triage.Targets.yaml. Default: the built-in copy.
	Assets fs.FS
	// PinnedSHA256 is the expected hash of that artifact. Default: TriageArtifactSHA256.
	PinnedSHA256 string
	// Log gets short progress lines. It never gets file content.
	Log func(format string, args ...any)
}

func (b Bootstrap) logf(format string, args ...any) {
	if b.Log != nil {
		b.Log(format, args...)
	}
}

func (b Bootstrap) clientDir() string {
	if b.ClientDir != "" {
		return b.ClientDir
	}
	return b.ConfigDir
}

func (b Bootstrap) serverConfig() string { return filepath.Join(b.ConfigDir, "server.config.yaml") }

// Run does the bootstrap.
func (b Bootstrap) Run(ctx context.Context) error {
	if !strings.HasPrefix(b.ServerURL, "https://") || strings.ContainsAny(b.ServerURL, " \t\r\n\"'") {
		return errors.New("bootstrap: the server address must be an https URL")
	}
	if err := os.MkdirAll(filepath.Join(b.ConfigDir, "artifacts"), 0o755); err != nil {
		return fmt.Errorf("bootstrap: %w", err)
	}
	if err := os.MkdirAll(b.KeyDir, 0o700); err != nil {
		return fmt.Errorf("bootstrap: %w", err)
	}
	if err := b.writeArtifact(); err != nil {
		return err
	}
	if err := b.ensureServerConfig(ctx); err != nil {
		return err
	}
	if err := b.ensureClientConfig(ctx); err != nil {
		return err
	}
	for _, identity := range identityPolicies {
		if err := b.ensureIdentity(ctx, identity.Name, identity.Policy); err != nil {
			return err
		}
	}
	return nil
}

func (b Bootstrap) writeArtifact() error {
	pin := b.PinnedSHA256
	if pin == "" {
		pin = TriageArtifactSHA256
	}
	assets := b.Assets
	if assets == nil {
		return errors.New("bootstrap: no assets")
	}
	data, err := fs.ReadFile(assets, "artifacts/"+triageArtifactFile)
	if err != nil {
		return fmt.Errorf("bootstrap: %w", err)
	}
	if sha(data) != pin {
		return errors.New("bootstrap: the built-in triage artifact does not match its pinned hash")
	}
	path := filepath.Join(b.ConfigDir, "artifacts", triageArtifactFile)
	if current, err := os.ReadFile(path); err == nil && sha(current) == pin {
		return nil
	}
	b.logf("bootstrap: writing the pinned triage artifact")
	return writeFileAtomic(path, data, 0o644)
}

func sha(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// run runs the program and returns its standard output. A failure carries a
// scrubbed message only.
func (b Bootstrap) run(ctx context.Context, op string, args ...string) ([]byte, error) {
	var out bytes.Buffer
	stderr, err := b.Runner.Run(ctx, args, &out)
	if err != nil {
		return nil, fmt.Errorf("bootstrap: %w", vr.CommandError(op, stderr, err))
	}
	return out.Bytes(), nil
}

func mergePatch(serverURL string) string {
	patch := map[string]any{
		"Client":    map[string]any{"server_urls": []string{serverURL}},
		"API":       map[string]any{"bind_address": "0.0.0.0", "bind_port": 8001, "bind_scheme": "tcp", "hostname": "velociraptor"},
		"GUI":       map[string]any{"bind_address": "127.0.0.1"},
		"Datastore": map[string]any{"location": "/vr-data", "filestore_directory": "/vr-data"},
		"defaults":  map[string]any{"artifact_definitions_directories": []string{"/vr-config/artifacts"}},
	}
	data, _ := json.Marshal(patch)
	return string(data)
}

func (b Bootstrap) ensureServerConfig(ctx context.Context) error {
	path := b.serverConfig()
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		b.logf("bootstrap: creating the server configuration")
		out, err := b.run(ctx, "config generate", "config", "generate", "--nobanner", "--merge", mergePatch(b.ServerURL))
		if err != nil {
			return err
		}
		return writeFileAtomic(path, out, 0o600)
	} else if err != nil {
		return fmt.Errorf("bootstrap: %w", err)
	}
	// The file exists. Follow a changed address; nothing else is touched.
	out, err := b.run(ctx, "config show", "--config", path, "config", "show", "--json")
	if err != nil {
		return err
	}
	var current struct {
		Client struct {
			ServerURLs []string `json:"server_urls"`
		} `json:"Client"`
	}
	if err := json.Unmarshal(out, &current); err != nil {
		return errors.New("bootstrap: the server configuration could not be read")
	}
	if reflect.DeepEqual(current.Client.ServerURLs, []string{b.ServerURL}) {
		return nil
	}
	b.logf("bootstrap: updating the server address")
	patch, _ := json.Marshal(map[string]any{"Client": map[string]any{"server_urls": []string{b.ServerURL}}})
	merged, err := b.run(ctx, "config show", "--config", path, "config", "show", "--merge", string(patch))
	if err != nil {
		return err
	}
	return writeFileAtomic(path, merged, 0o600)
}

func (b Bootstrap) ensureClientConfig(ctx context.Context) error {
	out, err := b.run(ctx, "config client", "--config", b.serverConfig(), "config", "client")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(b.clientDir(), 0o755); err != nil {
		return err
	}
	path := filepath.Join(b.clientDir(), "client.config.yaml")
	if current, err := os.ReadFile(path); err == nil && bytes.Equal(current, out) {
		if info, err := os.Stat(path); err == nil && info.Mode().Perm() == 0o600 {
			return nil
		}
	}
	return writeFileAtomic(path, out, 0o600)
}

// samePolicy compares two policies as data, so spacing and key order do not matter.
func samePolicy(a, b string) bool {
	var x, y map[string]any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func (b Bootstrap) ensureIdentity(ctx context.Context, name, policy string) error {
	keyPath := filepath.Join(b.KeyDir, name+".yaml")
	_, statErr := os.Stat(keyPath)
	haveKey := statErr == nil
	config := b.serverConfig()
	if haveKey {
		// The key file exists. The user must exist in the datastore too: the
		// datastore may have been replaced while the keys volume stayed.
		out, err := b.run(ctx, "acl show", "--config", config, "acl", "show", name)
		if err == nil {
			if samePolicy(strings.TrimSpace(string(out)), policy) {
				return nil
			}
			b.logf("bootstrap: changing the rights of the %s identity", name)
			_, err := b.run(ctx, "acl grant", "--config", config, "acl", "grant", name, policy)
			return err
		}
		var verr *vr.Error
		if !errors.As(err, &verr) || !strings.Contains(strings.ToLower(verr.Detail), "notfound") {
			return err
		}
		b.logf("bootstrap: the %s identity is missing in the datastore; creating it again", name)
	}
	b.logf("bootstrap: creating the %s identity", name)
	temp := filepath.Join(b.KeyDir, "."+name+".new")
	_ = os.Remove(temp)
	if _, err := b.run(ctx, "config api_client", "--config", config, "config", "api_client", "--name", name, "--role", "api", temp); err != nil {
		_ = os.Remove(temp)
		return err
	}
	if err := os.Chmod(temp, 0o600); err != nil {
		_ = os.Remove(temp)
		return fmt.Errorf("bootstrap: %w", err)
	}
	if err := os.Rename(temp, keyPath); err != nil {
		_ = os.Remove(temp)
		return fmt.Errorf("bootstrap: %w", err)
	}
	if _, err := b.run(ctx, "acl grant", "--config", config, "acl", "grant", name, policy); err != nil {
		return err
	}
	return nil
}

// writeFileAtomic writes to a temporary file in the same directory, sets the
// mode and renames it over the target, so a reader never sees half a file.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("bootstrap: %w", err)
	}
	name := temp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if err := temp.Chmod(mode); err != nil {
		temp.Close()
		cleanup()
		return fmt.Errorf("bootstrap: %w", err)
	}
	if _, err := io.Copy(temp, bytes.NewReader(data)); err != nil {
		temp.Close()
		cleanup()
		return fmt.Errorf("bootstrap: %w", err)
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		cleanup()
		return fmt.Errorf("bootstrap: %w", err)
	}
	if err := temp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("bootstrap: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		cleanup()
		return fmt.Errorf("bootstrap: %w", err)
	}
	return nil
}

// VersionOf runs `velociraptor version` and returns the version number.
func VersionOf(ctx context.Context, runner vr.Runner) (string, error) {
	var out bytes.Buffer
	stderr, err := runner.Run(ctx, []string{"version"}, &out)
	if err != nil {
		return "", vr.CommandError("version", stderr, err)
	}
	v := parseVersion(out.String())
	if v == "" {
		return "", errors.New("the version of Velociraptor could not be read")
	}
	return v, nil
}

func parseVersion(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "version:"); ok {
			v := strings.TrimSpace(rest)
			if len(v) > 0 && len(v) <= 40 {
				return v
			}
		}
	}
	return ""
}
