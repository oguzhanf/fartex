package launcher

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/release"
)

// makeBundle writes a bundle that holds every image of the fixture's release.
func (f *installFixture) makeBundle(t *testing.T, arch, version string) (path, sum string) {
	t.Helper()
	payload := map[string][]byte{}
	manifest := release.Manifest{Schema: 1, Version: version, Arch: arch}
	add := func(name, local, loadedAs, id string, want release.Image) {
		data := fakeBundleArchive(local, loadedAs, id)
		payload[name] = data
		sum := sha256hex(data)
		manifest.Images = append(manifest.Images, release.Member{Name: name, Ref: local, File: "images/" + name + ".tar", SHA256: sum, Size: int64(len(data)), Manifest: want.Manifest, Config: want.Config})
	}
	for _, s := range release.Services {
		img, _ := f.app.info.Image(s)
		add("fartex-"+s, "fartex-"+s+":"+version, "fartex-"+s+":"+version, img.Config, img)
	}
	for i, ref := range thirdPartyRefs() {
		name := "third" + string(rune('a'+i))
		config := "sha256:" + sha256hex([]byte(ref+"\n"))
		loaded := config
		if f.badThirdParty {
			loaded = "sha256:" + strings.Repeat("0", 64)
		}
		// Docker saved these by digest, so the engine loads them without a name.
		add(name, ref, "-", loaded, release.Image{Manifest: "sha256:" + strings.Repeat("d", 64), Config: config})
	}
	var buf bytes.Buffer
	if err := release.WriteBundle(&buf, manifest, func(m release.Member) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(payload[m.Name])), nil
	}); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), "bundle.tar")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, _ = release.FileSHA256(path)
	writeSignedFixture(t, path, sum, f.app.info.Version)
	return path, sum
}

func sha256hex(data []byte) string {
	sum, _ := release.FileSHA256Bytes(data)
	return sum
}

func TestInstallFromABundleNeedsNoRegistry(t *testing.T) {
	f := newInstallFixture(t)
	bundle, sum := f.makeBundle(t, "amd64", "0.1.0")
	f.engine.registryUp = false
	f.app.probeHost = func(context.Context, string) (bool, time.Time) { return false, time.Time{} }
	if code := f.run("install", "--yes", "--no-open", "--bundle", bundle, "--sha256", sum); code != 0 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	f.installed(t)
	if f.engine.count("pull") != 0 || f.engine.count("load") == 0 {
		t.Fatalf("the bundle was not used (pulls %d, loads %d)", f.engine.count("pull"), f.engine.count("load"))
	}
	if entries := listNames(f.home); slicesContains(entries, "bundle-") {
		t.Fatalf("the temporary bundle folder was left: %v", entries)
	}
}

func TestInstallRefusesACorruptedBundleBeforeLoadingAnything(t *testing.T) {
	f := newInstallFixture(t)
	bundle, sum := f.makeBundle(t, "amd64", "0.1.0")
	data, _ := os.ReadFile(bundle)
	data[len(data)/2] ^= 0xff
	_ = os.WriteFile(bundle, data, 0o600)
	before := f.imagesNow()
	if code := f.run("install", "--yes", "--no-open", "--bundle", bundle, "--sha256", sum); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if f.engine.count("load") != 0 {
		t.Fatal("something was loaded from an unverified bundle")
	}
	f.assertClean(t, before)
	if !strings.Contains(f.out.String(), "damaged") && !strings.Contains(f.out.String(), "checksum") {
		t.Fatalf("no explanation:\n%s", f.out)
	}
}

func TestInstallRefusesABundleWithTheWrongChecksum(t *testing.T) {
	f := newInstallFixture(t)
	bundle, _ := f.makeBundle(t, "amd64", "0.1.0")
	before := f.imagesNow()
	if code := f.run("install", "--yes", "--no-open", "--bundle", bundle, "--sha256", strings.Repeat("0", 64)); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	f.assertClean(t, before)
	if f.engine.count("load") != 0 {
		t.Fatal("a bundle with the wrong checksum was loaded")
	}
}

func TestInstallRefusesABundleForAnotherArchitecture(t *testing.T) {
	f := newInstallFixture(t)
	bundle, sum := f.makeBundle(t, "arm64", "0.1.0")
	before := f.imagesNow()
	if code := f.run("install", "--yes", "--no-open", "--bundle", bundle, "--sha256", sum); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	f.assertClean(t, before)
	if !strings.Contains(f.out.String(), "arm64") || !strings.Contains(f.out.String(), "amd64") || f.engine.count("load") != 0 {
		t.Fatalf("the architecture mismatch was not explained:\n%s", f.out)
	}
}

func TestInstallRefusesABundleOfAnotherVersion(t *testing.T) {
	f := newInstallFixture(t)
	bundle, sum := f.makeBundle(t, "amd64", "0.0.9")
	before := f.imagesNow()
	if code := f.run("install", "--yes", "--no-open", "--bundle", bundle, "--sha256", sum); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	f.assertClean(t, before)
}

func TestInstallRefusesABundleImageWithTheWrongDigest(t *testing.T) {
	f := newInstallFixture(t)
	// A release whose image digests differ from the bundle's images.
	other := newInstallFixture(t)
	other.info.Images[0].Manifest = "sha256:" + strings.Repeat("9", 64)
	other.info.Images[0].Config = "sha256:" + strings.Repeat("8", 64)
	bundle, sum := other.makeBundle(t, "amd64", "0.1.0")
	before := f.imagesNow()
	if code := f.run("install", "--yes", "--no-open", "--bundle", bundle, "--sha256", sum); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	f.assertClean(t, before)
	if !strings.Contains(f.out.String(), "The install did not finish: the bundle image fartex-api does not match the digests compiled into this release.\n") {
		t.Fatalf("no explanation:\n%s", f.out)
	}
}

func TestInstallWithABundleAndNoChecksumRefuses(t *testing.T) {
	f := newInstallFixture(t)
	bundle, _ := f.makeBundle(t, "amd64", "0.1.0")
	_ = os.Remove(filepath.Join(filepath.Dir(bundle), "SHA256SUMS"))
	if code := f.run("install", "--yes", "--no-open", "--bundle", bundle); code != 1 || !strings.Contains(f.out.String(), "SHA256SUMS") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
}

func TestInstallUsesTheBundleChecksumOfTheRelease(t *testing.T) {
	f := newInstallFixture(t)
	bundle, sum := f.makeBundle(t, "amd64", "0.1.0")
	f.app.info.Bundles = map[string]string{"amd64": sum}
	if code := f.run("install", "--yes", "--no-open", "--bundle", bundle); code != 0 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
}

func slicesContains(names []string, prefix string) bool {
	for _, n := range names {
		if strings.HasPrefix(n, prefix) {
			return true
		}
	}
	return false
}

// Docker before 29 cannot find a loaded image by digest, so a bundle install
// names the third-party images by their tag, and the kit file says the tag. The
// bundle checksum and the image ID check take the place of the digest pin.
func TestBundleInstallNamesThirdPartyImagesByTagAndDropsTheirDigestPins(t *testing.T) {
	f := newInstallFixture(t)
	bundle, sum := f.makeBundle(t, "amd64", "0.1.0")
	f.engine.registryUp = false
	f.app.probeHost = func(context.Context, string) (bool, time.Time) { return false, time.Time{} }
	if code := f.run("install", "--yes", "--no-open", "--bundle", bundle, "--sha256", sum); code != 0 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if _, ok := f.engine.images["postgres:17.12"]; !ok {
		t.Fatalf("the database image has no tag: %v", f.engine.images)
	}
	kitText, _ := os.ReadFile(filepath.Join(f.home, "kit.yaml"))
	for _, line := range strings.Split(string(kitText), "\n") {
		if strings.Contains(line, "image:") && strings.Contains(line, "@sha256:") {
			t.Errorf("a digest pin is left in a bundle install: %s", line)
		}
	}
	state, _ := os.ReadFile(filepath.Join(f.home, "state.json"))
	if !strings.Contains(string(state), `"localImages": true`) {
		t.Fatalf("the state does not say that the images are local:\n%s", state)
	}
	// A later start keeps the local names.
	if code := f.run("down"); code != 0 {
		t.Fatalf("down returned %d", code)
	}
	if code := f.run("up", "--no-open"); code != 0 {
		t.Fatalf("up returned %d:\n%s", code, f.out)
	}
	kitText, _ = os.ReadFile(filepath.Join(f.home, "kit.yaml"))
	if strings.Contains(string(kitText), "postgres:17.12@sha256") {
		t.Fatal("up put the digest pins back")
	}
}

func TestBundleThirdPartyImageThatIsNotTheOneInTheManifestIsRefused(t *testing.T) {
	f := newInstallFixture(t)
	before := f.imagesNow()
	f.badThirdParty = true
	bundle, sum := f.makeBundle(t, "amd64", "0.1.0")
	if code := f.run("install", "--yes", "--no-open", "--bundle", bundle, "--sha256", sum); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	if _, ok := f.engine.images["postgres:17.12"]; ok {
		t.Fatal("a wrong image kept the name of the database image")
	}
	f.assertClean(t, before)
}

func TestRegistryInstallKeepsTheDigestPins(t *testing.T) {
	f := newInstallFixture(t)
	if code := f.run("install", "--yes", "--no-open"); code != 0 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	kitText, _ := os.ReadFile(filepath.Join(f.home, "kit.yaml"))
	if !strings.Contains(string(kitText), "postgres:17.12@sha256:") {
		t.Fatal("a registry install lost the digest pins")
	}
}
