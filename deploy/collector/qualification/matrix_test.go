package qualification

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
)

type qualificationRow struct {
	Source   string                 `json:"source"`
	Version  string                 `json:"version"`
	Status   string                 `json:"status"`
	Gap      string                 `json:"gap"`
	Profile  *qualificationProfile  `json:"profile,omitempty"`
	Evidence *qualificationEvidence `json:"evidence,omitempty"`
}

type qualificationProfile struct {
	Operation           string   `json:"operation"`
	PeerIdentity        string   `json:"peer_identity"`
	LogicalIdentity     string   `json:"logical_identity"`
	MinimumPrivileges   []string `json:"minimum_privileges"`
	CandidatePrivileges []string `json:"candidate_privileges,omitempty"`
	PermittedFields     []string `json:"permitted_fields"`
	MethodEffects       string   `json:"method_effects"`
	Coverage            string   `json:"coverage"`
}

type qualificationEvidence struct {
	Kind       string `json:"kind"`
	Provenance string `json:"provenance"`
}

func TestM2MatrixListsSourcesAndLimits(t *testing.T) {
	f, err := os.Open("matrix.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	decoder := json.NewDecoder(f)
	decoder.DisallowUnknownFields()
	var rows []qualificationRow
	if err := decoder.Decode(&rows); err != nil {
		t.Fatal(err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Fatalf("matrix must contain one JSON array, got trailing input: %v", err)
	}

	required := []string{
		"windows", "linux", "macos", "active-directory", "kubernetes-workloads",
		"kubernetes-control-plane-audit", "aws-cloudtrail", "azure", "google-cloud",
		"saas-audit", "native-export-import",
	}
	sources := make(map[string]bool)
	seen := make(map[[3]string]bool)
	for _, row := range rows {
		operation := ""
		if row.Profile != nil {
			operation = row.Profile.Operation
		}
		key := [3]string{row.Source, row.Version, operation}
		if seen[key] {
			t.Errorf("duplicate qualification row %q", key)
		}
		seen[key] = true
		sources[row.Source] = true
		if err := validateQualificationRow(row); err != nil {
			t.Errorf("%q: %v", key, err)
		}
	}
	for _, source := range required {
		if !sources[source] {
			t.Errorf("missing M2 source %q", source)
		}
	}
}

func TestM2MatrixRejectsUnsupportedClaims(t *testing.T) {
	cases := []struct {
		name   string
		change func(*qualificationRow)
		want   string
	}{
		{"valid fixture", func(*qualificationRow) {}, ""},
		{"live status from fixture", func(r *qualificationRow) { r.Status = "authorized-live-source" }, "requires authorized-live-source evidence"},
		{"disposable status from fixture", func(r *qualificationRow) { r.Status = "disposable-real-source" }, "requires disposable-real-source evidence"},
		{"missing fixture provenance", func(r *qualificationRow) { r.Evidence.Provenance = " " }, "missing evidence provenance"},
		{"unknown peer identity", func(r *qualificationRow) { r.Profile.PeerIdentity = " Unknown " }, "identity proof"},
		{"unknown logical identity", func(r *qualificationRow) { r.Profile.LogicalIdentity = "" }, "identity proof"},
		{"broader candidate privileges", func(r *qualificationRow) {
			r.Profile.CandidatePrivileges = []string{"read events", "admin"}
		}, "outside profile"},
		{"missing candidate privileges", func(r *qualificationRow) { r.Profile.CandidatePrivileges = nil }, "candidate privileges"},
		{"missing coverage", func(r *qualificationRow) { r.Profile.Coverage = "" }, "coverage"},
		{"missing profile", func(r *qualificationRow) { r.Profile = nil }, "requires a profile"},
		{"pure gap", func(r *qualificationRow) {
			r.Status, r.Evidence, r.Profile = "untested", nil, nil
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := qualificationRow{
				Source: "synthetic-source", Version: "fixture-v1", Status: "fixture-only", Gap: "native retention unverified",
				Profile: &qualificationProfile{
					Operation: "read approved events", PeerIdentity: "pinned fixture certificate", LogicalIdentity: "fixture identity reply",
					MinimumPrivileges: []string{"read events"}, CandidatePrivileges: []string{"read events"},
					PermittedFields: []string{"event timestamp"}, MethodEffects: "read request", Coverage: "synthetic window",
				},
				Evidence: &qualificationEvidence{Kind: "fixture-only", Provenance: "synthetic data generated for this test"},
			}
			tc.change(&row)
			err := validateQualificationRow(row)
			if tc.want == "" && err == nil {
				return
			}
			if tc.want != "" && err != nil && strings.Contains(err.Error(), tc.want) {
				return
			}
			t.Fatalf("expected validation error containing %q, got %v", tc.want, err)
		})
	}
}

func validateQualificationRow(row qualificationRow) error {
	if strings.TrimSpace(row.Source) == "" || strings.TrimSpace(row.Version) == "" || strings.TrimSpace(row.Gap) == "" {
		return fmt.Errorf("source, version and qualification limits are required")
	}
	switch row.Status {
	case "fixture-only", "disposable-real-source", "authorized-live-source":
		if row.Evidence == nil || row.Evidence.Kind != row.Status {
			return fmt.Errorf("status %q requires %s evidence", row.Status, row.Status)
		}
		if strings.TrimSpace(row.Evidence.Provenance) == "" {
			return fmt.Errorf("missing evidence provenance")
		}
		if row.Profile == nil {
			return fmt.Errorf("status %q requires a profile", row.Status)
		}
		if len(row.Profile.CandidatePrivileges) == 0 {
			return fmt.Errorf("candidate privileges must be recorded for a qualified profile")
		}
	case "blocked", "untested":
		if row.Evidence != nil {
			return fmt.Errorf("status %q cannot claim qualification evidence", row.Status)
		}
	default:
		return fmt.Errorf("unknown status %q", row.Status)
	}
	profile := row.Profile
	if profile == nil {
		return nil
	}
	if strings.TrimSpace(profile.Operation) == "" || strings.TrimSpace(profile.MethodEffects) == "" || strings.TrimSpace(profile.Coverage) == "" {
		return fmt.Errorf("operation, method effects and coverage are required")
	}
	for _, identity := range []string{profile.PeerIdentity, profile.LogicalIdentity} {
		identity = strings.TrimSpace(identity)
		if identity == "" || strings.EqualFold(identity, "unknown") {
			return fmt.Errorf("peer and logical identity proof are required")
		}
	}
	if !qualificationListPresent(profile.MinimumPrivileges) || !qualificationListPresent(profile.PermittedFields) {
		return fmt.Errorf("minimum privileges and permitted fields are required")
	}
	for _, privilege := range profile.CandidatePrivileges {
		if !slices.Contains(profile.MinimumPrivileges, privilege) {
			return fmt.Errorf("candidate privilege %q is outside profile", privilege)
		}
	}
	return nil
}

func qualificationListPresent(values []string) bool {
	return len(values) > 0 && !slices.ContainsFunc(values, func(value string) bool {
		return strings.TrimSpace(value) == ""
	})
}
