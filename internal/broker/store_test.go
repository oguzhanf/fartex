package broker

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const storeCanary = "synthetic-store-credential-canary"

func fileStoreFixture(t *testing.T) (*fileStore, string, string) {
	t.Helper()
	root := t.TempDir()
	keyFile := filepath.Join(root, "key")
	if err := os.WriteFile(keyFile, bytes.Repeat([]byte{0x11}, 32), 0600); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(root, "credentials")
	store, err := openFileStore(stateDir, keyFile, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return store.(*fileStore), keyFile, stateDir
}

func putStoreCanary(t *testing.T, store credentialStore, binding string, expiry time.Time) int64 {
	t.Helper()
	secret := NewSecret([]byte(storeCanary))
	defer secret.Destroy()
	revision, err := store.put(binding, secret, expiry)
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

func checkStoreCanary(t *testing.T, store credentialStore, binding string, revision int64) {
	t.Helper()
	var buffer []byte
	err := store.use(binding, revision, func(secret Secret) error {
		return secret.WithBytes(func(value []byte) error {
			if !bytes.Equal(value, []byte(storeCanary)) {
				t.Fatal("stored credential changed")
			}
			// Save the alias solely to verify that the store clears it after use.
			buffer = value
			return nil
		})
	})
	if err != nil || len(buffer) != len(storeCanary) || !bytes.Equal(buffer, make([]byte, len(buffer))) {
		t.Fatalf("credential use failed or buffer was retained: %v", err)
	}
}

func TestM2CredentialStoreWriteOnlyLifecycle(t *testing.T) {
	store, keyFile, stateDir := fileStoreFixture(t)
	expiry := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	old := putStoreCanary(t, store, "fixture-a", expiry)
	current := putStoreCanary(t, store, "fixture-a", expiry)
	if current <= old {
		t.Fatal("replacement did not advance revision")
	}
	reopened, err := openFileStore(stateDir, keyFile, "", "")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := reopened.lease("fixture-a")
	if err != nil || lease.revision != current || !lease.expiresAt.Equal(expiry) || lease.revoked {
		t.Fatalf("persisted lease mismatch: %+v, %v", lease, err)
	}
	neverRead := func(Secret) error { t.Fatal("inactive credential was decrypted"); return nil }
	if err := reopened.use("fixture-a", old, neverRead); err == nil {
		t.Fatal("old revision was accepted")
	}
	checkStoreCanary(t, reopened, "fixture-a", current)
	if err := store.revoke("fixture-a"); err != nil {
		t.Fatal(err)
	}
	lease, err = reopened.lease("fixture-a")
	if err != nil || !lease.revoked || reopened.use("fixture-a", current, neverRead) == nil {
		t.Fatal("revocation did not survive reopening")
	}
	if err := store.delete("fixture-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.lease("fixture-a"); err == nil || reopened.use("fixture-a", current, neverRead) == nil {
		t.Fatal("deleted credential survived")
	}
	reentered := putStoreCanary(t, reopened, "fixture-a", expiry)
	if reentered <= current || reopened.use("fixture-a", current, neverRead) == nil {
		t.Fatal("re-entry revived the deleted revision")
	}

	stateDir = filepath.Join(filepath.Dir(stateDir), "restored-credential-volume")
	restored, err := openFileStore(stateDir, keyFile, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restored.lease("fixture-a"); err == nil {
		t.Fatal("normal restore did not start empty")
	}
	if revision := putStoreCanary(t, restored, "fixture-a", expiry); revision == reentered || restored.use("fixture-a", reentered, neverRead) == nil {
		t.Fatal("re-entry after normal restore revived an earlier revision")
	}
}

func TestM2CredentialStoreSealsOnInvalidState(t *testing.T) {
	for _, mutation := range []string{"missing-key", "wrong-key", "truncated", "tampered", "record-version"} {
		t.Run(mutation, func(t *testing.T) {
			store, keyFile, stateDir := fileStoreFixture(t)
			path := filepath.Join(stateDir, storeFilename)
			// Even an empty store authenticates its key and version.
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch mutation {
			case "missing-key":
				err = os.Remove(keyFile)
			case "wrong-key":
				err = os.WriteFile(keyFile, bytes.Repeat([]byte{0x22}, 32), 0600)
			case "truncated":
				err = os.WriteFile(path, data[:len(data)/2], 0600)
			case "tampered":
				data[len(data)-1] ^= 1
				err = os.WriteFile(path, data, 0600)
			case "record-version":
				data[len(storeVersion)-1] ^= 1
				err = os.WriteFile(path, data, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if fresh, err := openFileStore(stateDir, keyFile, "", ""); fresh != nil || !errors.Is(err, ErrSealed) {
				t.Fatalf("store did not seal: %v", err)
			}
			if _, err := store.lease("fixture-a"); !errors.Is(err, ErrSealed) {
				t.Fatalf("existing handle did not seal: %v", err)
			}
		})
	}
}

func TestM2CredentialStoreRejectsSwappedRecords(t *testing.T) {
	store, _, _ := fileStoreFixture(t)
	key := bytes.Repeat([]byte{0x11}, 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	for _, substitution := range []string{"binding", "revision", "generation", "ciphertext"} {
		t.Run(substitution, func(t *testing.T) {
			secret := NewSecret([]byte(storeCanary))
			defer secret.Destroy()
			generation := [16]byte{1}
			plainBinding, plainRevision := "fixture-a", int64(1)
			ciphertext := aead.Seal(nil, nil, secret.bytes(), credentialAAD(generation, plainBinding, plainRevision))
			binding, revision := plainBinding, plainRevision
			switch substitution {
			case "binding":
				binding = "fixture-b"
			case "revision":
				revision++
			case "generation":
				generation[0]++
			case "ciphertext":
				ciphertext[len(ciphertext)-1] ^= 1
			}
			state := diskState{Generation: generation, Records: map[string]diskRecord{
				binding: {Revision: revision, ExpiresAt: time.Now().UTC().Add(time.Hour), Ciphertext: ciphertext},
			}}
			if err := store.save(aead, state); err != nil {
				t.Fatal(err)
			}
			if err := store.use(binding, revision, func(Secret) error { t.Fatal("record substitution accepted"); return nil }); !errors.Is(err, ErrSealed) {
				t.Fatalf("record substitution did not seal: %v", err)
			}
		})
	}
}

func TestM2CredentialStoreSurvivesInterruptedRename(t *testing.T) {
	if path := os.Getenv("FARTEX_TEST_STORE_CRASH_FILE"); path != "" {
		_ = atomicStoreWrite(path, []byte("interrupted replacement"), func() { os.Exit(29) })
		os.Exit(30)
	}
	store, keyFile, stateDir := fileStoreFixture(t)
	revision := putStoreCanary(t, store, "fixture-a", time.Now().Add(time.Hour))
	path := filepath.Join(stateDir, storeFilename)
	cmd := exec.Command(os.Args[0], "-test.run=^TestM2CredentialStoreSurvivesInterruptedRename$")
	cmd.Env = append(os.Environ(), "FARTEX_TEST_STORE_CRASH_FILE="+path)
	var status *exec.ExitError
	if err := cmd.Run(); !errors.As(err, &status) || status.ExitCode() != 29 {
		t.Fatalf("writer did not die after syncing staging file: %v", err)
	}
	stages, err := filepath.Glob(filepath.Join(stateDir, ".bindings-*"))
	if err != nil || len(stages) != 1 {
		t.Fatal("interrupted write did not leave its staging file")
	}
	if runtime.GOOS != "windows" {
		for _, file := range append(stages, path) {
			info, err := os.Stat(file)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("credential file is not private")
			}
		}
	}
	reopened, err := openFileStore(stateDir, keyFile, "", "")
	if err != nil {
		t.Fatal(err)
	}
	checkStoreCanary(t, reopened, "fixture-a", revision)
}

func TestM2CredentialStoreRejectsKeyInsideState(t *testing.T) {
	stateDir := t.TempDir()
	keyFile := filepath.Join(stateDir, "key")
	if err := os.WriteFile(keyFile, bytes.Repeat([]byte{0x11}, 32), 0600); err != nil {
		t.Fatal(err)
	}
	if store, err := openFileStore(stateDir, keyFile, "", ""); store != nil || !errors.Is(err, ErrSealed) {
		t.Fatalf("key file inside the state directory was accepted: %v", err)
	}
}

func TestM2CredentialStoreBindsIncarnation(t *testing.T) {
	_, keyFile, _ := fileStoreFixture(t)
	stateDir := filepath.Join(filepath.Dir(keyFile), "incarnation-volume")
	store, err := openFileStore(stateDir, keyFile, "fixture-initial", "")
	if err != nil {
		t.Fatal(err)
	}
	old := putStoreCanary(t, store, "fixture-a", time.Now().Add(time.Hour))
	store, err = openFileStore(stateDir, keyFile, "fixture-initial", "")
	if err != nil {
		t.Fatal(err)
	}
	checkStoreCanary(t, store, "fixture-a", old)
	if wrong, err := openFileStore(stateDir, keyFile, "fixture-restored", ""); wrong != nil || !errors.Is(err, ErrSealed) {
		t.Fatalf("the previously bound volume was accepted by a different incarnation: %v", err)
	}
}

func TestM2CredentialStoreRejectsKeyMovedIntoSiblingIncarnation(t *testing.T) {
	_, keyFile, stateDir := fileStoreFixture(t)
	b, err := NewForIncarnation(stateDir, keyFile, "fixture-current", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	revision := putStoreCanary(t, b.store, "fixture-a", time.Now().Add(time.Hour))
	checkStoreCanary(t, b.store, "fixture-a", revision)
	sibling := filepath.Join(stateDir, "fixture-sibling")
	if err := os.Mkdir(sibling, 0700); err != nil {
		t.Fatal(err)
	}
	movedKey := filepath.Join(sibling, "key")
	if err := os.Rename(keyFile, movedKey); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(movedKey, keyFile); err != nil {
		if runtime.GOOS == "windows" && errors.Is(err, os.ErrPermission) {
			t.Skip("creating symlinks requires additional Windows privileges")
		}
		t.Fatal(err)
	}
	if _, err := b.store.lease("fixture-a"); !errors.Is(err, ErrSealed) {
		t.Fatalf("existing handle did not seal after the key moved into credential state: %v", err)
	}
}

func TestM2CredentialStoreConcurrentWriters(t *testing.T) {
	first, keyFile, stateDir := fileStoreFixture(t)
	second, err := openFileStore(stateDir, keyFile, "", "")
	if err != nil {
		t.Fatal(err)
	}
	const writes = 12
	var wg sync.WaitGroup
	errs := make(chan error, writes)
	for i := range writes {
		store := credentialStore(first)
		if i%2 == 1 {
			store = second
		}
		wg.Go(func() {
			secret := NewSecret([]byte(storeCanary))
			defer secret.Destroy()
			_, err := store.put(fmt.Sprintf("fixture-%02d", i), secret, time.Now().Add(time.Hour))
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := range writes {
		if _, err := second.lease(fmt.Sprintf("fixture-%02d", i)); err != nil {
			t.Fatalf("concurrent write %d lost its binding: %v", i, err)
		}
	}
}

func TestM2BrokerSecretRedaction(t *testing.T) {
	input := []byte(storeCanary)
	secret := NewSecret(input)
	clear(input)
	if err := secret.WithBytes(func(value []byte) error {
		if !bytes.Equal(value, []byte(storeCanary)) {
			t.Fatal("secret constructor did not copy its input")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(secret)
	if err != nil || string(encoded) != `"[redacted]"` {
		t.Fatal("JSON did not redact the credential")
	}
	encoded, err = secret.MarshalText()
	if err != nil || string(encoded) != "[redacted]" {
		t.Fatal("text did not redact the credential")
	}
	for _, pattern := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d", "%p"} {
		// Use a dynamic format specifically to exercise the fmt dispatch paths.
		formatted := fmt.Sprintf(pattern, secret)
		if strings.Contains(formatted, storeCanary) || strings.Contains(formatted, "115 121 110") {
			t.Fatalf("format %s disclosed the credential", pattern)
		}
		if pattern != "%p" && formatted != "[redacted]" {
			t.Fatalf("format %s did not redact the credential", pattern)
		}
	}
	secret.Destroy()
	if err := secret.WithBytes(func(value []byte) error {
		if !bytes.Equal(value, make([]byte, len(value))) {
			t.Fatal("destroy did not clear the credential")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
