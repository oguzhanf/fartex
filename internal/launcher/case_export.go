package launcher

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/oguzhanf/fartex/internal/evidence/caseexport"
)

// CaseCustody is provisioned independently on each host. Request builders
// resolve the authenticated operator, custody trust and approved locations
// from protected inputs. Neither signing keys nor authority come from flags.
// The standalone launcher remains unconfigured pending owner enrollment.
type CaseCustody struct {
	PolicyFile, PolicySHA256 string
	ExportRequest            func(context.Context, []byte) (caseexport.ExportRequest, error)
	RestoreRequest           func(context.Context, []byte) (caseexport.RestoreRequest, error)
}

func (l *Launcher) WithCaseCustody(c CaseCustody) *Launcher {
	l.custody = c
	return l
}

func (c CaseCustody) readPolicy() []byte {
	const limit = 16 << 20
	info, err := os.Lstat(c.PolicyFile)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || !validSnapshotPart(info.Size(), limit, c.PolicySHA256) {
		return nil
	}
	f, err := openStateCreationRecord(c.PolicyFile)
	if err != nil {
		return nil
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || checkStateFileOwner(f, opened) != nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || !matchesSnapshotPart(bytes.NewReader(data), info.Size(), c.PolicySHA256) {
		return nil
	}
	return data
}

func (l *Launcher) evidenceCommand(ctx context.Context, args []string) int {
	validPath := func(s string) bool { return strings.TrimSpace(s) != "" && !strings.HasPrefix(s, "-") && !hasControl(s) }
	export := len(args) == 3 && args[0] == "export" && args[1] == "--out" && validPath(args[2])
	restore := len(args) == 5 && args[0] == "verify-restore" && validPath(args[2]) && validPath(args[4]) &&
		((args[1] == "--input" && args[3] == "--target") || (args[1] == "--target" && args[3] == "--input"))
	if !export && !restore {
		fmt.Fprintln(l.out, "Usage: fartex evidence export --out PATH\n       fartex evidence verify-restore --input PATH --target EMPTY-DIR\nUse '@policy' in place of any sensitive path to read it from the protected policy.")
		return 2
	}
	c := l.custody
	if (export && c.ExportRequest == nil) || (restore && c.RestoreRequest == nil) {
		fmt.Fprintln(l.out, "No custody provider is configured for this operation. Keep all evidence.")
		return 1
	}
	policy := c.readPolicy()
	if policy == nil {
		fmt.Fprintln(l.out, "Check the private custody policy file, permissions and pinned digest. Keep all evidence.")
		return 1
	}
	defer clear(policy)
	approvedPath := func(arg, path string) bool { return path != "" && (arg == "@policy" || arg == path) }
	// Provider and storage errors can include sensitive data. Only emit
	// fixed messages and the validated, non-secret manifest digest.
	var receipt caseexport.ExportReceipt
	var err error
	if export {
		req, e := c.ExportRequest(ctx, policy)
		if e == nil && approvedPath(args[2], req.Out) {
			receipt, err = caseexport.Export(ctx, req)
		}
	} else {
		input, target := args[2], args[4]
		if args[1] == "--target" {
			input, target = target, input
		}
		req, e := c.RestoreRequest(ctx, policy)
		if e == nil && approvedPath(input, req.Input) && approvedPath(target, req.Target) {
			var restored caseexport.RestoreReceipt
			restored, err = caseexport.VerifyAndRestore(ctx, req)
			receipt = restored.ExportReceipt
		}
	}
	if err != nil || !receipt.Retain || !validSHA256(receipt.ManifestDigest) {
		fmt.Fprintln(l.out, "Evidence operation refused or incomplete. Check custody authorization, approved paths and storage. Keep all evidence.")
		return 1
	}
	fmt.Fprintf(l.out, "Evidence %s complete. Manifest SHA-256 %s. Disposition remains retain.\n", args[0], receipt.ManifestDigest)
	return 0
}
