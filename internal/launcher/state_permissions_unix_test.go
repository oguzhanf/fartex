//go:build linux || darwin

package launcher

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorFixOnlyChangesStateDirectoriesFartexCreated(t *testing.T) {
	for _, tc := range []struct {
		name    string
		created bool
	}{
		{name: "launcher created", created: true},
		{name: "user created"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInstallFixture(t)
			home := f.home + " folder"
			t.Setenv("FARTEX_HOME", home)
			if !tc.created {
				if err := os.Mkdir(home, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := ensureStateHome(home); err != nil {
				t.Fatal(err)
			}
			inst, err := saveInstallation(home, installation{}, defaultPort, "dev", endpointRequest{})
			if err != nil || inst.state == nil || !installIDPattern.MatchString(inst.state.InstallID) {
				t.Fatalf("saving the installation did not record an ID: %v", err)
			}
			if tc.created && recordedStateCreationID(home) != inst.state.InstallID {
				t.Fatal("creation record does not match the saved installation ID")
			}
			if err := os.Chmod(home, 0o772); err != nil {
				t.Fatal(err)
			}
			f.run("doctor")
			check := f.app.permissionCheck(home)
			if check.OK || check.Warn || !strings.Contains(check.Problem, "group") || !strings.Contains(check.Problem, "other users") ||
				check.Fix != "Run: chmod 700 '"+home+"'" {
				t.Fatalf("doctor did not identify the writers and exact fix: %+v", check)
			}
			if output := f.out.String(); !strings.Contains(output, check.Problem) || !strings.Contains(output, check.Fix) {
				t.Fatalf("plain doctor did not report the permission failure: %s", output)
			}
			f.out.Reset()
			if code := f.run("status"); code == 0 || !strings.Contains(f.out.String(), check.Fix) {
				t.Fatalf("status did not report the permission refusal: %s", f.out)
			}
			f.out.Reset()
			f.run("doctor", "--fix")
			info, err := os.Stat(home)
			if err != nil {
				t.Fatal(err)
			}
			want := os.FileMode(0o772)
			if tc.created {
				want = 0o700
			}
			if info.Mode().Perm() != want {
				t.Fatalf("mode after doctor --fix is %o, want %o. Output: %s", info.Mode().Perm(), want, f.out.String())
			}
		})
	}
}

func TestDoctorRefusesCopiedCreationRecord(t *testing.T) {
	dir := t.TempDir()
	created := filepath.Join(dir, "created")
	copied := filepath.Join(dir, "copied")
	if err := ensureStateHome(created); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(copied, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(copied, 0o770); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(created, stateCreationFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copied, stateCreationFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if (&Launcher{}).applyFixes(copied) {
		t.Fatal("a copied creation record allowed doctor to change another state folder")
	}
}
