package launcher

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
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
			if tc.blocked {
				f.app.diskFree = func(string) (uint64, error) { return 5 * gibibyte, nil }
			}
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
				if check.Fix != step.Fix {
					t.Errorf("%s advice differs between checks and steps", step.Code)
				}
				if step.Code == "disk-space" && tc.blocked && (!strings.Contains(step.Fix, "20 GiB") || !strings.Contains(check.Problem, "5 GiB")) {
					t.Error("disk diagnostics should use GiB")
				}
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

func TestM8DeployDoctorJSONBrokenState(t *testing.T) {
	t.Run("unreadable", func(t *testing.T) {
		f := newInstallFixture(t)
		if err := f.app.chooseRuntime(t.Context(), f.home, installation{}); err != nil {
			t.Fatal(err)
		}
		exit := f.app.doctorReport(t.Context(), f.home, installation{}, os.ErrPermission, doctorOptions{json: true})
		assertDoctorStateBlocked(t, exit, f.out.Bytes())
	})
	f := newInstallFixture(t)
	if err := os.Mkdir(f.home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.home, "state.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	exit := f.run("doctor", "--json")
	assertDoctorStateBlocked(t, exit, f.out.Bytes())
}

func assertDoctorStateBlocked(t *testing.T, exit int, data []byte) {
	t.Helper()
	var report doctorJSON
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if exit != 1 || report.OK || len(report.Checks) != len(report.Steps) {
		t.Fatalf("broken state gave exit %d, ok %v", exit, report.OK)
	}
	for i, c := range report.Checks {
		if c.ID == "installation-state" && !c.OK && !c.Warn && c.Problem != "" && c.Fix != "" && report.Steps[i] == (doctorStep{Code: c.ID, Status: "blocked", Fix: c.Fix}) {
			return
		}
	}
	t.Fatal("missing blocking installation-state check and step")
}

type failedDoctorOutput struct{}

func (failedDoctorOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestM8DeployDoctorJSONWriteFailure(t *testing.T) {
	f := newInstallFixture(t)
	if exit := f.run("doctor", "--json"); exit != 0 {
		t.Fatalf("healthy control returned %d", exit)
	}
	f.app.out = failedDoctorOutput{}
	if exit := f.run("doctor", "--json"); exit != 1 {
		t.Fatalf("failed delivery returned %d", exit)
	}
}
