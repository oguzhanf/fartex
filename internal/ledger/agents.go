package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// JobInvestigate is the job kind of an investigation. Its payload is {"run_id": ...}.
// The investigator service takes these jobs and no others.
const JobInvestigate = "agents.investigate"

// Statuses of an agent run.
const (
	AgentQueued  = "queued"
	AgentRunning = "running"
	AgentDone    = "done"
	AgentStopped = "stopped"
	AgentFailed  = "failed"
)

// Kinds of an agent step.
const (
	StepModelTurn  = "model_turn"
	StepToolCall   = "tool_call"
	StepToolResult = "tool_result"
	StepNote       = "note"
	StepError      = "error"
)

// Case event types of the investigator. The database lets the investigator role
// write these and no others.
const (
	EventAgentStep = "agent.step"
	EventAgentNote = "agent.note"
	EventAgentRun  = "agent.run"
)

// Bounds of what the investigator stores.
const (
	MaxNoteBytes       = 4000
	MaxNoteCitations   = 20
	MaxStepPayload     = 256 << 10
	MaxStepSummary     = 600
	MaxRunMessageBytes = 600
	// MaxAgentPage is the most rows any investigator read returns.
	MaxAgentPage = 100
)

// MessageInvestigationJobExhausted is what a run says when its job ran out of attempts.
const MessageInvestigationJobExhausted = "The investigation could not be completed because the investigation service failed again and again. Start a new investigation."

// ErrAgentRunNotActive means the investigation is not running (it ended, or it was never started).
var ErrAgentRunNotActive = errors.New("the investigation is not running")

// ErrBadCursor means a page cursor does not name a row of this case.
var ErrBadCursor = errors.New("the page cursor is not valid for this case")

// AgentRun is a row of agent_runs.
type AgentRun struct {
	ID               string     `json:"id"`
	CaseID           string     `json:"case_id"`
	Role             string     `json:"role"`
	Status           string     `json:"status"`
	StopReason       string     `json:"stop_reason"`
	Message          string     `json:"message"`
	RequestedBy      string     `json:"requested_by"`
	GraphVersionRead *int64     `json:"graph_version_read"`
	TokensIn         int64      `json:"tokens_in"`
	TokensOut        int64      `json:"tokens_out"`
	Turns            int        `json:"turns"`
	ModelFamily      *string    `json:"model_family"`
	ModelID          *string    `json:"model_id"`
	StopRequestedAt  *time.Time `json:"stop_requested_at"`
	CreatedAt        time.Time  `json:"created_at"`
	StartedAt        *time.Time `json:"started_at"`
	FinishedAt       *time.Time `json:"finished_at"`
}

const agentRunColumns = `id::text, case_id::text, role, status, stop_reason, message, requested_by, graph_version_read,
	tokens_in, tokens_out, turns, model_family, model_id, stop_requested_at, created_at, started_at, finished_at`

func scanAgentRun(row pgx.Row) (AgentRun, error) {
	var r AgentRun
	err := row.Scan(&r.ID, &r.CaseID, &r.Role, &r.Status, &r.StopReason, &r.Message, &r.RequestedBy, &r.GraphVersionRead,
		&r.TokensIn, &r.TokensOut, &r.Turns, &r.ModelFamily, &r.ModelID, &r.StopRequestedAt, &r.CreatedAt, &r.StartedAt, &r.FinishedAt)
	r.CreatedAt = r.CreatedAt.UTC()
	r.StopRequestedAt, r.StartedAt, r.FinishedAt = utcPtr(r.StopRequestedAt), utcPtr(r.StartedAt), utcPtr(r.FinishedAt)
	return r, err
}

func agentRunEvent(r AgentRun) map[string]any {
	event := map[string]any{"run_id": r.ID, "status": r.Status, "stop_reason": r.StopReason, "turns": r.Turns,
		"tokens_in": r.TokensIn, "tokens_out": r.TokensOut}
	// The model is there once the run has recorded it (and not before).
	if r.ModelFamily != nil && r.ModelID != nil {
		event["model_family"], event["model_id"] = *r.ModelFamily, *r.ModelID
	}
	return event
}

// StartInvestigation queues an investigation of a case: the run and its job, and
// the event agent.run, in one transaction. A case has at most one active run: when
// one exists it is returned and created is false.
func (db *DB) StartInvestigation(ctx context.Context, caseID, requestedBy string) (AgentRun, bool, error) {
	var run AgentRun
	created := false
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockCase(ctx, tx, caseID); err != nil {
			return err
		}
		active, err := scanAgentRun(tx.QueryRow(ctx,
			`SELECT `+agentRunColumns+` FROM agent_runs WHERE case_id = $1 AND status IN ('queued', 'running')`, caseID))
		if err == nil {
			run = active
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		at := now()
		id := NewID()
		run, err = scanAgentRun(tx.QueryRow(ctx,
			`INSERT INTO agent_runs (id, case_id, requested_by, created_at) VALUES ($1, $2, $3, $4) RETURNING `+agentRunColumns,
			id, caseID, scrub(requestedBy, 200), at))
		if err != nil {
			return err
		}
		if _, err := enqueueJobTx(ctx, tx, &caseID, JobInvestigate, map[string]string{"run_id": id}, time.Time{}); err != nil {
			return err
		}
		if err := writeCaseEvent(ctx, tx, caseID, at, EventAgentRun, agentRunEvent(run)); err != nil {
			return err
		}
		created = true
		return nil
	})
	return run, created && err == nil, err
}

// GetAgentRun reads one run. ErrNotFound when there is none.
func (db *DB) GetAgentRun(ctx context.Context, id string) (AgentRun, error) {
	if !ValidID(id) {
		return AgentRun{}, ErrNotFound
	}
	run, err := scanAgentRun(db.QueryRow(ctx, `SELECT `+agentRunColumns+` FROM agent_runs WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return AgentRun{}, ErrNotFound
	}
	return run, err
}

// Messages of a run that an operator cancelled before a worker took it up.
const (
	MessageCancelledBeforeStart = "An operator cancelled the investigation before it started."
	MessageCancelledNoWorker    = "An operator cancelled the investigation. The investigation service was not working on it, so it was ended at once. The notes written so far are kept."
	// MessageStaleInvestigation is what a run says when the service that held it stopped.
	MessageStaleInvestigation = "The investigation service stopped while this investigation was running, so it was ended. The notes written so far are kept. Start a new investigation."
)

// minLeaseFloor is the shortest silence of a job that counts as a dead worker. The
// database refuses an end by the api sooner than 15 seconds after the last heartbeat.
const minLeaseFloor = 20 * time.Second

// leaseSeconds is how old the last heartbeat of a job must be before nobody is
// taken to work on it.
func leaseSeconds() float64 { return max(JobVisibilityTimeout, minLeaseFloor).Seconds() }

// RequestAgentStop records that an operator asked the run to stop. A worker sees it
// between two steps and ends the run. When nobody works on the run (it is still
// queued, or its job has had no heartbeat for longer than the lease, because the
// investigation service is down) the request ends the run itself, as stopped with
// the reason operator_stop, so a case is never held by a run that no process will
// ever end. ErrAgentRunNotActive when the run already ended.
func (db *DB) RequestAgentStop(ctx context.Context, id string) (AgentRun, error) {
	if !ValidID(id) {
		return AgentRun{}, ErrNotFound
	}
	var out AgentRun
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var caseID string
		if err := tx.QueryRow(ctx, `SELECT case_id::text FROM agent_runs WHERE id = $1`, id).Scan(&caseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if err := lockCase(ctx, tx, caseID); err != nil {
			return err
		}
		at := now()
		run, err := scanAgentRun(tx.QueryRow(ctx,
			`UPDATE agent_runs SET stop_requested_at = COALESCE(stop_requested_at, $2)
			 WHERE id = $1 AND status IN ('queued', 'running') RETURNING `+agentRunColumns, id, at))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAgentRunNotActive
		}
		if err != nil {
			return err
		}
		out = run
		message := MessageCancelledBeforeStart
		if run.Status == AgentRunning {
			message = MessageCancelledNoWorker
			var held bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM jobs WHERE kind = $1 AND payload ->> 'run_id' = $2
				AND status = 'running' AND locked_at > now() - make_interval(secs => $3))`, JobInvestigate, id, leaseSeconds()).Scan(&held); err != nil {
				return err
			}
			if held {
				return nil
			}
		}
		ended, err := scanAgentRun(tx.QueryRow(ctx,
			`UPDATE agent_runs SET status = 'stopped', stop_reason = 'operator_stop', message = $2, finished_at = $3
			 WHERE id = $1 AND status IN ('queued', 'running') RETURNING `+agentRunColumns, id, message, at))
		if err != nil {
			return err
		}
		out = ended
		return writeCaseEvent(ctx, tx, caseID, at, EventAgentRun, agentRunEvent(ended))
	})
	return out, err
}

// FailStaleAgentRuns ends the running runs that no process works on: the run has
// no job that is queued to be taken again, and none whose lease is alive. The
// investigation service calls it when it starts. A run that was left running when
// the service stopped would otherwise hold its case until someone cancelled it.
// Each run ends as failed with the reason interrupted. It returns how many it ended.
func (db *DB) FailStaleAgentRuns(ctx context.Context) (int, error) {
	rows, err := db.Query(ctx,
		`SELECT r.id::text, r.case_id::text FROM agent_runs r
		 WHERE r.status = 'running' AND NOT EXISTS (
		     SELECT 1 FROM jobs j WHERE j.kind = $1 AND j.payload ->> 'run_id' = r.id::text
		       AND (j.status = 'queued' OR (j.status = 'running' AND j.locked_at > now() - make_interval(secs => $2))))
		 ORDER BY r.created_at LIMIT 100`, JobInvestigate, leaseSeconds())
	if err != nil {
		return 0, err
	}
	type stale struct{ id, caseID string }
	var list []stale
	for rows.Next() {
		var s stale
		if err := rows.Scan(&s.id, &s.caseID); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	ended := 0
	for _, s := range list {
		err := db.inTx(ctx, func(tx pgx.Tx) error {
			if err := lockLegacyCase(ctx, tx, s.id, s.caseID); err != nil {
				return err
			}
			var run AgentRun
			return finishAgentRunTx(ctx, tx, s.caseID, s.id, AgentFailed, "interrupted", MessageStaleInvestigation, &run)
		})
		switch {
		case err == nil:
			ended++
		case errors.Is(err, ErrAgentRunNotActive):
			// Ended by someone else meanwhile.
		default:
			return ended, err
		}
	}
	return ended, nil
}

// BeginAgentRun moves a queued run to running, records the graph version it reads
// (the newest case event now) and writes the event agent.run. started is true when
// this call did it. A run that is already running, or that ended, is returned as
// it is with started false: the caller decides (a running run of a job that was
// claimed again belongs to a process that stopped).
func (db *DB) BeginAgentRun(ctx context.Context, id string) (AgentRun, bool, error) {
	if !ValidID(id) {
		return AgentRun{}, false, ErrNotFound
	}
	var run AgentRun
	started := false
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var caseID string
		if err := tx.QueryRow(ctx, `SELECT case_id::text FROM agent_runs WHERE id = $1`, id).Scan(&caseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		var version int64
		if err := tx.QueryRow(ctx, `SELECT legacy_lock_case($1,$2)`, id, caseID).Scan(&version); err != nil {
			return err
		}
		at := now()
		updated, err := scanAgentRun(tx.QueryRow(ctx,
			`UPDATE agent_runs SET status = 'running', started_at = $2,
			        graph_version_read = $3
			 WHERE id = $1 AND status = 'queued' AND stop_requested_at IS NULL RETURNING `+agentRunColumns, id, at, version))
		if err == nil {
			run, started = updated, true
			return writeCaseEvent(ctx, tx, caseID, at, EventAgentRun, agentRunEvent(run))
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		run, err = scanAgentRun(tx.QueryRow(ctx, `SELECT `+agentRunColumns+` FROM agent_runs WHERE id = $1`, id))
		return err
	})
	return run, started && err == nil, err
}

func lockLegacyCase(ctx context.Context, tx pgx.Tx, runID, caseID string) error {
	_, err := tx.Exec(ctx, `SELECT legacy_lock_case($1,$2)`, runID, caseID)
	return err
}

// AgentStepInput is one step to write.
type AgentStepInput struct {
	Kind    string
	Summary string
	// Payload is any JSON value. It is stored as it is; the caller has bounded and
	// cleaned it. A payload above MaxStepPayload is refused.
	Payload   any
	TokensIn  int
	TokensOut int
	// Turn counts the step as a model turn: the run's turns grow by one.
	Turn bool
}

// AddAgentStep appends a step to a running run, adds its tokens and turn to the
// totals of the run and writes the event agent.step, in one transaction. It
// returns the run as it is after the step, and the number of the step. A run that
// is not running gives ErrAgentRunNotActive and nothing is written.
func (db *DB) AddAgentStep(ctx context.Context, runID string, in AgentStepInput) (AgentRun, int, error) {
	if !ValidID(runID) {
		return AgentRun{}, 0, ErrNotFound
	}
	if in.TokensIn < 0 || in.TokensOut < 0 {
		return AgentRun{}, 0, errors.New("the tokens of a step cannot be negative")
	}
	payload, err := stepPayload(in.Payload)
	if err != nil {
		return AgentRun{}, 0, err
	}
	var run AgentRun
	var seq int
	err = db.inTx(ctx, func(tx pgx.Tx) error {
		var caseID string
		if err := tx.QueryRow(ctx, `SELECT case_id::text FROM agent_runs WHERE id = $1`, runID).Scan(&caseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if err := lockLegacyCase(ctx, tx, runID, caseID); err != nil {
			return err
		}
		var err error
		run, seq, err = appendStepTx(ctx, tx, runID, caseID, in, payload)
		return err
	})
	return run, seq, err
}

func stepPayload(value any) ([]byte, error) {
	if value == nil {
		return []byte("{}"), nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("the step payload cannot be encoded: %w", err)
	}
	data, err = cleanPayload(data)
	if err != nil {
		return nil, fmt.Errorf("the step payload cannot be cleaned: %w", err)
	}
	data, err = cleanPayload(data)
	if err != nil {
		return nil, fmt.Errorf("the step payload cannot be cleaned: %w", err)
	}
	if len(data) > MaxStepPayload {
		return nil, errors.New("the step payload is too large")
	}
	return data, nil
}

// appendStepTx writes a step and its event. The case must be locked. The run row
// is updated first: that locks it, so seq cannot repeat, and it proves the run is running.
func appendStepTx(ctx context.Context, tx pgx.Tx, runID, caseID string, in AgentStepInput, payload []byte) (AgentRun, int, error) {
	turn := 0
	if in.Turn {
		turn = 1
	}
	run, err := scanAgentRun(tx.QueryRow(ctx,
		`UPDATE agent_runs SET tokens_in = tokens_in + $2, tokens_out = tokens_out + $3, turns = turns + $4
		 WHERE id = $1 AND status = 'running' AND stop_requested_at IS NULL RETURNING `+agentRunColumns, runID, in.TokensIn, in.TokensOut, turn))
	if errors.Is(err, pgx.ErrNoRows) {
		return AgentRun{}, 0, ErrAgentRunNotActive
	}
	if err != nil {
		return AgentRun{}, 0, err
	}
	var seq int
	if err := tx.QueryRow(ctx, `SELECT COALESCE(max(seq), 0) + 1 FROM agent_steps WHERE run_id = $1`, runID).Scan(&seq); err != nil {
		return AgentRun{}, 0, err
	}
	at := now()
	if _, err := tx.Exec(ctx,
		`INSERT INTO agent_steps (run_id, seq, kind, summary, payload, tokens_in, tokens_out, at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		runID, seq, in.Kind, scrub(in.Summary, MaxStepSummary), payload, in.TokensIn, in.TokensOut, at); err != nil {
		return AgentRun{}, 0, err
	}
	err = writeCaseEvent(ctx, tx, caseID, at, EventAgentStep, map[string]any{
		"run_id": runID, "seq": seq, "kind": in.Kind, "summary": scrub(in.Summary, MaxStepSummary)})
	return run, seq, err
}

// AgentStep is a row of agent_steps.
type AgentStep struct {
	RunID     string          `json:"run_id"`
	Seq       int             `json:"seq"`
	Kind      string          `json:"kind"`
	Summary   string          `json:"summary"`
	Payload   json.RawMessage `json:"payload"`
	TokensIn  int             `json:"tokens_in"`
	TokensOut int             `json:"tokens_out"`
	At        time.Time       `json:"at"`
}

// AgentSteps returns up to limit steps of a run after the given number, in order.
func (db *DB) AgentSteps(ctx context.Context, runID string, after, limit int) ([]AgentStep, bool, error) {
	limit = clampPage(limit)
	rows, err := db.Query(ctx,
		`SELECT run_id::text, seq, kind, summary, payload, tokens_in, tokens_out, at FROM agent_steps
		 WHERE run_id = $1 AND seq > $2 ORDER BY seq LIMIT $3`, runID, after, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []AgentStep
	for rows.Next() {
		var s AgentStep
		var payload []byte
		if err := rows.Scan(&s.RunID, &s.Seq, &s.Kind, &s.Summary, &payload, &s.TokensIn, &s.TokensOut, &s.At); err != nil {
			return nil, false, err
		}
		s.Payload, s.At = json.RawMessage(payload), s.At.UTC()
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	return out, more, nil
}

func clampPage(limit int) int {
	if limit < 1 {
		return 1
	}
	if limit > MaxAgentPage {
		return MaxAgentPage
	}
	return limit
}

// Citation names one item of a case that a note rests on. Kind is finding,
// occurrence, evidence or entity.
type Citation struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Kinds of citation.
const (
	CiteFinding    = "finding"
	CiteOccurrence = "occurrence"
	CiteEvidence   = "evidence"
	CiteEntity     = "entity"
)

// CitationError says which citation of a note is not valid and why. The reason is
// plain text that holds no text from evidence.
type CitationError struct {
	Index  int
	Kind   string
	Reason string
}

func (e *CitationError) Error() string {
	if e.Index < 0 {
		return e.Reason
	}
	return fmt.Sprintf("citation %d (%s): %s", e.Index+1, scrub(e.Kind, 20), e.Reason)
}

// NoteInput is a note to store.
type NoteInput struct {
	// CallID is the model's tool call that writes the note. A call that is made
	// again returns the note it wrote the first time.
	CallID    string
	Text      string
	Certainty string
	Citations []Citation
}

// AgentNote is a row of agent_notes.
type AgentNote struct {
	ID        string     `json:"id"`
	CaseID    string     `json:"case_id"`
	RunID     string     `json:"run_id"`
	Seq       int        `json:"seq"`
	Text      string     `json:"text"`
	Certainty string     `json:"certainty"`
	Citations []Citation `json:"citations"`
	CreatedAt time.Time  `json:"created_at"`
	// ModelFamily and ModelID name the model that wrote the note: the model of its run. Both are null
	// for a note of a run whose model was not recorded.
	ModelFamily *string `json:"model_family"`
	ModelID     *string `json:"model_id"`
}

const agentNoteColumns = `id::text, case_id::text, run_id::text, seq, text, certainty, citations, created_at, model_family, model_id`

func scanAgentNote(row pgx.Row) (AgentNote, error) {
	var n AgentNote
	var citations []byte
	err := row.Scan(&n.ID, &n.CaseID, &n.RunID, &n.Seq, &n.Text, &n.Certainty, &citations, &n.CreatedAt, &n.ModelFamily, &n.ModelID)
	if err != nil {
		return n, err
	}
	n.CreatedAt = n.CreatedAt.UTC()
	if err := json.Unmarshal(citations, &n.Citations); err != nil {
		return n, err
	}
	return n, nil
}

// RecordAgentNote stores a note of a running run. In one transaction it checks
// every citation against the case of the run, then writes the note, its step and
// the event agent.note. A citation that does not name an item of this case gives a
// *CitationError and nothing is written: a note is never stored without a valid
// citation. created is false when the same call already wrote a note.
func (db *DB) RecordAgentNote(ctx context.Context, runID string, in NoteInput) (AgentNote, bool, error) {
	if !ValidID(runID) {
		return AgentNote{}, false, ErrNotFound
	}
	text := strings.TrimSpace(stripControls(in.Text, true))
	callID := SafeCallID(in.CallID)
	if text == "" || len(text) > MaxNoteBytes {
		return AgentNote{}, false, &CitationError{Index: -1, Reason: "the note text is empty or too long"}
	}
	switch in.Certainty {
	case "observed", "inferred", "possible":
	default:
		return AgentNote{}, false, &CitationError{Index: -1, Reason: "the certainty must be observed, inferred or possible"}
	}
	if callID == "" {
		return AgentNote{}, false, errors.New("the note has no call id")
	}
	var note AgentNote
	created := false
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var caseID string
		if err := tx.QueryRow(ctx, `SELECT case_id::text FROM agent_runs WHERE id = $1`, runID).Scan(&caseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if err := lockLegacyCase(ctx, tx, runID, caseID); err != nil {
			return err
		}
		var active bool
		if err := tx.QueryRow(ctx, `SELECT status = 'running' AND stop_requested_at IS NULL FROM agent_runs WHERE id = $1`, runID).Scan(&active); err != nil {
			return err
		}
		if !active {
			return ErrAgentRunNotActive
		}
		readNote := func() (AgentNote, error) {
			return scanAgentNote(tx.QueryRow(ctx, `SELECT `+agentNoteColumns+` FROM legacy_note($1,$2)`, runID, callID))
		}
		existing, err := readNote()
		if err == nil {
			note = existing
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := checkCitations(ctx, tx, runID, caseID, in.Citations); err != nil {
			return err
		}
		citations, err := json.Marshal(in.Citations)
		if err != nil {
			return err
		}
		var seq int
		if err := tx.QueryRow(ctx, `SELECT COALESCE(max(seq), 0) + 1 FROM agent_notes WHERE run_id = $1`, runID).Scan(&seq); err != nil {
			return err
		}
		at := now()
		// The note takes the model of its run in the same statement (INSERT ... SELECT from the
		// run row), so it cannot name another model. The trigger agent_notes_model holds the same
		// rule for any other statement.
		inserted, err := tx.Exec(ctx,
			`INSERT INTO agent_notes (id, case_id, run_id, seq, call_id, text, certainty, citations, created_at, model_family, model_id)
			 SELECT $1::uuid, r.case_id, r.id, $3::integer, $4::text, $5::text, $6::text, $7::jsonb, $8::timestamptz, r.model_family, r.model_id
			 FROM agent_runs r WHERE r.id = $2::uuid ON CONFLICT (run_id, call_id) DO NOTHING`,
			NewID(), runID, seq, callID, text, in.Certainty, citations, at)
		if err != nil {
			return err
		}
		note, err = readNote()
		if err != nil || inserted.RowsAffected() == 0 {
			return err
		}
		if _, _, err := appendStepTx(ctx, tx, runID, caseID, AgentStepInput{
			Kind: StepNote, Summary: fmt.Sprintf("Note %d recorded (%s, %d citations).", seq, in.Certainty, len(in.Citations)),
			Payload: map[string]any{"note_id": note.ID, "note_seq": seq, "call_id": callID},
		}, mustJSON(map[string]any{"note_id": note.ID, "note_seq": seq, "call_id": callID})); err != nil {
			return err
		}
		created = true
		return writeCaseEvent(ctx, tx, caseID, at, EventAgentNote, map[string]any{
			"run_id": runID, "note_id": note.ID, "seq": seq, "certainty": in.Certainty})
	})
	return note, created && err == nil, err
}

// checkCitations proves that every citation names an item of the case. A citation
// of another case, of an item that does not exist, or of a kind that is not
// citable is refused.
func checkCitations(ctx context.Context, tx pgx.Tx, runID, caseID string, citations []Citation) error {
	if len(citations) == 0 {
		return &CitationError{Index: -1, Reason: "a note needs at least one citation"}
	}
	if len(citations) > MaxNoteCitations {
		return &CitationError{Index: -1, Reason: fmt.Sprintf("a note may cite at most %d items", MaxNoteCitations)}
	}
	for i, c := range citations {
		var query string
		var arg any = c.ID
		switch c.Kind {
		case CiteFinding:
			query = `SELECT EXISTS (SELECT 1 FROM legacy_findings($3) WHERE id = $1 AND case_id = $2)`
		case CiteEvidence:
			query = `SELECT EXISTS (SELECT 1 FROM legacy_evidence($3) WHERE id = $1 AND case_id = $2)`
		case CiteEntity:
			query = `SELECT EXISTS (SELECT 1 FROM legacy_entities($3) WHERE id = $1 AND case_id = $2)`
		case CiteOccurrence:
			query = `SELECT EXISTS (SELECT 1 FROM legacy_occurrences($3) WHERE id = $1 AND case_id = $2)`
			n, err := strconv.ParseInt(c.ID, 10, 64)
			if err != nil || n < 1 || strconv.FormatInt(n, 10) != c.ID {
				return &CitationError{Index: i, Kind: c.Kind, Reason: "an occurrence id is a whole number"}
			}
			arg = n
		default:
			return &CitationError{Index: i, Kind: c.Kind, Reason: "a citation is a finding, an occurrence, an evidence item or an entity"}
		}
		if c.Kind != CiteOccurrence && !ValidID(c.ID) {
			return &CitationError{Index: i, Kind: c.Kind, Reason: "the id is not an id of this kind"}
		}
		var exists bool
		if err := tx.QueryRow(ctx, query, arg, caseID, runID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return &CitationError{Index: i, Kind: c.Kind, Reason: "no such item in this case"}
		}
	}
	return nil
}

// AgentNotes returns the notes of a run in order.
func (db *DB) AgentNotes(ctx context.Context, runID string) ([]AgentNote, error) {
	rows, err := db.Query(ctx, `SELECT `+agentNoteColumns+` FROM agent_notes WHERE run_id = $1 ORDER BY seq`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentNote
	for rows.Next() {
		n, err := scanAgentNote(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// FinishAgentRun ends a queued or running run with a status (done, stopped or
// failed), a short reason code and a plain message, and writes the event
// agent.run. A run that already ended gives ErrAgentRunNotActive.
func (db *DB) FinishAgentRun(ctx context.Context, runID, status, reason, message string) (AgentRun, error) {
	if !ValidID(runID) {
		return AgentRun{}, ErrNotFound
	}
	switch status {
	case AgentDone, AgentStopped, AgentFailed:
	default:
		return AgentRun{}, errors.New("a run ends as done, stopped or failed")
	}
	var run AgentRun
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var caseID string
		if err := tx.QueryRow(ctx, `SELECT case_id::text FROM agent_runs WHERE id = $1`, runID).Scan(&caseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if err := lockLegacyCase(ctx, tx, runID, caseID); err != nil {
			return err
		}
		return finishAgentRunTx(ctx, tx, caseID, runID, status, reason, message, &run)
	})
	return run, err
}

func finishAgentRunTx(ctx context.Context, tx pgx.Tx, caseID, runID, status, reason, message string, out *AgentRun) error {
	at := now()
	run, err := scanAgentRun(tx.QueryRow(ctx,
		`UPDATE agent_runs SET status = $2, stop_reason = $3, message = $4, finished_at = $5
		 WHERE id = $1 AND status IN ('queued', 'running') RETURNING `+agentRunColumns,
		runID, status, scrub(reason, 40), scrub(message, MaxRunMessageBytes), at))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAgentRunNotActive
	}
	if err != nil {
		return err
	}
	*out = run
	return writeCaseEvent(ctx, tx, caseID, at, EventAgentRun, agentRunEvent(run))
}

// failAgentRunOfJobTx ends the run of an investigation job that ran out of
// attempts. The case is locked here, before the run is changed.
func failAgentRunOfJobTx(ctx context.Context, tx pgx.Tx, payload []byte, message string) error {
	var p struct {
		RunID string `json:"run_id"`
	}
	if json.Unmarshal(payload, &p) != nil || !ValidID(p.RunID) {
		return nil
	}
	var caseID string
	if err := tx.QueryRow(ctx, `SELECT case_id::text FROM agent_runs WHERE id = $1`, p.RunID).Scan(&caseID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if err := lockLegacyCase(ctx, tx, p.RunID, caseID); err != nil {
		return err
	}
	var run AgentRun
	err := finishAgentRunTx(ctx, tx, caseID, p.RunID, AgentFailed, "job_exhausted", message, &run)
	if errors.Is(err, ErrAgentRunNotActive) {
		return nil
	}
	return err
}
