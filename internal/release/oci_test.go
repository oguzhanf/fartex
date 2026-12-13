package release

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeOCI(t *testing.T, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	path := filepath.Join(t.TempDir(), "image.tar")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func blob(body string) (string, string) {
	sum := sumHex([]byte(body))
	return "sha256:" + sum, "blobs/sha256/" + sum
}

func TestOCIDigestsReadsManifestAndConfigDigest(t *testing.T) {
	config := `{"architecture":"amd64"}`
	configDigest, configPath := blob(config)
	manifest := `{"schemaVersion":2,"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"` + configDigest + `"},"layers":[]}`
	manifestDigest, manifestPath := blob(manifest)
	index := `{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"` + manifestDigest + `"}]}`
	path := writeOCI(t, map[string]string{"index.json": index, manifestPath: manifest, configPath: config})
	m, c, err := OCIDigests(path)
	if err != nil || m != manifestDigest || c != configDigest {
		t.Fatalf("got %q %q %v, want %q %q", m, c, err, manifestDigest, configDigest)
	}
}

func TestOCIDigestsRefusesAnIndexOfManyManifests(t *testing.T) {
	index := `{"schemaVersion":2,"manifests":[{"digest":"sha256:` + strings.Repeat("a", 64) + `"},{"digest":"sha256:` + strings.Repeat("b", 64) + `"}]}`
	path := writeOCI(t, map[string]string{"index.json": index})
	if _, _, err := OCIDigests(path); err == nil {
		t.Fatal("an archive with two manifests must be refused")
	}
}

func TestOCIDigestsRefusesAManifestThatDoesNotMatchItsName(t *testing.T) {
	manifest := `{"config":{"digest":"sha256:` + strings.Repeat("c", 64) + `"}}`
	wrong := "sha256:" + strings.Repeat("d", 64)
	index := `{"manifests":[{"digest":"` + wrong + `"}]}`
	path := writeOCI(t, map[string]string{"index.json": index, "blobs/sha256/" + strings.Repeat("d", 64): manifest})
	if _, _, err := OCIDigests(path); err == nil {
		t.Fatal("a manifest whose bytes do not hash to its digest must be refused")
	}
}

func TestOCIDigestsRefusesAnArchiveWithoutIndex(t *testing.T) {
	path := writeOCI(t, map[string]string{"other": "x"})
	if _, _, err := OCIDigests(path); err == nil {
		t.Fatal("no index.json")
	}
}

func ociArchive(t *testing.T, layers int) (path, manifestDigest, configDigest string, layerDigests []string) {
	t.Helper()
	files := map[string]string{}
	config := `{"architecture":"amd64","os":"linux"}`
	configDigest, configPath := blob(config)
	files[configPath] = config
	var layerJSON []string
	for i := 0; i < layers; i++ {
		body := strings.Repeat("layer", i+1)
		d, p := blob(body)
		files[p] = body
		layerDigests = append(layerDigests, d)
		layerJSON = append(layerJSON, `{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","digest":"`+d+`"}`)
	}
	manifest := `{"schemaVersion":2,"config":{"digest":"` + configDigest + `"},"layers":[` + strings.Join(layerJSON, ",") + `]}`
	manifestDigest, manifestPath := blob(manifest)
	files[manifestPath] = manifest
	files["index.json"] = `{"schemaVersion":2,"manifests":[{"digest":"` + manifestDigest + `"}]}`
	files["oci-layout"] = `{"imageLayoutVersion":"1.0.0"}`
	return writeOCI(t, files), manifestDigest, configDigest, layerDigests
}

func tarEntries(t *testing.T, path string) map[string]string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	out := map[string]string{}
	tr := tar.NewReader(file)
	for {
		h, err := tr.Next()
		if err != nil {
			return out
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(tr)
		out[h.Name] = buf.String()
	}
}

// Docker before 27 cannot load a plain OCI layout. It loads an archive that has a
// manifest.json, and newer engines read the same archive by its index.json.
func TestAddDockerManifestMakesAnOCIArchiveLoadableByOlderEngines(t *testing.T) {
	src, manifestDigest, configDigest, layers := ociArchive(t, 2)
	dst := filepath.Join(t.TempDir(), "hybrid.tar")
	if err := AddDockerManifest(src, dst, "fartex-api:0.1.0"); err != nil {
		t.Fatal(err)
	}
	entries := tarEntries(t, dst)
	var list []struct {
		Config   string
		RepoTags []string
		Layers   []string
	}
	if err := json.Unmarshal([]byte(entries["manifest.json"]), &list); err != nil || len(list) != 1 {
		t.Fatalf("manifest.json: %q %v", entries["manifest.json"], err)
	}
	m := list[0]
	if m.Config != "blobs/sha256/"+strings.TrimPrefix(configDigest, "sha256:") || len(m.RepoTags) != 1 || m.RepoTags[0] != "fartex-api:0.1.0" {
		t.Fatalf("wrong entry: %+v", m)
	}
	for i, l := range layers {
		if m.Layers[i] != "blobs/sha256/"+strings.TrimPrefix(l, "sha256:") {
			t.Fatalf("layer %d: %s", i, m.Layers[i])
		}
	}
	if entries["index.json"] == "" || entries["oci-layout"] == "" {
		t.Fatal("the OCI files were dropped")
	}
	if gotM, gotC, err := OCIDigests(dst); err != nil || gotM != manifestDigest || gotC != configDigest {
		t.Fatalf("digests changed: %q %q %v", gotM, gotC, err)
	}
	// Same input, same bytes.
	dst2 := filepath.Join(t.TempDir(), "hybrid2.tar")
	if err := AddDockerManifest(src, dst2, "fartex-api:0.1.0"); err != nil {
		t.Fatal(err)
	}
	a, _ := os.ReadFile(dst)
	b, _ := os.ReadFile(dst2)
	if !bytes.Equal(a, b) {
		t.Fatal("two runs gave different bytes")
	}
}

func TestAddDockerManifestKeepsAnArchiveThatAlreadyHasOne(t *testing.T) {
	src, _, _, _ := ociArchive(t, 1)
	once := filepath.Join(t.TempDir(), "once.tar")
	twice := filepath.Join(t.TempDir(), "twice.tar")
	if err := AddDockerManifest(src, once, "first:1"); err != nil {
		t.Fatal(err)
	}
	if err := AddDockerManifest(once, twice, "second:2"); err != nil {
		t.Fatal(err)
	}
	if got := tarEntries(t, twice)["manifest.json"]; !strings.Contains(got, "first:1") || strings.Contains(got, "second:2") {
		t.Fatalf("an existing manifest.json was replaced: %s", got)
	}
}

func TestOCIPlatformDigestsPicksTheImageOfThePlatform(t *testing.T) {
	config := `{"architecture":"amd64"}`
	configDigest, configPath := blob(config)
	manifest := `{"config":{"digest":"` + configDigest + `"}}`
	manifestDigest, manifestPath := blob(manifest)
	other := `{"config":{"digest":"sha256:` + strings.Repeat("e", 64) + `"}}`
	otherDigest, otherPath := blob(other)
	index := `{"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[` +
		`{"digest":"` + otherDigest + `","platform":{"os":"linux","architecture":"arm64"}},` +
		`{"digest":"sha256:` + strings.Repeat("f", 64) + `","platform":{"os":"unknown","architecture":"unknown"}},` +
		`{"digest":"` + manifestDigest + `","platform":{"os":"linux","architecture":"amd64"}}]}`
	indexDigest, indexPath := blob(index)
	path := writeOCI(t, map[string]string{
		"index.json": `{"manifests":[{"mediaType":"application/vnd.oci.image.index.v1+json","digest":"` + indexDigest + `"}]}`,
		indexPath:    index, manifestPath: manifest, otherPath: other, configPath: config,
	})
	m, c, err := OCIPlatformDigests(path, "linux", "amd64")
	if err != nil || m != manifestDigest || c != configDigest {
		t.Fatalf("got %q %q %v", m, c, err)
	}
	if _, _, err := OCIPlatformDigests(path, "linux", "s390x"); err == nil {
		t.Fatal("a platform that is not in the archive must be refused")
	}
}

func TestArchiveImageDigestsReadsADockerFormatArchive(t *testing.T) {
	config := `{"architecture":"amd64"}`
	configDigest, _ := blob(config)
	manifest := `[{"Config":"` + strings.TrimPrefix(configDigest, "sha256:") + `.json","RepoTags":["x:1"],"Layers":[]}]`
	path := writeOCI(t, map[string]string{"manifest.json": manifest, strings.TrimPrefix(configDigest, "sha256:") + ".json": config})
	_, c, err := ArchiveImageDigests(path, "linux", "amd64")
	if err != nil || c != configDigest {
		t.Fatalf("got %q %v, want %q", c, err, configDigest)
	}
}

func TestArchiveImageDigestsPrefersTheOCIIndexAndRefusesAJunkFile(t *testing.T) {
	src, m, c, _ := ociArchive(t, 1)
	gm, gc, err := ArchiveImageDigests(src, "linux", "amd64")
	if err != nil || gm != m || gc != c {
		t.Fatalf("got %q %q %v", gm, gc, err)
	}
	junk := filepath.Join(t.TempDir(), "junk.tar")
	_ = os.WriteFile(junk, []byte("not a tar"), 0o600)
	if _, _, err := ArchiveImageDigests(junk, "linux", "amd64"); err == nil {
		t.Fatal("a file that is not an archive must be refused")
	}
}
