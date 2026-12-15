package launcher

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/evidence/caseexport"
)

const fixtureCustodyPolicy = "private-fixture-approval"

func launcherCustody(t *testing.T) CaseCustody {
	t.Helper()
	p := filepath.Join(t.TempDir(), "private-policy")
	if err := writeStateFile(filepath.Dir(p), filepath.Base(p), []byte(fixtureCustodyPolicy), true); err != nil {
		t.Fatal(err)
	}
	return CaseCustody{PolicyFile: p, PolicySHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(fixtureCustodyPolicy)))}
}

func TestM8CaseExportLauncherRejectsUnsafeInputs(t *testing.T) {
	ctx := context.Background()
	var output bytes.Buffer
	l := New(nil, &output)
	args := []string{"evidence", "export", "--out", "private-path"}
	if l.Execute(ctx, args) != 1 || !strings.Contains(output.String(), "custody") {
		t.Fatal(output.String())
	}
	policy := launcherCustody(t)
	calls := 0
	policy.ExportRequest = func(_ context.Context, data []byte) (caseexport.ExportRequest, error) {
		calls++
		if string(data) != fixtureCustodyPolicy {
			t.Fatal("unverified policy")
		}
		return caseexport.ExportRequest{}, errors.New(fixtureCustodyPolicy)
	}
	l.WithCaseCustody(policy)
	for _, command := range []string{"evidence", "evidence export", "evidence export --out --yes", "evidence export --out private-path --out other", "evidence export --out private-path --key secret", "evidence verify-restore --input private-path", "evidence verify-restore --input private-path --target new --yes", "evidence restore --target new"} {
		if code := l.Execute(ctx, strings.Fields(command)); code != 2 || calls != 0 {
			t.Fatalf("%q code %d calls %d", command, code, calls)
		}
	}
	if l.Execute(ctx, args) != 1 || calls != 1 {
		t.Fatal("provider error ignored")
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(policy.PolicyFile, 0644); err != nil {
			t.Fatal(err)
		}
		if l.Execute(ctx, args) != 1 || calls != 1 {
			t.Fatal("public policy accepted")
		}
		if err := os.Chmod(policy.PolicyFile, 0600); err != nil {
			t.Fatal(err)
		}
		link := policy.PolicyFile + ".link"
		if err := os.Symlink(policy.PolicyFile, link); err != nil {
			t.Fatal(err)
		}
		linked := policy
		linked.PolicyFile = link
		l.WithCaseCustody(linked)
		if l.Execute(ctx, args) != 1 || calls != 1 {
			t.Fatal("linked policy accepted")
		}
	}
	l.WithCaseCustody(policy)
	if err := os.WriteFile(policy.PolicyFile, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if l.Execute(ctx, args) != 1 || calls != 1 {
		t.Fatal("changed policy accepted")
	}
	if strings.Contains(output.String(), fixtureCustodyPolicy) || strings.Contains(output.String(), "private-path") {
		t.Fatal("sensitive input echoed")
	}
}
