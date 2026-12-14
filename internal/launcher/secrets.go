package launcher

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	// secretsDirName is the folder of the state directory that holds one file for
	// each database account. Compose gives each file to the services that need it
	// at /run/secrets/<name>, so no password is in an environment variable.
	secretsDirName      = "secrets"
	ownerSecret         = "db_owner"
	reachApprovalSecret = "reach_approval_key"
	// defaultDetectCPUs is the CPU limit of the detection service (FARTEX_DETECT_CPUS
	// in compose.env). Chainsaw reads an event log with many threads; the limit keeps
	// one analysis from taking the whole machine.
	defaultDetectCPUs = 4
)

// The owner password stays in secrets.env. db_owner is a copy for the containers.
var roleSecretNames = [...]string{"db_api", "db_collector", "db_detect", "db_agents", "gateway_key",
	"db_connectors", "db_custody", "broker_key", "custody_seed"}

// This file contains paths only. Source registrations are empty at installation.
const connectorsConfig = `{
  "state_dir": "/data/broker",
  "key_file": "/run/secrets/broker_key",
  "connector_db": {
    "url": "postgresql://fartex_connectors@ledger:5432/fartex?sslmode=disable",
    "password_file": "/run/secrets/db_connectors"
  },
  "custody_db": {
    "url": "postgresql://fartex_custody@ledger:5432/fartex?sslmode=disable",
    "password_file": "/run/secrets/db_custody"
  },
  "approval_key_file": "/run/secrets/reach_approval_key",
  "custody_key_file": "/run/secrets/custody_seed",
  "custody_key_ref": "fartex-custody-v1",
  "restricted_dir": "/data/restricted",
  "evidence_dir": "/data/collected",
  "worker": "connectors-1",
  "ssh_users": {},
  "ssh_ordinary_sha256": {},
  "kubernetes": {}
}
`

var analysisSecretNames = [...]string{"db_normalizer", "db_scanner", "lake_query_key"}

func allRoleSecretNames() []string {
	return slices.Concat(roleSecretNames[:], analysisSecretNames[:])
}

// secrets lists the installation secrets that must be redacted from diagnostics.
func (inst installation) secrets() []string {
	var all []string
	if inst.password != "" {
		all = append(all, inst.password)
	}
	for _, name := range allRoleSecretNames() {
		if value := inst.roleSecrets[name]; value != "" {
			all = append(all, value)
		}
	}
	if inst.approvalKey != "" {
		all = append(all, inst.approvalKey)
	}
	return all
}

// secretsComplete detects installations that must be restarted with a new kit
// file to pick up a newly required secret.
func secretsComplete(home string) bool {
	if info, err := os.Lstat(filepath.Join(home, connectorsFile)); err != nil || !info.Mode().IsRegular() {
		return false
	}
	for _, name := range append([]string{ownerSecret, reachApprovalSecret}, roleSecretNames[:]...) {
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
	for _, name := range allRoleSecretNames() {
		path := filepath.Join(home, secretsDirName, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || (connectorSecret(name) && checkStateOwner(path, info, false) != nil) {
			return nil, errors.New("invalid installation secret file")
		}
		data, err := os.ReadFile(path)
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

// ensureSecretFiles writes the secret files. The owner file always has the
// owner password of secrets.env. A role file that exists is never changed; a
// missing one gets a new random value (first start after the upgrade).
func ensureSecretFiles(home string, inst *installation, analysis ...bool) error {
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
	names := roleSecretNames[:]
	if len(analysis) > 0 && analysis[0] {
		names = allRoleSecretNames()
	}
	for _, name := range names {
		if inst.roleSecrets[name] != "" {
			if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
				if connectorSecret(name) {
					file, err := openStateCreationRecord(filepath.Join(dir, name))
					if err != nil {
						return err
					}
					err = protectContainerSecret(file, name)
					file.Close()
					if err != nil {
						return err
					}
				}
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
	var err error
	inst.approvalKey, err = ensureReachApprovalKey(dir)
	return err
}

// readReachApprovalKey mirrors the API's literal, whitespace-trimmed key format.
func readReachApprovalKey(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("the collection approval key must be a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(data))
	if len(key) < sha256.Size {
		return "", errors.New("the collection approval key is too short")
	}
	return key, nil
}

func ensureReachApprovalKey(dir string) (string, error) {
	path := filepath.Join(dir, reachApprovalSecret)
	key, err := readReachApprovalKey(path)
	if errors.Is(err, os.ErrNotExist) {
		var raw [sha256.Size]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", err
		}
		key = hex.EncodeToString(raw[:])
		return key, writeSecretFile(dir, reachApprovalSecret, key)
	}
	if err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	return key, protectReachApprovalKey(file)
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
	if err := protectContainerSecret(file, name); err != nil {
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

func protectContainerSecret(file *os.File, name string) error {
	if name == reachApprovalSecret || connectorSecret(name) {
		return protectReachApprovalKey(file)
	}
	return shareSecret(file)
}

func connectorSecret(name string) bool {
	return name == "db_connectors" || name == "db_custody" || name == "broker_key" || name == "custody_seed"
}
