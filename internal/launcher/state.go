package launcher

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	kit "github.com/oguzhanf/fartex/deploy/compose"
)

const (
	// ledgerImage is the PostgreSQL image of the kit file, pinned to a minor
	// version. Keep it equal to the image line in deploy/compose/kit.yaml.
	ledgerImage = "postgres:17.12"
	// legacyLedgerImage was the floating image of earlier kit files. A saved
	// state that names it still loads, and is saved again with ledgerImage.
	legacyLedgerImage = "postgres:17"
	apiImage          = "fartex-api:"
	passwordKey       = "FARTEX_DB_PASSWORD="
)

var validImageTag = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`)

type imageTags struct {
	Ledger string `json:"ledger"`
	API    string `json:"api"`
}

type savedState struct {
	Port      int       `json:"port"`
	CreatedAt time.Time `json:"createdAt"`
	Images    imageTags `json:"images"`
}

type installation struct {
	state    *savedState
	password string
}

func stateHome() (string, error) {
	home := os.Getenv("FARTEX_HOME")
	if home == "" {
		home = ".fartex"
	}
	return filepath.Abs(home)
}

func loadInstallation(home string) (installation, error) {
	var inst installation
	data, err := os.ReadFile(filepath.Join(home, "state.json"))
	switch {
	case err == nil:
		var state savedState
		if err := json.Unmarshal(data, &state); err != nil {
			return inst, err
		}
		release, hasImage := strings.CutPrefix(state.Images.API, apiImage)
		if !validPort(state.Port) || state.CreatedAt.IsZero() || (state.Images.Ledger != ledgerImage && state.Images.Ledger != legacyLedgerImage) ||
			!hasImage || !validImageTag.MatchString(release) {
			return inst, errors.New("invalid installation state")
		}
		inst.state = &state
	case !errors.Is(err, os.ErrNotExist):
		return inst, err
	}

	data, err = os.ReadFile(filepath.Join(home, "secrets.env"))
	if errors.Is(err, os.ErrNotExist) && inst.state == nil {
		return inst, nil
	}
	if err != nil {
		return inst, err
	}
	value, ok := strings.CutPrefix(strings.TrimSpace(string(data)), passwordKey)
	decoded, err := hex.DecodeString(value)
	if !ok || err != nil || len(decoded) != 32 {
		return inst, errors.New("invalid installation password")
	}
	inst.password = value
	return inst, nil
}

func saveInstallation(home string, inst installation, port int, release string) (installation, error) {
	state := savedState{
		Port:      port,
		CreatedAt: time.Now().UTC(),
		Images:    imageTags{Ledger: ledgerImage, API: apiImage + release},
	}
	if inst.state != nil {
		state = *inst.state
		state.Images.Ledger = ledgerImage
		state.Port = port
		release = strings.TrimPrefix(state.Images.API, apiImage)
	}
	if !validPort(port) || !validImageTag.MatchString(release) {
		return inst, errors.New("invalid portal port or image tag")
	}
	if inst.password == "" {
		var secret [32]byte
		if _, err := rand.Read(secret[:]); err != nil {
			return inst, err
		}
		inst.password = hex.EncodeToString(secret[:])
		if err := writeStateFile(home, "secrets.env", []byte(passwordKey+inst.password+"\n"), true); err != nil {
			return inst, err
		}
	}
	if err := writeStateFile(home, "kit.yaml", []byte(kit.Kit), false); err != nil {
		return inst, err
	}
	env := fmt.Appendf(nil, "FARTEX_VERSION=%s\nFARTEX_PORT=%d\n", release, port)
	if err := writeStateFile(home, "compose.env", env, false); err != nil {
		return inst, err
	}
	if inst.state == nil || *inst.state != state {
		data, err := json.MarshalIndent(state, "", "  ")
		if err != nil {
			return inst, err
		}
		if err := writeStateFile(home, "state.json", append(data, '\n'), false); err != nil {
			return inst, err
		}
	}
	inst.state = &state
	return inst, nil
}

func writeStateFile(home, name string, data []byte, secret bool) error {
	file, err := os.CreateTemp(home, "."+name+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if secret {
		if err := protectSecret(file); err != nil {
			return err
		}
	}
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(home, name))
}

func lockInstallation(home string) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(home, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(file); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}
