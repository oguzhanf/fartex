package detect

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func dockerfile(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("../../build/detect.Dockerfile")
	if err != nil {
		t.Fatalf("the detect Dockerfile is not there: %v", err)
	}
	return string(data)
}

// argDefault reads `ARG NAME=value` from the Dockerfile.
func argDefault(t *testing.T, text, name string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^ARG ` + name + `=(\S+)\s*$`).FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("build/detect.Dockerfile has no `ARG %s=...` line", name)
	}
	return m[1]
}

func TestManifestIsComplete(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if m.Ruleset.Version != "sigma-"+m.Ruleset.Commit[:7] {
		t.Errorf("ruleset version %q is not sigma-<short commit> of %q", m.Ruleset.Version, m.Ruleset.Commit)
	}
	hash := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for name, value := range map[string]string{
		"binary archive": m.Engine.BinaryArchive.SHA256, "source archive": m.Engine.Source.ArchiveSHA256,
		"ruleset archive": m.Ruleset.Archive.SHA256, "sigma licence": m.Ruleset.SigmaLicence.SHA256, "DRL text": m.Ruleset.DRLText.SHA256,
	} {
		if !hash.MatchString(value) {
			t.Errorf("%s has no valid SHA-256: %q", name, value)
		}
	}
	for name, value := range map[string]string{
		"binary archive": m.Engine.BinaryArchive.URL, "source archive": m.Engine.Source.ArchiveURL, "ruleset archive": m.Ruleset.Archive.URL,
		"sigma licence": m.Ruleset.SigmaLicence.URL, "DRL text": m.Ruleset.DRLText.URL,
	} {
		if !strings.HasPrefix(value, "https://") {
			t.Errorf("%s URL is not https: %q", name, value)
		}
	}
}

// The Dockerfile and the manifest carry the same pins. A change in one without
// the other fails here.
func TestDockerfilePinsMatchTheManifest(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	text := dockerfile(t)
	for name, want := range map[string]string{
		"CHAINSAW_VERSION":       m.Engine.Version,
		"CHAINSAW_URL":           m.Engine.BinaryArchive.URL,
		"CHAINSAW_SHA256":        m.Engine.BinaryArchive.SHA256,
		"CHAINSAW_SOURCE_URL":    m.Engine.Source.ArchiveURL,
		"CHAINSAW_SOURCE_SHA256": m.Engine.Source.ArchiveSHA256,
		"SIGMA_COMMIT":           m.Ruleset.Commit,
		"SIGMA_URL":              m.Ruleset.Archive.URL,
		"SIGMA_SHA256":           m.Ruleset.Archive.SHA256,
		"SIGMA_LICENSE_URL":      m.Ruleset.SigmaLicence.URL,
		"SIGMA_LICENSE_SHA256":   m.Ruleset.SigmaLicence.SHA256,
		"DRL_URL":                m.Ruleset.DRLText.URL,
		"DRL_SHA256":             m.Ruleset.DRLText.SHA256,
	} {
		if got := argDefault(t, text, name); got != want {
			t.Errorf("ARG %s = %q in the Dockerfile, %q in ruleset.json", name, got, want)
		}
	}
	if !strings.Contains(m.Engine.BinaryArchive.URL, "/v"+m.Engine.Version+"/") {
		t.Errorf("the binary URL does not name version %s", m.Engine.Version)
	}
}

func TestSourceOfferNamesThePinnedSources(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	offer, err := Files.ReadFile("SOURCE-OFFER.txt")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"binary URL": m.Engine.BinaryArchive.URL, "binary hash": m.Engine.BinaryArchive.SHA256,
		"source URL": m.Engine.Source.ArchiveURL, "source hash": m.Engine.Source.ArchiveSHA256,
		"source commit": m.Engine.Source.Commit, "sigma commit": m.Ruleset.Commit, "sigma tag": m.Ruleset.Tag,
	} {
		if !strings.Contains(string(offer), want) {
			t.Errorf("SOURCE-OFFER.txt does not hold the %s %q", name, want)
		}
	}
	if !strings.Contains(string(offer), "GPL-3.0") || !strings.Contains(string(offer), "Detection Rule License") {
		t.Error("SOURCE-OFFER.txt does not name the licences")
	}
}

// Every base image of the Dockerfile is held by digest.
func TestEveryFromLineIsHeldByDigest(t *testing.T) {
	text := dockerfile(t)
	froms := regexp.MustCompile(`(?m)^FROM\s+(\S+)`).FindAllStringSubmatch(text, -1)
	if len(froms) == 0 {
		t.Fatal("no FROM lines")
	}
	stages := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?mi)^FROM\s+\S+\s+AS\s+(\S+)`).FindAllStringSubmatch(text, -1) {
		stages[m[1]] = true
	}
	for _, m := range froms {
		ref := m[1]
		if ref == "scratch" || stages[ref] {
			continue
		}
		// An ARG may hold the reference; then the ARG default must have the digest.
		if name, ok := strings.CutPrefix(strings.Trim(ref, "${}"), ""); ok && strings.HasPrefix(ref, "${") {
			ref = argDefault(t, text, name)
		}
		if !regexp.MustCompile(`@sha256:[0-9a-f]{64}$`).MatchString(ref) {
			t.Errorf("FROM %s is not held by digest", m[1])
		}
	}
}
