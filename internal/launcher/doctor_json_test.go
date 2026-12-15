package launcher

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestM8DeployDoctorJSON(t *testing.T) {
	for _, tc := range []struct {
		name    string
		blocked bool
	}{
		{"warning", false},
		{"blocked", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInstallFixture(t)
			f.app.portFree = func(int) bool { return !tc.blocked }
			f.app.probeHost = func(context.Context, string) (bool, time.Time) {
				return false, time.Time{}
			}
			wantExit := 0
			if tc.blocked {
				wantExit = 1
			}
			if exit := f.run("doctor", "--json"); exit != wantExit {
				t.Fatalf("exit %d, want %d: %s", exit, wantExit, f.out)
			}
			f.assertClean(t, nil)
			var report struct {
				OK     bool
				Checks []Check
				Steps  []struct {
					Code, Status, Fix string
				}
			}
			if err := json.Unmarshal(f.out.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
			if report.OK == tc.blocked || len(report.Checks) == 0 || len(report.Steps) != len(report.Checks) {
				t.Fatalf("expected ordered readiness steps matching legacy checks: %s", f.out)
			}
			seen := make(map[string]string)
			for i, step := range report.Steps {
				check := report.Checks[i]
				want := "passed"
				if !check.OK {
					want = "blocked"
					if check.Warn {
						want = "warning"
					}
				}
				if step.Code != check.ID || step.Status != want || (step.Fix == "") != check.OK {
					t.Errorf("step %+v disagrees with check %+v", step, check)
				}
				seen[step.Code] = step.Status
				if step.Code == "registry" && (!strings.Contains(step.Fix, "registry") || strings.Contains(step.Fix, "--sha256")) {
					t.Errorf("expected registry advice without checksum-only install: %+v", step)
				}
				if step.Code == "port-free" && tc.blocked && !strings.Contains(step.Fix, "--port") {
					t.Errorf("expected alternative port: %+v", step)
				}
			}
			if seen["registry"] != "warning" || seen["runtime-installed"] != "passed" || (seen["port-free"] == "blocked") != tc.blocked {
				t.Fatalf("unexpected statuses: %v", seen)
			}
		})
	}
}
