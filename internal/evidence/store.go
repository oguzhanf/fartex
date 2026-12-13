// Package evidence is the content-addressed evidence store and the custody
// chain. Evidence is never changed after it is stored.
//
// A file is stored under its own SHA-256 as
// <dir>/sha256/<aa>/<bb>/<hash>. The original file name is never part of a
// path. Files are written read-only. Every read checks the bytes against the
// hash. All access goes through os.Root, so a symbolic link inside the store
// cannot lead a read or a write out of it.
package evidence

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	// ErrIntegrity means the stored bytes do not match their hash, or the
	// stored file is missing.
	ErrIntegrity = errors.New("the stored evidence does not match its hash")
	// ErrTooLarge means a file is larger than the limit given to Put.
	ErrTooLarge = errors.New("the file is larger than the size limit")
	// ErrBadHash means a value is not a lower-case hexadecimal SHA-256.
	ErrBadHash = errors.New("not a valid SHA-256 hash")
	// ErrHashMismatch means the bytes read do not match the hash the source reported.
	ErrHashMismatch = errors.New("the bytes do not match the hash that was reported for them")
)

var hashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidHash reports whether s is a lower-case hexadecimal SHA-256.
func ValidHash(s string) bool { return hashPattern.MatchString(s) }

// StoredPath is the path of a file below the store directory, with forward slashes.
// It is only ever built from a validated hash.
func StoredPath(hash string) string {
	return "sha256/" + hash[0:2] + "/" + hash[2:4] + "/" + hash
}

type Store struct {
	dir   string
	root  *os.Root
	owner string

	mu   sync.Mutex
	held map[string]int // hash -> uploads that hold it until their database write ends

	hookMu      sync.Mutex
	afterVerify func(hash string)
}

// NewStore opens the store for the API. It is OpenStore with the owner "api".
func NewStore(dir string) (*Store, error) { return OpenStore(dir, "api") }

// OwnerAPI and OwnerCollector name the two programs that share the evidence
// volume.
const (
	OwnerAPI       = "api"
	OwnerCollector = "collector"
)

var ownerPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,15}$`)

// legacyTempAge is how old a temporary file directly in tmp (the layout before
// each program had its own folder) must be before it is removed.
const legacyTempAge = time.Hour

// OpenStore creates the store directories. Every program that writes to the
// directory has an owner name, and keeps its temporary files in tmp/<owner>. At
// start it removes the stale files of its own folder, and only those: another
// program may be writing in its folder at that moment.
func OpenStore(dir, owner string) (*Store, error) {
	if !ownerPattern.MatchString(owner) {
		return nil, errors.New("the store owner name is not valid")
	}
	return openStore(dir, owner, true)
}

// OpenAcquisitionStore opens the separate volume for published M2 originals.
// Multiple executors may share it, so opening it leaves their staging files alone.
func OpenAcquisitionStore(dir string) (*Store, error) {
	return openStore(dir, "acquisition", false)
}

func openStore(dir, owner string, clean bool) (*Store, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for _, sub := range []string{"tmp", path.Join("tmp", owner), "sha256"} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(sub)), 0o700); err != nil {
			return nil, err
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	store := &Store{dir: dir, root: root, owner: owner, held: map[string]int{}}
	if !clean {
		return store, nil
	}
	own := path.Join("tmp", owner)
	tmp, err := root.Open(own)
	if err != nil {
		root.Close()
		return nil, err
	}
	stale, err := tmp.Readdirnames(-1)
	tmp.Close()
	if err != nil {
		root.Close()
		return nil, err
	}
	for _, name := range stale {
		_ = root.RemoveAll(path.Join(own, name))
	}
	store.removeLegacyTemporaryFiles()
	return store, nil
}

// Close releases the store directory.
func (s *Store) Close() error { return s.root.Close() }

// SetAfterVerifyHook installs a function that Open calls after the check of the
// whole file has passed and before the first byte is returned. It exists so a
// test can change the file at that moment. Production code does not set it.
func (s *Store) SetAfterVerifyHook(hook func(hash string)) {
	s.hookMu.Lock()
	defer s.hookMu.Unlock()
	s.afterVerify = hook
}

func (s *Store) hook() func(string) {
	s.hookMu.Lock()
	defer s.hookMu.Unlock()
	return s.afterVerify
}

func (s *Store) hold(hash string) {
	s.mu.Lock()
	s.held[hash]++
	s.mu.Unlock()
}

func (s *Store) release(hash string) {
	s.mu.Lock()
	if s.held[hash]--; s.held[hash] <= 0 {
		delete(s.held, hash)
	}
	s.mu.Unlock()
}

// PutResult describes a stored file. The caller must call Release when the
// ledger write for the file has ended, whether it worked or not.
type PutResult struct {
	Hash string
	Size int64
	// Created is true when no file was stored under this hash and this call stored one.
	Created bool
	// Replaced is true when a file was stored under this hash but its bytes did
	// not match the hash, and this call replaced it with the new, verified bytes.
	Replaced bool

	store *Store
	once  sync.Once
}

// Release ends the claim the result has on its file. It can be called again.
func (r *PutResult) Release() {
	r.once.Do(func() { r.store.release(r.Hash) })
}

// DiscardDecider decides whether a stored file may be removed, and removes it by
// calling remove when it may. The ledger implements it: in one database
// transaction, under a lock for the hash, it checks that no evidence row names
// the hash and then calls remove. Adding evidence takes the same lock, so a row
// cannot be added for a file between the check and the removal.
type DiscardDecider func(ctx context.Context, hash string, remove func() error) (bool, error)

// DiscardIfUnreferenced removes the stored file when the ledger write for it
// failed. It keeps the file when decide says an evidence row uses the hash, and
// when another upload of the same bytes is in progress in this program. It
// reports whether it removed the file. Another program on the same volume is
// covered by decide, which runs in the database.
func (r *PutResult) DiscardIfUnreferenced(ctx context.Context, decide DiscardDecider) (bool, error) {
	s := r.store
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held[r.Hash] > 1 {
		return false, nil
	}
	return decide(ctx, r.Hash, func() error {
		if err := s.root.Remove(StoredPath(r.Hash)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
}

// Put streams r into the store. It hashes while it writes, flushes the file to
// disk, and moves it to its final path. It reads at most maxBytes; a longer
// input gives ErrTooLarge. On any failure nothing is left behind. If the hash
// is already stored, the stored copy is checked: an intact copy is kept and the
// new one removed; a damaged copy is replaced.
func (s *Store) Put(ctx context.Context, r io.Reader, maxBytes int64) (string, int64, error) {
	result, err := s.PutFile(ctx, r, maxBytes)
	if err != nil {
		return "", 0, err
	}
	result.Release()
	return result.Hash, result.Size, nil
}

// PutFile is Put with a result that says whether the file was new, kept or
// replaced, and that holds the file until Release.
func (s *Store) PutFile(ctx context.Context, r io.Reader, maxBytes int64) (*PutResult, error) {
	return s.PutFileExpecting(ctx, r, maxBytes, "")
}

// PutFileExpecting is PutFile for bytes whose hash the source reported. When the
// bytes do not hash to expected, nothing is stored and the error is
// ErrHashMismatch. An empty expected means no expectation.
func (s *Store) PutFileExpecting(ctx context.Context, r io.Reader, maxBytes int64, expected string) (*PutResult, error) {
	if expected != "" && !ValidHash(expected) {
		return nil, ErrBadHash
	}
	var token [12]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, err
	}
	tmpName := path.Join("tmp", s.owner, "put-"+hex.EncodeToString(token[:]))
	tmp, err := s.root.OpenFile(tmpName, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	moved := false
	defer func() {
		if !moved {
			tmp.Close()
			_ = s.root.Remove(tmpName)
		}
	}()

	hasher := sha256.New()
	limited := io.LimitReader(contextReader{ctx: ctx, r: r}, maxBytes+1)
	size, err := io.Copy(io.MultiWriter(tmp, hasher), limited)
	if err != nil {
		return nil, err
	}
	if size > maxBytes {
		return nil, ErrTooLarge
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		return nil, err
	}
	if err := tmp.Chmod(0o444); err != nil {
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}

	hashText := hex.EncodeToString(hasher.Sum(nil))
	if expected != "" && hashText != expected {
		return nil, ErrHashMismatch
	}
	// Claim the hash before looking at the stored copy, so that a failed
	// upload of the same bytes cannot remove the file under this one.
	s.hold(hashText)
	result := &PutResult{Hash: hashText, Size: size, store: s}
	succeeded := false
	defer func() {
		if !succeeded {
			result.Release()
		}
	}()

	final := StoredPath(hashText)
	info, err := s.root.Lstat(final)
	switch {
	case err == nil && info.Mode().IsRegular():
		if sum, _, herr := s.hashFile(ctx, final); herr == nil && sum == hashText {
			succeeded = true
			return result, nil // intact; the deferred cleanup removes the new copy
		} else if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		result.Replaced = true
	case err == nil:
		// A link or a directory where the file belongs.
		if err := s.root.RemoveAll(final); err != nil {
			return nil, err
		}
		result.Replaced = true
	case errors.Is(err, fs.ErrNotExist):
		result.Created = true
	default:
		return nil, err
	}
	if err := s.root.MkdirAll(path.Dir(final), 0o700); err != nil {
		return nil, err
	}
	if err := s.root.Rename(tmpName, final); err != nil {
		return nil, err
	}
	moved = true
	succeeded = true
	s.syncDir(path.Dir(final))
	return result, nil
}

// hashFile reads a stored file through the root and returns its SHA-256 and size.
func (s *Store) hashFile(ctx context.Context, name string) (string, int64, error) {
	file, err := s.root.Open(name)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	sum, size, err := hashReader(ctx, file)
	return sum, size, err
}

func hashReader(ctx context.Context, r io.Reader) (string, int64, error) {
	hasher := sha256.New()
	size, err := io.Copy(hasher, contextReader{ctx: ctx, r: r})
	if err != nil {
		return "", size, err
	}
	return hex.EncodeToString(hasher.Sum(nil)), size, nil
}

// syncDir flushes a directory entry to disk. It is best effort.
func (s *Store) syncDir(dir string) {
	if d, err := s.root.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// syncAcquisition makes a published blob durable before a caller commits its
// receipt. Sync parent entries up through the store root, including an intact
// deduplicated copy that could still be awaiting another publisher's sync.
func (s *Store) syncAcquisition(ctx context.Context, result *PutResult) error {
	file, err := s.open(ctx, result.Hash, result.Size, result.Size)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := file.file.Sync(); err != nil {
		return err
	}
	for dir := path.Dir(StoredPath(result.Hash)); ; dir = path.Dir(dir) {
		if err := syncRootDirectory(s.root, dir); err != nil {
			return err
		}
		if dir == "." {
			return ctx.Err()
		}
	}
}

func syncRootDirectory(root *os.Root, path string) error {
	dir, err := root.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Reader is the content of a stored file. Open checked the whole file before it
// returned, and the reader checks the bytes again as it reads.
type Reader struct {
	file   *os.File
	hasher hash.Hash
	want   string
	size   int64
	read   int64
	ctx    context.Context
}

// Size is the length of the file in bytes, as counted while the file was
// checked. A caller states the length of a response from it.
func (v *Reader) Size() int64 { return v.size }

// Open returns the content of a stored file. It reads the whole file and checks
// it against its hash before it returns, so a caller never starts to send bytes
// that fail the check. The returned reader checks the hash again as it reads. At
// the end it returns ErrIntegrity if the bytes differ from what was checked, so
// a caller that holds back the last chunk until the end never sends bad bytes
// as a complete answer. It never returns more bytes than the checked size.
func (s *Store) Open(ctx context.Context, hash string) (*Reader, error) {
	return s.open(ctx, hash, -1, -1)
}

// OpenRecorded verifies the original against its custody digest and size.
func (s *Store) OpenRecorded(ctx context.Context, hash string, size int64) (*Reader, error) {
	if size < 0 {
		return nil, ErrIntegrity
	}
	return s.open(ctx, hash, size, size)
}

// open is Open with two checks that come before the file is read: the stored
// size must not be above maxBytes (ErrTooLarge) and must equal wantSize
// (ErrIntegrity). A negative value switches a check off. Both read only the
// file system entry, so a huge or swapped file costs no hashing.
func (s *Store) open(ctx context.Context, hash string, maxBytes, wantSize int64) (*Reader, error) {
	if !ValidHash(hash) {
		return nil, ErrBadHash
	}
	name := StoredPath(hash)
	info, err := s.root.Lstat(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: the stored file is missing", ErrIntegrity)
		}
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: the stored path is not a regular file", ErrIntegrity)
	}
	if maxBytes >= 0 && info.Size() > maxBytes {
		return nil, ErrTooLarge
	}
	if wantSize >= 0 && info.Size() != wantSize {
		return nil, fmt.Errorf("%w: the size of the stored file is not the recorded size", ErrIntegrity)
	}
	file, err := s.root.Open(name)
	if err != nil {
		return nil, err
	}
	sum, size, err := hashReader(ctx, file)
	if err != nil {
		file.Close()
		return nil, err
	}
	if sum != hash {
		file.Close()
		return nil, fmt.Errorf("%w: the bytes were changed", ErrIntegrity)
	}
	if hook := s.hook(); hook != nil {
		hook(hash)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		file.Close()
		return nil, err
	}
	return &Reader{file: file, hasher: sha256.New(), want: hash, size: size, ctx: ctx}, nil
}

func (v *Reader) Read(p []byte) (int, error) {
	if err := v.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := v.file.Read(p)
	v.read += int64(n)
	if v.read > v.size {
		return 0, fmt.Errorf("%w: the file grew while it was read", ErrIntegrity)
	}
	_, _ = v.hasher.Write(p[:n])
	if errors.Is(err, io.EOF) {
		if v.read != v.size || hex.EncodeToString(v.hasher.Sum(nil)) != v.want {
			return 0, fmt.Errorf("%w: the bytes changed while they were read", ErrIntegrity)
		}
	}
	return n, err
}

func (v *Reader) Close() error { return v.file.Close() }

// contextReader stops reading when the context is done.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// removeLegacyTemporaryFiles removes the "put-*" files that an older version left
// directly in tmp, once they are old. Younger ones may belong to a process of
// that older version that is still writing.
func (s *Store) removeLegacyTemporaryFiles() {
	tmp, err := s.root.Open("tmp")
	if err != nil {
		return
	}
	entries, err := tmp.ReadDir(-1)
	tmp.Close()
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "put-") {
			continue
		}
		if info, err := entry.Info(); err == nil && time.Since(info.ModTime()) > legacyTempAge {
			_ = s.root.Remove(path.Join("tmp", entry.Name()))
		}
	}
}

// HasBlob reports whether a regular file is stored under hash. It does not read
// the bytes.
func (s *Store) HasBlob(hash string) bool {
	if !ValidHash(hash) {
		return false
	}
	info, err := s.root.Lstat(StoredPath(hash))
	return err == nil && info.Mode().IsRegular()
}

// OpenReadOnly opens a store that is mounted read only, as the detection service
// has it. It creates nothing and removes nothing: it only opens the directory and
// checks that the store is there. Put and Discard do not work on it.
func OpenReadOnly(dir string) (*Store, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	if info, err := root.Stat("sha256"); err != nil || !info.IsDir() {
		root.Close()
		return nil, errors.New("the evidence directory has no sha256 folder: it is not an evidence store")
	}
	return &Store{dir: dir, root: root, owner: "readonly", held: map[string]int{}}, nil
}

// Head returns up to n bytes from the start of a stored file, without a hash
// check. It is for a quick look at the type of a file that is already stored and
// checked. Anything that depends on the bytes must read the file with Open.
func (s *Store) Head(hash string, n int) ([]byte, error) {
	if !ValidHash(hash) {
		return nil, ErrBadHash
	}
	info, err := s.root.Lstat(StoredPath(hash))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: the stored file is missing", ErrIntegrity)
		}
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: the stored path is not a regular file", ErrIntegrity)
	}
	file, err := s.root.Open(StoredPath(hash))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	buf := make([]byte, n)
	got, err := io.ReadFull(file, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return buf[:got], nil
}

// CopyTo copies a stored file to a new file at dest, with the hash checked while
// it is copied: the store checks the whole file first, and the reader checks it
// again to the end. A file larger than maxBytes is refused before anything is
// hashed or written (the size of the stored file is read first). dest must not
// exist; it is created with mode 0600 and removed again if the copy fails. It
// returns the size.
func (s *Store) CopyTo(ctx context.Context, hash, dest string, maxBytes int64) (int64, error) {
	return s.CopyToExpect(ctx, hash, dest, maxBytes, -1)
}

// CopyToExpect is CopyTo with the size that the ledger recorded for the file. A
// stored file of another size is refused with ErrIntegrity before it is hashed:
// it cannot be the file that was recorded. A negative recordedSize skips that check.
func (s *Store) CopyToExpect(ctx context.Context, hash, dest string, maxBytes, recordedSize int64) (int64, error) {
	if maxBytes < 0 {
		maxBytes = 0
	}
	reader, err := s.open(ctx, hash, maxBytes, recordedSize)
	if err != nil {
		return 0, err
	}
	defer reader.Close()
	if reader.Size() > maxBytes {
		return 0, ErrTooLarge
	}
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	written, err := io.Copy(out, reader)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dest)
		return 0, err
	}
	return written, nil
}
