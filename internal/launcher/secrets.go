package launcher

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
)

const (
	// secretsDirName is the folder of the state directory that holds one file for
	// each database account. Compose gives each file to the services that need it
	// at /run/secrets/<name>, so no password is in an environment variable.
	secretsDirName = "secrets"
	ownerSecret    = "db_owner"
	// defaultDetectCPUs is the CPU limit of the detection service (FARTEX_DETECT_CPUS
	// in compose.env). Chainsaw reads an event log with many threads; the limit keeps
	// one analysis from taking the whole machine.
	defaultDetectCPUs = 4
)

// roleSecretNames are the files of the four service accounts of the ledger and the
// key of the model gateway (gateway_key: the agents service sends it, the gateway
// checks it). The owner password stays in secrets.env (an existing installation
// has it there and the database volume was made with it); db_owner is a copy for
// the containers.
var roleSecretNames = [...]string{"db_api", "db_collector", "db_detect", "db_agents", "gateway_key"}

// secrets lists every database password of the installation, for removing them
// from text that is shown to the user.
func (inst installation) secrets() []string {
	var all []string
	if inst.password != "" {
		all = append(all, inst.password)
	}
	for _, name := range roleSecretNames {
		if value := inst.roleSecrets[name]; value != "" {
			all = append(all, value)
		}
	}
	return all
}

// secretsComplete says whether the state directory has all four secret files.
// A directory from before the database roles does not, and the stack that runs
// from it must be started again with the new kit file.
func secretsComplete(home string) bool {
	for _, name := range append([]string{ownerSecret}, roleSecretNames[:]...) {
		if _, err := os.Stat(filepath.Join(home, secretsDirName, name)); err != nil {
			return false
		}
	}
	return true
}

func validSecretValue(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 32
}

// loadRoleSecrets reads the secret files that exist. A file that exists but is
// not 64 hex characters is an error: replacing it would give the service a
// password that its database account does not have.
func loadRoleSecrets(home string) (map[string]string, error) {
	secrets := map[string]string{}
	for _, name := range roleSecretNames {
		data, err := os.ReadFile(filepath.Join(home, secretsDirName, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		value := string(data)
		if !validSecretValue(value) {
			return nil, errors.New("invalid installation password")
		}
		secrets[name] = value
	}
	return secrets, nil
}

// ensureSecretFiles writes the four secret files. The owner file always has the
// owner password of secrets.env. A role file that exists is never changed; a
// missing one gets a new random value (first start after the upgrade).
func ensureSecretFiles(home string, inst *installation) error {
	dir := filepath.Join(home, secretsDirName)
	// The folder is closed to other users of the host. The files are readable by
	// anyone who can open the folder: Compose bind-mounts a single file and
	// ignores its owner and mode outside swarm, so the user of the container (uid
	// 65532, or postgres) must be able to read the file as "other".
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// A folder made by an earlier run keeps its mode; set it again. Windows has no
	// such mode (the files carry an owner-only ACL), so a failure is not an error.
	_ = os.Chmod(dir, 0o700)
	if current, err := os.ReadFile(filepath.Join(dir, ownerSecret)); err != nil || string(current) != inst.password {
		if err := writeSecretFile(dir, ownerSecret, inst.password); err != nil {
			return err
		}
	}
	if inst.roleSecrets == nil {
		inst.roleSecrets = map[string]string{}
	}
	for _, name := range roleSecretNames {
		if inst.roleSecrets[name] != "" {
			if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
				continue
			}
		}
		value := inst.roleSecrets[name]
		if value == "" {
			var raw [32]byte
			if _, err := rand.Read(raw[:]); err != nil {
				return err
			}
			value = hex.EncodeToString(raw[:])
		}
		if err := writeSecretFile(dir, name, value); err != nil {
			return err
		}
		inst.roleSecrets[name] = value
	}
	return nil
}

// writeSecretFile writes value, with no line break, into dir/name. The file is
// written under a temporary name and renamed, so a stop in the middle leaves the
// old file.
func writeSecretFile(dir, name, value string) error {
	file, err := os.CreateTemp(dir, "."+name+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := shareSecret(file); err != nil {
		return err
	}
	if _, err := file.WriteString(value); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dir, name))
}
