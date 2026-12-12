package evidence_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/oguzhanf/fartex/internal/evidence"
)

func sha(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func newStore(t *testing.T) (*evidence.Store, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "evidence")
	store, err := evidence.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return store, dir
}

// regularFiles lists every regular file under dir, tmp included.
func regularFiles(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func readAll(t *testing.T, store *evidence.Store, hash string) ([]byte, error) {
	t.Helper()
	reader, err := store.Open(context.Background(), hash)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(reader)
}

func TestPutOpenRoundTrip(t *testing.T) {
	store, dir := newStore(t)
	data := []byte("evidence bytes\nsecond line\x00\xff")
	hash, size, err := store.Put(context.Background(), bytes.NewReader(data), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if hash != sha(data) || size != int64(len(data)) {
		t.Fatalf("Put = %s, %d; want %s, %d", hash, size, sha(data), len(data))
	}
	want := filepath.Join(dir, "sha256", hash[:2], hash[2:4], hash)
	info, err := os.Stat(want)
	if err != nil {
		t.Fatalf("the file is not at the expected path: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o444 {
		t.Errorf("stored file mode = %v, want read-only 0444", info.Mode().Perm())
	}
	if evidence.StoredPath(hash) != filepath.ToSlash(filepath.Join("sha256", hash[:2], hash[2:4], hash)) {
		t.Errorf("StoredPath = %q", evidence.StoredPath(hash))
	}
	got, err := readAll(t, store, hash)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("Open returned %q, %v", got, err)
	}
	if files := regularFiles(t, dir); len(files) != 1 {
		t.Errorf("files after Put = %v, want only the stored file", files)
	}
}

func TestPutEmptyFile(t *testing.T) {
	store, _ := newStore(t)
	hash, size, err := store.Put(context.Background(), strings.NewReader(""), 10)
	if err != nil || size != 0 || hash != sha(nil) {
		t.Fatalf("Put(empty) = %s, %d, %v", hash, size, err)
	}
	if got, err := readAll(t, store, hash); err != nil || len(got) != 0 {
		t.Fatalf("Open(empty) = %q, %v", got, err)
	}
}

func TestPutRejectsOverLimit(t *testing.T) {
	store, dir := newStore(t)
	if _, _, err := store.Put(context.Background(), bytes.NewReader(make([]byte, 11)), 10); !errors.Is(err, evidence.ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	if files := regularFiles(t, dir); len(files) != 0 {
		t.Fatalf("an over-limit upload left files: %v", files)
	}
	// Exactly the limit is accepted.
	if _, size, err := store.Put(context.Background(), bytes.NewReader(make([]byte, 10)), 10); err != nil || size != 10 {
		t.Fatalf("a file of exactly the limit: %d, %v", size, err)
	}
}

type failingReader struct {
	data []byte
	err  error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func TestInterruptedPutLeavesNothing(t *testing.T) {
	store, dir := newStore(t)
	boom := errors.New("connection reset")
	reader := &failingReader{data: bytes.Repeat([]byte("x"), 100000), err: boom}
	if _, _, err := store.Put(context.Background(), reader, 1<<20); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the reader error", err)
	}
	if files := regularFiles(t, dir); len(files) != 0 {
		t.Fatalf("an interrupted upload left files: %v", files)
	}
	// An early EOF from the network is also an interruption, not a short file.
	reader = &failingReader{data: []byte("partial"), err: io.ErrUnexpectedEOF}
	if _, _, err := store.Put(context.Background(), reader, 1<<20); err == nil {
		t.Fatal("an unexpected EOF must fail the upload")
	}
	if files := regularFiles(t, dir); len(files) != 0 {
		t.Fatalf("files left after an unexpected EOF: %v", files)
	}
}

func TestCancelledPutLeavesNothing(t *testing.T) {
	store, dir := newStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := store.Put(ctx, bytes.NewReader([]byte("data")), 100); err == nil {
		t.Fatal("a cancelled context must fail Put")
	}
	if files := regularFiles(t, dir); len(files) != 0 {
		t.Fatalf("files left after cancel: %v", files)
	}
}

func TestOpenDetectsAlteredBytes(t *testing.T) {
	store, dir := newStore(t)
	data := []byte("original evidence content")
	hash, _, err := store.Put(context.Background(), bytes.NewReader(data), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, evidence.StoredPath(hash))

	// Same size, one byte changed.
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	altered := append([]byte(nil), data...)
	altered[3] ^= 0x01
	if err := os.WriteFile(path, altered, 0o600); err != nil {
		t.Fatal(err)
	}
	reader, err := store.Open(context.Background(), hash)
	if !errors.Is(err, evidence.ErrIntegrity) {
		if reader != nil {
			reader.Close()
		}
		t.Fatalf("altered bytes: err = %v, want ErrIntegrity", err)
	}
	if reader != nil {
		t.Fatal("Open must not return content that failed the check")
	}

	// Truncated.
	if err := os.WriteFile(path, data[:5], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Open(context.Background(), hash); !errors.Is(err, evidence.ErrIntegrity) {
		t.Fatalf("truncated file: err = %v, want ErrIntegrity", err)
	}

	// Missing.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Open(context.Background(), hash); !errors.Is(err, evidence.ErrIntegrity) {
		t.Fatalf("missing file: err = %v, want ErrIntegrity", err)
	}
}

func TestOpenRejectsBadHashes(t *testing.T) {
	store, _ := newStore(t)
	for _, hash := range []string{
		"", "abc", "../../etc/passwd", strings.Repeat("A", 64), strings.Repeat("g", 64),
		strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("a", 62) + "/.",
	} {
		_, err := store.Open(context.Background(), hash)
		if !errors.Is(err, evidence.ErrBadHash) {
			t.Errorf("Open(%q) err = %v, want ErrBadHash", hash, err)
		}
	}
}

func TestSameContentStoredOnce(t *testing.T) {
	store, dir := newStore(t)
	data := []byte("the same bytes")
	first, _, err := store.Put(context.Background(), bytes.NewReader(data), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	second, size, err := store.Put(context.Background(), bytes.NewReader(data), 1<<20)
	if err != nil || second != first || size != int64(len(data)) {
		t.Fatalf("second Put = %s, %d, %v", second, size, err)
	}
	files := regularFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("stored files = %v, want exactly one (temporary file removed)", files)
	}
	if got, err := readAll(t, store, first); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("content after the second Put: %q, %v", got, err)
	}
}

func storedPath(dir, hash string) string {
	return filepath.Join(dir, filepath.FromSlash(evidence.StoredPath(hash)))
}

// overwrite changes bytes of a stored file in place, as damage on disk would.
func overwrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOpenReportsTheVerifiedSize(t *testing.T) {
	store, _ := newStore(t)
	data := bytes.Repeat([]byte("size"), 5000)
	hash, _, err := store.Put(context.Background(), bytes.NewReader(data), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := store.Open(context.Background(), hash)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if reader.Size() != int64(len(data)) {
		t.Fatalf("Size = %d, want %d", reader.Size(), len(data))
	}
}

// TestReaderFailsAtTheEndWhenBytesChangeAfterTheCheck: the check before the
// first byte passes, then the file changes. The reader still gives ErrIntegrity,
// at the end, so a caller that holds back the last chunk never sends it.
func TestReaderFailsAtTheEndWhenBytesChangeAfterTheCheck(t *testing.T) {
	store, dir := newStore(t)
	data := bytes.Repeat([]byte("0123456789"), 30000)
	hash, _, err := store.Put(context.Background(), bytes.NewReader(data), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	store.SetAfterVerifyHook(func(string) {
		altered := append([]byte(nil), data...)
		altered[len(altered)-1] ^= 1
		overwrite(t, storedPath(dir, hash), altered)
	})
	reader, err := store.Open(context.Background(), hash)
	if err != nil {
		t.Fatalf("the check before the change must pass: %v", err)
	}
	defer reader.Close()
	got, err := io.ReadAll(reader)
	if !errors.Is(err, evidence.ErrIntegrity) {
		t.Fatalf("ReadAll = %d bytes, %v; want ErrIntegrity", len(got), err)
	}
}

func TestPutReplacesADamagedStoredCopy(t *testing.T) {
	store, dir := newStore(t)
	ctx := context.Background()
	data := []byte("good evidence bytes")
	first, err := store.PutFile(ctx, bytes.NewReader(data), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	if !first.Created || first.Replaced {
		t.Fatalf("first Put: created=%v replaced=%v", first.Created, first.Replaced)
	}

	// An intact copy is kept and not rewritten.
	before, _ := os.Stat(storedPath(dir, first.Hash))
	again, err := store.PutFile(ctx, bytes.NewReader(data), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Release()
	after, _ := os.Stat(storedPath(dir, first.Hash))
	if again.Created || again.Replaced || !os.SameFile(before, after) {
		t.Fatalf("an intact copy must be kept: created=%v replaced=%v", again.Created, again.Replaced)
	}

	// A damaged copy is replaced by the new, verified bytes, and the caller is told.
	overwrite(t, storedPath(dir, first.Hash), []byte("damaged!!!!!!!!!!!!"))
	healed, err := store.PutFile(ctx, bytes.NewReader(data), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer healed.Release()
	if !healed.Replaced || healed.Created {
		t.Fatalf("a damaged copy: created=%v replaced=%v, want replaced", healed.Created, healed.Replaced)
	}
	if got, err := readAll(t, store, first.Hash); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("after the replacement: %q, %v", got, err)
	}
	if files := regularFiles(t, dir); len(files) != 1 {
		t.Fatalf("files after the replacement = %v, want one", files)
	}

	// A copy that is missing is stored again; that is not a replacement.
	if err := os.Remove(storedPath(dir, first.Hash)); err != nil {
		t.Fatal(err)
	}
	fresh, err := store.PutFile(ctx, bytes.NewReader(data), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Release()
	if !fresh.Created || fresh.Replaced {
		t.Fatalf("a missing copy: created=%v replaced=%v", fresh.Created, fresh.Replaced)
	}
}

func TestConcurrentPutOfTheSameContent(t *testing.T) {
	store, dir := newStore(t)
	data := bytes.Repeat([]byte("same"), 100000)
	const workers = 16
	var wg sync.WaitGroup
	hashes := make(chan string, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hash, size, err := store.Put(context.Background(), bytes.NewReader(data), 1<<20)
			if err != nil || size != int64(len(data)) {
				t.Errorf("Put = %s, %d, %v", hash, size, err)
			}
			hashes <- hash
		}()
	}
	wg.Wait()
	close(hashes)
	for hash := range hashes {
		if hash != sha(data) {
			t.Errorf("hash = %s", hash)
		}
	}
	files := regularFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("stored files = %v, want exactly one and no temporary file", files)
	}
	if got, err := readAll(t, store, sha(data)); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("content after concurrent puts: %v", err)
	}
}

func TestDiscardRemovesOnlyUnreferencedUnheldContent(t *testing.T) {
	store, dir := newStore(t)
	ctx := context.Background()
	data := []byte("discard me")
	exists := func() bool { _, err := os.Lstat(storedPath(dir, sha(data))); return err == nil }
	// decide is what the ledger does: it removes the file only when no row names it.
	never := func(ctx context.Context, hash string, remove func() error) (bool, error) { return true, remove() }
	always := func(ctx context.Context, hash string, remove func() error) (bool, error) { return false, nil }

	put, err := store.PutFile(ctx, bytes.NewReader(data), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	// Another evidence row names the hash: keep the file.
	if removed, err := put.DiscardIfUnreferenced(ctx, always); err != nil || removed || !exists() {
		t.Fatalf("a referenced file: removed=%v err=%v exists=%v", removed, err, exists())
	}
	// Another upload of the same bytes is in progress: keep the file.
	other, err := store.PutFile(ctx, bytes.NewReader(data), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if removed, err := put.DiscardIfUnreferenced(ctx, never); err != nil || removed || !exists() {
		t.Fatalf("a file another upload holds: removed=%v err=%v exists=%v", removed, err, exists())
	}
	other.Release()
	// Nothing names it and nobody else holds it: remove it.
	if removed, err := put.DiscardIfUnreferenced(ctx, never); err != nil || !removed || exists() {
		t.Fatalf("an unreferenced file: removed=%v err=%v exists=%v", removed, err, exists())
	}
	put.Release()
	if files := regularFiles(t, dir); len(files) != 0 {
		t.Fatalf("files left: %v", files)
	}
}

// TestStoreDoesNotFollowSymlinkedDirectories: a symbolic link in place of a
// store directory must not lead a write or a read out of the store.
func TestStoreDoesNotFollowSymlinkedDirectories(t *testing.T) {
	store, dir := newStore(t)
	outside := t.TempDir()
	data := []byte("symlink escape attempt")
	hash := sha(data)

	// The directory for this hash is a link to a directory outside the store.
	if err := os.Symlink(outside, filepath.Join(dir, "sha256", hash[:2])); err != nil {
		t.Skipf("symbolic links are not available here: %v", err)
	}
	if _, _, err := store.Put(context.Background(), bytes.NewReader(data), 1<<20); err == nil {
		t.Fatal("Put went through a symbolic link that leaves the store")
	}
	if files := regularFiles(t, outside); len(files) != 0 {
		t.Fatalf("a file was written outside the store: %v", files)
	}
	if files := regularFiles(t, filepath.Join(dir, "tmp")); len(files) != 0 {
		t.Fatalf("a failed Put left temporary files: %v", files)
	}

	// A file outside, at the path the link leads to, is not served.
	if err := os.MkdirAll(filepath.Join(outside, hash[2:4]), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, hash[2:4], hash), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if reader, err := store.Open(context.Background(), hash); err == nil {
		reader.Close()
		t.Fatal("Open served a file through a symbolic link that leaves the store")
	}
}
