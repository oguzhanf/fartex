package release

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/release/releasetest"
)

// Keep the caller-key snapshot verifier behind the fixture planner. Check
// references, including function values, even in platform-specific files.
func TestFixtureVerifierIsolation(t *testing.T) {
	fset := token.NewFileSet()
	for _, dir := range []string{".", "../launcher", "../../cmd/fartex"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("listing %s: %v", dir, err)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			for _, spec := range file.Imports {
				pkg, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					t.Fatal(err)
				}
				if pkg == "github.com/oguzhanf/fartex/internal/release/miniverify" && path != "signature.go" && path != "trust.go" {
					t.Errorf("%s: unexpected configurable verifier import", path)
				}
			}
			for _, decl := range file.Decls {
				fn, _ := decl.(*ast.FuncDecl)
				ast.Inspect(decl, func(node ast.Node) bool {
					id, ok := node.(*ast.Ident)
					if !ok || fn != nil && id == fn.Name {
						return true
					}
					switch id.Name {
					case "VerifyRelease":
						if dir == "../launcher" && fn != nil && fn.Name.Name == "PlanDeployment" {
							return true
						}
					case "PlanDeployment":
					default:
						return true
					}
					t.Errorf("%s: unexpected reference to fixture-only %s", fset.Position(id.Pos()), id.Name)
					return true
				})
			}
		}
	}
}

func trustFixture(t *testing.T) (VerifyRequest, string) {
	t.Helper()
	meta, _ := m8Fixture(t)
	inv, files := NewFixtureInventory([]string{"amd64"}, meta)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for name, b := range files {
		lines = append(lines, fmt.Sprintf("%s  %s\n", sumHex(b), name))
	}
	slices.Sort(lines)
	sums := []byte(strings.Join(lines, ""))
	files["SHA256SUMS"] = sums
	files["SHA256SUMS.minisig"] = releasetest.Sign(key, sums, inv.Version, inv.Channel)
	dir := t.TempDir()
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0400); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Unix(1800000000, 0)
	return VerifyRequest{Candidate: dir, Root: pub, FixtureFingerprint: fixtureDigest(pub), Channel: inv.Channel, Version: inv.Version, OS: "linux", Arch: "amd64", Profile: "kit", HighWater: 4,
		Pin: ReleasePin{Digest: fixtureDigest(sums), Expires: now.Add(time.Hour)}, Now: now}, inv.Assets[0].Name
}

func rejectTrust(t *testing.T, r VerifyRequest) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	snapshot := func() map[string][32]byte {
		files := map[string][32]byte{}
		for _, dir := range []string{home, r.Candidate} {
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				path := filepath.Join(dir, entry.Name())
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				files[path] = sha256.Sum256(data)
			}
		}
		return files
	}
	before := snapshot()
	if got, err := VerifyRelease(t.Context(), r); err == nil || got != (VerifiedRelease{}) {
		t.Fatal("accepted invalid candidate or returned partial trust")
	}
	if os.Getenv("PATH") != home || !maps.Equal(before, snapshot()) {
		t.Fatal("rejection changed PATH, home or staging")
	}
}

func TestM8TrustRejectsMissingOrChangedRelease(t *testing.T) {
	r, launcher := trustFixture(t)
	got, err := VerifyRelease(t.Context(), r)
	if err != nil || got.Launcher != launcher || got.HighWater != 5 || got.Digest != r.Pin.Digest || got.Recovery {
		t.Fatalf("strict verification failed: %v", err)
	}
	for _, name := range []string{"SHA256SUMS.minisig", "SHA256SUMS", "release.json", launcher} {
		for _, mode := range []string{"missing", "changed"} {
			t.Run(mode+"/"+name, func(t *testing.T) {
				req, _ := trustFixture(t)
				path := filepath.Join(req.Candidate, name)
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if mode == "changed" {
					b[0] ^= 1
					if err := os.WriteFile(path, b, 0400); err != nil {
						t.Fatal(err)
					}
				}
				rejectTrust(t, req)
			})
		}
	}
}

func TestM8TrustRequiresHistoryAndTimes(t *testing.T) {
	base, _ := trustFixture(t)
	for name, edit := range map[string]func(*VerifyRequest){
		"missing clock":    func(r *VerifyRequest) { r.Now = time.Time{} },
		"missing expiry":   func(r *VerifyRequest) { r.Pin.Expires = time.Time{}; r.Now = r.Pin.Expires.Add(-time.Second) },
		"missing history":  func(r *VerifyRequest) { r.HighWater = 0 },
		"cache no history": func(r *VerifyRequest) { r.HighWater = 0; r.RecoveryDigest = r.Pin.Digest },
	} {
		t.Run(name, func(t *testing.T) { r := base; edit(&r); rejectTrust(t, r) })
	}
}

func TestM8TrustRejectsWrongRootAndReplay(t *testing.T) {
	base, _ := trustFixture(t)
	other, _ := trustFixture(t)
	for name, edit := range map[string]func(*VerifyRequest){
		"wrong signer":      func(r *VerifyRequest) { r.Candidate = other.Candidate },
		"fingerprint":       func(r *VerifyRequest) { r.FixtureFingerprint = other.FixtureFingerprint },
		"root substitution": func(r *VerifyRequest) { r.Candidate = other.Candidate; r.Root = other.Root },
		"expired":           func(r *VerifyRequest) { r.Now = r.Pin.Expires },
		"pin":               func(r *VerifyRequest) { r.Pin.Digest = r.FixtureFingerprint },
		"arch":              func(r *VerifyRequest) { r.Arch = "arm64" },
		"os":                func(r *VerifyRequest) { r.OS = "windows" },
		"profile":           func(r *VerifyRequest) { r.Profile = "team" },
		"version":           func(r *VerifyRequest) { r.Version = "1.2.4-fixture" },
		"channel":           func(r *VerifyRequest) { r.Channel = "stable" },
		"downgrade":         func(r *VerifyRequest) { r.HighWater = 6 },
		"wrong cache":       func(r *VerifyRequest) { r.HighWater = 6; r.RecoveryDigest = r.FixtureFingerprint },
	} {
		t.Run(name, func(t *testing.T) { r := base; edit(&r); rejectTrust(t, r) })
	}
	base.HighWater = 6
	base.RecoveryDigest = base.Pin.Digest
	got, err := VerifyRelease(t.Context(), base)
	if err != nil || !got.Recovery || got.Sequence != 5 || got.HighWater != 6 || got.Digest != base.Pin.Digest {
		t.Fatalf("recovery lost history: %v", err)
	}
	base.HighWater = got.HighWater
	base.RecoveryDigest = ""
	rejectTrust(t, base)
	base.RecoveryDigest = base.Pin.Digest
	base.Candidate = other.Candidate
	rejectTrust(t, base)
}
