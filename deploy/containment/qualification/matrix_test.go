package qualification

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestM6MatrixRequiresReviewedBytes(t *testing.T) {
	raw := []byte(inventory)
	if _, err := parseMatrix(raw); err != nil {
		t.Fatal(err)
	}
	for name, replacement := range map[string]string{
		"duplicate root":    `"rows": [], "rows":`,
		"duplicate row key": `"enabled": true, "enabled": false`,
		"escaped duplicate": `"\u0065nabled": true, "enabled": false`,
		"case alias":        `"Enabled": false`,
		"unknown field":     `"extra": true, "enabled": false`,
		"null enabled":      `"enabled": null`,
		"unpinned spacing":  `"enabled":  false`,
	} {
		t.Run(name, func(t *testing.T) {
			old := `"enabled": false`
			if name == "duplicate root" {
				old = `"rows":`
			}
			changed := bytes.Replace(raw, []byte(old), []byte(replacement), 1)
			if _, err := parseMatrix(changed); err == nil {
				t.Fatal("accepted unreviewed matrix")
			}
		})
	}
	if _, err := parseMatrix(append(raw, "{}"...)); err == nil {
		t.Fatal("accepted trailing data")
	}
}

func TestM6MatrixRejectsUnprovedLiveClaim(t *testing.T) {
	load := func(t *testing.T) Matrix {
		t.Helper()
		m, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := load(t)
	if err := Validate(m); err != nil {
		t.Fatal(err)
	}
	if len(m.Rows) != 10 {
		t.Fatalf("want ten S8 rows, got %d", len(m.Rows))
	}
	for _, row := range m.Rows {
		want := "unverified"
		if row.Platform == "entra" {
			want = "fixture"
		}
		if row.Enabled || row.Receipt != nil || row.Status != want {
			t.Fatalf("unexpected shipped profile for %s/%s", row.Action, row.Platform)
		}
		if row.Platform == "windows" {
			required := map[string][]string{
				"isolate_host": {"alternate_network_paths"},
				"stop_process": {"other_processes", "services"},
			}
			for _, path := range required[row.Action] {
				if !slices.Contains(row.KnownSurvivals, path) {
					t.Errorf("%s missing Windows survival %s", row.Action, path)
				}
			}
		}
	}

	for name, mutate := range map[string]func(*Matrix){
		"fixture enabled": func(m *Matrix) { m.Rows[5].Enabled = true },
		"fixture receipt": func(m *Matrix) { m.Rows[5].Receipt = &Receipt{} },
		"blocked enabled": func(m *Matrix) { m.Rows[0].Status = "blocked"; m.Rows[0].Enabled = true },
		"blocked receipt": func(m *Matrix) { m.Rows[0].Status = "blocked"; m.Rows[0].Receipt = &Receipt{} },
		"qualified enabled with receipt": func(m *Matrix) {
			m.Rows[0].Status = "qualified"
			m.Rows[0].Enabled = true
			m.Rows[0].Receipt = &Receipt{Lane: "isolated", OwnerApprovalRef: "example-approval",
				IndependentEvidenceRef: "example-proof", ProfileDigest: strings.Repeat("c", 64)}
		},
		"missing row":        func(m *Matrix) { m.Rows = m.Rows[1:] },
		"duplicate":          func(m *Matrix) { m.Rows[0] = m.Rows[1] },
		"unknown action":     func(m *Matrix) { m.Rows[0].Action = "unknown" },
		"unknown platform":   func(m *Matrix) { m.Rows[0].Platform = "unknown" },
		"unknown version":    func(m *Matrix) { m.Rows[0].Version++ },
		"unknown status":     func(m *Matrix) { m.Rows[0].Status = "ready" },
		"installer enabled":  func(m *Matrix) { m.Rows[0].Enabled = true },
		"untrusted receipt":  func(m *Matrix) { m.Rows[0].Receipt = &Receipt{} },
		"missing receipt":    func(m *Matrix) { m.Rows[0].Status = "qualified" },
		"stale artifact":     func(m *Matrix) { m.Rows[0].AdapterDigest = strings.Repeat("a", 64) },
		"changed observer":   func(m *Matrix) { m.Rows[0].ObserverDigest = strings.Repeat("b", 64) },
		"changed permission": func(m *Matrix) { m.Rows[0].PermissionProfile = "other" },
		"changed build":      func(m *Matrix) { m.Rows[0].Build = "other" },
		"missing survivals":  func(m *Matrix) { m.Rows[0].KnownSurvivals = nil },
		"wrong recovery":     func(m *Matrix) { m.Rows[0].RecoveryKind = "other" },
		"no reason":          func(m *Matrix) { m.Rows[2].UnsupportedReason = "" },
		"fixture promotion": func(m *Matrix) {
			m.Rows[5].Status = "qualified"
			m.Rows[5].Receipt = &Receipt{Lane: "fixture"}
		},
		"self attested": func(m *Matrix) {
			m.Rows[0].Status = "qualified"
			m.Rows[0].Receipt = &Receipt{
				Lane: "isolated", OwnerApprovalRef: "example-approval",
				IndependentEvidenceRef: "example-proof", ProfileDigest: strings.Repeat("c", 64),
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := load(t)
			mutate(&m)
			if Validate(m) == nil {
				t.Fatalf("accepted %s", name)
			}
		})
	}
	for _, check := range []string{"management_survival", "recovery", "independent_effect", "residual_access", "single_effect"} {
		t.Run("missing "+check, func(t *testing.T) {
			m := load(t)
			row := &m.Rows[0]
			row.AcceptanceChecks = slices.DeleteFunc(row.AcceptanceChecks, func(s string) bool { return s == check })
			if Validate(m) == nil {
				t.Fatalf("accepted missing %s", check)
			}
		})
	}
}
