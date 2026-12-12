// Package collector is the collection service: it holds the only credentials for
// Velociraptor, takes collection jobs from the ledger queue, drives Velociraptor
// through the vr package, verifies every transferred file and writes evidence and
// progress into the ledger.
package collector

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"sort"

	"github.com/oguzhanf/fartex/internal/collector/vr"
)

// TriageArtifactSHA256 pins deploy/collector/artifacts/Windows.Triage.Targets.yaml.
// See SOURCE.txt next to the file.
const TriageArtifactSHA256 = "832b00bd3a1f4646b127f359091e3d0c4da8bf8fde38bae7ece7239d10293612"

// Profile says what a collection collects. Profiles ship with fartex. Artifact
// names and parameters come from nowhere else.
type Profile struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	OS          string   `json:"os"`
	Order       int      `json:"order"`
	Artifacts   []string `json:"artifacts"`
	// Tables are the artifacts whose result rows are stored as one evidence
	// item each. Files that an artifact uploads are always stored.
	Tables     []string                     `json:"tables"`
	Parameters map[string]map[string]string `json:"parameters"`
	Limits     vr.Limits                    `json:"limits"`
}

// VR is the profile as the Velociraptor client takes it.
func (p Profile) VR() vr.Profile {
	return vr.Profile{Artifacts: p.Artifacts, Parameters: p.Parameters}
}

var (
	profileIDPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	artifactPattern     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.]{0,119}$`)
	maxProfileBytes     = int64(64) << 30
	knownProfileSystems = []string{"windows", "linux", "darwin"}
)

// LoadProfiles reads profiles/*.json from fsys, checks each one and returns them
// in order: by the order field, then by id. The first is the default.
func LoadProfiles(fsys fs.FS) ([]Profile, error) {
	files, err := fs.Glob(fsys, "profiles/*.json")
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no collection profiles found")
	}
	var profiles []Profile
	seen := map[string]bool{}
	for _, file := range files {
		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			return nil, err
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		var p Profile
		if err := decoder.Decode(&p); err != nil {
			return nil, fmt.Errorf("profile %s is not valid: %w", path.Base(file), err)
		}
		if err := p.check(); err != nil {
			return nil, fmt.Errorf("profile %s is not valid: %w", path.Base(file), err)
		}
		if seen[p.ID] {
			return nil, fmt.Errorf("two profiles have the id %q", p.ID)
		}
		seen[p.ID] = true
		profiles = append(profiles, p)
	}
	sort.SliceStable(profiles, func(i, j int) bool {
		if profiles[i].Order != profiles[j].Order {
			return profiles[i].Order < profiles[j].Order
		}
		return profiles[i].ID < profiles[j].ID
	})
	return profiles, nil
}

func (p Profile) check() error {
	if !profileIDPattern.MatchString(p.ID) {
		return fmt.Errorf("the id %q is not allowed", p.ID)
	}
	if p.Title == "" || p.Description == "" {
		return fmt.Errorf("a title and a description are required")
	}
	if !slices.Contains(knownProfileSystems, p.OS) {
		return fmt.Errorf("the operating system %q is not known", p.OS)
	}
	if len(p.Artifacts) == 0 {
		return fmt.Errorf("at least one artifact is required")
	}
	for _, name := range p.Artifacts {
		if !artifactPattern.MatchString(name) {
			return fmt.Errorf("the artifact name %q is not allowed", name)
		}
	}
	for _, name := range p.Tables {
		if !slices.Contains(p.Artifacts, name) {
			return fmt.Errorf("the table %q is not an artifact of the profile", name)
		}
	}
	for name := range p.Parameters {
		if !slices.Contains(p.Artifacts, name) {
			return fmt.Errorf("parameters are given for %q, which is not collected", name)
		}
	}
	if p.Limits.TimeoutSeconds < 1 || p.Limits.TimeoutSeconds > 7*24*3600 {
		return fmt.Errorf("the timeout must be 1 second to 7 days")
	}
	if p.Limits.MaxBytes < 1 || p.Limits.MaxBytes > maxProfileBytes {
		return fmt.Errorf("the byte limit must be set and at most 64 GiB")
	}
	if p.Limits.CPUPercent < 1 || p.Limits.CPUPercent > 100 {
		return fmt.Errorf("the CPU limit must be 1 to 100 percent")
	}
	if p.Limits.MaxFiles < 0 || p.Limits.MaxFiles > 1_000_000 {
		return fmt.Errorf("the file limit must be 0 to 1000000")
	}
	return nil
}

// FindProfile finds a profile by its exact id.
func FindProfile(profiles []Profile, id string) (Profile, bool) {
	for _, p := range profiles {
		if p.ID == id {
			return p, true
		}
	}
	return Profile{}, false
}

// CheckAgainstServer returns a sentence for every artifact that a profile names
// and the server does not have.
func CheckAgainstServer(profiles []Profile, serverArtifacts []string) []string {
	have := map[string]bool{}
	for _, name := range serverArtifacts {
		have[name] = true
	}
	var problems []string
	for _, p := range profiles {
		for _, name := range p.Artifacts {
			if !have[name] {
				problems = append(problems, fmt.Sprintf("profile %s needs the artifact %s, which the server does not have", p.ID, name))
			}
		}
	}
	return problems
}
