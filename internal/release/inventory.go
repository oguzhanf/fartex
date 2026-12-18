package release

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// Inventory schema 1 is limited to deterministic, unsigned Linux Kit fixtures.
// It cannot authorize an install, update or image import.
type Inventory struct {
	Schema    int                  `json:"schema"`
	Version   string               `json:"version"`
	Sequence  uint64               `json:"sequence"`
	Channel   string               `json:"channel"`
	Signed    bool                 `json:"signed"`
	Synthetic bool                 `json:"synthetic,omitempty"`
	Source    string               `json:"source"`
	Builder   string               `json:"builder"`
	Commands  []string             `json:"commands"`
	Toolchain string               `json:"toolchain"`
	Materials []InventoryComponent `json:"materials"`
	Platforms []InventoryPlatform  `json:"platforms"`
	Assets    []InventoryAsset     `json:"assets"`
}

type InventoryComponent struct {
	Name         string `json:"name"`
	Version      string `json:"version"`
	Digest       string `json:"digest"`
	License      string `json:"license"`
	Revision     string `json:"revision,omitempty"`
	SourceDigest string `json:"sourceDigest,omitempty"`
}

type InventoryPlatform struct {
	OS      string           `json:"os"`
	CPU     string           `json:"cpu"`
	Profile string           `json:"profile"`
	Images  []InventoryImage `json:"images"`
}

type InventoryImage struct {
	Service      string `json:"service"`
	Reference    string `json:"reference"`
	Index        string `json:"index"`
	Manifest     string `json:"manifest"`
	Config       string `json:"config"`
	IndexJSON    string `json:"indexJSON"`
	ManifestJSON string `json:"manifestJSON"`
	ConfigJSON   string `json:"configJSON"`
}

type InventoryAsset struct {
	Role       string               `json:"role"`
	Name       string               `json:"name"`
	OS         string               `json:"os"`
	CPU        string               `json:"cpu"`
	Profile    string               `json:"profile"`
	Digest     string               `json:"digest"`
	Size       int64                `json:"size"`
	SBOM       string               `json:"sbom,omitempty"`
	Provenance string               `json:"provenance,omitempty"`
	Components []InventoryComponent `json:"components,omitempty"`
	Subjects   []string             `json:"subjects,omitempty"`
}

const inventoryByteLimit = 8 << 20

// DecodeInventory accepts the canonical release.json emitted by the fixture
// builder. Re-encoding also excludes duplicates, case aliases, omitted fields,
// null scalars and unknown fields at every depth.
func DecodeInventory(r io.Reader) (Inventory, error) {
	data, err := io.ReadAll(io.LimitReader(r, inventoryByteLimit+1))
	if err != nil {
		return Inventory{}, err
	}
	if len(data) > inventoryByteLimit {
		return Inventory{}, errors.New("release.json exceeds 8 MiB")
	}
	var inv Inventory
	if err := json.Unmarshal(data, &inv); err != nil {
		return Inventory{}, err
	}
	if !bytes.Equal(data, fixtureJSON(inv)) {
		return Inventory{}, errors.New("noncanonical release.json")
	}
	return inv, nil
}

// Only concrete fixture structs and string-keyed maps of JSON primitives are
// encoded, so there are no unsupported values or cyclic references.
func fixtureJSON(value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return append(data, '\n')
}

func fixtureDigest(data []byte) string { return "sha256:" + sumHex(data) }

// NewFixtureInventory emits synthetic bytes only. Keep incomplete materials
// visible in diagnostic output so validation can report the entire licence gap.
func NewFixtureInventory(cpus []string, meta Inventory) (Inventory, map[string][]byte) {
	meta.Assets = nil
	meta.Platforms = nil
	files := make(map[string][]byte)
	var descriptors []map[string]any
	for _, cpu := range cpus {
		platform := map[string]string{"os": "linux", "architecture": cpu}
		config := fixtureJSON(platform)
		manifest := fixtureJSON(map[string]any{
			"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
			"config": map[string]any{"digest": fixtureDigest(config), "size": len(config), "mediaType": "application/vnd.oci.image.config.v1+json"},
			"layers": []string{},
		})
		descriptors = append(descriptors, map[string]any{
			"platform": platform, "digest": fixtureDigest(manifest), "size": len(manifest), "mediaType": "application/vnd.oci.image.manifest.v1+json",
		})
		image := InventoryImage{Service: "api", Manifest: fixtureDigest(manifest), Config: fixtureDigest(config), ConfigJSON: string(config), ManifestJSON: string(manifest)}
		meta.Platforms = append(meta.Platforms, InventoryPlatform{OS: "linux", CPU: cpu, Profile: "kit", Images: []InventoryImage{image}})
	}
	index := fixtureJSON(map[string]any{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json", "manifests": descriptors})
	for _, platform := range meta.Platforms {
		image := &platform.Images[0]
		image.IndexJSON = string(index)
		image.Index = fixtureDigest(index)
		image.Reference = "fixture.invalid/fartex-api@" + image.Index
		for _, role := range []string{"launcher", "image", "bundle"} {
			name := "fartex-" + role + "-" + meta.Version + "-linux-" + platform.CPU + "-kit"
			data := []byte("unsigned fixture " + name + "\n")
			if role == "image" {
				data = []byte(image.ManifestJSON)
			}
			asset := func(role, name string, data []byte) InventoryAsset {
				files[name] = data
				return InventoryAsset{Role: role, Name: name, OS: platform.OS, CPU: platform.CPU, Profile: platform.Profile, Digest: fixtureDigest(data), Size: int64(len(data))}
			}
			payload := asset(role, name, data)
			subjects := []string{payload.Digest}
			sbom := asset("sbom", name+".sbom.json", fixtureJSON(map[string]any{
				"subjects": subjects, "components": meta.Materials,
			}))
			sbom.Components, sbom.Subjects = meta.Materials, subjects
			provenance := asset("provenance", name+".provenance.json", fixtureJSON(map[string]any{
				"subjects": subjects, "source": meta.Source, "builder": meta.Builder, "commands": meta.Commands,
				"toolchain": meta.Toolchain, "materials": meta.Materials, "image": image,
			}))
			provenance.Subjects = subjects
			payload.SBOM, payload.Provenance = sbom.Digest, provenance.Digest
			meta.Assets = append(meta.Assets, payload, sbom, provenance)
		}
	}
	files["release.json"] = fixtureJSON(meta)
	return meta, files
}

var fixtureVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+-fixture$`)

// RegisteredMaterial freezes the S4 rows understood by schema 1. Generation
// additionally checks the staged register. A changed or unfamiliar component
// must be reviewed before its declared SPDX identifier can be accepted.
func RegisteredMaterial(name, version string) string {
	switch [2]string{name, version} {
	case [2]string{"github.com/parquet-go/parquet-go", "v0.33.1"}:
		return "Apache-2.0"
	case [2]string{"go.yaml.in/yaml/v4", "v4.0.0-rc.2"}:
		return "Apache-2.0 AND MIT"
	case [2]string{"golang.org/x/crypto", "v0.56.0"}, [2]string{"golang.org/x/sys", "v0.48.0"}, [2]string{"github.com/google/uuid", "v1.6.0"}, [2]string{"YARA-X", "1.25.0"}:
		return "BSD-3-Clause"
	case [2]string{"aead.dev/minisign", "v0.4.0"},
		[2]string{"github.com/anthropics/anthropic-sdk-go", "v1.84.0"},
		[2]string{"node", "22.16.0-bookworm-slim"},
		[2]string{"github.com/duckdb/duckdb-go/v2", "v2.20001.0"},
		[2]string{"github.com/duckdb/duckdb-go-bindings", "v0.20001.0"},
		[2]string{"github.com/go-viper/mapstructure/v2", "v2.5.0"},
		[2]string{"DuckDB", "2.0.1"}:
		return "MIT"
	case [2]string{"Chainsaw", "2.18.1"}:
		return "GPL-3.0-only"
	case [2]string{"Velociraptor", "0.77.4"}:
		return "AGPL-3.0-only"
	// S4 M8 module rows classified clear. Owner decisions remain unresolved.
	case [2]string{"github.com/andybalholm/brotli", "v1.3.0"}:
		return "MIT AND BSD-3-Clause"
	case [2]string{"github.com/bahlo/generic-list-go", "v0.2.0"},
		[2]string{"golang.org/x/sync", "v0.22.0"},
		[2]string{"golang.org/x/text", "v0.41.0"},
		[2]string{"google.golang.org/protobuf", "v1.36.12"}:
		return "BSD-3-Clause"
	case [2]string{"github.com/buger/jsonparser", "v1.1.2"},
		[2]string{"github.com/cespare/xxhash/v2", "v2.3.0"},
		[2]string{"github.com/invopop/jsonschema", "v0.14.0"},
		[2]string{"github.com/jackc/pgpassfile", "v1.0.0"},
		[2]string{"github.com/jackc/pgservicefile", "v0.0.0-20240606120523-5a60cdf6a761"},
		[2]string{"github.com/jackc/pgx/v5", "v5.9.2"},
		[2]string{"github.com/jackc/puddle/v2", "v2.2.2"},
		[2]string{"github.com/parquet-go/jsonlite", "v1.5.7"},
		[2]string{"github.com/standard-webhooks/standard-webhooks/libraries", "v0.0.1"},
		[2]string{"github.com/tidwall/gjson", "v1.18.0"},
		[2]string{"github.com/tidwall/match", "v1.1.1"},
		[2]string{"github.com/tidwall/pretty", "v1.2.1"},
		[2]string{"github.com/tidwall/sjson", "v1.2.5"}:
		return "MIT"
	case [2]string{"github.com/go-logr/logr", "v1.4.4"},
		[2]string{"github.com/go-logr/stdr", "v1.2.2"},
		[2]string{"github.com/parquet-go/bitpack", "v1.1.1"},
		[2]string{"github.com/pb33f/ordered-map/v2", "v2.3.1"},
		[2]string{"go.opentelemetry.io/auto/sdk", "v1.2.1"}:
		return "Apache-2.0"
	case [2]string{"github.com/klauspost/compress", "v1.20.5"}:
		return "BSD-3-Clause AND Apache-2.0 AND MIT"
	case [2]string{"github.com/pierrec/lz4/v4", "v4.1.35"}:
		return "BSD-3-Clause AND BSD-2-Clause"
	case [2]string{"github.com/twpayne/go-geom", "v1.6.1"}:
		return "BSD-2-Clause"
	}
	return ""
}

var fixtureRevision = regexp.MustCompile(`^[0-9a-f]{40}$`)

func validMaterialPin(m InventoryComponent) bool {
	switch m.Name {
	case "node":
		return m.Digest == "sha256:048ed02c5fd52e86fda6fbd2f6a76cf0d4492fd6c6fee9e2c463ed5108da0e34" && m.Revision == "" && m.SourceDigest == ""
	case "DuckDB", "YARA-X":
		return digestPattern.MatchString(m.Digest) && fixtureRevision.MatchString(m.Revision) && m.SourceDigest == ""
	case "Velociraptor":
		return digestPattern.MatchString(m.Digest) && m.Revision == "f48c1eb" && m.SourceDigest == ""
	case "Chainsaw":
		return digestPattern.MatchString(m.Digest) && digestPattern.MatchString(m.SourceDigest) && m.Revision == ""
	}
	h, ok := strings.CutPrefix(m.Digest, "h1:")
	raw, err := base64.StdEncoding.Strict().DecodeString(h)
	return ok && err == nil && len(raw) == 32 && base64.StdEncoding.EncodeToString(raw) == h && m.SourceDigest == "" && m.Revision == ""
}

func validateFixtureMetadata(inv Inventory) error {
	// S4 lookups happen at generation time. An unresolved mapping must remain
	// visible even when some of the same materials also lack immutable pins.
	var missing []string
	for _, m := range inv.Materials {
		if m.License == "" || m.License != RegisteredMaterial(m.Name, m.Version) {
			missing = append(missing, m.Name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("unlicensed dependencies: %s", strings.Join(slices.Compact(missing), ", "))
	}
	if inv.Schema != 1 || inv.Channel != "fixture" || inv.Signed || inv.Sequence == 0 || !fixtureVersion.MatchString(inv.Version) {
		return errors.New("expected an unsigned, versioned fixture")
	}
	if !digestPattern.MatchString(inv.Source) || !digestPattern.MatchString(inv.Builder) || strings.TrimSpace(inv.Toolchain) == "" || len(inv.Commands) == 0 || len(inv.Materials) == 0 {
		return errors.New("incomplete source, builder, toolchain or materials")
	}
	for _, command := range inv.Commands {
		if strings.TrimSpace(command) == "" {
			return errors.New("empty build command")
		}
	}
	seen := make(map[string]bool)
	for _, m := range inv.Materials {
		if seen[m.Name] || !validMaterialPin(m) {
			return fmt.Errorf("duplicate or unpinned material %q", m.Name)
		}
		seen[m.Name] = true
	}
	// Schema 1 has an independent material list only for the single-module
	// control. Full output remains diagnostic until it has its own manifest.
	if !inv.Synthetic {
		return errors.New("full inventory requires an independent material manifest")
	}
	control := InventoryComponent{
		Name: "github.com/parquet-go/parquet-go", Version: "v0.33.1",
		Digest: "h1:W6odBU4/XiW287/md5oOWxmxsESH66p07HA65rooj9c=", License: "Apache-2.0",
	}
	if len(inv.Materials) != 1 || inv.Materials[0] != control {
		return errors.New("expected the pinned parquet-go synthetic control only")
	}
	return nil
}

// ValidateInventory reconstructs the closed fixture contract from metadata
// and CPU rows. No declared asset, image descriptor or sidecar supplies its own
// expected value. Sums must come from hashing the actual files independently.
func ValidateInventory(inv Inventory, sums map[string]string) error {
	raw := fixtureJSON(inv)
	if len(raw) > inventoryByteLimit {
		return errors.New("release.json exceeds 8 MiB")
	}
	if err := validateFixtureMetadata(inv); err != nil {
		return err
	}
	var cpus []string
	for _, p := range inv.Platforms {
		if (p.CPU != "amd64" && p.CPU != "arm64") || slices.Contains(cpus, p.CPU) || p.OS != "linux" || p.Profile != "kit" || len(p.Images) != 1 {
			return errors.New("duplicate or unsupported fixture platform")
		}
		cpus = append(cpus, p.CPU)
	}
	if !slices.Contains(cpus, "amd64") {
		return errors.New("missing amd64 fixture")
	}
	want, files := NewFixtureInventory(cpus, inv)
	for n, p := range inv.Platforms {
		got, expected := p.Images[0], want.Platforms[n].Images[0]
		if got.Reference != expected.Reference || got.Service != expected.Service {
			return fmt.Errorf("invalid image reference for %s", p.CPU)
		}
		if got.Index != expected.Index || got.IndexJSON != expected.IndexJSON {
			return fmt.Errorf("invalid OCI index for %s", p.CPU)
		}
		if got.Manifest != expected.Manifest || got.ManifestJSON != expected.ManifestJSON {
			return fmt.Errorf("invalid manifest for %s", p.CPU)
		}
		if got.Config != expected.Config || got.ConfigJSON != expected.ConfigJSON {
			return fmt.Errorf("invalid config for %s", p.CPU)
		}
	}
	if len(inv.Assets) != len(want.Assets) || len(sums) != len(files) {
		return errors.New("fixture asset or checksum count mismatch")
	}
	for n, a := range inv.Assets {
		expected := want.Assets[n]
		if !bytes.Equal(fixtureJSON(a), fixtureJSON(expected)) {
			return fmt.Errorf("invalid asset or attestation for %s", expected.Name)
		}
		if sums[a.Name] != sumHex(files[a.Name]) {
			return fmt.Errorf("checksum mismatch for %s", a.Name)
		}
	}
	if sums["release.json"] != sumHex(raw) {
		return errors.New("release.json checksum mismatch")
	}
	return nil
}
