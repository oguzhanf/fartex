package m8

import (
	"slices"
	"strings"
)

// This in-memory model is provisional, awaiting owner. All observations,
// including a simulated "qualified" state, are synthetic. There is no reader
// for real evidence and no path to a passing exit.
type exitCandidate struct {
	Snapshot [32]byte
	Manifest [32]byte
}

type exitReceipt struct {
	Lane      string
	Candidate exitCandidate
	State     string
	Proof     [32]byte
	Checks    []string
}

func exitFixtureGaps(candidate exitCandidate, receipts []exitReceipt) []string {
	const strict = "strict-install online offline ssh pre-write signature-negative manifest-negative launcher-negative wrong-root downgrade replay "
	required := map[string]string{
		"debian-docker":             strict + "full-regression",
		"ubuntu-docker":             strict + "pull-cut ssh-recovery",
		"fedora-docker":             strict + "remote-ready remote-status",
		"alpine-docker":             strict + "digest-form restart",
		"debian-podman":             strict + "rootless resume rollback",
		"ubuntu-podman":             strict + "rootless pull-backoff ssh-recovery",
		"fedora-podman":             strict + "rootless pinned-compose",
		"alpine-podman":             strict + "rootless pull-cut foreign-retained",
		"signing":                   "signature-file verified-bytes owner-root provenance sbom",
		"windows11":                 "clean native",
		"macos":                     "clean native",
		"linux-arm64":               "native images offline-bundle",
		"windows11/docker-desktop":  "native lifecycle",
		"windows11/rancher-desktop": "native lifecycle",
		"macos/docker-desktop":      "native lifecycle",
		"macos/rancher-desktop":     "native lifecycle",
		"macos/colima":              "native lifecycle",
		"m1e-full":                  "full-regression native-reviewed signing-reviewed",
		"offline-fresh":             "clean signed-media zero-egress browser removed",
		"readiness":                 "kit-cold kit-warm browser wizard profiles",
		"team":                      "ready",
		"kind":                      "integration",
		"cluster":                   "qualified-storage ready",
		"s10-kit":                   "qualify reconciled",
		"s10-team":                  "qualify reconciled",
		"s10-cluster":               "qualify reconciled multi-tb",
		"export-restore":            "external custody complete independent",
		"teardown":                  "zero-residue foreign-retained custody-readable",
		"external":                  "private-s1 live m6 m7 independent",
	}

	gaps := []string{"real qualification pending"}
	if candidate.Snapshot == ([32]byte{}) || candidate.Manifest == ([32]byte{}) {
		return append([]string{"missing candidate"}, gaps...)
	}
	byLane := make(map[string][]exitReceipt)
	proofUses := make(map[[32]byte]int)
	unknown := false
	for _, r := range receipts {
		if _, ok := required[r.Lane]; !ok {
			unknown = true
			continue
		}
		byLane[r.Lane] = append(byLane[r.Lane], r)
		proofUses[r.Proof]++
	}
	if unknown {
		gaps = append(gaps, "unknown lane")
	}
	for lane, checks := range required {
		rows := byLane[lane]
		if len(rows) != 1 || !rows[0].matches(candidate, checks) || proofUses[rows[0].Proof] != 1 {
			gaps = append(gaps, lane)
		}
	}
	slices.Sort(gaps)
	return gaps
}

func (r exitReceipt) matches(candidate exitCandidate, checks string) bool {
	if r.Candidate != candidate || r.State != "qualified" || r.Proof == ([32]byte{}) {
		return false
	}
	// Failure injection may precede or follow the positive. Compare exact
	// multisets so duplicates and contradictory extra observations fail.
	want, got := strings.Fields(checks), slices.Clone(r.Checks)
	slices.Sort(want)
	slices.Sort(got)
	return slices.Equal(got, want)
}
