package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Run states.
const (
	RunQueued  = "queued"
	RunRunning = "running"
	RunDone    = "done"
	RunPartial = "partial"
	RunFailed  = "failed"
)

// ErrNotEventLog means the evidence is not a Windows event log, so there is
// nothing to analyse.
var ErrNotEventLog = errors.New("this file is not a Windows event log")

// ErrRunNotActive means the run has ended (or never began), so it takes no more matches.
var ErrRunNotActive = errors.New("the analysis is not running")

// MessageDetectJobExhausted is what a run says when its job ran out of attempts.
const MessageDetectJobExhausted = "The analysis could not be completed because the detection service failed again and again. It was stopped. Ask for it again."

// DetectionRun is a row of detection_runs: one analysis of one evidence item with
// one engine and one ruleset.
type DetectionRun struct {
	ID             string          `json:"id"`
	CaseID         string          `json:"case_id"`
	EvidenceID     string          `json:"evidence_id"`
	Engine         string          `json:"engine"`
	EngineVersion  string          `json:"engine_version"`
	RulesetVersion string          `json:"ruleset_version"`
	Status         string          `json:"status"`
	Message        string          `json:"message"`
	MatchedEvents  int             `json:"matched_events"`
	Stats          json.RawMessage `json:"stats"`
	// SourceEndpoint is the host name of the endpoint that the evidence was
	// collected from. It is empty when the evidence was uploaded.
	SourceEndpoint string     `json:"source_endpoint,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	StartedAt      *time.Time `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at"`
}

const runColumns = `id::text, case_id::text, evidence_id::text, engine, engine_version, ruleset_version, status, message, matched_events, stats, source_endpoint, created_at, started_at, finished_at`

func scanRun(row pgx.Row) (DetectionRun, error) {
	var r DetectionRun
	var stats []byte
	err := row.Scan(&r.ID, &r.CaseID, &r.EvidenceID, &r.Engine, &r.EngineVersion, &r.RulesetVersion, &r.Status, &r.Message,
		&r.MatchedEvents, &stats, &r.SourceEndpoint, &r.CreatedAt, &r.StartedAt, &r.FinishedAt)
	r.Stats = json.RawMessage(stats)
	r.CreatedAt = r.CreatedAt.UTC()
	r.StartedAt, r.FinishedAt = utcPtr(r.StartedAt), utcPtr(r.FinishedAt)
	return r, err
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// SetEvtxCheck installs the check that adding evidence runs to see whether the
// stored file is a Windows event log (its first bytes are the event-log magic).
// Call it once at start, like SetBlobCheck.
func (db *DB) SetEvtxCheck(check func(ctx context.Context, hash string) (bool, error)) {
	db.evtxCheck = check
}

// SetDetectVersions records the engine and ruleset versions that the detection
// service runs with. The API reads them to say whether an analysis is current.
func (db *DB) SetDetectVersions(ctx context.Context, engine, engineVersion, rulesetVersion string) error {
	return db.inTx(ctx, func(tx pgx.Tx) error {
		for key, value := range map[string]string{
			"detect.engine": engine, "detect.engine_version": engineVersion, "detect.ruleset_version": rulesetVersion,
		} {
			if _, err := tx.Exec(ctx,
				`INSERT INTO ledger_meta (key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, key, value); err != nil {
				return err
			}
		}
		return nil
	})
}

// DetectVersions returns the versions the detection service last recorded. ok is
// false when it never started.
func (db *DB) DetectVersions(ctx context.Context) (engine, engineVersion, rulesetVersion string, ok bool, err error) {
	return detectVersions(ctx, db)
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func detectVersions(ctx context.Context, q rowQuerier) (engine, engineVersion, rulesetVersion string, ok bool, err error) {
	targets := map[string]*string{"detect.engine": &engine, "detect.engine_version": &engineVersion, "detect.ruleset_version": &rulesetVersion}
	for key, target := range targets {
		err = q.QueryRow(ctx, `SELECT value FROM ledger_meta WHERE key = $1`, key).Scan(target)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", "", false, nil
		}
		if err != nil {
			return "", "", "", false, err
		}
	}
	return engine, engineVersion, rulesetVersion, true, nil
}

func runEvent(run DetectionRun) map[string]any {
	return map[string]any{"run_id": run.ID, "evidence_id": run.EvidenceID, "status": run.Status,
		"matched_events": run.MatchedEvents, "message": run.Message, "ruleset_version": run.RulesetVersion}
}

func writeRunTransition(ctx context.Context, tx pgx.Tx, run DetectionRun, at time.Time) error {
	if err := writeCaseEvent(ctx, tx, run.CaseID, at, "detection.updated", runEvent(run)); err != nil {
		return err
	}
	_, err := appendGraphRevision(ctx, tx, run.CaseID, "detect", at, GraphMutation{})
	return err
}

// BeginDetection starts, or resumes, the run for this evidence and these
// versions. finished is true when that run already ended as done or partial:
// there is nothing to do. A run that failed is started again, so an analyst who
// asks again gets a new attempt; its message is cleared. A run that was running
// (the worker stopped) is resumed: the matches it has already written are known
// by their keys and are skipped.
func (db *DB) BeginDetection(ctx context.Context, evidenceID, engine, engineVersion, rulesetVersion string) (DetectionRun, bool, error) {
	var run DetectionRun
	finished := false
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var caseID string
		if err := tx.QueryRow(ctx, `SELECT case_id::text FROM evidence WHERE id = $1`, evidenceID).Scan(&caseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if err := lockCase(ctx, tx, caseID); err != nil {
			return err
		}
		at := now()
		existing, err := scanRun(tx.QueryRow(ctx,
			`SELECT `+runColumns+` FROM detection_runs WHERE evidence_id = $1 AND engine = $2 AND engine_version = $3 AND ruleset_version = $4 FOR UPDATE`,
			evidenceID, engine, engineVersion, rulesetVersion))
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			id := NewID()
			// The endpoint that the evidence was collected from, if any. The worker
			// compares the computer named in an event with it.
			var endpoint string
			if err := tx.QueryRow(ctx,
				`SELECT COALESCE((SELECT en.hostname FROM collection_files cf
					                  JOIN collections c ON c.id = cf.collection_id JOIN endpoints en ON en.id = c.endpoint_id
					                  WHERE cf.evidence_id = $1 ORDER BY cf.at, cf.collection_id LIMIT 1), '')`, evidenceID).Scan(&endpoint); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx,
				`INSERT INTO detection_runs (id, case_id, evidence_id, engine, engine_version, ruleset_version, status, created_at, started_at, source_endpoint)
					 VALUES ($1, $2, $3, $4, $5, $6, 'running', $7, $7, $8)`, id, caseID, evidenceID, engine, engineVersion, rulesetVersion, at, scrub(endpoint, 512)); err != nil {
				return err
			}
			run, err = scanRun(tx.QueryRow(ctx, `SELECT `+runColumns+` FROM detection_runs WHERE id = $1`, id))
			if err != nil {
				return err
			}
			return writeRunTransition(ctx, tx, run, at)
		case err != nil:
			return err
		}
		run = existing
		switch existing.Status {
		case RunDone, RunPartial:
			finished = true
			return nil
		case RunRunning:
			return nil // resumed
		}
		// queued or failed: start again.
		if _, err := tx.Exec(ctx,
			`UPDATE detection_runs SET status = 'running', message = '', started_at = $2, finished_at = NULL WHERE id = $1`, existing.ID, at); err != nil {
			return err
		}
		run, err = scanRun(tx.QueryRow(ctx, `SELECT `+runColumns+` FROM detection_runs WHERE id = $1`, existing.ID))
		if err != nil {
			return err
		}
		return writeRunTransition(ctx, tx, run, at)
	})
	return run, finished, err
}

// FinishDetection ends a run that is running as done, partial or failed. The
// message is plain text for the analyst. stats is for the record only.
func (db *DB) FinishDetection(ctx context.Context, runID, status, message string, stats any) error {
	if status != RunDone && status != RunPartial && status != RunFailed {
		return fmt.Errorf("%q is not an end state of a run", status)
	}
	return db.inTx(ctx, func(tx pgx.Tx) error {
		var caseID string
		if err := tx.QueryRow(ctx, `SELECT case_id::text FROM detection_runs WHERE id = $1`, runID).Scan(&caseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if err := lockCase(ctx, tx, caseID); err != nil {
			return err
		}
		at := now()
		tag, err := tx.Exec(ctx,
			`UPDATE detection_runs SET status = $2, message = $3, stats = $4, finished_at = $5 WHERE id = $1 AND status IN ('queued', 'running')`,
			runID, status, scrub(message, 1000), mustJSON(stats), at)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrRunNotActive
		}
		run, err := scanRun(tx.QueryRow(ctx, `SELECT `+runColumns+` FROM detection_runs WHERE id = $1`, runID))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE cases SET updated_at = $2 WHERE id = $1`, caseID, at); err != nil {
			return err
		}
		if err := writeAudit(ctx, tx, at, "detect", "detection."+status, "evidence", run.EvidenceID,
			map[string]any{"case_id": caseID, "run_id": runID, "matched_events": run.MatchedEvents, "ruleset_version": run.RulesetVersion}); err != nil {
			return err
		}
		return writeRunTransition(ctx, tx, run, at)
	})
}

// AnalyseResult says what AnalyseEvidence did.
type AnalyseResult struct {
	Queued  bool
	Message string
}

// AnalyseEvidence queues an analysis of an evidence item, for an analyst who asks.
// It does nothing, with a plain message, when an analysis is already waiting or
// running, or when this evidence was already analysed with the current engine
// and ruleset. A run that failed is queued again. Evidence added before event
// logs were recognised is checked now.
func (db *DB) AnalyseEvidence(ctx context.Context, evidenceID, actor string) (AnalyseResult, error) {
	var result AnalyseResult
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		result = AnalyseResult{}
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
		at := now()
		if !item.EventLog {
			if db.evtxCheck == nil {
				return ErrNotEventLog
			}
			isLog, err := db.evtxCheck(ctx, item.SHA256)
			if err != nil {
				return err
			}
			if !isLog {
				return ErrNotEventLog
			}
			if _, err := tx.Exec(ctx, `UPDATE evidence SET event_log = true WHERE id = $1`, item.ID); err != nil {
				return err
			}
			if _, err := appendGraphRevision(ctx, tx, item.CaseID, actor, at, GraphMutation{}); err != nil {
				return err
			}
		}
		var active bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM jobs WHERE kind = $1 AND payload->>'evidence_id' = $2 AND status IN ('queued', 'running'))`,
			JobDetect, item.ID).Scan(&active); err != nil {
			return err
		}
		if active {
			result.Message = "An analysis of this file is already waiting or running."
			return nil
		}
		engine, engineVersion, rulesetVersion, known, err := detectVersions(ctx, tx)
		if err != nil {
			return err
		}
		if known {
			var status string
			err := tx.QueryRow(ctx,
				`SELECT status FROM detection_runs WHERE evidence_id = $1 AND engine = $2 AND engine_version = $3 AND ruleset_version = $4`,
				item.ID, engine, engineVersion, rulesetVersion).Scan(&status)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil && (status == RunDone || status == RunPartial || status == RunRunning) {
				result.Message = "This file was already analysed with the current rules. Nothing new was queued."
				return nil
			}
		}
		if _, err := enqueueJobTx(ctx, tx, &item.CaseID, JobDetect, map[string]any{"evidence_id": item.ID}, time.Time{}); err != nil {
			return err
		}
		if err := writeAudit(ctx, tx, at, actor, "detection.requested", "evidence", item.ID, map[string]any{"case_id": item.CaseID}); err != nil {
			return err
		}
		result.Queued = true
		result.Message = "The analysis is queued."
		return writeCaseEvent(ctx, tx, item.CaseID, at, "detection.updated",
			map[string]any{"evidence_id": item.ID, "status": RunQueued})
	})
	return result, err
}

// FailDetectJob ends a detect job for good and, in the same transaction, ends its
// run as failed with a plain message for the analyst. reason is for the job row.
func (db *DB) FailDetectJob(ctx context.Context, id, worker, reason, message string) error {
	return db.inTx(ctx, func(tx pgx.Tx) error {
		var payload []byte
		err := tx.QueryRow(ctx,
			`UPDATE jobs SET status = 'failed', finished_at = now(), locked_by = NULL, error = $3
			 WHERE id = $1 AND locked_by = $2 AND status = 'running' RETURNING payload`, id, worker, scrub(reason, 1000)).Scan(&payload)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLeaseLost
		}
		if err != nil {
			return err
		}
		return failRunOfJobTx(ctx, tx, payload, message)
	})
}

// failRunOfJobTx ends the unfinished runs of the job's evidence as failed. When
// there is none, it records a failed run for the current versions, so the
// analyst sees why nothing was analysed.
func failRunOfJobTx(ctx context.Context, tx pgx.Tx, payload []byte, message string) error {
	var p struct {
		EvidenceID string `json:"evidence_id"`
	}
	if json.Unmarshal(payload, &p) != nil || !ValidID(p.EvidenceID) {
		return nil
	}
	var caseID string
	if err := tx.QueryRow(ctx, `SELECT case_id::text FROM evidence WHERE id = $1`, p.EvidenceID).Scan(&caseID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if err := lockCase(ctx, tx, caseID); err != nil {
		return err
	}
	at := now()
	rows, err := tx.Query(ctx,
		`UPDATE detection_runs SET status = 'failed', message = $2, finished_at = $3
		 WHERE evidence_id = $1 AND status IN ('queued', 'running') RETURNING `+runColumns, p.EvidenceID, scrub(message, 1000), at)
	if err != nil {
		return err
	}
	var failed []DetectionRun
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			rows.Close()
			return err
		}
		failed = append(failed, run)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(failed) == 0 {
		engine, engineVersion, rulesetVersion, ok, err := detectVersions(ctx, tx)
		if err != nil {
			return err
		}
		if !ok {
			engine, engineVersion, rulesetVersion = "unknown", "unknown", "unknown"
		}
		id := NewID()
		tag, err := tx.Exec(ctx,
			`INSERT INTO detection_runs (id, case_id, evidence_id, engine, engine_version, ruleset_version, status, message, created_at, finished_at)
			 VALUES ($1, $2, $3, $4, $5, $6, 'failed', $7, $8, $8) ON CONFLICT DO NOTHING`,
			id, caseID, p.EvidenceID, engine, engineVersion, rulesetVersion, scrub(message, 1000), at)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			run, err := scanRun(tx.QueryRow(ctx, `SELECT `+runColumns+` FROM detection_runs WHERE id = $1`, id))
			if err != nil {
				return err
			}
			failed = append(failed, run)
		}
	}
	for _, run := range failed {
		if err := writeAudit(ctx, tx, at, "detect", "detection.failed", "evidence", run.EvidenceID,
			map[string]any{"case_id": caseID, "run_id": run.ID}); err != nil {
			return err
		}
		if err := writeCaseEvent(ctx, tx, caseID, at, "detection.updated", runEvent(run)); err != nil {
			return err
		}
	}
	if len(failed) > 0 {
		_, err = appendGraphRevision(ctx, tx, caseID, "detect", at, GraphMutation{})
	}
	return err
}

// scrub makes text safe to store: valid UTF-8, no NUL (PostgreSQL text and jsonb
// cannot hold it), and at most max bytes, cut at a character boundary.
func scrub(s string, max int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "�")
	}
	if len(s) > max {
		n := max
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n]
	}
	return s
}

func scrubList(list []string, maxItems, maxBytes int) []string {
	if len(list) > maxItems {
		list = list[:maxItems]
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		out = append(out, scrub(item, maxBytes))
	}
	return out
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC().Truncate(time.Microsecond)
	return &u
}

func earlier(a, b *time.Time) *time.Time {
	if a == nil || (b != nil && b.Before(*a)) {
		return b
	}
	return a
}

func later(a, b *time.Time) *time.Time {
	if a == nil || (b != nil && b.After(*a)) {
		return b
	}
	return a
}

func uniqueStrings(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range list {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func severityOf(s string) string {
	switch s {
	case "low", "medium", "high", "critical":
		return s
	}
	return "info"
}
