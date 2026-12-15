package launcher

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Each archive is copied with only its own volume mounted. The broker,
// import spool and private custody staging paths are never archived.
type custodyStore struct {
	part, name, prefix string
}

var custodyStores = []custodyStore{
	{partCollected, "collected", ""},
	{partRestricted, "restricted", "sealed-originals/"},
}

func (s custodyStore) toolArgs(inst installation, readOnly bool, entrypoint string, command ...string) []string {
	args := evidenceToolArgs(inst, readOnly, entrypoint, command...)
	for i, arg := range args {
		if suffix, ok := strings.CutPrefix(arg, evidenceVolume+":/data/evidence"); ok {
			args[i] = "fartex-" + s.name + ":/data/" + s.name + suffix
			break
		}
	}
	return args
}

func validateCustodyArchives(parts string, inst *installation) error {
	_, err := os.Stat(filepath.Join(parts, partCollected))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if inst != nil && (inst.state != nil && inst.state.Images.Connectors != "") != (err == nil) {
		return errors.New("the backup and installation require matching custody stores")
	}
	// The manifest already enforces either both archives or neither.
	if err == nil {
		for _, s := range custodyStores {
			if err := validateCustodyFile(filepath.Join(parts, s.part), s.prefix); err != nil {
				return err
			}
		}
	}
	return nil
}

func (l *Launcher) restoreCustody(ctx context.Context, inst installation, parts string) error {
	for _, s := range custodyStores {
		file, err := os.Open(filepath.Join(parts, s.part))
		if err != nil {
			return err
		}
		r := l.streamCommand(ctx, file, io.Discard, s.toolArgs(inst, false, "sh", "-ec",
			"umask 077; cd /data/"+s.name+"; find . -mindepth 1 -delete; mkdir -p "+s.prefix+"sha256; tar --no-same-owner --no-same-permissions -xf -")...)
		file.Close()
		if !r.ok() {
			return errors.New("the " + s.name + " originals could not be restored")
		}
	}
	return nil
}
