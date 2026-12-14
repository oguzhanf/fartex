package ocsf

import (
	"context"
	"os"
	"path/filepath"
	"sync"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/evidence"
)

type stagingKey struct{}

type stagingAuthority struct {
	input Input
	mu    sync.Mutex
	file  *os.File
}

// WithStagingAuthorization binds a single scratch attempt to an ordinary
// custody object and the same live grant used by Normalize.
func WithStagingAuthorization(ctx context.Context, input Input) context.Context {
	return context.WithValue(ctx, stagingKey{}, &stagingAuthority{input: input})
}

// StageVerified copies the custody-checked object to a generated private path
// under the attempt's scratch directory. It returns a read-only descriptor.
// The caller owns the descriptor and removes the attempt scratch on cleanup.
func StageVerified(ctx context.Context, store *evidence.Store, ref analysis.RawRef, scratchDir string, maxBytes int64) (*os.File, error) {
	authority, _ := ctx.Value(stagingKey{}).(*stagingAuthority)
	if authority == nil || authority.input.Ref != ref {
		return nil, ErrSourceDenied
	}
	if err := checkAuthority(ctx, authority.input); err != nil {
		return nil, err
	}
	if isArchive(ref.Format) && authority.input.Profile != "kubernetes-audit" && authority.input.Profile != "cloudtrail-management" {
		return nil, ErrSourceDenied
	}
	if store == nil || scratchDir == "" || !validObject(ref) {
		return nil, ErrInvalidInput
	}
	if ref.Size > maxBytes || ref.Size > maxSourceBytes {
		return nil, evidence.ErrTooLarge
	}
	authority.mu.Lock()
	defer authority.mu.Unlock()
	if authority.file != nil {
		return nil, ErrInvalidInput
	}
	dir, err := os.MkdirTemp(scratchDir, "normalize-")
	if err != nil {
		return nil, err
	}
	leaf := "source"
	if ref.Format == FormatEVTX {
		leaf = "source.evtx"
	}
	dest := filepath.Join(dir, leaf)
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(dest)
			_ = os.Remove(dir)
		}
	}()
	copied, err := store.CopyToExpect(ctx, ref.SHA256, dest, min(maxBytes, maxSourceBytes), ref.Size)
	if err != nil {
		return nil, err
	}
	if copied != ref.Size {
		return nil, evidence.ErrIntegrity
	}
	if err := checkAuthority(ctx, authority.input); err != nil {
		return nil, err
	}
	file, err := os.Open(dest)
	if err != nil {
		return nil, err
	}
	authority.file, keep = file, true
	return file, nil
}

func authorizedStaged(ctx context.Context, ref analysis.RawRef, file *os.File) bool {
	authority, _ := ctx.Value(stagingKey{}).(*stagingAuthority)
	if authority == nil || authority.input.Ref != ref {
		return false
	}
	authority.mu.Lock()
	defer authority.mu.Unlock()
	return authority.file == file && file != nil
}
