package release

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"strings"
	"testing"
)

func TestM8NodeBuilderPinned(t *testing.T) {
	data, err := os.ReadFile("../../build/api.Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.EqualFold(fields[0], "FROM") {
			continue
		}
		for _, ref := range fields[1:] {
			if strings.HasPrefix(ref, "node:") {
				found = true
				tag, digest, _ := strings.Cut(ref, "@")
				if !digestPattern.MatchString(digest) {
					t.Errorf("unpinned Node builder in build/api.Dockerfile: %s", ref)
					continue
				}
				m := InventoryComponent{Name: "node", Version: strings.TrimPrefix(tag, "node:"), Digest: digest, License: "MIT"}
				if RegisteredMaterial(m.Name, m.Version) != m.License || !validMaterialPin(m) {
					t.Errorf("unregistered Node builder: %s", ref)
				}
				m.Digest = "sha256:" + strings.Repeat("0", 64)
				if validMaterialPin(m) {
					t.Error("accepted substituted Node digest")
				}
			}
		}
	}
	if !found {
		t.Fatal("missing Node builder in build/api.Dockerfile")
	}
}

func m8Fixture(t *testing.T) (Inventory, map[string]string) {
	t.Helper()
	meta := Inventory{
		Schema: 1, Version: "1.2.3-fixture", Channel: "fixture", Sequence: 5, Synthetic: true,
		Source: "sha256:" + sumHex([]byte("snapshot")), Builder: "sha256:" + sumHex([]byte("builder")),
		Toolchain: "go1.26.12", Commands: []string{"generate fixture"},
		Materials: []InventoryComponent{{
			Name: "github.com/parquet-go/parquet-go", Version: "v0.33.1",
			Digest: "h1:W6odBU4/XiW287/md5oOWxmxsESH66p07HA65rooj9c=", License: "Apache-2.0",
		}},
	}
	_, files := NewFixtureInventory([]string{"amd64", "arm64"}, meta)
	sums := map[string]string{}
	for name, data := range files {
		sums[name] = sumHex(data)
	}
	inv, err := DecodeInventory(bytes.NewReader(files["release.json"]))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateInventory(inv, sums); err != nil {
		t.Fatalf("valid synthetic inventory: %v", err)
	}
	return inv, sums
}

// Rehash the candidate after every edit so a stale release.json checksum
// cannot hide a missing semantic check.
func m8Reject(t *testing.T, inv Inventory, sums map[string]string) {
	t.Helper()
	data, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	sums["release.json"] = sumHex(append(data, '\n'))
	if err := ValidateInventory(inv, sums); err == nil {
		t.Fatal("accepted invalid inventory")
	}
}

func TestM8InventorySizeLimit(t *testing.T) {
	meta, _ := m8Fixture(t)
	// Keep attestation byte counts at seven digits while sizing the command.
	meta.Commands[0] = strings.Repeat("x", 1<<20)
	_, sample := NewFixtureInventory([]string{"amd64"}, meta)
	overhead := len(sample["release.json"]) - len(meta.Commands[0])
	const limit = 8 << 20
	for _, size := range []int{limit, limit + 1} {
		meta.Commands[0] = strings.Repeat("x", size-overhead)
		inv, files := NewFixtureInventory([]string{"amd64"}, meta)
		raw := files["release.json"]
		if len(raw) != size {
			t.Fatalf("fixture size %d, want %d", len(raw), size)
		}
		sums := map[string]string{}
		for name, data := range files {
			sums[name] = sumHex(data)
		}
		if _, err := DecodeInventory(bytes.NewReader(raw)); (err == nil) != (size == limit) {
			t.Errorf("decode %d bytes: %v", len(raw), err)
		}
		if err := ValidateInventory(inv, sums); (err == nil) != (size == limit) {
			t.Errorf("validate %d bytes: %v", len(raw), err)
		}
	}
}

func TestM8InventoryRequiresExactCoverage(t *testing.T) {
	base, sums := m8Fixture(t)
	raw, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{
		"null", string(raw) + "{}", `{"unknown":1,` + string(raw[1:]),
		`{"schema":1,` + string(raw[1:]), `{"Schema":1,` + string(raw[1:]),
		strings.Replace(string(raw), `"signed":false,`, "", 1),
		strings.Replace(string(raw), `"license":`, `"extra":1,"license":`, 1),
	} {
		if _, err := DecodeInventory(strings.NewReader(input + "\n")); err == nil {
			t.Errorf("accepted malformed release.json (%.60s)", input)
		}
	}
	for _, name := range []string{"release.json", "SHA256SUMS", "SHA256SUMS.minisig"} {
		bad := maps.Clone(sums)
		bad[name] = sumHex(nil)
		if err := ValidateInventory(base, bad); err == nil {
			t.Errorf("accepted invalid checksum coverage for %s", name)
		}
	}
	delete(sums, "release.json")
	if err := ValidateInventory(base, sums); err == nil {
		t.Error("accepted missing release.json checksum")
	}
	for name, edit := range map[string]func(*Inventory){
		"signed":                     func(i *Inventory) { i.Signed = true },
		"schema":                     func(i *Inventory) { i.Schema++ },
		"sequence":                   func(i *Inventory) { i.Sequence = 0 },
		"channel":                    func(i *Inventory) { i.Channel = "stable" },
		"version":                    func(i *Inventory) { i.Version = "../1" },
		"mutable source":             func(i *Inventory) { i.Source = "main" },
		"mutable builder":            func(i *Inventory) { i.Builder = "go:latest" },
		"missing material":           func(i *Inventory) { i.Materials = nil },
		"mutable material":           func(i *Inventory) { i.Materials[0].Digest = "latest" },
		"duplicate":                  func(i *Inventory) { i.Assets = append(i.Assets, i.Assets[0]) },
		"omitted":                    func(i *Inventory) { i.Assets = i.Assets[1:] },
		"wrong size":                 func(i *Inventory) { i.Assets[0].Size++ },
		"missing components":         func(i *Inventory) { i.Assets[1].Components = nil },
		"missing SBOM subject":       func(i *Inventory) { i.Assets[1].Subjects = nil },
		"missing provenance subject": func(i *Inventory) { i.Assets[2].Subjects = nil },
		"wrong subject":              func(i *Inventory) { i.Assets[2].Subjects = []string{i.Source} },
		"swapped SBOM refs":          func(i *Inventory) { i.Assets[0].SBOM, i.Assets[3].SBOM = i.Assets[3].SBOM, i.Assets[0].SBOM },
		"swapped provenance refs": func(i *Inventory) {
			i.Assets[0].Provenance, i.Assets[3].Provenance = i.Assets[3].Provenance, i.Assets[0].Provenance
		},
	} {
		t.Run(name, func(t *testing.T) {
			inv, sums := m8Fixture(t)
			edit(&inv)
			m8Reject(t, inv, sums)
		})
	}
	for _, name := range []string{"renamed", "../escape", "x/y", `x\y`, "C:stream", "release.json", "SHA256SUMS.minisig"} {
		inv, sums := m8Fixture(t)
		a := &inv.Assets[0]
		sums[name] = sums[a.Name]
		delete(sums, a.Name)
		a.Name = name
		m8Reject(t, inv, sums)
	}
	for _, n := range []int{1, 2} {
		inv, sums := m8Fixture(t)
		a, b := &inv.Assets[n], &inv.Assets[n+3]
		a.Digest, b.Digest = b.Digest, a.Digest
		sums[a.Name], sums[b.Name] = sums[b.Name], sums[a.Name]
		if n == 1 {
			inv.Assets[0].SBOM, inv.Assets[3].SBOM = a.Digest, b.Digest
		} else {
			inv.Assets[0].Provenance, inv.Assets[3].Provenance = a.Digest, b.Digest
		}
		m8Reject(t, inv, sums)
	}
	inv, sums := m8Fixture(t)
	delete(sums, inv.Assets[0].Name)
	m8Reject(t, inv, sums)
	inv.Assets = inv.Assets[1:]
	m8Reject(t, inv, sums)
	inv, sums = m8Fixture(t)
	sums["extra"] = sumHex(nil)
	m8Reject(t, inv, sums)
	extra := inv.Assets[0]
	extra.Name = "extra"
	inv.Assets = append(inv.Assets, extra)
	sums["extra"] = strings.TrimPrefix(extra.Digest, "sha256:")
	m8Reject(t, inv, sums)
	inv, sums = m8Fixture(t)
	inv.Materials = []InventoryComponent{{Name: "no-license"}, {Name: "unreviewed", License: "NOASSERTION"}}
	if err := ValidateInventory(inv, sums); err == nil || !strings.Contains(err.Error(), "no-license") || !strings.Contains(err.Error(), "unreviewed") {
		t.Fatalf("expected all unlicensed dependency names, got %v", err)
	}
	for _, edit := range []func(*InventoryComponent){
		func(m *InventoryComponent) { m.Name, m.License = "example.org/unregistered", "MIT" },
		func(m *InventoryComponent) { m.Version = "v0.33.2" },
		func(m *InventoryComponent) { m.License = "MIT" },
		func(m *InventoryComponent) { m.Digest = base.Source },
		func(m *InventoryComponent) { m.Name, m.Version, m.Digest = "golang", "1.26.12", base.Builder },
		func(m *InventoryComponent) {
			m.Name, m.Version, m.Digest, m.License = "golang", "1.26.12-bookworm", base.Builder, "BSD-3-Clause"
		},
		func(m *InventoryComponent) {
			m.Name, m.Version, m.License = "go.opentelemetry.io/otel", "v1.47.0", "Apache-2.0 AND BSD-3-Clause"
		},
	} {
		m := base.Materials[0]
		edit(&m)
		meta := base
		meta.Materials = []InventoryComponent{m}
		candidate, files := NewFixtureInventory([]string{"amd64"}, meta)
		checksums := map[string]string{}
		for name, data := range files {
			checksums[name] = sumHex(data)
		}
		if err := ValidateInventory(candidate, checksums); err == nil || !strings.Contains(err.Error(), m.Name) {
			t.Errorf("expected named rejection for %+v, got %v", m, err)
		}
	}
}

func TestM8InventoryRequiresCompleteControl(t *testing.T) {
	for name, edit := range map[string]func(*Inventory){
		"full reduced to control": func(inv *Inventory) {
			inv.Synthetic = false
			inv.Commands = []string{"bash scripts/release/provenance.sh OUT", "go mod edit -json"}
		},
		"changed module hash": func(inv *Inventory) {
			inv.Materials[0].Digest = "h1:" + strings.Repeat("A", 43) + "="
		},
		"extra module": func(inv *Inventory) {
			extra := inv.Materials[0]
			extra.Name, extra.Version, extra.License = "github.com/google/uuid", "v1.6.0", "BSD-3-Clause"
			inv.Materials = append(inv.Materials, extra)
		},
	} {
		t.Run(name, func(t *testing.T) {
			meta, _ := m8Fixture(t)
			edit(&meta)
			inv, files := NewFixtureInventory([]string{"amd64"}, meta)
			sums := map[string]string{}
			for file, data := range files {
				sums[file] = sumHex(data)
			}
			if err := ValidateInventory(inv, sums); err == nil {
				t.Fatal("accepted self-declared material set")
			}
		})
	}
}

func TestM8InventoryRejectsArchitectureSubstitution(t *testing.T) {
	for name, edit := range map[string]func(*InventoryImage, *InventoryImage){
		"mutable tag":    func(a, b *InventoryImage) { a.Reference = "fixture.invalid/fartex-api:latest" },
		"index":          func(a, b *InventoryImage) { a.Index = b.Manifest },
		"manifest":       func(a, b *InventoryImage) { a.Manifest = b.Manifest },
		"config":         func(a, b *InventoryImage) { a.Config = b.Config },
		"config bytes":   func(a, b *InventoryImage) { a.ConfigJSON = b.ConfigJSON },
		"manifest bytes": func(a, b *InventoryImage) { a.ManifestJSON = b.ManifestJSON },
		"index bytes":    func(a, b *InventoryImage) { a.IndexJSON += " " },
		"whole graph":    func(a, b *InventoryImage) { *a, *b = *b, *a },
	} {
		t.Run(name, func(t *testing.T) {
			inv, sums := m8Fixture(t)
			edit(&inv.Platforms[0].Images[0], &inv.Platforms[1].Images[0])
			m8Reject(t, inv, sums)
		})
	}
	inv, sums := m8Fixture(t)
	inv.Platforms[0].CPU = "arm64"
	m8Reject(t, inv, sums)
	inv, sums = m8Fixture(t)
	inv.Platforms[0].Images = nil
	m8Reject(t, inv, sums)
}
