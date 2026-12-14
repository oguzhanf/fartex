package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	kit "github.com/oguzhanf/fartex/deploy/compose"
)

const installOwnerLabel = "io.fartex.install-id"

var installIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func ownershipOverlay(id string) string {
	var out strings.Builder
	labels := func(section string, entries []string) {
		fmt.Fprintln(&out, section+":")
		for _, name := range entries {
			fmt.Fprintf(&out, "  %s:\n    labels:\n      %s: \"%s\"\n", name, installOwnerLabel, id)
		}
	}
	labels("services", slices.Concat(serviceNames[:], initServices[:]))
	labels("networks", []string{"default", "detect", "agents_db", "gateway_net", "connectors_db"})
	labels("volumes", fartexVolumes)
	return out.String()
}

// Keep optional labels with their definitions. Compose also reads ownership.yaml
// with just the base kit, where a label-only service would have no image.
func labelAnalysisOverlay(body, id string) (string, error) {
	names := slices.Concat(analysisServices[:], []string{"analysis-init", "analysis_db", "scanner_db", lakeVolume, lakeIPCVolume})
	for _, name := range names {
		header := "\n  " + name + ":\n"
		if strings.Count(body, header) != 1 {
			return "", fmt.Errorf("expected one analysis resource named %s", name)
		}
		body = strings.Replace(body, header, header+"    labels:\n      "+installOwnerLabel+": \""+id+"\"\n", 1)
	}
	return body, nil
}

func modelComposeText(id string) string {
	if id == "" {
		return kit.Model
	}
	return strings.Replace(kit.Model, "    name: fartex_egress\n",
		"    name: fartex_egress\n    labels:\n      "+installOwnerLabel+": \""+id+"\"\n", 1)
}

func sameResources(a, b []string) bool {
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// projectOwner checks all project resources before Compose can act on them.
// An older installation can prove its origin using Compose's working directory.
func (l *Launcher) projectOwner(ctx context.Context, home string, inst installation, retainLegacy bool) error {
	containers, networks, volumes, ok := l.projectResources(ctx)
	if !ok {
		return errors.New("the engine could not list the Fartex project")
	}
	if len(containers)+len(networks)+len(volumes) == 0 {
		return nil
	}
	if inst.state == nil {
		return errResourceOwner
	}
	if id := inst.state.InstallID; id != "" {
		c, n, v, ok := l.projectResources(ctx, installOwnerLabel+"="+id)
		if ok && sameResources(containers, c) && sameResources(networks, n) && sameResources(volumes, v) {
			return nil
		}
		return errResourceOwner
	}
	// A legacy project must contain only resources from a launcher that did
	// not issue install IDs.
	c, n, v, ok := l.projectResources(ctx, installOwnerLabel)
	if !ok || len(c)+len(n) != 0 || len(v) != 0 {
		return errResourceOwner
	}
	origin, err := filepath.EvalSymlinks(home)
	if err != nil {
		return errResourceOwner
	}
	proof := filepath.Join(home, legacyOwnerFile)
	if len(containers) == 0 {
		data, err := os.ReadFile(proof)
		if err == nil && string(data) == origin {
			return nil
		}
		return errResourceOwner
	}
	workingDir := "com.docker.compose.project.working_dir=" + origin
	c, _, _, ok = l.projectResources(ctx, workingDir)
	if !ok || !sameResources(containers, c) {
		return errResourceOwner
	}
	if retainLegacy {
		if err := writeStateFile(home, legacyOwnerFile, []byte(origin), false); err != nil {
			return errors.New("Fartex could not record the original state folder of the legacy project")
		}
	}
	return nil
}
