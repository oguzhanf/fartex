package launcher

import (
	"archive/tar"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/release"
)

type engineTestRunner func(context.Context, string, ...string) (string, string, int, error)

func TestPodmanBackupAndFailedUpdatePreserveTheOverlayAndData(t *testing.T) {
	f := newInstallFixture(t)
	podmanOnly(f)
	if code := f.run("install", "--yes", "--no-open", "--engine", "podman"); code != 0 {
		t.Fatalf("install returned %d", code)
	}
	path := filepath.Join(f.home, podmanFile)
	overlay, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	overlay = append(overlay, []byte("\n# saved before the update\n")...)
	if err := writeStateFile(f.home, podmanFile, overlay, false); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "backup.tar")
	f.engine.db = "podman database before update"
	f.engine.evidence = map[string]string{"a.bin": "podman evidence before update"}
	if code := f.run("backup", "--out", out); code != 0 {
		t.Fatalf("backup returned %d", code)
	}
	parts := filepath.Join(t.TempDir(), "parts")
	if _, err := readBackup(out, parts); err != nil {
		t.Fatal(err)
	}
	cfg, err := os.Open(filepath.Join(parts, partConfig))
	if err != nil {
		t.Fatal(err)
	}
	defer cfg.Close()
	files := tar.NewReader(cfg)
	for {
		header, err := files.Next()
		if err != nil {
			t.Fatalf("backup did not contain the Podman configuration: %v", err)
		}
		if header.Name == podmanFile {
			saved, err := io.ReadAll(files)
			if err != nil || string(saved) != string(overlay) {
				t.Fatalf("backup did not keep the saved Podman overlay: %v", err)
			}
			break
		}
	}
	f.app.info = f.newRelease("0.2.0")
	f.engine.migrateOn, f.engine.unhealthyVersion = "0.2.0", "0.2.0"
	if code := f.run("update", "--yes", "--no-open"); code != 1 {
		t.Fatalf("unhealthy update returned %d", code)
	}
	restored, err := os.ReadFile(path)
	if err != nil || string(restored) != string(overlay) {
		t.Fatalf("update rollback did not restore the original Podman overlay: %v", err)
	}
	if f.engine.runningVersion != "0.1.0" || f.engine.db != "podman database before update" ||
		f.engine.evidence["a.bin"] != "podman evidence before update" {
		t.Fatal("update rollback did not restore the former version and data")
	}
}

func (run engineTestRunner) Run(ctx context.Context, name string, args ...string) (string, string, int, error) {
	return run(ctx, name, args...)
}

func TestRuntimeSkipsDockerWhenInfoReturnsZero(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.have["podman"] = true
	f.app.runner = engineTestRunner(func(ctx context.Context, name string, args ...string) (string, string, int, error) {
		if filepath.Base(name) == "docker" && len(args) > 0 && args[0] == "info" {
			return "0\n", "", 0, nil
		}
		return f.engine.Run(ctx, name, args...)
	})
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("install returned %d", code)
	}
	state := readSavedState(t, f.home)
	if state.Runtime != "podman" || !filepath.IsAbs(state.RuntimePath) {
		t.Fatalf("saved engine = %q at %q, want an absolute Podman path", state.Runtime, state.RuntimePath)
	}
}

func TestSavedEngineAcceptsTheSameBinaryThroughAPathAlias(t *testing.T) {
	f := newInstallFixture(t)
	original := filepath.Join(t.TempDir(), "docker")
	alias := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(original, []byte("fake engine"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(original, alias); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("this Windows session cannot create a symbolic link: %v", err)
		}
		t.Fatal(err)
	}
	chosen := original
	lookPath := f.app.lookPath
	f.app.lookPath = func(name string) (string, error) {
		if name == "docker" {
			return chosen, nil
		}
		return lookPath(name)
	}
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("install returned %d", code)
	}
	chosen = alias
	if code := f.run("status"); code != 0 {
		t.Fatalf("status returned %d with a second path to the same engine", code)
	}
}

func TestReleaseInstallAndUpAcceptThePinnedManifestImageID(t *testing.T) {
	f := newInstallFixture(t)
	for _, service := range release.Services {
		pin, _ := f.info.Image(service)
		f.engine.registry[f.info.Ref(service)] = pin.Manifest
	}
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("install returned %d with the pinned manifest IDs", code)
	}
	// An older release's pins have to survive in state when a newer launcher
	// starts it, including when rolling back an update.
	f.app.info = f.newRelease("0.2.0")
	if code := f.run("down"); code != 0 {
		t.Fatalf("down returned %d", code)
	}
	if code := f.run("up", "--no-open"); code != 0 {
		t.Fatalf("up returned %d for the previously pinned images", code)
	}
}

func TestPodmanComposeIgnoresTheInheritedProvider(t *testing.T) {
	f := newInstallFixture(t)
	podmanOnly(f)
	t.Setenv("PODMAN_COMPOSE_PROVIDER", filepath.Join(t.TempDir(), "podman-compose"))
	want, err := f.app.lookPath("docker-compose")
	if err != nil {
		t.Fatal(err)
	}
	var checked bool
	f.app.runner = engineTestRunner(func(ctx context.Context, name string, args ...string) (string, string, int, error) {
		if filepath.Base(name) == "podman" && len(args) > 0 && args[0] == "compose" {
			checked = true
			var providers []string
			for _, entry := range engineEnv(ctx) {
				key, path, _ := strings.Cut(entry, "=")
				if strings.EqualFold(key, "PODMAN_COMPOSE_PROVIDER") {
					providers = append(providers, path)
				}
			}
			if len(providers) != 1 || providers[0] != want || !filepath.IsAbs(name) {
				t.Fatalf("compose invoked by %q with providers %q, want absolute engine and provider %q", name, providers, want)
			}
		}
		return f.engine.Run(ctx, name, args...)
	})
	if code := f.run("install", "--yes", "--no-open", "--engine", "podman"); code != 0 || !checked {
		t.Fatalf("install returned %d, compose invocation checked = %t", code, checked)
	}
}

func TestAnEnginePathInStateOrJournalCannotSelectAnotherBinary(t *testing.T) {
	for _, source := range []string{"state", "journal", "PATH"} {
		t.Run(source, func(t *testing.T) {
			f := newInstallFixture(t)
			if code := f.run("install", "--yes", "--no-open"); code != 0 {
				t.Fatalf("initial install returned %d", code)
			}
			other := filepath.Join(t.TempDir(), "docker")
			args := []string{"status"}
			switch source {
			case "state":
				state := readSavedState(t, f.home)
				state.RuntimePath = other
				data, err := json.Marshal(state)
				if err != nil {
					t.Fatal(err)
				}
				if err := writeStateFile(f.home, "state.json", data, false); err != nil {
					t.Fatal(err)
				}
			case "journal":
				data, err := os.ReadFile(filepath.Join(f.home, installJournalName))
				if err != nil {
					t.Fatal(err)
				}
				state := readSavedState(t, f.home)
				before, _ := json.Marshal(state.RuntimePath)
				after, _ := json.Marshal(other)
				data = []byte(strings.ReplaceAll(string(data), string(before), string(after)))
				if err := writeStateFile(f.home, installJournalName, data, false); err != nil {
					t.Fatal(err)
				}
				args = []string{"uninstall", "--yes"}
			case "PATH":
				f.app.lookPath = func(string) (string, error) { return other, nil }
			}
			before := len(f.engine.calls)
			f.out.Reset()
			if code := f.run(args...); code == 0 || !strings.Contains(strings.ToLower(f.out.String()), "engine") {
				t.Fatalf("returned %d without an engine refusal", code)
			}
			if len(f.engine.calls) != before {
				t.Fatal("the launcher ran the engine before verifying its saved path")
			}
		})
	}
}

func TestPodmanProbesHealthWhileComposeWaits(t *testing.T) {
	f := newInstallFixture(t)
	podmanOnly(f)
	started, checked := make(chan struct{}), make(chan struct{})
	f.app.runner = engineTestRunner(func(ctx context.Context, name string, args ...string) (string, string, int, error) {
		if hasSeq(args, []string{"up", "-d"}) {
			close(started)
			select {
			case <-checked:
			case <-ctx.Done():
				return "", "ledger never became healthy", 1, ctx.Err()
			}
		}
		if len(args) > 0 && args[0] == "ps" && hasSeq(args, []string{"--filter", "status=running"}) {
			if !hasSeq(args, []string{"--filter", "label=com.docker.compose.project=fartex"}) {
				return "", "missing Compose project label filter", 1, nil
			}
			select {
			case <-started:
				return "0123456789ab\n", "", 0, nil
			default:
			}
		}
		if hasSeq(args, []string{"healthcheck", "run", "0123456789ab"}) {
			select {
			case <-checked:
			default:
				close(checked)
			}
			return "healthy", "", 0, nil
		}
		return f.engine.Run(ctx, name, args...)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if code := f.app.Execute(ctx, []string{"install", "--yes", "--no-open", "--engine", "podman"}); code != 0 {
		t.Fatalf("install returned %d while Compose waited for the ledger", code)
	}
}
