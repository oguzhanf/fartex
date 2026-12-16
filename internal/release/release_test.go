package release

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	m1 = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	c1 = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

func TestParseInfoAcceptsACompleteRelease(t *testing.T) {
	images := "api=" + m1 + "/" + c1 + ",collector=" + m1 + "/" + c1 + ",detect=" + m1 + "/" + c1 + ",gateway=" + m1 + "/" + c1 + ",agents=" + m1 + "/" + c1 + ",connectors=" + m1 + "/" + c1
	info, err := ParseInfo("0.1.0", "ghcr.io/oguzhanf", images, "amd64="+strings.Repeat("a", 64)+",arm64="+strings.Repeat("b", 64))
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasDigests() || info.Ref("api") != "ghcr.io/oguzhanf/fartex-api@"+m1 {
		t.Fatalf("unexpected info %+v ref %q", info, info.Ref("api"))
	}
	if info.Bundles["arm64"] != strings.Repeat("b", 64) {
		t.Fatal("bundle checksum not parsed")
	}
}

func TestParseInfoWithoutDigestsIsADevBuild(t *testing.T) {
	info, err := ParseInfo("dev", "", "", "")
	if err != nil || info.HasDigests() {
		t.Fatalf("a build without digests must parse as a dev build: %v", err)
	}
}

func TestParseInfoAnalysisImages(t *testing.T) {
	image := "=" + m1 + "/" + c1
	base := "api" + image + ",collector" + image + ",detect" + image + ",gateway" + image + ",agents" + image + ",connectors" + image
	analysis := ",analysis" + image + ",lake-query" + image + ",yara" + image
	info, err := ParseInfo("0.1.0", "ghcr.io/oguzhanf", base+analysis, "")
	if err != nil || !info.HasDigests() || info.Ref("lake-query") != "ghcr.io/oguzhanf/fartex-lake-query@"+m1 {
		t.Fatalf("analysis release is not usable: %v", err)
	}
	for _, invalid := range []string{
		base + ",analysis" + image,
		base + ",api" + image,
		strings.Replace(base, "gateway"+image, "analysis"+image, 1),
	} {
		if _, err := ParseInfo("0.1.0", "ghcr.io/oguzhanf", invalid, ""); err == nil {
			t.Error("accepted a partial fleet or duplicate image")
		}
	}
}

func TestParseInfoRefusesBadValues(t *testing.T) {
	for name, images := range map[string]string{
		"short digest":  "api=sha256:abc/" + c1,
		"missing slash": "api=" + m1,
		"unknown":       "evil=" + m1 + "/" + c1,
		"upper":         "api=sha256:" + strings.Repeat("A", 64) + "/" + c1,
		"partial set":   "api=" + m1 + "/" + c1,
	} {
		if _, err := ParseInfo("0.1.0", "ghcr.io/oguzhanf", images, ""); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := ParseInfo("0.1.0", "ghcr.io/x y", "", ""); err == nil {
		t.Error("registry with a space accepted")
	}
	if _, err := ParseInfo("0.1.0", "ghcr.io/x@evil", "", ""); err == nil {
		t.Error("registry with @ accepted")
	}
}

func TestParseSumsIsStrict(t *testing.T) {
	good := strings.Repeat("a", 64)
	sums, err := ParseSums(good + "  fartex-linux-amd64\n" + strings.ToUpper(good) + " *fartex-windows-amd64.exe\n")
	if err != nil || sums["fartex-linux-amd64"] != good || sums["fartex-windows-amd64.exe"] != good {
		t.Fatalf("good sums rejected: %v %v", sums, err)
	}
	for name, text := range map[string]string{
		"path":      good + "  ./fartex\n",
		"duplicate": good + "  a\n" + good + "  a\n",
		"short":     "abc  a\n",
		"extra":     good + "  a b\n",
		"empty":     "",
	} {
		if _, err := ParseSums(text); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestFileSHA256(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := FileSHA256(path)
	if err != nil || got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("got %q %v", got, err)
	}
}

func TestInstallerAndLauncherPlaceholderKeysMustHoldOneValue(t *testing.T) {
	t.Skip("awaiting owner: signature format")
	for script, assignment := range map[string]string{
		"install.sh":  "public_key=" + PlaceholderKey,
		"install.ps1": "$publicKey = '" + PlaceholderKey + "'",
	} {
		src, err := os.ReadFile(filepath.Join("..", "..", "scripts", script))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains("\n"+strings.ReplaceAll(string(src), "\r\n", "\n"), "\n"+assignment+"\n") {
			t.Errorf("%s must carry the same public key as the launcher", script)
		}
	}
}

func TestVerifySignatureRefusesThePlaceholderKey(t *testing.T) {
	ok, err := VerifySignature(nil, "SHA256SUMS", "SHA256SUMS.minisig", PlaceholderKey, nil)
	if ok || err == nil || !strings.Contains(err.Error(), "placeholder") {
		t.Fatalf("a placeholder key must never verify: %v %v", ok, err)
	}
}
