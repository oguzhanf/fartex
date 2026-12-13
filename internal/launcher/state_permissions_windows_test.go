//go:build windows

package launcher

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsStateDirectoryUsesAnOwnerOnlyDACL(t *testing.T) {
	home := filepath.Join(t.TempDir(), "state")
	if err := ensureStateHome(home); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkStateOwner(home, info, true); err != nil {
		t.Fatalf("new state directory is not private: %v", err)
	}
	sid, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	if err := setPathDACL(home, "D:P(A;OICI;FA;;;"+sid+")(A;OICI;GW;;;WD)"); err != nil {
		t.Fatal(err)
	}
	err = validateStateHome(home)
	if err == nil || !strings.Contains(err.Error(), "S-1-1-0") {
		t.Fatalf("state directory refusal did not name the Everyone SID: %v", err)
	}
	check := (&Launcher{}).permissionCheck(home)
	if check.OK || !strings.Contains(check.Fix, "icacls.exe") || !strings.Contains(check.Fix, "'*S-1-1-0'") {
		t.Fatalf("doctor did not give an exact command for Everyone's explicit grant: %+v", check)
	}
	if !(&Launcher{}).applyFixes(home) {
		t.Fatal("doctor did not repair the ACL on a folder created by Fartex")
	}
}
