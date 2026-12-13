package launcher

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const backupMACKeyFile = "backup-mac"

func backupMACKey(home string, create bool) ([]byte, error) {
	if home == "" {
		return nil, errors.New("the installation's backup key is unavailable")
	}
	dir := filepath.Join(home, secretsDirName)
	name := filepath.Join(dir, backupMACKeyFile)
	if !journalPath(home, name) {
		return nil, errors.New("the backup key path is outside the installation")
	}
	info, err := os.Lstat(name)
	if err == nil && info.Mode().IsRegular() && info.Size() == 32 {
		return os.ReadFile(name)
	}
	if !create || !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("the installation's backup key cannot be read")
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return nil, err
	}
	if err := writeStateFile(dir, backupMACKeyFile, key[:], true); err != nil {
		return nil, err
	}
	if err := syncStateDir(dir); err != nil {
		return nil, err
	}
	return key[:], nil
}

func backupMAC(home string, meta backupMeta, passphrase string, create bool) ([]byte, error) {
	var key []byte
	var err error
	if meta.Secrets {
		salt, saltErr := hex.DecodeString(meta.MACSalt)
		if saltErr != nil || len(salt) != 16 || passphrase == "" {
			return nil, errors.New("the backup authentication salt or passphrase is missing")
		}
		key, err = pbkdf2.Key(sha256.New, passphrase, salt, pbkdf2Iterations, 32)
	} else {
		key, err = backupMACKey(home, create)
	}
	if err != nil {
		return nil, err
	}
	meta.MAC = ""
	data, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("fartex backup manifest v1\x00"))
	mac.Write(data)
	return mac.Sum(nil), nil
}

func verifyBackupMAC(home string, meta backupMeta, passphrase string) bool {
	want, err := hex.DecodeString(meta.MAC)
	if err != nil || len(want) != sha256.Size {
		return false
	}
	got, err := backupMAC(home, meta, passphrase, false)
	return err == nil && hmac.Equal(got, want)
}

func (l *Launcher) authenticateBackup(home string, meta backupMeta, options backupOptions) (passphrase string, authenticated bool, err error) {
	if meta.Secrets {
		passphrase, err = l.readPassphrase(options.passphraseFile, false)
		if err != nil {
			return "", false, err
		}
	}
	if verifyBackupMAC(home, meta, passphrase) {
		return passphrase, true, nil
	}
	if !options.allowUnauthenticated || !l.stdinTTY() {
		return "", false, errors.New("the backup could not be authenticated. A trusted legacy backup requires --allow-unauthenticated and typed confirmation in a terminal")
	}
	const confirmation = "restore unauthenticated backup"
	fmt.Fprintf(l.out, "Fartex could not authenticate this backup. Type %q to accept it: ", confirmation)
	if l.inReader == nil {
		l.inReader = newLineReader(l.in)
	}
	line, err := l.inReader.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != confirmation {
		return "", false, errors.New("the backup confirmation did not match")
	}
	return passphrase, false, nil
}
