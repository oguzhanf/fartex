package broker

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	storeFilename = "bindings.v1"
	storeVersion  = "FARTEX-CREDENTIAL-STORE\x01"
	recordVersion = "FARTEX-CREDENTIAL-RECORD\x01"
	maxStoreBytes = 64 << 20
	maxSecretSize = 128 << 10
	maxRevision   = 1<<53 - 1
)

// ErrSealed means the embedded store cannot authenticate its key or state.
var ErrSealed = errors.New("credential store sealed")

var errBindingUnavailable = errors.New("credential binding unavailable")

type bindingLease struct {
	revision  int64
	expiresAt time.Time
	revoked   bool
}

type credentialStore interface {
	put(binding string, secret Secret, expiresAt time.Time) (int64, error)
	delete(binding string) error
	revoke(binding string) error
	lease(binding string) (bindingLease, error)
	use(binding string, revision int64, callback func(Secret) error) error
}

type fileStore struct {
	dir, key, domain, credentialRoot string
}

// The outer manifest authenticates the version, lease metadata and the set of
// current bindings. Its records are individually encrypted so loading or
// modifying other bindings never decrypts their credentials.
type diskState struct {
	Generation [16]byte              `json:"generation"`
	Records    map[string]diskRecord `json:"bindings"`
}

type diskRecord struct {
	Revision   int64     `json:"revision"`
	ExpiresAt  time.Time `json:"expires_at"`
	Revoked    bool      `json:"revoked,omitempty"`
	Ciphertext []byte    `json:"ciphertext,omitempty"`
}

func openFileStore(stateDir, keyFile, domain, credentialRoot string) (credentialStore, error) {
	if stateDir == "" || keyFile == "" {
		return nil, ErrSealed
	}
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, ErrSealed
	}
	dir, err := physicalPath(stateDir)
	if err != nil {
		return nil, ErrSealed
	}
	if credentialRoot == "" {
		credentialRoot = dir
	}
	if !insideDirectory(credentialRoot, dir) {
		return nil, ErrSealed
	}
	// Keep the supplied key path so a protected mount can atomically rotate or
	// remove its path. Check its resolved placement before every use.
	keyFile, err = filepath.Abs(keyFile)
	if err != nil {
		return nil, ErrSealed
	}
	s := &fileStore{dir: dir, key: keyFile, domain: domain, credentialRoot: credentialRoot}
	aead, err := s.cipher()
	if err != nil {
		return nil, err
	}
	if _, err := s.load(aead); err == nil {
		return s, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, ErrSealed
	}
	unlock, err := lockStore(filepath.Join(dir, ".bindings.lock"))
	if err != nil {
		return nil, ErrSealed
	}
	defer unlock()
	if _, err := s.load(aead); err == nil {
		return s, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, ErrSealed
	}
	state := diskState{Records: make(map[string]diskRecord)}
	if _, err := rand.Read(state.Generation[:]); err != nil {
		return nil, ErrSealed
	}
	if err := s.save(aead, state); err != nil {
		return nil, err
	}
	return s, nil
}

func physicalPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(absolute)
}

func insideDirectory(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (s *fileStore) cipher() (cipher.AEAD, error) {
	path, err := physicalPath(s.key)
	if err != nil || insideDirectory(s.credentialRoot, path) {
		return nil, ErrSealed
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, ErrSealed
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != 32 {
		return nil, ErrSealed
	}
	var key [33]byte
	defer clear(key[:])
	n, err := io.ReadFull(file, key[:])
	if n != 32 || !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, ErrSealed
	}
	block, err := aes.NewCipher(key[:32])
	if err != nil {
		return nil, ErrSealed
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, ErrSealed
	}
	return aead, nil
}

func (s *fileStore) load(aead cipher.AEAD) (diskState, error) {
	path := filepath.Join(s.dir, storeFilename)
	file, err := os.Open(path)
	if err != nil {
		if _, statErr := os.Lstat(path); errors.Is(err, fs.ErrNotExist) && errors.Is(statErr, fs.ErrNotExist) {
			return diskState{}, fs.ErrNotExist
		}
		return diskState{}, ErrSealed
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxStoreBytes {
		return diskState{}, ErrSealed
	}
	data, err := io.ReadAll(io.LimitReader(file, maxStoreBytes+1))
	if err != nil || len(data) > maxStoreBytes || !bytes.HasPrefix(data, []byte(storeVersion)) {
		return diskState{}, ErrSealed
	}
	plain, err := aead.Open(nil, nil, data[len(storeVersion):], s.manifestAAD())
	if err != nil {
		return diskState{}, ErrSealed
	}
	defer clear(plain)
	var state diskState
	if err := json.Unmarshal(plain, &state); err != nil || state.Records == nil || state.Generation == [16]byte{} {
		return diskState{}, ErrSealed
	}
	return state, nil
}

func (s *fileStore) manifestAAD() []byte { return []byte(storeVersion + "\x00" + s.domain) }

func credentialAAD(generation [16]byte, binding string, revision int64) []byte {
	aad := []byte(recordVersion)
	aad = append(aad, generation[:]...)
	aad = binary.BigEndian.AppendUint64(aad, uint64(revision))
	return append(aad, binding...)
}

func (s *fileStore) save(aead cipher.AEAD, state diskState) error {
	plain, err := json.Marshal(state)
	if err != nil || len(plain) > maxStoreBytes-len(storeVersion)-aead.Overhead() {
		return ErrSealed
	}
	defer clear(plain)
	data := aead.Seal([]byte(storeVersion), nil, plain, s.manifestAAD())
	if err := atomicStoreWrite(filepath.Join(s.dir, storeFilename), data, nil); err != nil {
		return ErrSealed
	}
	return nil
}

func atomicStoreWrite(path string, data []byte, beforeRename func()) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".bindings-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, err = temp.Write(data)
	if err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if beforeRename != nil {
		beforeRename()
	}
	return replaceAndSync(temp.Name(), path)
}

func (s *fileStore) read() (cipher.AEAD, diskState, error) {
	aead, err := s.cipher()
	if err != nil {
		return nil, diskState{}, err
	}
	state, err := s.load(aead)
	if err != nil {
		return nil, diskState{}, ErrSealed
	}
	return aead, state, nil
}

func (s *fileStore) change(update func(cipher.AEAD, diskState) error) error {
	unlock, err := lockStore(filepath.Join(s.dir, ".bindings.lock"))
	if err != nil {
		return ErrSealed
	}
	defer unlock()
	aead, state, err := s.read()
	if err != nil {
		return err
	}
	if err := update(aead, state); err != nil {
		return err
	}
	return s.save(aead, state)
}

func validBinding(binding string) bool {
	return binding != "" && strings.TrimSpace(binding) == binding && len(binding) <= 1024 && !strings.ContainsAny(binding, "\x00\r\n")
}

func (s *fileStore) put(binding string, secret Secret, expiresAt time.Time) (int64, error) {
	if !validBinding(binding) || len(secret.bytes()) == 0 || len(secret.bytes()) > maxSecretSize ||
		!expiresAt.After(time.Now()) || expiresAt.Year() > 9999 {
		return 0, errBindingUnavailable
	}
	var revision int64
	err := s.change(func(aead cipher.AEAD, state diskState) error {
		previous := state.Records[binding].Revision
		if previous >= maxRevision {
			return errBindingUnavailable
		}
		revision = previous + 1
		if previous == 0 {
			// Keep binding revisions exact in JSON clients and leave headroom for
			// rotation. An empty store never starts at a predictable revision.
			var seed [8]byte
			if _, err := rand.Read(seed[:]); err != nil {
				return ErrSealed
			}
			revision += int64(binary.BigEndian.Uint64(seed[:]) & (1<<52 - 1))
		}
		aad := credentialAAD(state.Generation, binding, revision)
		state.Records[binding] = diskRecord{Revision: revision, ExpiresAt: expiresAt.UTC(),
			Ciphertext: aead.Seal(nil, nil, secret.bytes(), aad)}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return revision, nil
}

func (s *fileStore) delete(binding string) error {
	return s.change(func(_ cipher.AEAD, state diskState) error {
		record := state.Records[binding]
		if len(record.Ciphertext) == 0 {
			return errBindingUnavailable
		}
		// The tombstone keeps only the revision fence.
		state.Records[binding] = diskRecord{Revision: record.Revision, Revoked: true}
		return nil
	})
}

func (s *fileStore) revoke(binding string) error {
	return s.change(func(_ cipher.AEAD, state diskState) error {
		record := state.Records[binding]
		if len(record.Ciphertext) == 0 {
			return errBindingUnavailable
		}
		record.Revoked = true
		state.Records[binding] = record
		return nil
	})
}

func (s *fileStore) lease(binding string) (bindingLease, error) {
	_, state, err := s.read()
	if err != nil {
		return bindingLease{}, err
	}
	record := state.Records[binding]
	if len(record.Ciphertext) == 0 {
		return bindingLease{}, errBindingUnavailable
	}
	return bindingLease{revision: record.Revision, expiresAt: record.ExpiresAt, revoked: record.Revoked}, nil
}

func (s *fileStore) use(binding string, revision int64, callback func(Secret) error) error {
	aead, state, err := s.read()
	if err != nil {
		return err
	}
	record := state.Records[binding]
	if len(record.Ciphertext) == 0 || record.Revision != revision || record.Revoked || !time.Now().Before(record.ExpiresAt) {
		return errBindingUnavailable
	}
	plain, err := aead.Open(nil, nil, record.Ciphertext, credentialAAD(state.Generation, binding, revision))
	if err != nil {
		return ErrSealed
	}
	secret := takeSecret(plain)
	defer secret.Destroy()
	return callback(secret)
}
