package launcher

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/evidence"
)

const restoreUsage = "Usage: fartex restore FILE [--yes] [--verify-only] [--passphrase-file FILE] [--secrets-to DIR] [--allow-unauthenticated]"

func (l *Launcher) cmdRestore(ctx context.Context, args []string) int {
	// The file name may come before or after the flags.
	var file string
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case strings.HasPrefix(a, "-") && (a == "--secrets-to" || a == "--passphrase-file") && i+1 < len(args):
			rest = append(rest, a, args[i+1])
			i++
		case strings.HasPrefix(a, "-"):
			rest = append(rest, a)
		case file == "":
			file = a
		default:
			fmt.Fprintln(l.out, restoreUsage)
			return 2
		}
	}
	var o backupOptions
	var secretsTo string
	flags := flag.NewFlagSet("restore", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&o.yes, "yes", false, "")
	flags.BoolVar(&o.verifyOnly, "verify-only", false, "")
	flags.BoolVar(&o.allowUnauthenticated, "allow-unauthenticated", false, "")
	flags.StringVar(&secretsTo, "secrets-to", "", "")
	flags.StringVar(&o.passphraseFile, "passphrase-file", "", "")
	if file == "" || flags.Parse(rest) != nil || flags.NArg() != 0 {
		fmt.Fprintln(l.out, restoreUsage)
		return 2
	}
	home, err := stateHome()
	if err != nil {
		fmt.Fprintln(l.out, "The Fartex state directory could not be located. Set FARTEX_HOME to a valid directory.")
		return 1
	}
	if o.verifyOnly || secretsTo != "" {
		return l.verifyBackupCommand(home, file, secretsTo, o)
	}
	home, inst, ok := l.installedHome(ctx)
	if !ok {
		return 1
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
	work, err := os.MkdirTemp(home, "restore-")
	if err != nil {
		fmt.Fprintln(l.out, "A temporary folder cannot be created in the state folder.")
		return 1
	}
	defer os.RemoveAll(work)
	parts := filepath.Join(work, "parts")
	meta, err := readBackup(file, parts)
	if err != nil {
		fmt.Fprintf(l.out, "The backup was refused: %s. Nothing was changed.\n", err)
		return 1
	}
	_, _, err = l.authenticateBackup(home, meta, o)
	if err != nil {
		fmt.Fprintf(l.out, "The backup was refused: %s. Nothing was changed.\n", err)
		return 1
	}
	if err := validateEvidenceFile(filepath.Join(parts, partEvidence)); err != nil {
		fmt.Fprintf(l.out, "The backup was refused: %s. Nothing was changed.\n", err)
		return 1
	}
	if _, err := validateLakeBackup(filepath.Join(parts, partLake)); err != nil {
		fmt.Fprintf(l.out, "The backup was refused: %s. Nothing was changed.\n", err)
		return 1
	}
	if err := validateCustodyArchives(parts, &inst); err != nil {
		fmt.Fprintf(l.out, "The backup was refused: %s. Nothing was changed.\n", err)
		return 1
	}
	installed := strings.TrimPrefix(inst.state.Images.API, apiImage)
	if meta.Version != installed {
		fmt.Fprintf(l.out, "The backup is from Fartex %s, but Fartex %s is installed here. A backup can be restored only into the same version. Install that version (or restore, then update). Nothing was changed.\n", meta.Version, installed)
		return 1
	}
	fmt.Fprintf(l.out, "The backup is valid. It was made %s by Fartex %s.\n", meta.Created.Format(time.RFC3339), meta.Version)
	fmt.Fprintln(l.out, "Restoring replaces the database and the evidence of this installation with the backup. Fartex first saves the current data to a backup of its own.")
	if !o.yes {
		if !l.stdinTTY() {
			fmt.Fprintln(l.out, "There is no terminal to ask you. Run again with --yes. Nothing was changed.")
			return 1
		}
		if !l.confirm(installOptions{}, "Replace the current data?", false) {
			fmt.Fprintln(l.out, "Nothing was changed.")
			return 1
		}
	}
	safety := filepath.Join(home, "backups", "pre-restore-"+time.Now().UTC().Format("20060102T150405Z")+backupExtension)
	if err := l.createBackup(ctx, home, inst, safety, ""); err != nil {
		fmt.Fprintf(l.out, "Fartex could not save the current data first (%s), so it did not restore. Nothing was changed.\n", redact(err.Error(), inst.secrets()...))
		return 1
	}
	fmt.Fprintf(l.out, "The current data is saved in %s.\n", safety)
	if err := l.restoreData(ctx, home, inst, parts, false); err != nil {
		if errors.Is(err, errRestoreRefused) {
			fmt.Fprintf(l.out, "%s. The database was not replaced.\n", redact(err.Error(), inst.secrets()...))
			return 1
		}
		fmt.Fprintf(l.out, "The restore failed: %s. The data may be incomplete. To go back, run: fartex restore %s --yes\n", redact(err.Error(), inst.secrets()...), safety)
		return 1
	}
	fmt.Fprintln(l.out, "The data is restored and Fartex is running again.")
	return 0
}

// verifyBackupCommand checks a backup without an installation, and can decrypt
// its secrets into a folder for recovery.
func (l *Launcher) verifyBackupCommand(home, file, secretsTo string, options backupOptions) int {
	parent := os.TempDir()
	if stateParent, err := stateHome(); err == nil {
		if dirExists(stateParent) {
			parent = stateParent
		}
	}
	work, err := os.MkdirTemp(parent, ".fartex-verify-")
	if err != nil {
		fmt.Fprintln(l.out, "A temporary folder cannot be created.")
		return 1
	}
	defer os.RemoveAll(work)
	parts := filepath.Join(work, "parts")
	meta, err := readBackup(file, parts)
	if err != nil {
		fmt.Fprintf(l.out, "The backup was refused: %s.\n", err)
		return 1
	}
	passphrase, _, err := l.authenticateBackup(home, meta, options)
	if err != nil {
		fmt.Fprintf(l.out, "The backup was refused: %s.\n", err)
		return 1
	}
	if err := validateEvidenceFile(filepath.Join(parts, partEvidence)); err != nil {
		fmt.Fprintf(l.out, "The backup was refused: %s.\n", err)
		return 1
	}
	if _, err := validateLakeBackup(filepath.Join(parts, partLake)); err != nil {
		fmt.Fprintf(l.out, "The backup was refused: %s.\n", err)
		return 1
	}
	if err := validateCustodyArchives(parts, nil); err != nil {
		fmt.Fprintf(l.out, "The backup was refused: %s.\n", err)
		return 1
	}
	fmt.Fprintf(l.out, "The backup is valid. It was made %s by Fartex %s, and holds %d parts.\n", meta.Created.Format(time.RFC3339), meta.Version, len(meta.Parts))
	if secretsTo == "" {
		return 0
	}
	if !meta.Secrets {
		fmt.Fprintln(l.out, "This backup has no secrets (it was made without --with-secrets).")
		return 1
	}
	data, err := os.ReadFile(filepath.Join(parts, partSecrets))
	if err != nil {
		return 1
	}
	plain, err := decryptSecrets(data, passphrase)
	if err != nil {
		fmt.Fprintln(l.out, err.Error()+".")
		return 1
	}
	if _, err := os.Stat(secretsTo); err == nil {
		fmt.Fprintln(l.out, "The folder "+secretsTo+" exists already. Choose a new folder, so no file is overwritten.")
		return 1
	}
	if err := extractSecrets(plain, secretsTo); err != nil {
		fmt.Fprintf(l.out, "The secrets could not be written: %v\n", err)
		return 1
	}
	fmt.Fprintf(l.out, "The secrets are in %s (private to you). To use them with the data volumes of the old installation, set FARTEX_HOME to that folder.\n", secretsTo)
	return 0
}

func extractSecrets(plain []byte, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tr := tar.NewReader(bytes.NewReader(plain))
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		clean := filepath.Clean(filepath.FromSlash(header.Name))
		if header.Typeflag != tar.TypeReg || !filepath.IsLocal(clean) || clean == "." || header.Size > 1<<20 {
			return errors.New("the secrets part holds a name that is not allowed")
		}
		target := filepath.Join(dir, clean)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(tr, 1<<20))
		if err != nil {
			return err
		}
		file, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if clean == filepath.Join(secretsDirName, reachApprovalSecret) {
			err = protectReachApprovalKey(file)
		} else if clean == filepath.Join(secretsDirName, "db_connectors") || clean == filepath.Join(secretsDirName, "db_custody") {
			err = protectContainerSecret(file, filepath.Base(clean))
		} else {
			err = protectSecret(file)
		}
		if err == nil {
			_, err = file.Write(data)
		}
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
	}
}

// restoreData puts the database (and, unless dbOnly, the evidence) of a verified
// backup into the running installation, then starts everything.
func (l *Launcher) restoreData(ctx context.Context, home string, inst installation, parts string, dbOnly bool) error {
	if !dbOnly {
		if err := validateEvidenceFile(filepath.Join(parts, partEvidence)); err != nil {
			return err
		}
		if err := validateCustodyArchives(parts, &inst); err != nil {
			return err
		}
	}
	lakeFile := filepath.Join(parts, partLake)
	withLake, err := validateLakeBackup(lakeFile)
	if err != nil {
		return err
	}
	secrets := inst.secrets()
	run := func(args ...string) error {
		r := l.compose(ctx, home, args...)
		if !r.ok() {
			return fmt.Errorf("%s failed: %s", strings.Join(args[:min(len(args), 2)], " "), firstLine(redact(r.stderr, secrets...)))
		}
		return nil
	}
	if err := run("up", "-d", "ledger"); err != nil {
		return err
	}
	if err := l.waitForService(ctx, home, "ledger"); err != nil {
		return err
	}
	dump, err := os.Open(filepath.Join(parts, partLedger))
	if err != nil {
		return err
	}
	defer dump.Close()
	var list bytes.Buffer
	result := l.streamCommand(ctx, dump, &list, l.composeArgs(home, "exec", "-T", "ledger", "pg_restore", "--list")...)
	if !result.ok() {
		return fmt.Errorf("%w: its contents could not be listed", errRestoreRefused)
	}
	// Check the full migration history before stopping workers or replacing
	// any data. The listing is only an additional format check.
	if err := l.extractRows(ctx, home, dump, nil, io.Discard); err != nil {
		return fmt.Errorf("%w: %v", errRestoreRefused, err)
	}
	if err := validateDumpList(list.String()); err != nil {
		return fmt.Errorf("%w: %v", errRestoreRefused, err)
	}
	if err := l.stopAnalysis(ctx, home); err != nil {
		return err
	}
	withCustody := inst.state != nil && inst.state.Images.Connectors != ""
	if withCustody {
		if err := run("stop", "connectors"); err != nil {
			return err
		}
	}
	if err := run("stop", "api", "collector", "detect", "gateway", "agents", "velociraptor"); err != nil {
		return err
	}
	if err := l.restoreSQL(ctx, home, "postgres", "DROP DATABASE IF EXISTS fartex WITH (FORCE)", "CREATE DATABASE fartex OWNER fartex TEMPLATE template0"); err != nil {
		return err
	}
	// Both restore modes and update rollback use only the shipped definitions.
	if err := run("run", "--rm", "--no-deps", "ledger-init"); err != nil {
		return fmt.Errorf("restored ledger initialization failed: %w", err)
	}
	if err := l.loadLedgerRows(ctx, home, dump); err != nil {
		return err
	}
	if !dbOnly {
		ev, err := os.Open(filepath.Join(parts, partEvidence))
		if err != nil {
			return err
		}
		r := l.streamCommand(ctx, ev, io.Discard, evidenceToolArgs(inst, false, "sh", "-c", "find /data/evidence -mindepth 1 -delete && tar --no-same-owner --no-same-permissions -xf - -C /data/evidence")...)
		ev.Close()
		if !r.ok() {
			return fmt.Errorf("the evidence could not be restored: %s", firstLine(redact(r.stderr, secrets...)))
		}
		if withCustody {
			if err := l.restoreCustody(ctx, inst, parts); err != nil {
				return err
			}
		}
	}
	if withLake {
		if !l.hasLakeVolume(ctx) {
			fmt.Fprintln(l.out, "The backup contains a derived lake. Its volume is unavailable in this installation.")
		} else if err := l.restoreLake(ctx, inst, lakeFile); err != nil {
			fmt.Fprintln(l.out, err.Error())
		}
	}
	if withLake || inst.state != nil && inst.state.Analysis {
		if err := l.reconcileRestoredLake(ctx, home, inst); err != nil {
			fmt.Fprintln(l.out, err.Error())
		}
	}
	port := inst.port()
	if err := run("up", "-d"); err != nil {
		return err
	}
	startup, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	if ready, failed := l.waitReady(startup, home, portalURL(port), port); !ready {
		return fmt.Errorf("the %s service did not become ready after the restore", failed)
	}
	return nil
}

var restoredLakeKey = regexp.MustCompile(`^[0-9a-f]{64}-[0-9a-f]{64}\.parquet$`)
var restoredEvidenceKey = regexp.MustCompile(`^sha256/[0-9a-f]{2}/[0-9a-f]{2}/[0-9a-f]{64}$`)

func validateLakeBackup(name string) (bool, error) {
	file, err := os.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, errors.New("the derived lake backup could not be opened")
	}
	defer file.Close()
	reader := tar.NewReader(file)
	seen := map[string]bool{}
	for {
		hdr, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		if err != nil || hdr.Typeflag != tar.TypeReg || !restoredLakeKey.MatchString(hdr.Name) ||
			hdr.Linkname != "" || len(hdr.PAXRecords) > 1 ||
			(len(hdr.PAXRecords) == 1 && hdr.PAXRecords["path"] != hdr.Name) || seen[hdr.Name] ||
			hdr.Size <= 0 || hdr.Size > 1<<30 || len(seen) >= 1_000_000 {
			return false, errors.New("the derived lake backup contains an unsafe entry")
		}
		seen[hdr.Name] = true
		digest := sha256.New()
		if _, err := io.Copy(digest, reader); err != nil || hex.EncodeToString(digest.Sum(nil)) != hdr.Name[65:129] {
			return false, errors.New("a derived lake object did not match its content digest")
		}
	}
}

func (l *Launcher) restoreLake(ctx context.Context, inst installation, archive string) error {
	file, err := os.Open(archive)
	if err != nil {
		return errors.New("The derived lake archive could not be opened.")
	}
	defer file.Close()
	// Objects are content addressed. Keep data outside the restored manifest
	// for the normal orphan sweep, and replace only entries in the archive.
	result := l.streamCommand(ctx, file, io.Discard, lakeToolArgs(inst, false, "tar", "--no-same-owner", "--no-same-permissions",
		"--unlink-first", "-xf", "-", "-C", "/data/lake")...)
	if !result.ok() {
		return errors.New("The derived lake could not be extracted. Event queries may report incomplete coverage.")
	}
	return nil
}

func (l *Launcher) reconcileRestoredLake(ctx context.Context, home string, inst installation) error {
	const query = `SELECT DISTINCT x.hash, x.path FROM (
		SELECT s.segment->>'SHA256' AS hash, 'lake/' || (s.segment->>'StorageKey') AS path
		FROM lake_segments s JOIN lake_generations g ON (s.case_id,s.evidence_id,s.generation_id)=(g.case_id,g.evidence_id,g.id)
		WHERE g.active
		UNION
		SELECT e.sha256, 'evidence/' || e.stored_at FROM evidence e
		JOIN lake_generations g ON (g.case_id,g.evidence_id)=(e.case_id,e.id) WHERE g.active
		UNION
		SELECT a.sha256, 'collected/sha256/' || left(a.sha256,2) || '/' || substr(a.sha256,3,2) || '/' || a.sha256
		FROM lake_generations g JOIN brokered_objects o ON o.id=g.evidence_id
		JOIN brokered_artifacts a ON (a.id,a.case_id)=(o.artifact_id,g.case_id)
		WHERE g.active AND NOT a.restricted AND NOT EXISTS (
			SELECT FROM brokered_artifacts r WHERE r.case_id=a.case_id AND r.sha256=a.sha256 AND r.restricted)
	) x LIMIT 10001`
	result := l.compose(ctx, home, "exec", "-T", "ledger", "psql", "-w", "-U", "fartex", "-d", "fartex", "-At", "-F", "\t", "-v", "ON_ERROR_STOP=1", "-c", query)
	if !result.ok() {
		return errors.New("The restored lake manifest could not be reconciled.")
	}
	var lake, evidence, collected strings.Builder
	for i, line := range strings.Split(strings.TrimSpace(result.stdout), "\n") {
		if line == "" {
			continue
		}
		hash, value, ok := strings.Cut(line, "\t")
		if !ok || !validSHA256(hash) || i >= 10_000 {
			return errors.New("The restored lake manifest exceeds reconciliation bounds or contains an invalid digest.")
		}
		dir, name, _ := strings.Cut(value, "/")
		switch {
		case dir == "lake" && restoredLakeKey.MatchString(name) && name[65:129] == hash:
			fmt.Fprintf(&lake, "%s  /data/lake/%s\n", hash, name)
		case dir == "evidence" && restoredEvidenceKey.MatchString(name) && strings.HasSuffix(name, "/"+hash):
			fmt.Fprintf(&evidence, "%s  /data/evidence/%s\n", hash, name)
		case dir == "collected" && name == "sha256/"+hash[:2]+"/"+hash[2:4]+"/"+hash:
			fmt.Fprintf(&collected, "%s  /data/collected/%s\n", hash, name)
		default:
			return errors.New("The restored lake manifest contains an invalid object path.")
		}
	}
	for _, check := range []struct {
		list *strings.Builder
		args []string
	}{
		{&lake, lakeToolArgs(inst, true, "sha256sum", "--check", "--strict", "--quiet", "-")},
		{&evidence, evidenceToolArgs(inst, true, "sha256sum", "--check", "--strict", "--quiet", "-")},
		{&collected, custodyStore{name: "collected"}.toolArgs(inst, true, "sha256sum", "--check", "--strict", "--quiet", "-")},
	} {
		if check.list.Len() > 0 {
			if r := l.streamCommand(ctx, strings.NewReader(check.list.String()), io.Discard, check.args...); !r.ok() {
				return errors.New("An object referenced by the restored lake is missing or damaged. Event queries may report incomplete coverage.")
			}
		}
	}
	return nil
}

func (l *Launcher) restoreSQL(ctx context.Context, home, database string, statements ...string) error {
	args := []string{"exec", "-T", "ledger", "psql", "-X", "-w", "-U", "fartex", "-d", database, "-v", "ON_ERROR_STOP=1"}
	for _, statement := range statements {
		args = append(args, "-c", statement)
	}
	if r := l.compose(ctx, home, args...); !r.ok() {
		return errors.New("the database could not be prepared or its ownership could not be restored")
	}
	return nil
}

const maxEvidenceBytes = 64 << 30

func validateEvidenceFile(file string) error {
	return validateOriginals(file, nil)
}

func validateCustodyFile(file, prefix string) error {
	return validateOriginals(file, &prefix)
}

func matchesSnapshotPart(r io.Reader, size int64, hash string) bool {
	digest := sha256.New()
	n, err := io.Copy(digest, r)
	return err == nil && n == size && hex.EncodeToString(digest.Sum(nil)) == hash
}

func validateOriginals(file string, custodyPrefix *string) error {
	data, err := os.Open(file)
	if err != nil {
		return err
	}
	defer data.Close()
	tr := tar.NewReader(data)
	var size int64
	seen := make(map[string]bool)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return errors.New("the evidence archive is damaged")
		}
		name := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag != tar.TypeReg || h.Linkname != "" || name == "." || !filepath.IsLocal(filepath.FromSlash(name)) ||
			path.Clean(name) != name || strings.ContainsAny(name, "\\:") || hasControl(name) || seen[name] ||
			h.Size < 0 || h.Size > maxEvidenceBytes-size || len(seen) >= 1_000_000 {
			return errors.New("the evidence archive contains an unsafe file name, type or size")
		}
		for key := range h.PAXRecords {
			switch key {
			case "path", "size", "mtime", "atime", "ctime":
			default:
				return errors.New("the evidence archive contains unsupported file metadata")
			}
		}
		if custodyPrefix != nil {
			hash := path.Base(name)
			if !evidence.ValidHash(hash) || name != *custodyPrefix+evidence.StoredPath(hash) {
				return errors.New("the custody archive contains a misplaced original")
			}
			if !matchesSnapshotPart(tr, h.Size, hash) {
				return errors.New("the custody original does not match its recorded digest")
			}
		}
		seen[name] = true
		size += h.Size
	}
}

var dumpEntry = regexp.MustCompile(`^\d+;\s+\d+\s+\d+\s+(.+)$`)

func validateDumpList(list string) error {
	for _, line := range strings.Split(list, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		match := dumpEntry.FindStringSubmatch(line)
		if len(match) != 2 || !allowedDumpObject(match[1]) {
			return errors.New("the database archive contains an object outside the Fartex backup format")
		}
	}
	return nil
}

func allowedDumpObject(object string) bool {
	if object == "SCHEMA - public pg_database_owner" || object == "COMMENT - SCHEMA public pg_database_owner" || object == "ACL - SCHEMA public pg_database_owner" {
		return true
	}
	switch object {
	case "ROW SECURITY public identity_claims fartex", "ROW SECURITY public identity_merges fartex",
		"ROW SECURITY public identity_reversals fartex", "ROW SECURITY public identity_lineage fartex":
		return true
	case "ROW SECURITY public graph_assertions fartex", "ROW SECURITY public graph_revisions fartex",
		"ROW SECURITY public graph_current fartex":
		return true
	case "ROW SECURITY public detection_runs fartex", "ROW SECURITY public findings fartex",
		"ROW SECURITY public finding_evidence fartex", "ROW SECURITY public finding_occurrences fartex",
		"POLICY public detection_runs lake_legacy_scope fartex", "POLICY public findings lake_legacy_scope fartex",
		"POLICY public finding_evidence lake_legacy_scope fartex", "POLICY public finding_occurrences lake_legacy_scope fartex":
		return true
	}
	fields := strings.Fields(object)
	if len(fields) < 4 || fields[len(fields)-1] != "fartex" {
		return false
	}
	for _, kind := range []string{"TABLE DATA", "SEQUENCE OWNED BY", "SEQUENCE SET", "FK CONSTRAINT", "CHECK CONSTRAINT",
		"DEFAULT ACL", "TABLE", "SEQUENCE", "DEFAULT", "CONSTRAINT", "INDEX", "TRIGGER", "ACL"} {
		if strings.HasPrefix(object, kind+" public ") {
			return true
		}
	}
	if fields[1] != "public" {
		return false
	}
	name := strings.Join(fields[2:len(fields)-1], " ")
	switch fields[0] {
	case "FUNCTION":
		switch name {
		case "containment_capture()", "containment_rights(uuid, uuid, bytea)",
			"containment_audit_link()", "containment_audit_digest(jsonb, bytea)", "containment_audit_valid()",
			"containment_visible_evidence(uuid, jsonb)",
			"containment_read(uuid, uuid, bytea, text, text, text, integer)", "containment_refusal(uuid, uuid, bytea)":
			return true
		case "containment_recovery_check(uuid)", "containment_record_clearance()", "containment_release_recovery_reservation()":
			return true
		case "containment_endpoint_guard()", "containment_endpoint_facts(jsonb)":
			return true
		case "containment_locked_facts(jsonb, text)", "containment_intent(jsonb)",
			"containment_locked_dispatch(jsonb)", "containment_snapshot_participant(uuid, text)",
			"containment_snapshot_facts(jsonb, text)",
			"containment_release_unresolved(uuid, bytea, timestamp with time zone, text, bigint, uuid)",
			"containment_release_verified(text, bytea, text)", "containment_release_audit()",
			"containment_dispatch_facts(jsonb)", "containment_dispatch_begin(jsonb, jsonb)",
			"containment_dispatch_record(jsonb, jsonb)", "containment_dispatch_fence()":
			return true
		case "containment_observation_facts(text)", "containment_attest(jsonb, jsonb)",
			"containment_observation_snapshot(text, uuid)", "containment_observer_guard()",
			"containment_observation_view(uuid, text, uuid, bytea)":
			return true
		case "containment_claim(text)", "containment_facts(jsonb)",
			"containment_admit(jsonb, jsonb, jsonb, jsonb, jsonb)", "containment_deny(jsonb, boolean)",
			"containment_stop(uuid, bytea, timestamp with time zone, bigint, text, text)",
			"containment_stop_audit()", "containment_admission_fence()", "containment_participant(uuid, text)",
			"containment_precondition(jsonb)", "cancel_restored_decisions()":
			return true
		case "containment_guard(uuid, uuid, bytea, text, text, jsonb)",
			"containment_propose(uuid, uuid, uuid, text, integer, jsonb)",
			"containment_job_guard()", "containment_member_guard()",
			"containment_disable()", "cancel_restored_reach()":
			return true
		case "custody_json(jsonb)", "custody_append(uuid, timestamp with time zone, text, text, jsonb)",
			"audit_append(timestamp with time zone, text, text, text, text, jsonb)":
			return true
		case "brief_access(uuid, uuid, text)", "brief_snapshot(uuid, uuid)", "brief_support(uuid, uuid, jsonb)",
			"brief_certainty(uuid, jsonb)", "brief_queue(uuid, text)", "brief_invalidate()":
			return true
		case "brief_authority(uuid, text, bigint)", "brief_clock(uuid, uuid, text, jsonb)", "brief_base_ref(uuid, jsonb, timestamp with time zone)", "brief_command(uuid, uuid, text, jsonb)", "brief_ref(uuid, jsonb, timestamp with time zone)", "brief_claim(uuid, jsonb, timestamp with time zone)":
			return true
		}
		// PostgreSQL lists the input types in each function's TOC identity.
		// Match those types as well as the name to exclude other overloads.
		switch name {
		case "agent_route_bounds(jsonb, bigint)", "agent_route_pause(jsonb, jsonb)",
			"agent_route_fallback(jsonb, text)", "agent_fallback_active(jsonb)", "agent_route_handoff(uuid, uuid, uuid)",
			"agent_reserve_budget(jsonb)", "agent_settle_budget(uuid, jsonb)":
			return true
		case "agent_fixture_epoch(uuid, uuid, uuid, uuid, uuid)", "agent_fixture_spawn(uuid, bigint, uuid, text)",
			"agent_utc(timestamp with time zone)", "agent_guard_limits()", "agent_lock_tree(uuid)",
			"agent_lease(uuid, bigint)", "agent_reserve_turn(jsonb)", "agent_consume_turn(uuid, bytea)",
			"legacy_cases(uuid)",
			"legacy_findings(uuid)",
			"legacy_entities(uuid)",
			"legacy_occurrences(uuid)",
			"legacy_evidence(uuid)",
			"legacy_edges(uuid)",
			"legacy_collections(uuid)",
			"legacy_analyses(uuid)",
			"legacy_finding_evidence(uuid)",
			"legacy_finding_entities(uuid)",
			"legacy_note(uuid, text)",
			"legacy_events(uuid)",
			"legacy_lock_case(uuid, uuid)",
			"agent_model_projection(jsonb, jsonb)", "agent_model_ref(uuid, text, text)",
			"agent_settle_turn(uuid, jsonb)", "agent_legacy_fence()":
			return true
		case "agent_roster_access(uuid, uuid)", "agent_roster_base_spawn(jsonb, jsonb)",
			"agent_roster_event()", "agent_roster_fanout()",
			"agent_roster_page(uuid, uuid, uuid, timestamp with time zone, uuid, integer)",
			"agent_roster_redirect(uuid, uuid, uuid, jsonb)", "agent_roster_revision(uuid)",
			"agent_roster_stop(uuid, uuid, uuid)", "sync_detection_occurrence_time()":
			return true
		case "agent_tree_pin(jsonb, text)", "agent_tree_binding(uuid, bigint)",
			"agent_tree_spawn(jsonb, jsonb)", "agent_tree_claim(jsonb, uuid)",
			"agent_tree_save(jsonb, jsonb)", "agent_tree_steps(jsonb)", "agent_tree_stop(uuid, uuid, uuid)":
			return true
		case "identity_change(uuid, text, text, jsonb)", "identity_visible_merges(uuid, text, bigint)",
			"identity_detect_claims(uuid, bigint, jsonb)",
			"identity_check_claim(uuid, text, jsonb)", "identity_component(uuid, text)", "identity_evidence_visible(uuid, text, jsonb)":
			return true
		case "graph_capture(uuid, text, timestamp with time zone, jsonb)", "graph_capture_source()",
			"graph_history(uuid, uuid, bigint)", "graph_head(uuid)", "graph_visible(uuid, uuid, uuid)",
			"graph_node_kind(uuid, text)", "graph_direction(text, text, text)", "graph_assertion_direction()", "graph_refs(jsonb)",
			"graph_reference(uuid, jsonb)", "graph_assertion_visible(uuid, uuid, jsonb)", "graph_retry(uuid, uuid, jsonb)",
			"graph_store_assertion(uuid, bigint, text, jsonb)", "graph_read_assertions(uuid, uuid, bigint)":
			return true
		case "fartex_refuse_change()", "fartex_protect_evidence()", "fartex_protect_findings()", "fartex_agents_event_types()",
			"fartex_collector_job_deletes()", "fartex_agents_job_updates()", "fartex_agent_runs_guard()", "fartex_agent_notes_citations()",
			"fartex_agent_notes_model()", "fartex_service_health_writes()":
			return true
		case "cancel_restored_approvals()", "reach_request_current(uuid)",
			"reach_immutable()", "reach_bind_run_requester()", "reach_current(jsonb, uuid, uuid, uuid, text, integer)",
			"reach_require_scope(jsonb, jsonb)", "reach_propose(uuid, jsonb, uuid, uuid, text, integer, text)",
			"reach_record_decision(uuid, uuid, bigint, uuid, text, uuid, uuid, bytea)",
			"reach_protect_job()", "reach_protect_receipt()", "reach_legacy_fence()":
			return true
		case "brokered_live(uuid, uuid, uuid, text, integer)", "brokered_claim(text)",
			"brokered_operate(uuid, uuid, uuid, text, integer, text, timestamp with time zone, bigint, bigint, bigint, bigint)",
			"brokered_end(uuid, uuid, uuid, text, integer)", "brokered_record(uuid, uuid, uuid, text, integer, jsonb, jsonb, jsonb)":
			return true
		case "credential_broker_open_authority(uuid, uuid, text, integer, text)", "credential_broker_incarnation()":
			return true
		case "analysis_protect_job()", "analysis_protect_scope()", "analysis_scope_live(uuid, uuid, bigint)",
			"analysis_dirty(uuid, uuid)", "analysis_dispatch(text)", "analysis_live(uuid, uuid, uuid, text, text, text, bigint)",
			"analysis_check_intake(uuid, bigint, bigint, bigint, boolean)", "analysis_admit(uuid, uuid, text, text, bigint)",
			"analysis_claim(text, text, bigint, bigint, boolean)", "analysis_progress(uuid, uuid)",
			"analysis_renew(uuid, uuid, uuid, text, text, text, bigint)",
			"analysis_finish(uuid, uuid, uuid, text, text, text, bigint, text, text, timestamp with time zone)":
			return true
		case "analysis_work_source(uuid, uuid, uuid, text, text, text, bigint)", "analysis_reconcile(integer, uuid, uuid)",
			"analysis_orphan_guard(text)", "analysis_fleet_ready()", "analysis_fleet_pressure(text, boolean)",
			"analysis_reconcile_brokered(uuid, uuid, text)":
			return true
		case "analysis_policy_get(uuid, uuid)", "analysis_policy_set(uuid, uuid, text[], uuid[])",
			"analysis_policy_backfill(uuid, uuid, uuid[])", "analysis_visible_sources(uuid, uuid)",
			"analysis_commit_source()", "analysis_check_legacy()", "analysis_apply_policy(uuid, uuid, boolean)",
			"analysis_policy_owner(uuid, uuid)", "analysis_brokered_manifest(jsonb)":
			return true
		case "lake_publish_segment(uuid, uuid, uuid, text, text, text, bigint, jsonb, jsonb)",
			"lake_pending_generation(uuid, uuid, uuid, text, text, text, bigint, text, jsonb)",
			"lake_activate_generation(uuid, uuid, uuid, text, text, text, bigint, text, jsonb, text)",
			"lake_read_generation(uuid, uuid, uuid, text)", "lake_invalidate_generation()",
			"lake_valid_coverage(jsonb)", "lake_require_activation()":
			return true
		case "lake_match_event_id(uuid, uuid, text, text)", "lake_locator_order(text)", "lake_add_matches(uuid, uuid, uuid, text, text, text, bigint, jsonb)",
			"lake_read_match_receipts(uuid, uuid, uuid, bigint)", "lake_valid_match_locator(text, bigint)",
			"lake_detection_read_scope(uuid, uuid, uuid)", "lake_find_occurrences(uuid, uuid, uuid, bigint, integer)":
			return true
		case "reach_read_memberships(uuid, uuid)", "reach_case_access(uuid, uuid)", "reach_read_targets(uuid, uuid)",
			"reach_agent_lease(uuid, uuid, text, integer)", "reach_read_agent_targets(uuid, uuid, text, integer, text, text)",
			"reach_read_requests(uuid, uuid, uuid, uuid)", "reach_emit_pending()", "reach_evidence_visible(uuid, uuid[])",
			"agent_model_check_citations()":
			return true
		case "reach_import_source(uuid, uuid, text, text[], timestamp with time zone, timestamp with time zone, bigint)",
			"reach_register_import(uuid, uuid, jsonb, jsonb, jsonb)", "reach_import_memberships(uuid, uuid)",
			"reach_resolve_import(uuid, uuid, text)", "reach_import_is_expired(uuid, uuid, text)", "reach_expired_imports(text[])",
			"brokered_import_receipt(uuid, uuid, text, integer)", "brokered_read_download(uuid, uuid, uuid, boolean)":
			return true
		case "kit_issue_operator_link(uuid, bytea, timestamp with time zone, timestamp with time zone)",
			"kit_add_operator(uuid, text, boolean, boolean, boolean, bytea, timestamp with time zone, timestamp with time zone)",
			"kit_redeem_operator_link(bytea, bytea, uuid, timestamp with time zone, timestamp with time zone)",
			"kit_disable_operator(uuid, timestamp with time zone)",
			"reach_require_registry_admin(uuid)", "reach_log_registry_change(uuid, uuid, text, text, text, jsonb)",
			"reach_register_case(uuid, uuid)", "reach_register_target(uuid, uuid, jsonb, uuid)",
			"reach_grant_membership(uuid, uuid, uuid, text, text, text)":
			return true
		}
	case "VIEW":
		switch name {
		case "analysis_originals":
			return true
		case "agent_model_evidence", "agent_model_findings", "agent_model_occurrences", "agent_model_entities",
			"agent_model_edges", "agent_model_analyses", "agent_model_collections", "agent_model_cases":
			return true
		}
	}
	return false
}

// waitForService waits until one service is healthy.
func (l *Launcher) waitForService(ctx context.Context, home, service string) error {
	stopProbes := l.watchPodmanHealth(ctx, home)
	defer stopProbes()
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		if services, ok := l.services(ctx, home); ok && services[service].healthy() {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(pollInterval):
		}
	}
	return fmt.Errorf("the %s service did not become healthy", service)
}
