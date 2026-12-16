package m8

import (
	"crypto/sha256"
	"slices"
	"strings"
	"testing"
)

var exitStrictCases = map[string]string{
	"debian-docker": "full-regression",
	"ubuntu-docker": "pull-cut ssh-recovery",
	"fedora-docker": "remote-ready remote-status",
	"alpine-docker": "digest-form restart",
	"debian-podman": "rootless resume rollback",
	"ubuntu-podman": "rootless pull-backoff ssh-recovery",
	"fedora-podman": "rootless pinned-compose",
	"alpine-podman": "rootless pull-cut foreign-retained",
}

// Construct the control independently of the evaluator's required matrix.
func exitControl() (exitCandidate, []exitReceipt) {
	c := exitCandidate{Snapshot: [32]byte{1}, Manifest: [32]byte{2}}
	var rows []exitReceipt
	add := func(lane, checks string) {
		rows = append(rows, exitReceipt{
			Lane: lane, Candidate: c, State: "qualified",
			Proof: sha256.Sum256([]byte(lane)), Checks: strings.Fields(checks),
		})
	}
	for lane, extra := range exitStrictCases {
		add(lane, "signature-negative manifest-negative launcher-negative wrong-root downgrade replay pre-write strict-install online offline ssh "+extra)
	}
	add("signing", "signature-file verified-bytes owner-root provenance sbom")
	add("windows11", "clean native")
	add("macos", "clean native")
	add("linux-arm64", "native images offline-bundle")
	for _, lane := range []string{"windows11/docker-desktop", "windows11/rancher-desktop", "macos/docker-desktop", "macos/rancher-desktop", "macos/colima"} {
		add(lane, "native lifecycle")
	}
	add("m1e-full", "full-regression native-reviewed signing-reviewed")
	add("offline-fresh", "clean signed-media zero-egress browser removed")
	add("readiness", "kit-cold kit-warm browser wizard profiles")
	add("team", "ready")
	add("kind", "integration")
	add("cluster", "qualified-storage ready")
	add("s10-kit", "qualify reconciled")
	add("s10-team", "qualify reconciled")
	add("s10-cluster", "qualify reconciled multi-tb")
	add("export-restore", "external custody complete independent")
	add("teardown", "zero-residue foreign-retained custody-readable")
	add("external", "private-s1 live m6 m7 independent")
	return c, rows
}

func expectExitGaps(t *testing.T, c exitCandidate, rows []exitReceipt, want ...string) {
	t.Helper()
	want = append(want, "real qualification pending")
	slices.Sort(want)
	if got := exitFixtureGaps(c, rows); !slices.Equal(got, want) {
		t.Fatalf("got gaps %v, want %v", got, want)
	}
}

func TestM8ExitRejectsMissingOrStaleReceipt(t *testing.T) {
	c, rows := exitControl()
	expectExitGaps(t, c, rows)
	expectExitGaps(t, exitCandidate{Manifest: c.Manifest}, rows, "missing candidate")
	expectExitGaps(t, exitCandidate{Snapshot: c.Snapshot}, rows, "missing candidate")
	reused := slices.Clone(rows)
	reused[1].Proof = reused[0].Proof
	expectExitGaps(t, c, reused, reused[0].Lane, reused[1].Lane)
	for i, row := range rows {
		t.Run("missing/"+row.Lane, func(t *testing.T) {
			expectExitGaps(t, c, slices.Delete(slices.Clone(rows), i, i+1), row.Lane)
		})
	}
	for _, tc := range []struct {
		name, lane string
		change     func(*exitReceipt)
	}{
		{"stale", "m1e-full", func(r *exitReceipt) { r.Candidate.Snapshot[0]++ }},
		{"other release", "linux-arm64", func(r *exitReceipt) { r.Candidate.Manifest[0]++ }},
		{"missing proof", "team", func(r *exitReceipt) { r.Proof = [32]byte{} }},
		{"signature file only", "signing", func(r *exitReceipt) { r.Checks = []string{"signature-file", "owner-root", "provenance", "sbom"} }},
		{"unsigned fixture", "signing", func(r *exitReceipt) { r.State = "fixture" }},
		{"skipped", "windows11", func(r *exitReceipt) { r.State = "skipped" }},
		{"unavailable", "macos/colima", func(r *exitReceipt) { r.State = "unavailable" }},
		{"smoke", "s10-cluster", func(r *exitReceipt) { r.Checks[0] = "smoke" }},
		{"partial restore", "export-restore", func(r *exitReceipt) { r.Checks[2] = "partial" }},
		{"replay", "external", func(r *exitReceipt) { r.Checks[1] = "replay" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rows := exitControl()
			i := slices.IndexFunc(rows, func(r exitReceipt) bool { return r.Lane == tc.lane })
			tc.change(&rows[i])
			expectExitGaps(t, c, rows, tc.lane)
		})
	}
	expectExitGaps(t, c, append(rows, rows[0]), rows[0].Lane)
	unknown := rows[0]
	unknown.Lane = "extra"
	expectExitGaps(t, c, append(rows, unknown), "unknown lane")
}

func TestM8ExitRequiresEightPositiveStrictLanes(t *testing.T) {
	for lane := range exitStrictCases {
		t.Run(lane, func(t *testing.T) {
			c, rows := exitControl()
			i := slices.IndexFunc(rows, func(r exitReceipt) bool { return r.Lane == lane })
			checks := rows[i].Checks
			slices.Reverse(checks)
			expectExitGaps(t, c, rows)
			for j, check := range checks {
				t.Run("without-"+check, func(t *testing.T) {
					rows[i].Checks = slices.Delete(slices.Clone(checks), j, j+1)
					expectExitGaps(t, c, rows, lane)
				})
			}
		})
	}
}
