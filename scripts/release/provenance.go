// Command provenance emits unsigned M8 fixture data only. The snapshot is the
// staged input set listed below, not a claim about a Git commit or a real build.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/oguzhanf/fartex/internal/release"
)

const register = "docs/decisions/S4-licence-register.md"
const offer = "deploy/collector/licenses/SOURCE-OFFER.txt"

func main() {
	log.SetFlags(0)
	if len(os.Args) != 2 && !(len(os.Args) == 3 && os.Args[2] == "--synthetic") {
		log.Fatal("expected OUT [--synthetic]")
	}
	if err := generate(os.Args[1], len(os.Args) == 3); err != nil {
		log.Fatal(err)
	}
}

func generate(out string, synthetic bool) error {
	paths := []string{"go.mod", "go.sum", register, offer, "scripts/release/build.sh", "scripts/release/provenance.sh",
		"scripts/release/provenance.go", "scripts/test/m8/release-fixtures.sh",
		"internal/release/release.go", "internal/release/inventory.go", "internal/release/bundle.go", "internal/release/oci.go"}
	services := []string{"agents", "analysis", "api", "collector", "connectors", "detect", "gateway", "lake-query", "launcher", "yara"}
	for _, s := range services {
		paths = append(paths, "build/"+s+".Dockerfile")
	}
	files := map[string]string{}
	snapshot := sha256.New()
	slices.Sort(paths)
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[path] = string(b)
		fmt.Fprintf(snapshot, "%x  %s\n", sha256.Sum256(b), path)
	}
	modules, err := goModules(files)
	if err != nil {
		return err
	}
	meta := release.Inventory{
		Schema: 1, Version: "1.0.0-fixture", Sequence: 1, Channel: "fixture", Signed: false, Synthetic: synthetic,
		Source:    fmt.Sprintf("sha256:%x", snapshot.Sum(nil)),
		Toolchain: runtime.Version() + " " + runtime.GOOS + "/" + runtime.GOARCH,
		Commands:  []string{"bash scripts/release/provenance.sh OUT", "go mod edit -json"},
	}
	var gaps []error
	for _, m := range modules {
		if !synthetic || m.Name == "github.com/parquet-go/parquet-go" {
			meta.Materials = append(meta.Materials, m)
		}
	}
	if synthetic {
		meta.Commands[0] += " --synthetic"
		if len(meta.Materials) != 1 {
			return errors.New("synthetic fixture requires parquet-go")
		}
	}
	bases := map[string]bool{}
	for _, s := range services {
		recipe := files["build/"+s+".Dockerfile"]
		stages := map[string]bool{"scratch": true}
		for _, line := range strings.Split(recipe, "\n") {
			f := strings.Fields(line)
			if len(f) < 2 || !strings.EqualFold(f[0], "FROM") {
				continue
			}
			f = f[1:]
			if strings.HasPrefix(f[0], "--platform=") {
				f = f[1:]
			}
			if len(f) == 0 {
				return fmt.Errorf("invalid FROM in %s", s)
			}
			ref := f[0]
			if len(f) == 3 && strings.EqualFold(f[1], "AS") {
				stages[f[2]] = true
			}
			if stages[ref] {
				continue
			}
			if ref == "${VELOCIRAPTOR_IMAGE}" {
				ref = pin(recipe, "(?m)^ARG VELOCIRAPTOR_IMAGE=([^\\s]+)")
			}
			if bases[ref] {
				continue
			}
			bases[ref] = true
			tag, digest, _ := strings.Cut(ref, "@")
			name, version, _ := strings.Cut(tag, ":")
			if name == "golang" {
				if !strings.HasPrefix(version, strings.TrimPrefix(runtime.Version(), "go")+"-") {
					return errors.New("builder Go version differs from Dockerfile")
				}
				meta.Builder = digest
			}
			if synthetic {
				continue
			}
			if !regexp.MustCompile("^sha256:[a-f0-9]{64}$").MatchString(digest) {
				gaps = append(gaps, fmt.Errorf("unpinned base %s in build/%s.Dockerfile", tag, s))
			}
			var revision string
			if name == "ghcr.io/velocidex/velociraptor-server" {
				name = "Velociraptor"
				if !strings.Contains(files[offer], tag+"\n  (index digest "+digest+")") {
					return errors.New("Velociraptor image and source offer disagree")
				}
				revision = pin(files[offer], "Upstream version: "+regexp.QuoteMeta(version)+", commit ([a-f0-9]{7,40}),")
			}
			meta.Materials = append(meta.Materials, release.InventoryComponent{Name: name, Version: version, Revision: revision, Digest: digest, License: imageLicense(files[register], name, version, digest)})
		}
	}
	if !synthetic {
		duck, yara, detect := files["build/lake-query.Dockerfile"], files["build/yara.Dockerfile"], files["build/detect.Dockerfile"]
		native := []release.InventoryComponent{
			{Name: "DuckDB", Version: pin(duck, "-DDUCKDB_EXPLICIT_VERSION=v([0-9.]+)"), Digest: "sha256:" + pin(duck, "([a-f0-9]{64})\\s+\\\\\\s+/native/duckdb\\.tar\\.gz")},
			{Name: "YARA-X", Version: pin(yara, "yara-x/tar.gz/refs/tags/v([0-9.]+)"), Digest: "sha256:" + pin(yara, "([a-f0-9]{64}) /native/yara-x\\.tar\\.gz")},
			{Name: "Chainsaw", Version: pin(detect, "(?m)^ARG CHAINSAW_VERSION=([0-9.]+)"), Digest: "sha256:" + pin(detect, "(?m)^ARG CHAINSAW_SHA256=([a-f0-9]{64})")},
		}
		for _, c := range native {
			switch c.Name {
			case "DuckDB":
				c.Revision = pin(duck, "commit=([a-f0-9]{40});")
				if !strings.Contains(files[register], "| DuckDB | `v"+c.Version+"`, commit `"+c.Revision+"`") {
					gaps = append(gaps, errors.New("DuckDB commit not confirmed by S4"))
				}
			case "YARA-X":
				c.Revision = pin(files[register], "YARA-X isolated scanner \\| `v"+regexp.QuoteMeta(c.Version)+"`, commit `([a-f0-9]{40})`")
			case "Chainsaw":
				c.SourceDigest = "sha256:" + pin(detect, "(?m)^ARG CHAINSAW_SOURCE_SHA256=([a-f0-9]{64})")
				if !strings.Contains(files["build/analysis.Dockerfile"], "ARG CHAINSAW_SHA256="+strings.TrimPrefix(c.Digest, "sha256:")) {
					gaps = append(gaps, errors.New("Chainsaw binary pins differ between detect and analysis"))
				}
			}
			c.License = componentLicense(files[register], c.Name, c.Version)
			meta.Materials = append(meta.Materials, c)
		}
	}
	for i, m := range meta.Materials {
		if m.License != release.RegisteredMaterial(m.Name, m.Version) {
			meta.Materials[i].License = ""
		}
	}
	_, payloads := release.NewFixtureInventory([]string{"amd64"}, meta)
	if err := os.Mkdir(out, 0700); err != nil {
		return err
	}
	var checksums strings.Builder
	for _, name := range slices.Sorted(maps.Keys(payloads)) {
		if filepath.Base(name) != name {
			return errors.New("invalid fixture filename")
		}
		b := payloads[name]
		if err := os.WriteFile(filepath.Join(out, name), b, 0600); err != nil {
			return err
		}
		fmt.Fprintf(&checksums, "%x  %s\n", sha256.Sum256(b), name)
	}
	if err := os.WriteFile(filepath.Join(out, "SHA256SUMS"), []byte(checksums.String()), 0600); err != nil {
		return err
	}
	sums, err := release.ParseSums(checksums.String())
	if err != nil {
		return err
	}
	inv, err := release.DecodeInventory(bytes.NewReader(payloads["release.json"]))
	if err != nil {
		return err
	}
	result := errors.Join(append(gaps, release.ValidateInventory(inv, sums))...)
	fmt.Printf("unsigned fixture, provisional, awaiting owner, synthetic=%t, snapshot=%s, release.json sha256:%x\n", synthetic, meta.Source, sha256.Sum256(payloads["release.json"]))
	return result
}

func pin(text, pattern string) string {
	found := regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1)
	if len(found) != 1 {
		log.Fatalf("missing or ambiguous Dockerfile pin for %s", pattern)
	}
	return found[0][1]
}

// Ask the local toolchain for declared requirements only. This does not
// resolve a module graph, fetch archives or include unrelated go.sum history.
func goModules(files map[string]string) ([]release.InventoryComponent, error) {
	raw, err := exec.Command("go", "mod", "edit", "-json").Output()
	if err != nil {
		return nil, fmt.Errorf("go mod edit: %w", err)
	}
	var mod struct {
		Require          []struct{ Path, Version string }
		Replace, Exclude []json.RawMessage
	}
	if err := json.Unmarshal(raw, &mod); err != nil {
		return nil, err
	}
	if len(mod.Require) == 0 || len(mod.Replace)+len(mod.Exclude) > 0 {
		return nil, errors.New("expected a nonempty module list without replacements or exclusions")
	}
	sums := map[string]string{}
	for _, line := range strings.Split(files["go.sum"], "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 3 {
			return nil, errors.New("invalid go.sum record")
		}
		key := f[0] + " " + f[1]
		if _, dup := sums[key]; dup {
			return nil, fmt.Errorf("duplicate checksum for %s", key)
		}
		sums[key] = f[2]
	}
	var modules []release.InventoryComponent
	for _, m := range mod.Require {
		key := m.Path + " " + m.Version
		if sums[key] == "" {
			return nil, fmt.Errorf("missing module checksum for %s", key)
		}
		modules = append(modules, release.InventoryComponent{Name: m.Path, Version: m.Version, Digest: sums[key], License: moduleLicense(files[register], m.Path, m.Version)})
	}
	return modules, nil
}

// A classified S4 row takes precedence over earlier prose, including when it
// withholds clearance. An ambiguous match is never a grant. The image table
// binds its review to the Dockerfile digest as well as the tag.
func classifiedLicense(s4, name, version, digest string, image bool) (string, bool) {
	columns, classification := 9, 7
	if image {
		columns, classification = 8, 6
	}
	var license string
	for _, row := range strings.Split(s4, "\n") {
		cells := strings.Split(row, "|")
		if len(cells) != columns+2 || strings.TrimSpace(cells[1]) != "`"+name+"`" || strings.TrimSpace(cells[2]) != "`"+version+"`" {
			continue
		}
		if license != "" || strings.TrimSpace(cells[classification]) != "clear" {
			return "", true
		}
		if image && strings.TrimSpace(cells[4]) != "`"+digest+"`" {
			return "", true
		}
		license = strings.Trim(strings.TrimSpace(cells[3]), "`")
		if license == "" {
			return "", true
		}
	}
	return license, license != ""
}

func imageLicense(s4, name, version, digest string) string {
	if license, found := classifiedLicense(s4, name, version, digest, true); found {
		return license
	}
	return componentLicense(s4, name, version)
}

// Only recognize explicit, version-matched grants in S4. A link to a
// repository or a different release is insufficient. Unrecognized prose
// remains an open finding rather than inferring terms from a related module.
func moduleLicense(s4, name, version string) string {
	if license, found := classifiedLicense(s4, name, version, "", false); found {
		return license
	}
	for _, row := range strings.Split(s4, "\n") {
		cells := strings.Split(row, "|")
		if len(cells) != 5 {
			continue
		}
		pin, terms := cells[2], strings.TrimSpace(cells[3])
		if !strings.HasPrefix(terms, "**Yes") {
			continue
		}
		if name == "github.com/anthropics/anthropic-sdk-go" && strings.Contains(pin, "Existing Anthropic SDK "+version+" ") && strings.Contains(terms, "legacy SDK MIT notice") {
			return "MIT"
		}
		if !strings.Contains(pin, "`"+name+" "+version+"`") &&
			!(name == "github.com/parquet-go/parquet-go" && strings.TrimSpace(cells[1]) == "`parquet-go/parquet-go`" && strings.Contains(pin, "`"+version+"`")) {
			continue
		}
		_, grant, ok := strings.Cut(terms[2:], "** ")
		if !ok {
			continue
		}
		grant = strings.ReplaceAll(grant, "`", "")
		switch {
		case strings.HasPrefix(grant, "Apache-2.0 and MIT by file."):
			return "Apache-2.0 AND MIT"
		case strings.HasPrefix(grant, "Apache-2.0."):
			return "Apache-2.0"
		case strings.HasPrefix(grant, "MIT."):
			return "MIT"
		case strings.HasPrefix(grant, "BSD-3-Clause"):
			return "BSD-3-Clause"
		}
	}
	return ""
}

func componentLicense(s4, name, version string) string {
	if name == "DuckDB" {
		name = "DuckDB, audited archive set"
	}
	for _, row := range strings.Split(s4, "\n") {
		cells := strings.Split(row, "|")
		if len(cells) != 10 || strings.TrimSpace(cells[1]) != name || !strings.HasPrefix(strings.TrimSpace(cells[3]), "["+version+" ") {
			continue
		}
		switch strings.TrimSpace(cells[6]) {
		case "yes", "conditional":
			words := strings.Fields(cells[4])
			if len(words) > 0 {
				return strings.Trim(words[0], "`")
			}
		}
	}
	return ""
}
