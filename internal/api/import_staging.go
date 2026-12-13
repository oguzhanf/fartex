package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/collector/brokered/importexport"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

const (
	importLifetime      = time.Hour
	importTimeout       = 2 * time.Minute
	importMetadataLimit = 4 << 10
	importPendingDir    = ".incoming"
)

// ImportStaging is the API's write capability for a dedicated private spool.
// The broker opens the same directory independently with read-only access.
type ImportStaging struct {
	root     *os.Root
	inflight chan struct{}
}

func OpenImportStaging(dir string) (*ImportStaging, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err != nil || info.Mode().Perm()&0o027 != 0 {
		root.Close()
		return nil, errors.New("the import staging directory must be private and writable only by its owner")
	}
	if err := root.Mkdir(importPendingDir, 0o700); err != nil && !os.IsExist(err) {
		root.Close()
		return nil, err
	}
	pending, err := root.Lstat(importPendingDir)
	if err != nil || !pending.IsDir() || pending.Mode().Perm()&0o077 != 0 {
		root.Close()
		return nil, errors.New("the import staging temporary directory must be private")
	}
	return &ImportStaging{root: root, inflight: make(chan struct{}, 4)}, nil
}

func (s *ImportStaging) Close() error { return s.root.Close() }

// Maintain removes expired publications and abandoned partial uploads. It
// keeps the receipt in the protected ledger for custody and human history.
func (s *ImportStaging) Maintain(ctx context.Context, db *ledger.DB) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		s.sweep(ctx, db)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *ImportStaging) sweep(ctx context.Context, db *ledger.DB) {
	root, err := s.root.Open(".")
	if err != nil {
		return
	}
	defer root.Close()
	old := time.Now().Add(-importLifetime)
	s.sweepPending(ctx, old)
	for ctx.Err() == nil {
		entries, readErr := root.ReadDir(128)
		ids := make([]string, 0, len(entries))
		for _, entry := range entries {
			id := entry.Name()
			if !evidence.ValidHash(id) || !entry.Type().IsRegular() {
				continue
			}
			if info, err := entry.Info(); err == nil && info.ModTime().Before(old) {
				_ = s.remove(id)
			} else {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
			expired, err := db.ExpiredImports(lookup, ids)
			cancel()
			if err == nil {
				for _, id := range expired {
					_ = s.remove(id)
				}
			}
		}
		if readErr != nil {
			return
		}
	}
}

func (s *ImportStaging) sweepPending(ctx context.Context, old time.Time) {
	dir, err := s.root.Open(importPendingDir)
	if err != nil {
		return
	}
	defer dir.Close()
	for ctx.Err() == nil {
		entries, readErr := dir.ReadDir(128)
		for _, entry := range entries {
			if !entry.Type().IsRegular() || !evidence.ValidHash(entry.Name()) {
				continue
			}
			if info, err := entry.Info(); err == nil && info.ModTime().Before(old) {
				_ = s.root.Remove(path.Join(importPendingDir, entry.Name()))
			}
		}
		if readErr != nil {
			return
		}
	}
}

func (s *ImportStaging) remove(id string) error {
	if !evidence.ValidHash(id) {
		return reach.ErrDenied
	}
	return s.root.Remove(id)
}

func (s *ImportStaging) contains(id string) bool {
	if s == nil || !evidence.ValidHash(id) {
		return false
	}
	info, err := s.root.Lstat(id)
	return err == nil && info.Mode().IsRegular()
}

type importMetadata struct {
	Source        string              `json:"source"`
	Format        importexport.Format `json:"format"`
	Classes       []string            `json:"classes"`
	Size          int64               `json:"size_bytes"`
	SHA256        string              `json:"sha256"`
	SourceReceipt string              `json:"source_receipt"`
	SourceSHA256  string              `json:"source_sha256,omitempty"`
	WindowStart   time.Time           `json:"window_start"`
	WindowEnd     time.Time           `json:"window_end"`
	ExportedAt    time.Time           `json:"exported_at"`
}

func decodeImportMetadata(parts *multipart.Reader) (importMetadata, error) {
	part, err := parts.NextRawPart()
	if err != nil {
		return importMetadata{}, err
	}
	if part.FormName() != "metadata" || part.FileName() != "" || part.Header.Get("Content-Transfer-Encoding") != "" {
		return importMetadata{}, reach.ErrDenied
	}
	data, err := io.ReadAll(io.LimitReader(part, importMetadataLimit+1))
	if err != nil {
		return importMetadata{}, err
	}
	if len(data) > importMetadataLimit {
		return importMetadata{}, reach.ErrBounds
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var meta *importMetadata
	if dec.Decode(&meta) != nil || meta == nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		return importMetadata{}, reach.ErrDenied
	}
	slices.Sort(meta.Classes)
	return *meta, nil
}

func (s *Server) stageImport(w http.ResponseWriter, r *http.Request) {
	caseID, actor, ok := s.reachCase(w, r)
	if !ok {
		return
	}
	staging := s.backend.ImportStaging
	if staging == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "Import staging is unavailable.")
		return
	}
	const maxRequest = importexport.MaxStagedBytes + 32<<10
	if r.ContentLength > maxRequest {
		writeTooLarge(w, importexport.MaxStagedBytes)
		return
	}
	select {
	case staging.inflight <- struct{}{}:
		defer func() { <-staging.inflight }()
	default:
		writeError(w, http.StatusServiceUnavailable, "unavailable", "Import staging is busy. Try again shortly.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequest)
	deadline := time.Now().Add(importTimeout)
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(deadline)
	_ = controller.SetWriteDeadline(deadline.Add(5 * time.Second))
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	r = r.WithContext(ctx)
	parts, err := r.MultipartReader()
	if err != nil {
		writeImportError(w, reach.ErrDenied)
		return
	}
	meta, err := decodeImportMetadata(parts)
	if err != nil {
		writeImportError(w, err)
		return
	}
	if meta.Size > importexport.MaxStagedBytes {
		writeTooLarge(w, importexport.MaxStagedBytes)
		return
	}
	if meta.Size < 1 || !evidence.ValidHash(meta.SHA256) || !reachUTCTime(meta.WindowStart) ||
		!reachUTCTime(meta.WindowEnd) || !reachUTCTime(meta.ExportedAt) || !meta.WindowStart.Before(meta.WindowEnd) {
		writeImportError(w, reach.ErrDenied)
		return
	}
	source, err := s.backend.Ledger.ImportSource(ctx, caseID, actor.ID, meta.Source, meta.Classes, meta.WindowStart, meta.WindowEnd, meta.Size)
	if err != nil {
		if errors.Is(err, ledger.ErrNotFound) || errors.Is(err, reach.ErrDenied) {
			writeNotFound(w, "import source")
		} else {
			writeReachError(w, err)
		}
		return
	}
	var authority reach.Authority
	if json.Unmarshal(source, &authority) != nil {
		writeReachError(w, errors.New("invalid import source registration"))
		return
	}
	part, err := parts.NextRawPart()
	if err != nil || part.FormName() != "file" || part.Header.Get("Content-Transfer-Encoding") != "" {
		writeImportError(w, reach.ErrDenied)
		return
	}
	filename := rawFileName(part)
	receipt := importexport.Receipt{
		StageID: stagingID(), Version: stagingID(), CaseID: caseID, TenantID: authority.Scope.TenantID,
		Source: meta.Source, SourceOwner: authority.Owner, Stager: actor.ID, SourceReceipt: meta.SourceReceipt,
		Format: meta.Format, Classes: meta.Classes, StageSize: meta.Size, StageSHA256: meta.SHA256, SourceSHA256: meta.SourceSHA256,
		WindowStart: meta.WindowStart.UTC(), WindowEnd: meta.WindowEnd.UTC(), ExportedAt: meta.ExportedAt.UTC(),
		SuspectedFilename: strings.ContainsAny(filename, "/\\") || importexport.SuspectedFilename(filename),
	}
	target, err := importexport.ApprovedTarget(receipt, authority.Scope.Target.Purpose)
	if err != nil {
		writeImportError(w, err)
		return
	}
	authority.Scope.Target = target
	authority.Scope.WindowStart, authority.Scope.WindowEnd = receipt.WindowStart, receipt.WindowEnd
	expires := time.Now().UTC().Truncate(time.Microsecond).Add(importLifetime)
	if authority.Scope.ExpiresAt.Before(expires) {
		expires = authority.Scope.ExpiresAt.UTC()
	}
	if retainedUntil := receipt.WindowStart.Add(authority.Retention); retainedUntil.Before(expires) {
		expires = retainedUntil
	}
	if !expires.After(time.Now()) || expires.Before(receipt.WindowEnd) {
		writeNotFound(w, "import source")
		return
	}
	authority.Scope.ExpiresAt = expires
	if err := staging.publish(ctx, parts, part, &receipt); err != nil {
		writeImportError(w, err)
		return
	}
	if session, ok := s.authenticate(w, r); !ok || session.Operator.ID != actor.ID {
		_ = staging.remove(receipt.StageID)
		return
	}
	if err := s.backend.Ledger.RegisterImport(ctx, caseID, actor.ID, receipt, authority, source); err != nil {
		// A lost database connection can leave the commit result unknown.
		// Leave ambiguous publications for the private spool sweep.
		if errors.Is(err, reach.ErrDenied) {
			_ = staging.remove(receipt.StageID)
		}
		writeReachError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"staged_id": receipt.StageID, "expires_at": expires})
}

func stagingID() string {
	var raw [32]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

var errImportStorage = errors.New("import staging unavailable")

func (s *ImportStaging) publish(ctx context.Context, parts *multipart.Reader, part *multipart.Part, receipt *importexport.Receipt) error {
	pending := path.Join(importPendingDir, receipt.StageID)
	file, err := s.root.OpenFile(pending, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return errImportStorage
	}
	defer s.root.Remove(pending)
	defer file.Close()
	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, h), io.LimitReader(part, importexport.MaxStagedBytes+1))
	if size > importexport.MaxStagedBytes {
		return reach.ErrBounds
	}
	if err != nil {
		if errors.Is(err, multipart.ErrMessageTooLarge) {
			return reach.ErrBounds
		}
		return err
	}
	digest := hex.EncodeToString(h.Sum(nil))
	if size != receipt.StageSize || digest != receipt.StageSHA256 || ctx.Err() != nil {
		return reach.ErrDenied
	}
	if _, err := parts.NextRawPart(); err != io.EOF {
		if err != nil {
			return err
		}
		return reach.ErrDenied
	}
	if err := importexport.ValidateStagedFormat(ctx, receipt.Format, file, size); err != nil {
		return err
	}
	receipt.StageSize, receipt.StageSHA256 = size, digest
	if file.Chmod(0o440) != nil || file.Sync() != nil || file.Close() != nil {
		return errImportStorage
	}
	if err := s.root.Link(pending, receipt.StageID); err != nil {
		return errImportStorage
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		dir, err := s.root.Open(".")
		if err == nil {
			err = dir.Sync()
			_ = dir.Close()
		}
		if err != nil {
			_ = s.remove(receipt.StageID)
			return errImportStorage
		}
	}
	return nil
}

func writeImportError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge), errors.Is(err, reach.ErrBounds), errors.Is(err, multipart.ErrMessageTooLarge):
		writeTooLarge(w, importexport.MaxStagedBytes)
	case errors.Is(err, errImportStorage):
		writeError(w, http.StatusServiceUnavailable, "unavailable", "Import staging is unavailable.")
	default:
		badRequest(w, "Send one valid native export with matching metadata, size and SHA-256.")
	}
}
