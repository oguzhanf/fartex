package launcher

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/release/miniverify"
	"github.com/oguzhanf/fartex/internal/release/releasetest"
)

// Test fixtures are reproducible across simulated machines. Their key exists
// only in this test binary and is never trusted by a production Launcher.
func fixtureSignature(sums []byte, version, channel string) []byte {
	return releasetest.Sign(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)), sums, version, channel)
}

func verifySignedFixture(sums, signature []byte, version, channel string) error {
	if !bytes.Equal(signature, fixtureSignature(sums, version, channel)) {
		return errors.New("wrong fixture signature")
	}
	return nil
}

func writeSignedFixture(t *testing.T, file, sum, version string) {
	t.Helper()
	data := []byte(sum + "  " + filepath.Base(file) + "\n")
	path := filepath.Join(filepath.Dir(file), "SHA256SUMS")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".minisig", fixtureSignature(data, version, "stable"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseAuthProductionRejectsFixture(t *testing.T) {
	f := newInstallFixture(t)
	file, sum := f.makeBundle(t, "amd64", "0.1.0")
	app := New(f.engine, f.out)
	app.info = releaseFixture()
	if _, err := app.signedChecksum(file, sum); err == nil {
		t.Fatal("untrusted key accepted")
	}
}

func TestInstalledLauncherMinisign(t *testing.T) {
	dir := t.TempDir()
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("..", "release", "testdata", "minisign", name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	sums := read("SHA256SUMS")
	write("SHA256SUMS", sums)
	write("SHA256SUMS.minisig", read("SHA256SUMS.minisig"))
	payload := []byte("abc")
	file := write("fartex", payload)
	want := sha256hex(payload)
	f := newInstallFixture(t)
	app := New(f.engine, f.out)
	app.info = f.newRelease("1.2.3")
	if _, err := app.verifiedLauncherSum(file, "amd64", ""); err == nil {
		t.Fatal("production launcher accepted disposable signer")
	}

	// Only this test instance substitutes the disposable key.
	_, root, _ := strings.Cut(string(read("test.pub")), "\n")
	app.verifySignature = func(data, raw []byte, version, channel string) error {
		return miniverify.Verify(strings.TrimSpace(root), data, raw, version, channel)
	}
	accept := func(path string) {
		t.Helper()
		if got, err := app.verifiedLauncherSum(path, "amd64", ""); err != nil || got != want {
			t.Fatalf("%s: got %q, %v", filepath.Base(path), got, err)
		}
	}
	platform := write("fartex-linux-amd64", payload)
	accept(file)
	accept(platform)
	refuse := func(path, arch, supplied string) {
		t.Helper()
		if _, err := app.verifiedLauncherSum(path, arch, supplied); err == nil {
			t.Errorf("accepted %s for %s with supplied checksum %q", filepath.Base(path), arch, supplied)
		}
	}
	refuse(write("renamed", payload), "amd64", "")
	refuse(file, "arm64", "")
	refuse(file, "amd64", strings.Repeat("0", 64))
	app.info.Version = "1.2.4"
	refuse(file, "amd64", "")
	app.info.Version = "1.2.3"
	write("fartex", []byte("changed"))
	refuse(file, "amd64", "")
	write("fartex", payload)
	write("SHA256SUMS", append(sums, []byte(want+"  extra\n")...))
	refuse(file, "amd64", "")

	// Only the installed name uses bootstrap's private sidecar directory.
	const metadata = ".fartex-release"
	if err := os.Mkdir(filepath.Join(dir, metadata), 0700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(metadata, "SHA256SUMS"), sums)
	signature := filepath.Join(metadata, "SHA256SUMS.minisig")
	write(signature, read("SHA256SUMS.minisig"))
	accept(file)
	refuse(platform, "amd64", "")
	refuse(file, "arm64", "")

	// Valid adjacent sidecars must never rescue invalid installed metadata.
	write("SHA256SUMS", sums)
	write(signature, []byte("invalid"))
	refuse(file, "amd64", "")
	accept(platform)
	if err := os.Remove(filepath.Join(dir, signature)); err != nil {
		t.Fatal(err)
	}
	refuse(file, "amd64", "")
	if err := os.Rename(filepath.Join(dir, metadata), filepath.Join(dir, "saved")); err != nil {
		t.Fatal(err)
	}
	write(metadata, []byte("not a directory"))
	refuse(file, "amd64", "")
	accept(platform)
	t.Run("linked metadata directory", func(t *testing.T) {
		path := filepath.Join(dir, metadata)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(dir, path); err != nil {
			t.Skipf("cannot create directory symlink: %v", err)
		}
		if _, err := app.verifiedLauncherSum(file, "amd64", ""); err == nil {
			t.Fatal("followed a symlink to valid adjacent sidecars")
		}
	})
}

func TestReleaseAuthBuildManifest(t *testing.T) {
	f := newInstallFixture(t)
	dir := t.TempDir()
	const name = "fartex-linux-amd64"
	sum := strings.Repeat("a", 64)
	other := strings.Repeat("b", 64)
	// scripts/release/build.sh hashes the entire output tree, including
	// licensing files, SBOMs and image archives beside the root launchers.
	manifest := other + "  images/fartex-api.tar\n" +
		other + "  licenses/go-licenses/example.LICENSE.txt\n" +
		other + "  sbom/fartex-linux-amd64.txt\n" +
		other + "  release.json\n"
	check := func(text string, valid bool) {
		t.Helper()
		data := []byte(text)
		path := filepath.Join(dir, "SHA256SUMS")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".minisig", fixtureSignature(data, f.app.info.Version, "stable"), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := f.app.signedChecksum(filepath.Join(dir, name), "")
		if valid && (err != nil || got != sum) || !valid && err == nil {
			t.Errorf("manifest %q returned %q, %v", text, got, err)
		}
	}
	check(manifest+sum+"  images/"+name+"\n", false)
	manifest += sum + "  " + name + "\n"
	check(manifest+other+"  images/"+name+"\n", true)
	for _, bad := range []string{"./" + name, "images/../" + name, "images//x", "/x", "C:/x", "images\\x", "images/fartex-api.tar", name} {
		check(manifest+other+"  "+bad+"\n", false)
	}
}

func TestReleaseAuthNoUnsignedBundle(t *testing.T) {
	for _, action := range []string{"install", "verify", "update"} {
		t.Run(action, func(t *testing.T) {
			f := newInstallFixture(t)
			if action == "update" {
				f = updatedFixture(t)
			}
			file, sum := f.makeBundle(t, "amd64", f.app.info.Version)
			_ = os.Remove(filepath.Join(filepath.Dir(file), "SHA256SUMS.minisig"))
			f.app.info.Bundles = map[string]string{"amd64": sum}
			args := []string{action, "--yes", "--no-open", "--bundle", file}
			if action == "verify" {
				args = []string{"bundle", "verify", file}
			}
			if f.run(append(args, "--sha256", sum)...) != 1 || f.engine.count("load") != 0 || !strings.Contains(f.out.String(), "SHA256SUMS") {
				t.Fatalf("unsigned bundle was not refused before load: %s", f.out)
			}
		})
	}
}

func TestReleaseAuthNoUnsignedRemote(t *testing.T) {
	app, ssh, out, _, file := remoteFixture(t)
	_ = os.Remove(filepath.Join(filepath.Dir(file), "SHA256SUMS.minisig"))
	args := []string{"install", "--host", "admin@server.example", "--yes", "--host-key-fingerprint", testFingerprint}
	if app.Execute(context.Background(), append(args, verifiedRemoteArgs(t, file)...)) != 1 || ssh.find("scp") >= 0 || !strings.Contains(out.String(), "SHA256SUMS") {
		t.Fatalf("unsigned launcher was not refused before upload: %s", out)
	}
}

func TestReleaseAuthRemoteBundle(t *testing.T) {
	for _, change := range []string{"valid", "unsigned", "replaced", "wrong-arch", "wrong-version", "self-unsigned"} {
		t.Run(change, func(t *testing.T) {
			app, ssh, out, _, file := remoteFixture(t)
			bundle := filepath.Join(t.TempDir(), "bundle.tar")
			if err := os.WriteFile(bundle, []byte("payload"), 0600); err != nil {
				t.Fatal(err)
			}
			sum := sha256hex([]byte("payload"))
			writeSignedFixture(t, bundle, sum, app.info.Version)
			args := []string{"install", "--host", "admin@server.example", "--yes", "--host-key-fingerprint", testFingerprint, "--bundle", bundle, "--sha256", sum}
			if change == "self-unsigned" {
				app.goos = "linux"
				app.selfPath = func() (string, error) { return file, nil }
				_ = os.Remove(filepath.Join(filepath.Dir(file), "SHA256SUMS.minisig"))
			} else {
				args = append(args, "--remote-launcher", file)
			}
			switch change {
			case "unsigned":
				_ = os.Remove(filepath.Join(filepath.Dir(bundle), "SHA256SUMS.minisig"))
			case "replaced":
				_ = os.WriteFile(bundle, []byte("replacement"), 0600)
			case "wrong-arch":
				ssh.uname = "Linux\naarch64\n1000\n"
			case "wrong-version":
				writeSignedFixture(t, file, ssh.remoteSum, "0.0.9")
			}
			code := app.Execute(context.Background(), args)
			if change == "valid" {
				if code != 0 || ssh.find("/SHA256SUMS.minisig") < 0 || ssh.find("/bundle.tar") < 0 {
					t.Fatal("missing remote bundle sidecars", out)
				}
			} else if code != 1 || ssh.find("scp") >= 0 {
				t.Fatal("invalid remote payload transferred", out)
			}
		})
	}
}

func requireNoDowngradeLog(t *testing.T, home string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(home, "downgrade.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no downgrade log after refusal, stat error: %v", err)
	}
}

func TestReleaseAuthRollback(t *testing.T) {
	for _, target := range []string{"0.1.0", "0.0.9"} {
		t.Run(target, func(t *testing.T) {
			f := dataFixture(t)
			if target != "0.1.0" {
				f.app.info = f.newRelease(target)
			}
			if f.run("update", "--yes", "--no-open") != 1 || f.stateVersion(t) != "0.1.0" {
				t.Errorf("accepted rollback: %s", f.out)
			}
			requireNoDowngradeLog(t, f.home)
			f.out.Reset()
			if f.run("update", "--yes", "--no-open", "--allow-downgrade") != 0 || f.stateVersion(t) != target {
				t.Fatalf("override failed: %s", f.out)
			}
			log, err := os.ReadFile(filepath.Join(f.home, "downgrade.log"))
			if err != nil || !strings.Contains(string(log), "--allow-downgrade 0.1.0 -> "+target) {
				t.Fatalf("missing override log: %q, %v", log, err)
			}
			if _, ok := f.engine.images["fartex-api:"+target]; !ok {
				t.Fatal("target image removed")
			}
		})
	}
}

func TestDowngradeLogChain(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "downgrade.log")
	operator, err := user.Current()
	if err != nil || operator.Username == "" {
		t.Fatalf("cannot determine current OS user: %v", err)
	}
	t.Setenv("USER", "spoofed-operator")
	t.Setenv("USERNAME", "spoofed-operator")
	read := func(t *testing.T) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	prev := strings.Repeat("0", 64)
	history := ""
	for _, versions := range [][2]string{{"1.10.0", "1.9.0"}, {"1.9.0", "1.8.0"}} {
		if err := logDowngrade(home, versions[0], versions[1]); err != nil {
			t.Fatal(err)
		}
		log := read(t)
		line, ok := strings.CutPrefix(log, history)
		if !ok || !strings.HasSuffix(line, "\n") || strings.Count(line, "\n") != 1 {
			t.Fatal("override did not append exactly one complete record")
		}
		body, hash, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " hash=")
		if !ok || hash != sha256hex([]byte(body)) || !strings.Contains(body, " prev="+prev) {
			t.Fatal("incorrect record digest or previous hash")
		}
		if !strings.Contains(" "+body+" ", " operator="+url.QueryEscape(operator.Username)+" ") || strings.Contains(body, "spoofed-operator") ||
			!strings.Contains(body, "--allow-downgrade "+versions[0]+" -> "+versions[1]) {
			t.Fatal("missing OS operator or incorrect downgrade details")
		}
		prev, history = hash, log
	}

	first, _, _ := strings.Cut(history, "\n")
	body, _, _ := strings.Cut(first, " hash=")
	rehashed := func(s string) string {
		return s + " hash=" + sha256hex([]byte(s)) + "\n"
	}
	for name, broken := range map[string]string{
		"invalid timestamp":   rehashed("X" + body[1:]),
		"missing operator":    rehashed(strings.Replace(body, "operator=", "user=", 1)),
		"invalid version":     rehashed(strings.Replace(body, "1.10.0", "invalid", 1)),
		"edited first record": strings.Replace(history, "1.10.0", "1.11.0", 1),
		"replayed link":       history + first + "\n",
		"partial record":      strings.TrimSuffix(history, "\n"),
		"empty log":           "",
		"legacy record":       "2026-01-01T00:00:00Z --allow-downgrade 1.9.0 -> 1.8.0\n",
		"oversized record":    strings.Repeat("x", 4097) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(broken), 0600); err != nil {
				t.Fatal(err)
			}
			if logDowngrade(home, "1.8.0", "1.7.0") == nil || read(t) != broken {
				t.Fatal("accepted or modified an invalid downgrade log")
			}
		})
	}
}

func TestRefusedDowngradePreservesLog(t *testing.T) {
	f := dataFixture(t)
	if err := logDowngrade(f.home, "0.2.0", "0.1.0"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.home, "downgrade.log")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f.app.info = f.newRelease("0.0.9")
	if f.run("update", "--yes", "--no-open") != 1 || !strings.Contains(f.out.String(), "--allow-downgrade") {
		t.Fatal("expected downgrade refusal", f.out)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("refusal changed the existing downgrade log")
	}
}

func TestReleaseAuthOverrideRequiresLog(t *testing.T) {
	f := dataFixture(t)
	f.app.info = f.newRelease("0.0.9")
	if err := os.Mkdir(filepath.Join(f.home, "downgrade.log"), 0700); err != nil {
		t.Fatal(err)
	}
	if f.run("update", "--yes", "--allow-downgrade") != 1 || f.stateVersion(t) != "0.1.0" || !strings.Contains(f.out.String(), "log") {
		t.Fatal("unlogged override was not refused", f.out)
	}
}

func TestReleaseAuthBundleIdentity(t *testing.T) {
	for _, change := range []string{"rename", "version", "sums", "signature"} {
		t.Run(change, func(t *testing.T) {
			f := newInstallFixture(t)
			file, sum := f.makeBundle(t, "amd64", "0.1.0")
			var err error
			switch change {
			case "rename":
				err = os.Rename(file, file+".renamed")
				file += ".renamed"
			case "version":
				f.app.info = f.newRelease("0.2.0")
			case "sums":
				err = os.WriteFile(filepath.Join(filepath.Dir(file), "SHA256SUMS"), []byte(sum+"  "+filepath.Base(file)+"\n"+sum+"  extra\n"), 0600)
			case "signature":
				err = os.WriteFile(filepath.Join(filepath.Dir(file), "SHA256SUMS.minisig"), []byte("invalid"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if f.run("bundle", "verify", file, "--sha256", sum) != 1 || !strings.Contains(f.out.String(), "SHA256SUMS") {
				t.Fatalf("bundle identity check failed: %s", f.out)
			}
		})
	}
}

func TestReleaseAuthVerifyChecksInnerVersion(t *testing.T) {
	f := newInstallFixture(t)
	file, sum := f.makeBundle(t, "amd64", "0.0.9")
	if f.run("bundle", "verify", file, "--sha256", sum) != 1 || !strings.Contains(f.out.String(), "bundle version") {
		t.Fatal("a signed manifest for another version passed verification", f.out)
	}
}

func TestReleaseAuthOverrideCannotBypassSignature(t *testing.T) {
	f := dataFixture(t)
	f.app.info = f.newRelease("0.0.9")
	file, sum := f.makeBundle(t, "amd64", f.app.info.Version)
	writeSignedFixture(t, file, sum, "0.1.0")
	if f.run("update", "--yes", "--allow-downgrade", "--bundle", file, "--sha256", sum) != 1 ||
		f.stateVersion(t) != "0.1.0" || !strings.Contains(f.out.String(), "signature refused") {
		t.Fatal("override bypassed version binding", f.out)
	}
	requireNoDowngradeLog(t, f.home)
}
