package procsec

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// MaxPrivateCopyBytes is the largest secret file that InstallPrivateCopy copies.
// It is the limit of the gateway secret files.
const MaxPrivateCopyBytes = 4096

// InstallPrivateCopy copies the secret file src to dst. The copy is a regular
// file that only its owner can read (mode 0400).
//
// Why it exists: Compose bind-mounts a file secret and, outside swarm, ignores the
// mode, owner and group that the compose file names. Inside the container the file
// is readable by everyone, and the gateway and the agents service refuse a key file
// that group or others can read. Each of them runs as one user in a container of
// its own, and its secret directory is a private tmpfs, so a copy at 0400 in that
// directory is the file that the check wants.
//
// An earlier file at dst is removed first, and a link at dst is replaced, never
// followed. The error names no content of the file.
func InstallPrivateCopy(src, dst string) error {
	if src == "" || dst == "" {
		return errors.New("a secret source and a target path are required")
	}
	info, err := os.Lstat(src)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("the secret file is missing or is not a regular file")
	}
	file, err := os.Open(src)
	if err != nil {
		return errors.New("the secret file could not be read")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return errors.New("the secret file could not be read")
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxPrivateCopyBytes+1))
	if err != nil {
		return errors.New("the secret file could not be read")
	}
	if len(data) > MaxPrivateCopyBytes {
		return errors.New("the secret file is too large")
	}
	if strings.TrimSpace(string(data)) == "" {
		return errors.New("the secret file is empty")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return errors.New("the private secret directory could not be made")
	}
	if existing, err := os.Lstat(dst); err == nil && !existing.IsDir() {
		if err := os.Remove(dst); err != nil {
			return errors.New("an earlier private copy could not be removed")
		}
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400)
	if err != nil {
		return errors.New("the private copy could not be created")
	}
	_, werr := out.Write(data)
	cerr := out.Close()
	if werr != nil || cerr != nil || os.Chmod(dst, 0o400) != nil {
		_ = os.Remove(dst)
		return errors.New("the private copy could not be written")
	}
	return nil
}
