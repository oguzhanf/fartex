package launcher

import (
	"strings"
)

const evidenceVolume = "fartex-evidence"

// toolImage is a local image that has tar, sh and find, and that the install
// already holds: the database image of the kit file, pinned by digest.
func toolImage(inst installation) string {
	if inst.state != nil && inst.state.LocalImages {
		return inst.state.Images.Ledger
	}
	for _, ref := range kitImages() {
		if strings.HasPrefix(ref, "postgres:") {
			return ref
		}
	}
	return ledgerImage
}

// evidenceToolArgs builds the arguments of a throwaway container that reads or
// replaces the evidence volume. The api container cannot be used for this: its
// root file system is read only, and docker cp refuses to write into it. The
// container has no network, no capability and the user of the api service, it
// is removed when it ends, and it carries the project label so that an
// uninstall finds it if the run was cut.
func evidenceToolArgs(inst installation, readOnly bool, entrypoint string, command ...string) []string {
	mount := evidenceVolume + ":/data/evidence"
	if readOnly {
		mount += ":ro"
	}
	args := []string{"run", "--rm", "-i", "--network", "none", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--read-only", "--user", "65532:65532", "--label", "com.docker.compose.project=" + projectName}
	if inst.state != nil && inst.state.InstallID != "" {
		args = append(args, "--label", installOwnerLabel+"="+inst.state.InstallID)
	}
	args = append(args, "--pull=never", "-v", mount, "--entrypoint", entrypoint, toolImage(inst))
	return append(args, command...)
}
