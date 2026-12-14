package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/oguzhanf/fartex/internal/evidence"
)

// EvidenceItem is a row of evidence. Field names equal column names in JSON.
// stored_at is internal and is not returned.
type EvidenceItem struct {
	ID           string          `json:"id"`
	CaseID       string          `json:"case_id"`
	SHA256       string          `json:"sha256"`
	SizeBytes    int64           `json:"size_bytes"`
	Kind         string          `json:"kind"`
	OriginalName string          `json:"original_name"`
	Source       json.RawMessage `json:"source"`
	CollectedAt  *time.Time      `json:"collected_at"`
	AddedAt      time.Time       `json:"added_at"`
	AddedBy      string          `json:"added_by"`
	// CustodyFormat says which rules hash the custody entries: 1 is legacy, 2 is
	// current. It is internal and is not returned.
	CustodyFormat int `json:"-"`
	// EventLog is true when the stored file starts with the Windows event-log
	// magic. Kind never changes, so this column carries the fact.
	EventLog bool `json:"event_log"`
}

// currentCustodyFormat is the format of evidence added now.
const currentCustodyFormat = 2

// custodyCaseID is the case id that goes into the hashed custody payload of
// item. A legacy chain has none.
func custodyCaseID(item EvidenceItem) string {
	if item.CustodyFormat < currentCustodyFormat {
		return ""
	}
	return item.CaseID
}

// EvidenceMeta describes evidence that is being added. OriginalName is data,
// kept as received. Source says where the evidence came from.
type EvidenceMeta struct {
	Kind         string
	OriginalName string
	Source       json.RawMessage
	CollectedAt  *time.Time
	Actor        string
}

const evidenceColumns = `id::text, case_id::text, sha256, size_bytes, kind, original_name, source, collected_at, added_at, added_by, custody_format, event_log`

func scanEvidence(row pgx.Row) (EvidenceItem, error) {
	var item EvidenceItem
	var source []byte
	err := row.Scan(&item.ID, &item.CaseID, &item.SHA256, &item.SizeBytes, &item.Kind, &item.OriginalName,
		&source, &item.CollectedAt, &item.AddedAt, &item.AddedBy, &item.CustodyFormat, &item.EventLog)
	item.Source = json.RawMessage(source)
	item.AddedAt = item.AddedAt.UTC()
	if item.CollectedAt != nil {
		t := item.CollectedAt.UTC()
		item.CollectedAt = &t
	}
	return item, err
}

// AddEvidence records evidence whose content is already in the store. In one
// transaction it writes the evidence row, its custody entry, an audit row and
// the case event evidence.added; if any of them fails none is kept.
//
// If the case already holds this content, nothing new is stored: the existing
// item is returned with created false, and a duplicate_add custody entry, an
// audit row and a custody.added event are written instead.
func (db *DB) AddEvidence(ctx context.Context, caseID string, meta EvidenceMeta, sha256 string, size int64) (EvidenceItem, bool, error) {
	if !evidence.ValidHash(sha256) {
		return EvidenceItem{}, false, evidence.ErrBadHash
	}
	var item EvidenceItem
	var created bool
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var err error
		item, created, err = addEvidenceTx(ctx, tx, db, caseID, meta, sha256, size)
		if err == nil && created {
			_, err = appendGraphRevision(ctx, tx, caseID, meta.Actor, item.AddedAt, GraphMutation{})
		}
		return err
	})
	if err != nil {
		return EvidenceItem{}, false, err
	}
	db.reconcileAnalysisCommit(ctx, item.CaseID, item.ID)
	return item, created, nil
}

// Processing failures leave the committed original and its custody receipt
// available. The worker periodically reconciles explicit grants missed here.
func (db *DB) reconcileAnalysisCommit(ctx context.Context, caseID, evidenceID string) {
	if !analysisDeploymentEnabled() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	_, _ = db.Exec(ctx, `SELECT analysis_reconcile(1,$1,$2)`, caseID, evidenceID)
}

func analysisDeploymentEnabled() bool {
	return os.Getenv("FARTEX_ANALYSIS_ENABLED") == "1" || os.Getenv("FARTEX_LAKE_QUERY_SOCKET") != ""
}

// addEvidenceTx is AddEvidence inside a transaction that the caller owns, so a
// caller can write more rows in the same transaction.
func addEvidenceTx(ctx context.Context, tx pgx.Tx, db *DB, caseID string, meta EvidenceMeta, sha256 string, size int64) (EvidenceItem, bool, error) {
	if !evidence.ValidHash(sha256) {
		return EvidenceItem{}, false, evidence.ErrBadHash
	}
	if len(meta.Source) == 0 {
		meta.Source = json.RawMessage(`{}`)
	}
	if err := lockCase(ctx, tx, caseID); err != nil {
		return EvidenceItem{}, false, err
	}
	// Under the lock for the hash, a program that discards a file cannot remove it
	// between this check and the commit of the row.
	if err := lockHash(ctx, tx, sha256); err != nil {
		return EvidenceItem{}, false, err
	}
	if db.blobCheck != nil {
		present, err := db.blobCheck(ctx, sha256)
		if err != nil {
			return EvidenceItem{}, false, err
		}
		if !present {
			return EvidenceItem{}, false, ErrBlobMissing
		}
	}
	at := now()
	id := NewID()
	tag, err := tx.Exec(ctx,
		`INSERT INTO evidence (id, case_id, sha256, size_bytes, kind, original_name, source, stored_at, collected_at, added_at, added_by, custody_format)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		 ON CONFLICT (case_id, sha256) DO NOTHING`,
		id, caseID, sha256, size, meta.Kind, meta.OriginalName, []byte(meta.Source), evidence.StoredPath(sha256),
		meta.CollectedAt, at, meta.Actor, currentCustodyFormat)
	if err != nil {
		return EvidenceItem{}, false, err
	}
	if tag.RowsAffected() == 0 {
		// The case already holds this content.
		item, err := scanEvidence(tx.QueryRow(ctx,
			`SELECT `+evidenceColumns+` FROM evidence WHERE case_id = $1 AND sha256 = $2`, caseID, sha256))
		if err != nil {
			return EvidenceItem{}, false, err
		}
		_, err = appendCustody(ctx, tx, item, at, meta.Actor, "duplicate_add",
			map[string]any{"offered_name": meta.OriginalName, "size_bytes": size}, "custody.added")
		return item, false, err
	}
	item, err := scanEvidence(tx.QueryRow(ctx, `SELECT `+evidenceColumns+` FROM evidence WHERE id = $1`, id))
	if err != nil {
		return EvidenceItem{}, false, err
	}
	// The received entry holds the facts of the evidence row. Verification
	// compares them with the row, so an edit of the row shows.
	if _, err := appendCustody(ctx, tx, item, at, meta.Actor, "received",
		map[string]any{"sha256": item.SHA256, "size_bytes": item.SizeBytes, "kind": item.Kind, "original_name": item.OriginalName}, ""); err != nil {
		return EvidenceItem{}, false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE cases SET updated_at = $2 WHERE id = $1`, caseID, at); err != nil {
		return EvidenceItem{}, false, err
	}
	// A Windows event log is queued for analysis in this same transaction.
	if db.evtxCheck != nil {
		isLog, err := db.evtxCheck(ctx, sha256)
		if err != nil {
			return EvidenceItem{}, false, err
		}
		if isLog {
			if _, err := tx.Exec(ctx, `UPDATE evidence SET event_log = true WHERE id = $1`, item.ID); err != nil {
				return EvidenceItem{}, false, err
			}
			item.EventLog = true
			if _, err := enqueueJobTx(ctx, tx, &caseID, JobDetect, map[string]any{"evidence_id": item.ID}, time.Time{}); err != nil {
				return EvidenceItem{}, false, err
			}
		}
	}
	err = writeCaseEvent(ctx, tx, caseID, at, "evidence.added", map[string]any{
		"evidence_id": item.ID, "sha256": item.SHA256, "size_bytes": item.SizeBytes,
		"kind": item.Kind, "original_name": item.OriginalName, "added_by": item.AddedBy, "event_log": item.EventLog,
	})
	return item, true, err
}

// appendCustody adds one entry to the custody chain of item, with its audit
// row and, when eventType is not empty, a case event. The case must be locked
// by the caller; that lock also serialises appends, so the chain cannot fork.
func appendCustody(ctx context.Context, tx pgx.Tx, item EvidenceItem, at time.Time, actor, action string, detail any, eventType string) (evidence.Entry, error) {
	prev := item.SHA256
	err := tx.QueryRow(ctx,
		`SELECT entry_hash FROM custody_events WHERE evidence_id = $1 ORDER BY id DESC LIMIT 1`, item.ID).Scan(&prev)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return evidence.Entry{}, err
	}
	entry, err := evidence.NewEntry(prev, custodyCaseID(item), item.ID, at, actor, action, detail)
	if err != nil {
		return evidence.Entry{}, err
	}
	if err := tx.QueryRow(ctx,
		`INSERT INTO custody_events (evidence_id, at, actor, action, detail, prev_hash, entry_hash)
		 VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
		item.ID, entry.At, actor, action, []byte(entry.Detail), entry.PrevHash, entry.EntryHash).Scan(&entry.ID); err != nil {
		return evidence.Entry{}, err
	}
	// The audit row repeats the entry hash. The custody endpoint compares the
	// last custody hash with it, which shows that entries were cut off the end.
	auditAction := "custody." + action
	if action == "received" {
		auditAction = "evidence.added"
	}
	if err := writeAudit(ctx, tx, at, actor, auditAction, "evidence", item.ID,
		map[string]any{"case_id": item.CaseID, "custody_id": entry.ID, "entry_hash": entry.EntryHash, "sha256": item.SHA256}); err != nil {
		return evidence.Entry{}, err
	}
	if eventType != "" {
		if err := writeCaseEvent(ctx, tx, item.CaseID, at, eventType, map[string]any{
			"evidence_id": item.ID, "custody_id": entry.ID, "action": action, "actor": actor,
			"at": at.UTC().Format(time.RFC3339Nano),
		}); err != nil {
			return evidence.Entry{}, err
		}
	}
	return entry, nil
}

// AppendCustody adds a custody entry (read, verified, verify_failed, exported)
// to an evidence item, with an audit row and a custody.added case event.
func (db *DB) AppendCustody(ctx context.Context, evidenceID, actor, action string, detail any) (evidence.Entry, error) {
	var entry evidence.Entry
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		// case_id and sha256 never change, so they can be read before the lock.
		item, err := scanEvidence(tx.QueryRow(ctx, `SELECT `+evidenceColumns+` FROM evidence WHERE id = $1`, evidenceID))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := lockCase(ctx, tx, item.CaseID); err != nil {
			return err
		}
		entry, err = appendCustody(ctx, tx, item, now(), actor, action, detail, "custody.added")
		return err
	})
	return entry, err
}

func (db *DB) GetEvidence(ctx context.Context, id string) (EvidenceItem, error) {
	item, err := scanEvidence(db.QueryRow(ctx, `SELECT `+evidenceColumns+` FROM evidence WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return EvidenceItem{}, ErrNotFound
	}
	return item, err
}

func (db *DB) ListEvidence(ctx context.Context, caseID string) ([]EvidenceItem, error) {
	if _, err := db.GetCase(ctx, caseID); err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, `SELECT `+evidenceColumns+` FROM evidence WHERE case_id = $1 ORDER BY added_at, id`, caseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []EvidenceItem{}
	for rows.Next() {
		item, err := scanEvidence(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// CustodyReport is the custody record of one evidence item and what the
// ledger found when it checked it.
type CustodyReport struct {
	Entries []evidence.Entry
	// ChainValid is false when the record is inconsistent: the hashes do not
	// link, the first entry disagrees with the evidence row, or the newest
	// audit row names another last hash. It is true when no inconsistency is
	// found. It cannot tell that someone who controls the database rewrote
	// the whole record.
	ChainValid bool
	// Legacy marks evidence recorded before the case id joined the hashed
	// payload. Its record is checked by the older rules.
	Legacy bool
	// FileVerifiedAt is when the stored file last passed a hash check, and
	// FileVerifyFailedAt when it last failed one. Both come from the custody
	// entries. nil means never.
	FileVerifiedAt     *time.Time
	FileVerifyFailedAt *time.Time
}

// Custody returns the custody entries of an evidence item in order and whether
// they are consistent. See CustodyReport.
func (db *DB) Custody(ctx context.Context, evidenceID string) ([]evidence.Entry, bool, error) {
	report, err := db.CustodyReport(ctx, evidenceID)
	return report.Entries, report.ChainValid, err
}

// CustodyReport reads the evidence row, its custody entries and the newest
// audit hash in one repeatable-read, read-only transaction, so the three come
// from one moment. Separate statements would let an append that commits in
// between look like a broken chain.
func (db *DB) CustodyReport(ctx context.Context, evidenceID string) (CustodyReport, error) {
	var report CustodyReport
	err := pgx.BeginTxFunc(ctx, db.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		item, err := scanEvidence(tx.QueryRow(ctx, `SELECT `+evidenceColumns+` FROM evidence WHERE id = $1`, evidenceID))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx,
			`SELECT id, evidence_id::text, at, actor, action, detail, prev_hash, entry_hash
			 FROM custody_events WHERE evidence_id = $1 ORDER BY id`, evidenceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		entries := []evidence.Entry{}
		for rows.Next() {
			var e evidence.Entry
			var detail []byte
			if err := rows.Scan(&e.ID, &e.EvidenceID, &e.At, &e.Actor, &e.Action, &detail, &e.PrevHash, &e.EntryHash); err != nil {
				return err
			}
			e.At = e.At.UTC()
			e.CaseID = custodyCaseID(item)
			e.Detail = json.RawMessage(detail)
			entries = append(entries, e)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()

		legacy := item.CustodyFormat < currentCustodyFormat
		report = CustodyReport{Entries: entries, Legacy: legacy}
		if legacy {
			report.ChainValid = evidence.VerifyLegacy(item.SHA256, entries)
		} else {
			report.ChainValid = evidence.Verify(item.SHA256, item.CaseID, entries)
		}
		if report.ChainValid {
			report.ChainValid = evidence.CheckReceived(entries, evidence.Facts{
				SHA256: item.SHA256, SizeBytes: item.SizeBytes, Kind: item.Kind, OriginalName: item.OriginalName,
			}, legacy)
		}
		if report.ChainValid {
			// The newest audit row of this evidence names the newest custody hash.
			var latest string
			err := tx.QueryRow(ctx,
				`SELECT detail->>'entry_hash' FROM audit_log
				 WHERE object_type = 'evidence' AND object_id = $1 AND detail ? 'entry_hash'
				 ORDER BY id DESC LIMIT 1`, evidenceID).Scan(&latest)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			report.ChainValid = err == nil && latest == entries[len(entries)-1].EntryHash
		}
		report.FileVerifiedAt, report.FileVerifyFailedAt = fileChecks(entries)
		return nil
	})
	if err != nil {
		return CustodyReport{}, err
	}
	return report, nil
}

// fileChecks finds the times of the newest passed and failed hash check of the
// stored file in the custody entries. A verified entry is a passed check, and
// so is a read whose outcome is completed: the whole file was hashed before and
// while it was sent. A read that stopped early is not.
func fileChecks(entries []evidence.Entry) (verified, failed *time.Time) {
	for _, e := range entries {
		at := e.At
		switch e.Action {
		case "verified":
			verified = &at
		case "read":
			// Reads of the legacy format hold verified: true. They checked the whole
			// file before the first byte, like a completed read.
			var detail struct {
				Outcome  string `json:"outcome"`
				Verified bool   `json:"verified"`
			}
			if json.Unmarshal(e.Detail, &detail) == nil && (detail.Outcome == "completed" || detail.Verified) {
				verified = &at
			}
		case "verify_failed":
			failed = &at
		}
	}
	return verified, failed
}

// HashReferenced reports whether any evidence row, in any case, names sha256.
func (db *DB) HashReferenced(ctx context.Context, sha256 string) (bool, error) {
	var used bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM evidence WHERE sha256 = $1)`, sha256).Scan(&used)
	return used, err
}

// AppendCustodyForHash adds one custody entry to every evidence item that names
// sha256. The stored file is shared by them, so an event that concerns the file
// concerns each item. It returns how many items got an entry.
func (db *DB) AppendCustodyForHash(ctx context.Context, sha256, actor, action string, detail any) (int, error) {
	rows, err := db.Query(ctx, `SELECT id::text FROM evidence WHERE sha256 = $1 ORDER BY added_at, id`, sha256)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for n, id := range ids {
		if _, err := db.AppendCustody(ctx, id, actor, action, detail); err != nil {
			return n, err
		}
	}
	return len(ids), nil
}
