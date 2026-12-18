package m9

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/release"
	"github.com/oguzhanf/fartex/internal/release/releasetest"
)

func TestM9ReleaseGateRequiresEveryExitAndArtifact(t *testing.T) {
	c, records, key := gateSample(t)
	check := func(t *testing.T, c Candidate, records []Receipt, issues ...string) {
		t.Helper()
		got, err := EvaluateRelease(c, records)
		want := append(ownerGaps(), issues...)
		if err != nil || got.Ready || !slices.Equal(got.Blockers, want) || got.Summary == [32]byte{} {
			t.Fatalf("got %+v, %v, want blocked by %v", got, err, want)
		}
	}
	check(t, c, records)
	first, _ := EvaluateRelease(c, records)
	for i, r := range records {
		t.Run("missing-"+r.Gate, func(t *testing.T) {
			check(t, c, slices.Delete(slices.Clone(records), i, i+1), "missing "+r.Gate)
		})
	}
	for _, tc := range []struct {
		name, gate string
		edit       func(*Receipt)
	}{
		{"failed safety", "safety", func(r *Receipt) { r.Status = "fail" }},
		{"open finding", "review-closure", func(r *Receipt) { r.OpenFindings = 1 }},
		{"omitted closure", "review-closure", func(r *Receipt) { r.Closed = false }},
		{"not applicable", "M1b", func(r *Receipt) { r.Status = "not_applicable" }},
		{"not run", "M8", func(r *Receipt) { r.Status = "not_run" }},
		{"future", "M2", func(r *Receipt) { r.Issued = c.Request.Now.Add(time.Second) }},
		{"undated", "M3", func(r *Receipt) { r.Issued = time.Time{} }},
		{"expired", "M0", func(r *Receipt) { r.Expires = c.Request.Now }},
		{"wrong artifacts", "M4", func(r *Receipt) { r.Digest = gateHash([]byte("other")) }},
		{"replay", "live-B", func(r *Receipt) { r.Lane = "replay" }},
		{"fixture", "M9", func(r *Receipt) { r.Lane = "fixture" }},
		{"missing evidence", "M5", func(r *Receipt) { r.Evidence = "" }},
		{"unknown lane", "M1a", func(r *Receipt) { r.Lane = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := slices.Clone(records)
			for i, r := range rows {
				if r.Gate == tc.gate {
					tc.edit(&rows[i])
					signExit(t, &rows[i], key)
				}
			}
			check(t, c, rows, "invalid "+tc.gate)
		})
	}
	for i, r := range records {
		rows := slices.Clone(records)
		rows[i].Signature = nil
		check(t, c, rows, "invalid "+r.Gate)
		if r.Lane == "live" {
			rows[i].Lane = "fixture"
			signExit(t, &rows[i], key)
			check(t, c, rows, "invalid "+r.Gate)
		}
	}
	rows := slices.Clone(records)
	rows[0].Evidence = gateHash([]byte("tampered"))
	check(t, c, rows, "invalid M0")
	signExit(t, &rows[0], key)
	second, _ := EvaluateRelease(c, rows)
	if second.Summary == first.Summary {
		t.Fatal("summary ignored changed receipt")
	}
	check(t, c, append(slices.Clone(records), records[0]), "invalid M0")
	check(t, c, append(slices.Clone(records), Receipt{Gate: "unrecognized"}), "unknown gate")
	other := c
	other.ReceiptKey = nil
	check(t, other, records, invalidGates(records)...)
	other = c
	other.TagSource = gateHash([]byte("unqualified"))
	check(t, other, records, "invalid tag")
	other = c
	other.Rebuild = c.Request.Candidate
	check(t, other, records, "invalid independent-rebuild")
	other = c
	other.Request.Arch = "arm64"
	check(t, other, records, "invalid M8 signed inventory")
	other = c
	other.Request.Channel = "stable"
	other.Request.Version = "1.0.0"
	check(t, other, records, "invalid M8 signed inventory")
	for _, name := range []string{"artifact", "signature", "SBOM unit", "provenance", "wrong root", "rebuild mismatch"} {
		t.Run(name, func(t *testing.T) {
			c, rows, _ := gateSample(t)
			dir := c.Request.Candidate
			file := "fartex-launcher-1.0.0-fixture-linux-amd64-kit"
			switch name {
			case "signature":
				file = "SHA256SUMS.minisig"
			case "SBOM unit":
				file += ".sbom.json"
			case "provenance":
				file += ".provenance.json"
			case "wrong root":
				c.Request.Root = nil
			case "rebuild mismatch":
				dir = c.Rebuild
			}
			if name != "wrong root" {
				path := filepath.Join(dir, file)
				if name == "SBOM unit" || name == "provenance" {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				} else {
					b, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					b[0] ^= 1
					if err := os.WriteFile(path, b, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if name == "rebuild mismatch" {
				check(t, c, rows, "invalid independent-rebuild")
			} else {
				check(t, c, rows, "invalid M8 signed inventory")
			}
		})
	}
}

func invalidGates(rows []Receipt) []string {
	var out []string
	for _, r := range rows {
		out = append(out, "invalid "+r.Gate)
	}
	return out
}

func ownerGaps() []string {
	return []string{"blocked: thresholds unset", "blocked: authenticated release pin missing", "blocked: owner-signed release evidence missing", "blocked: platforms unset"}
}

func TestM9ReleaseGateRealRepository(t *testing.T) {
	got, err := RepositoryRelease(os.DirFS("../../.."))
	want := append(ownerGaps(),
		"missing deploy/qualification/m9/contract.json", "missing docs/qualification/m9/exit-matrix.json", "missing M8 signed inventory",
		"missing M0", "missing M1", "missing M1a", "missing M1b", "missing M1c", "missing M1d", "missing M1e",
		"missing M2", "missing M3", "missing M4", "missing M5", "missing M6", "missing M7", "missing M8", "missing M9",
		"missing live-A", "missing live-B", "missing live-C", "missing safety", "missing hostile", "missing recovery", "missing replay",
		"missing review-closure", "missing newcomer", "missing repository-visibility", "missing site-publication", "missing tag", "missing independent-rebuild")
	if err != nil || got.Ready || !slices.Equal(got.Blockers, want) {
		t.Fatalf("got %+v, %v, want %v", got, err, want)
	}
	t.Logf("not-ready: %v", got.Blockers)
}

func gateHash(data []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(data)) }

func signExit(t *testing.T, r *Receipt, key ed25519.PrivateKey) {
	t.Helper()
	r.Signature = nil
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	r.Signature = ed25519.Sign(key, data)
}

func gateSample(t *testing.T) (Candidate, []Receipt, ed25519.PrivateKey) {
	t.Helper()
	root, signer, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1800000000, 0).UTC()
	meta := release.Inventory{Schema: 1, Version: "1.0.0-fixture", Channel: "fixture", Sequence: 1, Synthetic: true,
		Source: gateHash([]byte("source")), Builder: gateHash([]byte("builder")), Commands: []string{"generate fixture"}, Toolchain: "go1.26.12",
		Materials: []release.InventoryComponent{{Name: "github.com/parquet-go/parquet-go", Version: "v0.33.1", Digest: "h1:W6odBU4/XiW287/md5oOWxmxsESH66p07HA65rooj9c=", License: "Apache-2.0"}}}
	c := Candidate{TagSource: meta.Source, ReceiptKey: pub, Rebuild: t.TempDir(), Request: release.VerifyRequest{
		Candidate: t.TempDir(), Root: root, FixtureFingerprint: gateHash(root), Channel: meta.Channel, Version: meta.Version, OS: "linux", Arch: "amd64", Profile: "kit", HighWater: 1, Now: now}}
	for _, dir := range []string{c.Request.Candidate, c.Rebuild} {
		_, files := release.NewFixtureInventory([]string{"amd64"}, meta)
		var lines []string
		for name, b := range files {
			lines = append(lines, fmt.Sprintf("%x  %s\n", sha256.Sum256(b), name))
		}
		slices.Sort(lines)
		sums := []byte(strings.Join(lines, ""))
		files["SHA256SUMS"] = sums
		files["SHA256SUMS.minisig"] = releasetest.Sign(signer, sums, meta.Version, meta.Channel)
		for name, b := range files {
			if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
				t.Fatal(err)
			}
		}
		c.Request.Pin = release.ReleasePin{Digest: gateHash(sums), Expires: now.Add(time.Hour)}
	}
	var rows []Receipt
	for _, id := range strings.Fields("M0 M1 M1a M1b M1c M1d M1e M2 M3 M4 M5 M6 M7 M8 M9 live-A live-B live-C safety hostile recovery replay review-closure newcomer repository-visibility site-publication tag independent-rebuild") {
		lane := "measured"
		if (strings.HasPrefix(id, "M") && id != "M0" && len(id) == 2) || strings.HasPrefix(id, "live-") {
			lane = "live"
		}
		r := Receipt{Gate: id, Lane: lane, Status: "pass", Closed: true, Digest: c.Request.Pin.Digest, Evidence: gateHash([]byte(id)), Issued: now.Add(-time.Minute), Expires: now.Add(time.Hour)}
		signExit(t, &r, key)
		rows = append(rows, r)
	}
	return c, rows, key
}
