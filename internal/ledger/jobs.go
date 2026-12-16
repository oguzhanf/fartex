package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Job kinds. The enrolled collector takes the collector.* kinds.
const (
	JobCollect       = "collector.collect"
	JobSync          = "collector.sync_endpoints"
	JobCancelPending = "collector.cancel_pending"
	JobReach         = "reach.collect"
)

// MessageJobExhausted is what a collection says when its job ran out of attempts.
const MessageJobExhausted = "The collection could not be completed because the collection service failed again and again. It was stopped. Start a new collection."

// JobVisibilityTimeout is how long a claimed job stays with its worker without a
// heartbeat. After that another worker may claim it. A worker that holds a job
// calls TouchJob more often than this.
var JobVisibilityTimeout = 45 * time.Second

// MaxJobAttempts is how many times a job may be claimed. A job that was claimed
// that often and still has no result is marked failed, so a job that kills its
// worker is not claimed for ever.
var MaxJobAttempts = 20

// ErrLeaseLost means the job is no longer held by this worker: its lease ran out
// and another worker may have it.
var ErrLeaseLost = errors.New("the job is no longer held by this worker")

// Job is a unit of work from the queue.
type Job struct {
	ID       string
	CaseID   *string
	Kind     string
	Payload  json.RawMessage
	Attempts int
}

// EnqueueJob adds a queued job. A zero runAfter means now.
func (db *DB) EnqueueJob(ctx context.Context, caseID *string, kind string, payload any, runAfter time.Time) (string, error) {
	var id string
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var err error
		id, err = enqueueJobTx(ctx, tx, caseID, kind, payload, runAfter)
		return err
	})
	return id, err
}

func enqueueJobTx(ctx context.Context, tx pgx.Tx, caseID *string, kind string, payload any, runAfter time.Time) (string, error) {
	if isAnalysisJobKind(kind) {
		return "", ErrAnalysisQueueRequired
	}
	at := now()
	if runAfter.IsZero() || runAfter.Before(at) {
		runAfter = at
	}
	id := NewID()
	_, err := tx.Exec(ctx,
		`INSERT INTO jobs (id, case_id, kind, payload, status, run_after, created_at) VALUES ($1, $2, $3, $4, 'queued', $5, $6)`,
		id, caseID, kind, mustJSON(payload), runAfter.UTC(), at)
	return id, err
}

// ClaimJob takes the next job of one of the kinds for worker. A queued job whose
// time has come, or a running job whose lease ran out, can be claimed. Many
// workers may call it at the same time: FOR UPDATE SKIP LOCKED gives each job to
// one of them. It returns nil when there is no job to take.
func (db *DB) ClaimJob(ctx context.Context, kinds []string, worker string) (*Job, error) {
	if slices.ContainsFunc(kinds, isAnalysisJobKind) {
		return nil, ErrAnalysisQueueRequired
	}
	visibility := JobVisibilityTimeout.Seconds()
	const ordinary = `((status = 'queued' AND run_after <= now())
		OR (status = 'running' AND locked_at < now() - make_interval(secs => $3)))`
	eligible := ordinary
	// A job that ran out of attempts is failed instead of claimed, and so is its
	// collection.
	if slices.Contains(kinds, JobReach) {
		if len(kinds) != 1 || worker == "" {
			return nil, errors.New("brokered jobs require a dedicated worker")
		}
		// Recovery requires a durable checkpoint. Until the executor adds it,
		// brokered jobs can only receive their initial lease.
		eligible = `status = 'queued' AND run_after <= now() AND attempts = 0
			AND EXISTS (SELECT 1 FROM reach_decisions d JOIN reach_requests r ON r.id=d.request_id
				WHERE d.job_id=jobs.id AND d.kind='approved' AND r.expires_at > clock_timestamp()
				AND reach_request_current(r.id)
				AND NOT EXISTS (SELECT 1 FROM reach_decisions stop WHERE stop.request_id=r.id AND stop.kind='revoked'))`
	} else if err := db.failExhaustedJobs(ctx, kinds, visibility); err != nil {
		return nil, err
	}
	var job Job
	var payload []byte
	query :=
		`WITH candidate AS (
		     SELECT id FROM jobs
		     WHERE kind = ANY($1) AND ` + eligible + `
		     ORDER BY run_after, created_at, id
		     FOR UPDATE SKIP LOCKED
		     LIMIT 1)
		 UPDATE jobs j
		 SET status = 'running', locked_by = $2, locked_at = now(), attempts = j.attempts + 1
		 FROM candidate
		 WHERE j.id = candidate.id
		 RETURNING j.id::text, j.case_id::text, j.kind, j.payload, j.attempts`
	args := []any{kinds, worker}
	if eligible == ordinary {
		args = append(args, visibility)
	}
	err := db.QueryRow(ctx, query, args...).Scan(&job.ID, &job.CaseID, &job.Kind, &payload, &job.Attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	job.Payload = json.RawMessage(payload)
	return &job, nil
}

// leaseUpdate runs an update that only touches a job this worker still holds.
func (db *DB) leaseUpdate(ctx context.Context, query string, args ...any) error {
	tag, err := db.Exec(ctx, query, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

// TouchJob renews the lease. It returns ErrLeaseLost when another worker took
// the job over.
func (db *DB) TouchJob(ctx context.Context, id, worker string) error {
	return db.leaseUpdate(ctx,
		`UPDATE jobs SET locked_at = now() WHERE id = $1 AND locked_by = $2 AND status = 'running'
		 AND kind NOT LIKE 'analysis.%'`, id, worker)
}

// CompleteJob marks the job done.
func (db *DB) CompleteJob(ctx context.Context, id, worker string) error {
	return db.leaseUpdate(ctx,
		`UPDATE jobs SET status = 'done', finished_at = now(), locked_by = NULL, error = NULL
		 WHERE id = $1 AND locked_by = $2 AND status = 'running' AND kind NOT LIKE 'analysis.%'`, id, worker)
}

// FailJob ends an attempt that went wrong. With a retryAfter above zero the job
// goes back to the queue for that time later, and the attempt stays counted.
// With zero the job is failed for good.
func (db *DB) FailJob(ctx context.Context, id, worker string, retryAfter time.Duration, reason string) error {
	if retryAfter > 0 {
		return db.leaseUpdate(ctx,
			`UPDATE jobs SET status = 'queued', locked_by = NULL, locked_at = NULL, error = $3,
			        run_after = now() + make_interval(secs => $4)
			 WHERE id = $1 AND locked_by = $2 AND status = 'running' AND kind NOT LIKE 'analysis.%'`, id, worker, reason, retryAfter.Seconds())
	}
	return db.leaseUpdate(ctx,
		`UPDATE jobs SET status = 'failed', finished_at = now(), locked_by = NULL, error = $3
		 WHERE id = $1 AND locked_by = $2 AND status = 'running' AND kind NOT LIKE 'analysis.%'`, id, worker, reason)
}

// ReleaseJob gives the job back without counting the attempt. A worker uses it
// when the work must wait for something outside (the collection service is not
// reachable): waiting is not a failure.
func (db *DB) ReleaseJob(ctx context.Context, id, worker string, retryAfter time.Duration) error {
	return db.leaseUpdate(ctx,
		`UPDATE jobs SET status = 'queued', locked_by = NULL, locked_at = NULL,
		        attempts = GREATEST(attempts - 1, 0), run_after = now() + make_interval(secs => $3)
		 WHERE id = $1 AND locked_by = $2 AND status = 'running' AND kind <> 'reach.collect'
		 AND kind NOT LIKE 'analysis.%'`, id, worker, retryAfter.Seconds())
}

// EnsurePeriodicJob makes sure a job of this kind is queued or running. When
// none is, it queues one that is due `every` after the last one finished. Done
// jobs of the kind older than an hour are removed so they do not pile up. It
// reports whether it queued a job.
func (db *DB) EnsurePeriodicJob(ctx context.Context, kind string, every time.Duration) (bool, error) {
	if isAnalysisJobKind(kind) {
		return false, ErrAnalysisQueueRequired
	}
	created := false
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		// One transaction at a time per kind decides, so two callers do not queue two jobs.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "ensure-job:"+kind); err != nil {
			return err
		}
		var active int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind = $1 AND status IN ('queued', 'running')`, kind).Scan(&active); err != nil {
			return err
		}
		var last *time.Time
		if err := tx.QueryRow(ctx, `SELECT max(finished_at) FROM jobs WHERE kind = $1 AND status = 'done'`, kind).Scan(&last); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM jobs WHERE kind = $1 AND status = 'done' AND finished_at < now() - interval '1 hour'`, kind); err != nil {
			return err
		}
		if active > 0 {
			return nil
		}
		runAfter := time.Time{}
		if last != nil && every > 0 {
			runAfter = last.Add(every)
		}
		if _, err := enqueueJobTx(ctx, tx, nil, kind, map[string]any{}, runAfter); err != nil {
			return err
		}
		created = true
		return nil
	})
	return created, err
}

// failExhaustedJobs fails the running jobs of the kinds that were claimed
// MaxJobAttempts times and whose lease ran out. A collect job takes its
// collection with it, in the same transaction.
func (db *DB) failExhaustedJobs(ctx context.Context, kinds []string, visibility float64) error {
	const due = `kind = ANY($1) AND status = 'running' AND attempts >= $2 AND locked_at < now() - make_interval(secs => $3)`
	var any bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM jobs WHERE `+due+`)`, kinds, MaxJobAttempts, visibility).Scan(&any); err != nil {
		return err
	}
	if !any {
		return nil
	}
	return db.inTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx,
			`UPDATE jobs SET status = 'failed', finished_at = now(), locked_by = NULL,
			        error = 'The job was claimed too many times without a result.'
			 WHERE `+due+` RETURNING kind, payload`, kinds, MaxJobAttempts, visibility)
		if err != nil {
			return err
		}
		type failed struct {
			kind    string
			payload []byte
		}
		var list []failed
		for rows.Next() {
			var f failed
			if err := rows.Scan(&f.kind, &f.payload); err != nil {
				rows.Close()
				return err
			}
			list = append(list, f)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, f := range list {
			switch f.kind {
			case JobCollect:
				if err := failCollectionOfJobTx(ctx, tx, f.payload); err != nil {
					return err
				}
			case JobDetect:
				if err := failRunOfJobTx(ctx, tx, f.payload, MessageDetectJobExhausted); err != nil {
					return err
				}
			case JobInvestigate:
				if err := failAgentRunOfJobTx(ctx, tx, f.payload, MessageInvestigationJobExhausted); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// FailCollectJob ends a collect job for good (it ran out of attempts) and, in the
// same transaction, ends its collection as failed with a plain message, with
// the audit row and the case event, and queues the cancel of its flow.
func (db *DB) FailCollectJob(ctx context.Context, id, worker, reason string) error {
	return db.inTx(ctx, func(tx pgx.Tx) error {
		var payload []byte
		err := tx.QueryRow(ctx,
			`UPDATE jobs SET status = 'failed', finished_at = now(), locked_by = NULL, error = $3
			 WHERE id = $1 AND locked_by = $2 AND status = 'running' AND kind NOT LIKE 'analysis.%'
			 RETURNING payload`, id, worker, reason).Scan(&payload)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLeaseLost
		}
		if err != nil {
			return err
		}
		return failCollectionOfJobTx(ctx, tx, payload)
	})
}

func isAnalysisJobKind(kind string) bool {
	return strings.HasPrefix(kind, "analysis.")
}

func failCollectionOfJobTx(ctx context.Context, tx pgx.Tx, payload []byte) error {
	var p struct {
		CollectionID string `json:"collection_id"`
	}
	if json.Unmarshal(payload, &p) != nil || !ValidID(p.CollectionID) {
		return nil
	}
	var caseID string
	if err := tx.QueryRow(ctx, `SELECT case_id::text FROM collections WHERE id = $1`, p.CollectionID).Scan(&caseID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if err := lockCase(ctx, tx, caseID); err != nil {
		return err
	}
	message := MessageJobExhausted
	_, _, err := updateCollectionTx(ctx, tx, p.CollectionID, CollectionChange{
		From: ActiveStatuses, Status: StatusFailed, Message: &message, CancelFlow: true})
	return err
}
