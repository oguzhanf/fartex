package launcher

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/release"
	"github.com/oguzhanf/fartex/internal/release/releasetest"
)

func deploymentFixture(t *testing.T) (*Launcher, DeploymentOptions, string) {
	t.Helper()
	digest := func(b []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(b)) }
	inv, files := release.NewFixtureInventory([]string{"amd64"}, release.Inventory{
		Schema: 1, Version: "1.2.3-fixture", Channel: "fixture", Sequence: 5, Synthetic: true,
		Source: digest([]byte("source")), Builder: digest([]byte("builder")), Toolchain: "go1.26.12", Commands: []string{"generate fixture"},
		Materials: []release.InventoryComponent{{Name: "github.com/parquet-go/parquet-go", Version: "v0.33.1", Digest: "h1:W6odBU4/XiW287/md5oOWxmxsESH66p07HA65rooj9c=", License: "Apache-2.0"}},
	})
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for name, b := range files {
		lines = append(lines, fmt.Sprintf("%x  %s\n", sha256.Sum256(b), name))
	}
	slices.Sort(lines)
	sums := []byte(strings.Join(lines, ""))
	files["SHA256SUMS"] = sums
	files["SHA256SUMS.minisig"] = releasetest.Sign(key, sums, inv.Version, inv.Channel)
	dir := t.TempDir()
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	opts, err := ParseDeploymentOptions(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1800000000, 0)
	opts.Trust = release.VerifyRequest{Candidate: dir, Root: pub, FixtureFingerprint: digest(pub), Channel: inv.Channel, Version: inv.Version, OS: "linux", Arch: "amd64", Profile: "kit", HighWater: 4, Pin: release.ReleasePin{Digest: digest(sums), Expires: now.Add(time.Hour)}, Now: now}
	ready := EngineSurvey{Installed: true, Running: true, Compatible: true, Allowed: true, Compose: true, Architecture: "amd64", Memory: minimumMemory}
	opts.Survey = DeploymentSurvey{Docker: ready, Podman: ready, Rootless: true, Disk: requiredDisk, Lock: "free", CanBind: func(string, int) bool { return true }, Reachable: func(context.Context, string) bool { return true }}
	return &Launcher{goos: "linux", goarch: "amd64"}, opts, filepath.Join(dir, inv.Assets[6].Name)
}

func expectDeploymentFailure(t *testing.T, l *Launcher, o DeploymentOptions, code string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("FARTEX_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "existing"), []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot := func() map[string][32]byte {
		result := map[string][32]byte{}
		for _, dir := range []string{home, o.Trust.Candidate} {
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				path := filepath.Join(dir, entry.Name())
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				result[path] = sha256.Sum256(b)
			}
		}
		return result
	}
	before := snapshot()
	p, err := l.PlanDeployment(t.Context(), o)
	var e *DeploymentError
	if !errors.As(err, &e) || e.Code != code || e.Cause == "" || e.Fix == "" || !reflect.DeepEqual(p, DeploymentPlan{}) {
		t.Fatalf("want %s and empty plan, got %+v %v", code, p, err)
	}
	if !maps.Equal(before, snapshot()) {
		t.Fatal("refusal changed home or release files")
	}
}

func TestDeploymentFixtureCannotAuthorizeStable(t *testing.T) {
	l, o, _ := deploymentFixture(t)
	o.Trust.Channel = "stable"
	o.Trust.Version = "1.2.3"
	expectDeploymentFailure(t, l, o, "release")
}

func TestM8DeployPreflightAndPromptLimit(t *testing.T) {
	l, o, _ := deploymentFixture(t)
	for _, args := range [][]string{{"--unknown"}, {"--profile", "other"}, {"--profile", "kit", "--k8s"}, {"--engine", "other"}, {"--port", "65536"}, {"--profile=team", "--profile=kit"}, {"--bundle", ""}, {"extra"}} {
		if _, err := ParseDeploymentOptions(args); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	for _, args := range [][]string{{"--profile", "team"}, {"--k8s"}, {"--profile=cluster"}} {
		opts, err := ParseDeploymentOptions(args)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = l.PlanDeployment(t.Context(), opts); err == nil || !strings.Contains(err.Error(), "not available in this build") {
			t.Errorf("unexpected refusal for %v: %v", args, err)
		}
	}
	for code, edit := range map[string]func(*DeploymentSurvey){
		"runtime-installed":  func(s *DeploymentSurvey) { s.Docker.Installed = false },
		"runtime-running":    func(s *DeploymentSurvey) { s.Docker.Running = false },
		"runtime-compatible": func(s *DeploymentSurvey) { s.Docker.Compatible = false },
		"runtime-rights":     func(s *DeploymentSurvey) { s.Docker.Allowed = false },
		"compose-available":  func(s *DeploymentSurvey) { s.Docker.Compose = false },
		"architecture":       func(s *DeploymentSurvey) { s.Docker.Architecture = "arm64" },
		"disk-space":         func(s *DeploymentSurvey) { s.Disk-- },
		"memory":             func(s *DeploymentSurvey) { s.Docker.Memory-- },
		"lock":               func(s *DeploymentSurvey) { s.Lock = "stale" },
		"profile":            func(s *DeploymentSurvey) { s.ExistingProfile = "team" },
		"dns": func(s *DeploymentSurvey) {
			s.Reachable = func(_ context.Context, probe string) bool { return probe != "dns" }
		},
		"registry": func(s *DeploymentSurvey) {
			s.Reachable = func(_ context.Context, probe string) bool { return probe != "registry" }
		},
		"prompt-limit": func(s *DeploymentSurvey) { s.Questions = 6 },
	} {
		t.Run(code, func(t *testing.T) { bad := o; edit(&bad.Survey); expectDeploymentFailure(t, l, bad, code) })
	}
	for _, ip := range []string{"127.0.0.1", "::1"} {
		bad := o
		bad.Port = 8088
		bad.Survey.CanBind = func(host string, port int) bool { return host != ip || port != 8088 }
		expectDeploymentFailure(t, l, bad, "port-free")
	}
	for _, platform := range []string{"windows", "darwin"} {
		vm := Launcher{goos: platform, goarch: "amd64"}
		expectDeploymentFailure(t, &vm, o, "virtualization")
		bad := o
		bad.Survey.Virtualization = true
		expectDeploymentFailure(t, &vm, bad, "vm")
	}
	missing := o
	missing.Survey.CanBind = nil
	expectDeploymentFailure(t, l, missing, "port-free")
	missing = o
	missing.Survey.Reachable = nil
	expectDeploymentFailure(t, l, missing, "dns")
	o.Survey.Questions = 5
	p, err := l.PlanDeployment(t.Context(), o)
	if err != nil || p.Engine != "docker" || p.Profile != "kit" || p.Scope != "local" || p.Port != defaultPort || p.RequiredDisk != requiredDisk || p.RequiredMemory != minimumMemory || p.Questions != 5 {
		t.Fatalf("kit plan %+v: %v", p, err)
	}
	o.Survey.Docker.Installed = false
	o.ConfirmPodman = true
	expectDeploymentFailure(t, l, o, "prompt-limit")
	o.Survey.Questions = 4
	o.Survey.Podman.Allowed = false
	expectDeploymentFailure(t, l, o, "runtime-rights")
	o.Survey.Podman.Allowed = true
	o.Survey.Rootless = false
	expectDeploymentFailure(t, l, o, "rootless")
	o.Survey.Rootless = true
	p, err = l.PlanDeployment(t.Context(), o)
	if err != nil || p.Engine != "podman" || p.Questions != 5 {
		t.Fatalf("fallback %+v: %v", p, err)
	}
}

type fakeDeployment struct {
	assets     map[string]string
	ops        []string
	healthy    bool
	afterWrite func()
}

func (f *fakeDeployment) Owner(op string) string { return f.assets[op] }
func (f *fakeDeployment) Create(op, owner string) error {
	f.ops = append(f.ops, op)
	if f.Owner(op) != "" {
		return errors.New("already exists")
	}
	f.assets[op] = owner
	if f.afterWrite != nil {
		f.afterWrite()
	}
	return nil
}
func (f *fakeDeployment) Remove(op, owner string) error {
	f.ops = append(f.ops, "remove-"+op)
	if f.Owner(op) != owner {
		return errors.New("owner changed")
	}
	delete(f.assets, op)
	return nil
}
func (f *fakeDeployment) Healthy() bool { return f.healthy && f.assets["start"] != "" }

func TestM8DeployOfflineArchitectureAndNoPull(t *testing.T) {
	// Independent M1e checksum lane. The synthetic Task 2 media below cannot
	// start a real Kit and must never be passed to the existing installer.
	t.Run("legacy fake engine restart", func(t *testing.T) {
		f := newInstallFixture(t)
		path, sum := f.makeBundle(t, "amd64", "0.1.0")
		f.engine.registryUp = false
		f.app.internet = func(context.Context) bool { return false }
		f.app.probeHost = func(context.Context, string) (bool, time.Time) { return false, time.Time{} }
		checks := 0
		f.app.ready = func(context.Context, string) bool { checks++; return true }
		if f.run("install", "--yes", "--no-open", "--bundle", path, "--sha256", sum) != 0 || checks == 0 || f.engine.count("load") == 0 {
			t.Fatal("offline launch failed")
		}
		f.installed(t)
		if f.run("down") != 0 {
			t.Fatal("shutdown failed")
		}
		checks = 0
		if f.run("up", "--no-open") != 0 || checks == 0 || f.engine.count("pull") != 0 {
			t.Fatal("offline healthy restart without pulls failed")
		}
	})
	l, o, bundle := deploymentFixture(t)
	parsed, err := ParseDeploymentOptions([]string{"--engine=podman", "--bundle", bundle})
	if err != nil {
		t.Fatal(err)
	}
	o.Engine, o.Bundle = parsed.Engine, parsed.Bundle
	o.Survey.Reachable = func(context.Context, string) bool { t.Fatal("offline network probe"); return false }
	for name, edit := range map[string]func(*DeploymentOptions){
		"wrong CPU":     func(b *DeploymentOptions) { b.Trust.Arch = "arm64" },
		"wrong profile": func(b *DeploymentOptions) { b.Trust.Profile = "team" },
		"expired":       func(b *DeploymentOptions) { b.Trust.Now = b.Trust.Pin.Expires },
		"rollback":      func(b *DeploymentOptions) { b.Trust.HighWater = 6; b.Trust.RecoveryDigest = b.Trust.Pin.Digest },
		"other bundle":  func(b *DeploymentOptions) { b.Bundle += ".other" },
	} {
		t.Run(name, func(t *testing.T) { bad := o; edit(&bad); expectDeploymentFailure(t, l, bad, "release") })
	}
	p, err := l.PlanDeployment(t.Context(), o)
	if err != nil || !p.Offline || p.Engine != "podman" || p.Architecture != "amd64" || p.Release.Digest != o.Trust.Pin.Digest || p.Release.Sequence != 5 || p.Media != filepath.Base(bundle) {
		t.Fatalf("offline plan %+v: %v", p, err)
	}
	home := t.TempDir()
	f := &fakeDeployment{assets: map[string]string{}}
	run := kitDeployment{plan: p, target: f, home: home}
	if err := run.Apply(); err == nil || run.Status() {
		t.Fatal("unhealthy startup accepted")
	}
	f.healthy = true
	restart := kitDeployment{plan: p, target: f, home: home}
	if err := restart.Apply(); err != nil || !restart.Status() || !slices.Equal(f.ops, []string{"stage", "load", "start"}) {
		t.Fatalf("restart %v %v", f.ops, err)
	}
	if err := os.WriteFile(bundle, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	expectDeploymentFailure(t, l, o, "release")
}

func TestM8DeployRollbackLeavesForeignState(t *testing.T) {
	l, o, _ := deploymentFixture(t)
	p, err := l.PlanDeployment(t.Context(), o)
	if err != nil || !slices.Equal(p.Actions, []string{"stage", "pull", "start"}) {
		t.Fatalf("plan %v %v", p.Actions, err)
	}
	foreign := map[string]string{"process": "existing", "engine": "existing", "data": "existing"}
	interrupt := func(fn func() error) {
		t.Helper()
		defer func() {
			if recover() != "stop" {
				t.Fatal("did not reach interruption")
			}
		}()
		t.Fatalf("unexpected return: %v", fn())
	}
	for cut := 1; cut <= 7; cut++ {
		f := &fakeDeployment{assets: maps.Clone(foreign), healthy: true}
		run := kitDeployment{home: t.TempDir(), target: f, plan: p}
		run.after = func(seq int, _ string) {
			if seq == cut {
				panic("stop")
			}
		}
		interrupt(run.Apply)
		resumed := kitDeployment{home: run.home, target: f, plan: p}
		if err := resumed.Rollback(); err != nil {
			t.Fatal(err)
		}
		if cut == 7 {
			if !resumed.Status() {
				t.Fatal("rolled back committed deployment")
			}
		} else if !maps.Equal(f.assets, foreign) {
			t.Fatalf("cut %d: %v", cut, f.assets)
		}
	}
	for i, action := range p.Actions {
		f := &fakeDeployment{assets: maps.Clone(foreign), healthy: true}
		run := kitDeployment{home: t.TempDir(), target: f, plan: p}
		f.afterWrite = func() {
			if len(f.ops) == i+1 {
				panic("stop")
			}
		}
		interrupt(run.Apply)
		if err := run.Rollback(); err != nil || !maps.Equal(f.assets, foreign) {
			t.Fatalf("after %s: %v %v", action, f.assets, err)
		}
		f.assets[action] = "foreign"
		if err := run.Apply(); err == nil || f.assets[action] != "foreign" {
			t.Fatal("overwrote existing resource")
		}
	}
	for cut := 7; cut <= 10; cut++ {
		f := &fakeDeployment{assets: maps.Clone(foreign)}
		run := kitDeployment{home: t.TempDir(), target: f, plan: p}
		if err := run.Apply(); err == nil {
			t.Fatal("expected unhealthy")
		}
		run.after = func(seq int, _ string) {
			if seq == cut {
				panic("stop")
			}
		}
		interrupt(run.Rollback)
		run.after = nil
		if err := run.Rollback(); err != nil || !maps.Equal(f.assets, foreign) {
			t.Fatalf("cleanup %d: %v %v", cut, f.assets, err)
		}
	}
	f := &fakeDeployment{assets: maps.Clone(foreign)}
	run := kitDeployment{home: t.TempDir(), target: f, plan: p}
	if err := run.Apply(); err == nil {
		t.Fatal("expected unhealthy")
	}
	f.assets["start"] = "foreign"
	n := len(f.ops)
	if err := run.Rollback(); err == nil || len(f.ops) != n || f.assets["start"] != "foreign" {
		t.Fatal("attempted cleanup after ownership changed")
	}
}
