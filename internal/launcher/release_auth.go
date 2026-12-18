package launcher

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/oguzhanf/fartex/internal/release"
)

// Read each sidecar once. Parse precisely the bytes whose signature was checked.
func readSidecar(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("missing or invalid %s beside the release file", filepath.Base(path))
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, fmt.Errorf("cannot read %s", filepath.Base(path))
	}
	return data, nil
}

func (l *Launcher) signedChecksum(file, supplied string) (string, error) {
	path := filepath.Join(filepath.Dir(file), "SHA256SUMS")
	data, err := readSidecar(path, 1<<20)
	if err != nil {
		return "", err
	}
	sig, err := readSidecar(path+".minisig", 4096)
	if err != nil {
		return "", err
	}
	if err := l.verifySignature(data, sig, l.info.Version, "stable"); err != nil {
		return "", fmt.Errorf("SHA256SUMS signature refused: %w", err)
	}
	sums, err := release.ParseReleaseSums(string(data))
	if err != nil {
		return "", fmt.Errorf("invalid signed SHA256SUMS: %w", err)
	}
	want, ok := sums[filepath.Base(file)]
	if !ok || supplied != "" && !strings.EqualFold(want, supplied) {
		return "", errors.New("the file name or checksum does not match the signed SHA256SUMS")
	}
	return want, nil
}
