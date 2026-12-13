package launcher

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const stateCreationFile = ".fartex-created"

type stateAccessError struct {
	problem string
	fix     string
}

func (e *stateAccessError) Error() string { return e.problem }

func stateHomeFix(err error) string {
	var access *stateAccessError
	if errors.As(err, &access) {
		return access.fix
	}
	return "Use a state folder owned by you with no write access for other users."
}

func (l *Launcher) statePermissionError(err error) int {
	fmt.Fprintln(l.out, err.Error(), stateHomeFix(err))
	return 1
}

func newInstallID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

// recordStateCreation runs only after Fartex makes the directory itself. A
// protected marker binds the install ID to the actual directory, so replacing
// files in a writable directory or copying a marker cannot authorize repair.
func recordStateCreation(home string) error {
	dir, err := os.Open(home)
	if err != nil {
		return err
	}
	defer dir.Close()
	identity, err := stateFileIdentity(dir)
	if err != nil {
		return err
	}
	id, err := newInstallID()
	if err != nil {
		return err
	}
	if err := writeStateFile(home, stateCreationFile, []byte(id+"\n"+identity+"\n"), true); err != nil {
		return err
	}
	return syncStateDir(home)
}

func stateCreationID(dir *os.File, home string) string {
	identity, err := stateFileIdentity(dir)
	if err != nil {
		return ""
	}
	name := filepath.Join(home, stateCreationFile)
	info, err := os.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	file, err := openStateCreationRecord(name)
	if err != nil {
		return ""
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || checkStateFileOwner(file, opened) != nil {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(file, 128))
	if err != nil {
		return ""
	}
	id, recorded, _ := strings.Cut(string(data), "\n")
	if !installIDPattern.MatchString(id) || recorded != identity+"\n" {
		return ""
	}
	return id
}

func recordedStateCreationID(home string) string {
	dir, err := os.Open(home)
	if err != nil {
		return ""
	}
	defer dir.Close()
	return stateCreationID(dir, home)
}

func repairStatePermissions(home string) error {
	info, err := os.Lstat(home)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return errors.New("the state folder must be a real directory")
	}
	var access *stateAccessError
	if err := checkStateOwner(home, info, true); !errors.As(err, &access) {
		return errors.New("Fartex cannot safely fix this state folder's permissions")
	}
	dir, err := openStateHomeForRepair(home)
	if err != nil {
		return err
	}
	defer dir.Close()
	opened, err := dir.Stat()
	if err != nil || !os.SameFile(info, opened) || stateCreationID(dir, home) == "" {
		return errors.New("Fartex could not verify that it created this state folder")
	}
	if err := repairStateHome(dir); err != nil {
		return fmt.Errorf("could not change state folder permissions: %w", err)
	}
	return validateStateHome(home)
}
