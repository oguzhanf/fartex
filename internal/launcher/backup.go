package launcher

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	backupSchema     = 1
	backupExtension  = ".fxbak"
	secretsMagic     = "FXSEC1"
	pbkdf2Iterations = 600000
	minPassphrase    = 12
)

type backupPart struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type backupMeta struct {
	Schema  int          `json:"schema"`
	Version string       `json:"version"`
	Created time.Time    `json:"created"`
	Project string       `json:"project"`
	Secrets bool         `json:"secrets"`
	Parts   []backupPart `json:"parts"`
	MACSalt string       `json:"macSalt,omitempty"`
	MAC     string       `json:"mac,omitempty"`
}

const (
	partLedger     = "ledger.dump"
	partEvidence   = "evidence.tar"
	partCollected  = "collected.tar"
	partRestricted = "restricted.tar"
	partLake       = "lake.tar"
	partConfig     = "config.tar"
	partSecrets    = "secrets.enc"
)

// configFiles are the files of the state folder that hold no secret and that a
// restore needs to start the same installation.
var configFiles = []string{"state.json", "compose.env", "kit.yaml", "podman.yaml", "endpoint.yaml", "model.yaml",
	analysisFile, analysisPodmanFile,
	filepath.Join(modelDirName, providerFileName), filepath.Join(modelDirName, qualificationName)}

type backupOptions struct {
	out, passphraseFile, in string
	withSecrets, yes        bool
	verifyOnly              bool
	allowUnauthenticated    bool
}

func (l *Launcher) cmdBackup(ctx context.Context, args []string) int {
	var o backupOptions
	flags := flag.NewFlagSet("backup", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&o.out, "out", "", "")
	flags.BoolVar(&o.withSecrets, "with-secrets", false, "")
	flags.StringVar(&o.passphraseFile, "passphrase-file", "", "")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		fmt.Fprintln(l.out, "Usage: fartex backup [--out FILE] [--with-secrets [--passphrase-file FILE]]")
		return 2
	}
	home, inst, ok := l.installedHome(ctx)
	if !ok {
		return 1
	}
	if o.out == "" {
		o.out = filepath.Join(home, "backups", "fartex-"+time.Now().UTC().Format("20060102T150405Z")+backupExtension)
	}
	passphrase := ""
	if o.withSecrets {
		var err error
		if passphrase, err = l.readPassphrase(o.passphraseFile, true); err != nil {
			fmt.Fprintln(l.out, err.Error())
			return 1
		}
	}
	lock, err := lockInstallation(home)
	if err != nil {
		return l.lockError()
	}
	defer lock.Close()
	inst, err = loadInstallation(home)
	if err != nil || inst.state == nil {
		return l.stateError()
	}
	if err := l.createBackup(ctx, home, inst, o.out, passphrase); err != nil {
		fmt.Fprintf(l.out, "The backup failed: %s. No backup file was written.\n", redact(err.Error(), inst.secrets()...))
		return 1
	}
	info, _ := os.Stat(o.out)
	fmt.Fprintf(l.out, "Backup written to %s (%d bytes).\n", o.out, info.Size())
	if o.withSecrets {
		fmt.Fprintln(l.out, "The secrets in it are encrypted with your passphrase. Without the passphrase they cannot be recovered.")
	} else {
		fmt.Fprintln(l.out, "It holds the database, the evidence and the configuration, and no secrets. The evidence is not encrypted: keep the file as safe as the evidence.")
	}
	return 0
}

// installedHome returns the state folder of an installation and sets the runtime.
func (l *Launcher) installedHome(ctx context.Context) (string, installation, bool) {
	home, err := stateHome()
	if err != nil {
		fmt.Fprintln(l.out, "The Fartex state directory could not be located. Set FARTEX_HOME to a valid directory.")
		return "", installation{}, false
	}
	inst, err := loadInstallation(home)
	if err != nil {
		l.stateError()
		return "", inst, false
	}
	if inst.state == nil {
		fmt.Fprintln(l.out, "Fartex is not installed with this state folder. Run fartex install first, or set FARTEX_HOME to the right folder.")
		return "", inst, false
	}
	if !l.runtimeRunning(ctx) {
		fmt.Fprintln(l.out, l.rtName()+" does not answer. Start it, then run the command again. Run fartex doctor for the details.")
		return "", inst, false
	}
	if err := l.projectOwner(ctx, home, inst, false); err != nil {
		fmt.Fprintln(l.out, "Fartex could not verify ownership of the project.")
		return "", inst, false
	}
	return home, inst, true
}

func (l *Launcher) readPassphrase(file string, confirm bool) (string, error) {
	var value string
	switch {
	case file != "":
		data, err := os.ReadFile(file)
		if err != nil {
			return "", errors.New("the passphrase file cannot be read")
		}
		value = strings.TrimRight(string(data), "\r\n")
	case l.stdinTTY():
		first, err := l.hiddenPrompt(l.out, "Passphrase for the secrets: ")
		if err != nil {
			return "", errors.New("no passphrase was given")
		}
		if confirm {
			second, err := l.hiddenPrompt(l.out, "Type it again: ")
			if err != nil || first != second {
				return "", errors.New("the two passphrases are not the same")
			}
		}
		value = first
	default:
		return "", errors.New("a passphrase is needed. Give --passphrase-file FILE, or run in a terminal")
	}
	if len(value) < minPassphrase {
		return "", fmt.Errorf("the passphrase must have at least %d characters", minPassphrase)
	}
	return value, nil
}

// createBackup writes one file. The parts are written to a private folder next
// to it first, and the file appears only when all of them are complete.
func (l *Launcher) createBackup(ctx context.Context, home string, inst installation, out, passphrase string) error {
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		return errors.New("the folder for the backup cannot be created")
	}
	work, err := os.MkdirTemp(filepath.Dir(out), ".fartex-backup-")
	if err != nil {
		return errors.New("a temporary folder cannot be created next to the backup file")
	}
	defer os.RemoveAll(work)
	meta := backupMeta{Schema: backupSchema, Version: strings.TrimPrefix(inst.state.Images.API, apiImage), Created: time.Now().UTC(), Project: projectName}

	add := func(name string, write func(io.Writer) error) error {
		path := filepath.Join(work, name)
		file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		hash := sha256.New()
		counter := &countWriter{}
		err = write(io.MultiWriter(file, hash, counter))
		if cerr := file.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		meta.Parts = append(meta.Parts, backupPart{Name: name, SHA256: hex.EncodeToString(hash.Sum(nil)), Size: counter.n})
		return nil
	}
	if err := add(partLedger, func(w io.Writer) error {
		r := l.streamCommand(ctx, nil, w, l.composeArgs(home, "exec", "-T", "ledger", "pg_dump", "-U", "fartex", "-d", "fartex",
			"--format=custom", "--no-owner")...)
		if !r.ok() {
			return fmt.Errorf("the database dump failed: %s", firstLine(r.stderr))
		}
		return nil
	}); err != nil {
		return err
	}
	if err := add(partEvidence, func(w io.Writer) error {
		r := l.streamCommand(ctx, nil, w, evidenceToolArgs(inst, true, "bash", "-e", "-o", "pipefail", "-c",
			"cd /data/evidence; find . -type f -printf '%P\\0' | tar -cf - --null --hard-dereference -T -")...)
		if !r.ok() {
			return fmt.Errorf("the evidence could not be copied: %s", firstLine(r.stderr))
		}
		return nil
	}); err != nil {
		return err
	}
	if inst.state.Images.Connectors != "" {
		for _, store := range custodyStores {
			if err := add(store.part, func(w io.Writer) error {
				r := l.streamCommand(ctx, nil, w, store.toolArgs(inst, true, "bash", "-e", "-o", "pipefail", "-c",
					"cd /data/"+store.name+"; find "+store.prefix+"sha256 -type f -print0 | tar -cf - --null --no-recursion --verbatim-files-from --hard-dereference -T -")...)
				if !r.ok() {
					return errors.New("the " + store.name + " originals could not be copied")
				}
				return nil
			}); err != nil {
				return err
			}
			if err := validateCustodyFile(filepath.Join(work, store.part), store.prefix); err != nil {
				return err
			}
		}
	}
	if inst.roleSecrets[analysisSecretNames[0]] != "" && l.hasLakeVolume(ctx) {
		if err := add(partLake, func(w io.Writer) error {
			r := l.streamCommand(ctx, nil, w, lakeToolArgs(inst, true, "bash", "-e", "-o", "pipefail", "-c",
				"cd /data/lake; find . -maxdepth 1 -type f -name '*.parquet' -printf '%P\\0' | tar -cf - --null --verbatim-files-from --hard-dereference -T -")...)
			if !r.ok() {
				return errors.New("the derived lake could not be copied")
			}
			return nil
		}); err != nil {
			fmt.Fprintln(l.out, "The backup includes case and custody data. The derived lake could not be copied.")
		}
	}
	if err := add(partConfig, func(w io.Writer) error { return writeConfigTar(w, home) }); err != nil {
		return err
	}
	if passphrase != "" {
		meta.Secrets = true
		var salt [16]byte
		if _, err := rand.Read(salt[:]); err != nil {
			return err
		}
		meta.MACSalt = hex.EncodeToString(salt[:])
		if err := add(partSecrets, func(w io.Writer) error {
			var plain bytes.Buffer
			if err := writeSecretsTar(&plain, home); err != nil {
				return err
			}
			return encryptSecrets(w, plain.Bytes(), passphrase)
		}); err != nil {
			return err
		}
	}
	mac, err := backupMAC(home, meta, passphrase, true)
	if err != nil {
		return err
	}
	meta.MAC = hex.EncodeToString(mac)
	file, err := os.CreateTemp(filepath.Dir(out), ".fartex-backup-*.partial")
	if err != nil {
		return errors.New("the backup file cannot be created")
	}
	defer os.Remove(file.Name())
	if err := protectSecret(file); err != nil {
		file.Close()
		return err
	}
	tw := tar.NewWriter(file)
	metaData, _ := json.MarshalIndent(meta, "", "  ")
	werr := writeTarBytes(tw, "backup.json", append(metaData, '\n'))
	for _, part := range meta.Parts {
		if werr == nil {
			werr = writeTarFile(tw, filepath.Join(work, part.Name), part.Name)
		}
	}
	if werr == nil {
		werr = tw.Close()
	}
	if werr == nil {
		werr = file.Sync()
	}
	if cerr := file.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return werr
	}
	return os.Rename(file.Name(), out)
}

func (l *Launcher) hasLakeVolume(ctx context.Context) bool {
	_, _, volumes, ok := l.projectResources(ctx)
	return ok && slices.Contains(volumes, lakeVolume)
}

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

func writeTarBytes(tw *tar.Writer, name string, data []byte) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

func writeTarFile(tw *tar.Writer, path, name string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: info.Size(), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err = io.Copy(tw, file)
	return err
}

func writeConfigTar(w io.Writer, home string) error {
	tw := tar.NewWriter(w)
	for _, name := range configFiles {
		data, err := os.ReadFile(filepath.Join(home, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := writeTarBytes(tw, filepath.ToSlash(name), data); err != nil {
			return err
		}
	}
	return tw.Close()
}

// writeSecretsTar holds the files that are secret: the owner password, the
// service passwords, model credential and collection approval key.
func writeSecretsTar(w io.Writer, home string) error {
	tw := tar.NewWriter(w)
	names := []string{"secrets.env"}
	entries, _ := os.ReadDir(filepath.Join(home, secretsDirName))
	for _, e := range entries {
		// Source credentials stay in the broker volume. Its unlock key and
		// the private signing seed require independent operator recovery.
		if e.Name() == "broker_key" || e.Name() == "custody_seed" {
			continue
		}
		if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, filepath.Join(secretsDirName, e.Name()))
		}
	}
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(home, name))
		if err != nil {
			return err
		}
		if err := writeTarBytes(tw, filepath.ToSlash(name), data); err != nil {
			return err
		}
	}
	return tw.Close()
}

// encryptSecrets writes magic, salt, nonce and an AES-256-GCM ciphertext. The key
// comes from the passphrase with PBKDF2-HMAC-SHA-256.
func encryptSecrets(w io.Writer, plain []byte, passphrase string) error {
	salt := make([]byte, 16)
	nonce := make([]byte, 12)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, pbkdf2Iterations, 32)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	sealed := gcm.Seal(nil, nonce, plain, []byte(secretsMagic))
	for _, chunk := range [][]byte{[]byte(secretsMagic), salt, nonce, sealed} {
		if _, err := w.Write(chunk); err != nil {
			return err
		}
	}
	return nil
}

func decryptSecrets(data []byte, passphrase string) ([]byte, error) {
	if len(data) < len(secretsMagic)+16+12+16 || string(data[:len(secretsMagic)]) != secretsMagic {
		return nil, errors.New("the secrets part is not valid")
	}
	rest := data[len(secretsMagic):]
	salt, nonce, sealed := rest[:16], rest[16:28], rest[28:]
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, pbkdf2Iterations, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, sealed, []byte(secretsMagic))
	if err != nil {
		return nil, errors.New("the passphrase is wrong, or the secrets part is damaged")
	}
	return plain, nil
}

// readBackup reads and verifies a backup in one pass and writes its parts to
// dir. Nothing is trusted before every part matches the checksum in backup.json.
func readBackup(path, dir string) (backupMeta, error) {
	var meta backupMeta
	file, err := os.Open(path)
	if err != nil {
		return meta, errors.New("the backup file cannot be opened")
	}
	defer file.Close()
	if err := os.Mkdir(dir, 0o700); err != nil {
		return meta, err
	}
	reader := tar.NewReader(bufio.NewReader(file))
	seen := map[string]bool{}
	first := true
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return meta, errors.New("the backup file is damaged")
		}
		if header.Typeflag != tar.TypeReg || strings.ContainsAny(header.Name, `/\`) {
			return meta, errors.New("the backup file holds something that is not allowed")
		}
		if first {
			first = false
			data, err := io.ReadAll(io.LimitReader(reader, 1<<20))
			if header.Name != "backup.json" || header.Size > 1<<20 || err != nil ||
				json.Unmarshal(data, &meta) != nil || meta.Schema != backupSchema || !validBackupManifest(meta) {
				return meta, errors.New("this is not a Fartex backup, or it is from a newer version of Fartex")
			}
			continue
		}
		var want *backupPart
		for i := range meta.Parts {
			if meta.Parts[i].Name == header.Name {
				want = &meta.Parts[i]
			}
		}
		if want == nil || seen[header.Name] || header.Size != want.Size {
			return meta, fmt.Errorf("the backup file holds %q, which its manifest does not list", header.Name)
		}
		seen[header.Name] = true
		target, err := os.OpenFile(filepath.Join(dir, header.Name), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if err != nil {
			return meta, err
		}
		hash := sha256.New()
		_, err = io.Copy(io.MultiWriter(target, hash), reader)
		if cerr := target.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return meta, err
		}
		if hex.EncodeToString(hash.Sum(nil)) != want.SHA256 {
			return meta, fmt.Errorf("the part %s of the backup is damaged (its checksum does not match)", header.Name)
		}
	}
	for _, part := range meta.Parts {
		if !seen[part.Name] {
			return meta, fmt.Errorf("the backup file is missing its part %s", part.Name)
		}
	}
	if first {
		return meta, errors.New("the backup file is empty")
	}
	return meta, nil
}

func validSnapshotPart(size, limit int64, digest string) bool {
	return size >= 0 && size <= limit && validSHA256(digest)
}

func validBackupManifest(meta backupMeta) bool {
	if !validImageTag.MatchString(meta.Version) || meta.Project != projectName || meta.Created.IsZero() {
		return false
	}
	want := map[string]int64{partLedger: 64 << 30, partEvidence: (64 << 30) + (1 << 30), partConfig: 16 << 20}
	if meta.Secrets {
		want[partSecrets] = 16 << 20
	}
	want[partLake] = (64 << 30) + (1 << 30)
	want[partCollected], want[partRestricted] = want[partEvidence], want[partEvidence]
	for _, part := range meta.Parts {
		cap, ok := want[part.Name]
		if !ok || !validSnapshotPart(part.Size, cap, part.SHA256) {
			return false
		}
		delete(want, part.Name)
	}
	delete(want, partLake)
	if want[partCollected] != 0 && want[partRestricted] != 0 {
		delete(want, partCollected)
		delete(want, partRestricted)
	}
	return len(want) == 0
}

func lakeToolArgs(inst installation, readOnly bool, entrypoint string, command ...string) []string {
	args := evidenceToolArgs(inst, readOnly, entrypoint, command...)
	for i, arg := range args {
		if strings.HasPrefix(arg, evidenceVolume+":/data/evidence") {
			args[i] = strings.Replace(arg, evidenceVolume+":/data/evidence", lakeVolume+":/data/lake", 1)
			break
		}
	}
	return args
}
