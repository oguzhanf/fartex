package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/reach"
)

// Collection statuses. The API returns them as they are.
const (
	StatusQueued          = "queued"
	StatusWaitingEndpoint = "waiting_endpoint"
	StatusRunning         = "running"
	StatusTransferring    = "transferring"
	StatusDone            = "done"
	StatusPartial         = "partial"
	StatusFailed          = "failed"
	StatusCancelled       = "cancelled"
	StatusExpired         = "expired"
)

// ActiveStatuses are the statuses of a collection that is not finished.
var ActiveStatuses = []string{StatusQueued, StatusWaitingEndpoint, StatusRunning, StatusTransferring}

func isActive(status string) bool { return slices.Contains(ActiveStatuses, status) }

var (
	// ErrCollectionClosed means the collection is finished (for example
	// cancelled) and takes no more files.
	ErrCollectionClosed = errors.New("the collection is finished")
)

// ActiveElsewhereError means the same endpoint and profile are being collected
// for another case. It does not say which case: the caller may not be allowed
// to see it.
type ActiveElsewhereError struct{}

func (e *ActiveElsewhereError) Error() string {
	return "this endpoint is already being collected with the same profile for another case"
}

// cleanText makes text that an endpoint sent safe to store: invalid UTF-8 and NUL
// (which PostgreSQL text cannot hold) become U+FFFD. Nothing else is changed; the
// text stays data.
func cleanText(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	if strings.ContainsRune(s, 0) {
		s = strings.ReplaceAll(s, "\x00", "�")
	}
	return s
}

// CleanText is cleanText for callers outside the package.
func CleanText(s string) string { return cleanText(s) }

// Endpoint is a machine that Velociraptor knows. Hostname and OS are data from
// the endpoint.
type Endpoint struct {
	ID          string    `json:"id"`
	ClientID    string    `json:"collector_client_id"`
	Hostname    string    `json:"hostname"`
	OS          string    `json:"os"`
	FirstSeenAt time.Time `json:"first_seen_at"`
	LastSeenAt  time.Time `json:"last_seen_at"`
}

// EndpointInput is one client as the collection service reports it.
type EndpointInput struct {
	ClientID string
	Hostname string
	OS       string
	LastSeen time.Time
	Raw      json.RawMessage
}

// UpsertEndpoints records the clients. An endpoint keeps its id, and its first
// seen time, for ever.
func (db *DB) UpsertEndpoints(ctx context.Context, items []EndpointInput) error {
	return db.inTx(ctx, func(tx pgx.Tx) error {
		// Lock existing identities in a stable order and remember only cases
		// whose durable endpoint metadata may change. Heartbeats stay live.
		var clients, names, systems []string
		for _, item := range items {
			clients = append(clients, item.ClientID)
			names = append(names, cleanText(item.Hostname))
			systems = append(systems, cleanText(item.OS))
		}
		rows, err := tx.Query(ctx, `WITH previous AS MATERIALIZED (
			SELECT id,collector_client_id,hostname,os FROM endpoints
			WHERE collector_client_id=ANY($1::text[]) ORDER BY id FOR NO KEY UPDATE
		)
		SELECT DISTINCT c.case_id::text FROM previous e
		JOIN unnest($1::text[],$2::text[],$3::text[]) incoming(client,name,system_name)
			ON incoming.client=e.collector_client_id
		JOIN collections c ON c.endpoint_id=e.id
		WHERE (e.hostname,e.os) IS DISTINCT FROM (incoming.name,incoming.system_name) ORDER BY 1`, clients, names, systems)
		if err != nil {
			return err
		}
		affected, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, item := range items {
			raw := item.Raw
			if len(raw) == 0 || !json.Valid(raw) {
				raw = json.RawMessage(`{}`)
			}
			// jsonb cannot hold NUL either; the raw row is data, so it is cleaned as text.
			rawText := cleanText(strings.ReplaceAll(string(raw), `\u0000`, "�"))
			seen := item.LastSeen.UTC().Truncate(time.Microsecond)
			if _, err := tx.Exec(ctx,
				`INSERT INTO endpoints (id, collector_client_id, hostname, os, first_seen_at, last_seen_at, raw)
				 VALUES ($1, $2, $3, $4, $5, $5, $6)
				 ON CONFLICT (collector_client_id) DO UPDATE
				 SET hostname = EXCLUDED.hostname, os = EXCLUDED.os, raw = EXCLUDED.raw,
				     last_seen_at = GREATEST(endpoints.last_seen_at, EXCLUDED.last_seen_at)`,
				NewID(), item.ClientID, cleanText(item.Hostname), cleanText(item.OS), seen, []byte(rawText)); err != nil {
				return err
			}
		}
		for _, caseID := range affected {
			if _, err := appendGraphRevision(ctx, tx, caseID, "collector", now(), GraphMutation{}); err != nil {
				return err
			}
		}
		return nil
	})
}

const endpointColumns = `id::text, collector_client_id, hostname, os, first_seen_at, last_seen_at`

func scanEndpoint(row pgx.Row) (Endpoint, error) {
	var e Endpoint
	err := row.Scan(&e.ID, &e.ClientID, &e.Hostname, &e.OS, &e.FirstSeenAt, &e.LastSeenAt)
	e.FirstSeenAt, e.LastSeenAt = e.FirstSeenAt.UTC(), e.LastSeenAt.UTC()
	return e, err
}

func (db *DB) ListEndpoints(ctx context.Context) ([]Endpoint, error) {
	rows, err := db.Query(ctx, `SELECT `+endpointColumns+` FROM endpoints ORDER BY lower(hostname), collector_client_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Endpoint{}
	for rows.Next() {
		e, err := scanEndpoint(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, e)
	}
	return list, rows.Err()
}

func (db *DB) GetEndpoint(ctx context.Context, id string) (Endpoint, error) {
	e, err := scanEndpoint(db.QueryRow(ctx, `SELECT `+endpointColumns+` FROM endpoints WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Endpoint{}, ErrNotFound
	}
	return e, err
}

// CollectionStats count what a collection stored. The names are part of the API.
type CollectionStats struct {
	FilesDone   int   `json:"files_done"`
	FilesTotal  int   `json:"files_total"`
	FilesFailed int   `json:"files_failed"`
	BytesDone   int64 `json:"bytes_done"`
}

// Collection is a row of collections, with the host name of its endpoint. Field
// names equal column names in JSON.
type Collection struct {
	ID               string          `json:"id"`
	CaseID           string          `json:"case_id"`
	EndpointID       string          `json:"endpoint_id"`
	EndpointHostname string          `json:"endpoint_hostname"`
	Profile          string          `json:"profile"`
	Status           string          `json:"status"`
	FlowID           *string         `json:"flow_id"`
	Limits           json.RawMessage `json:"limits"`
	Stats            CollectionStats `json:"stats"`
	Message          string          `json:"message"`
	RequestedBy      string          `json:"requested_by"`
	RequestedAt      time.Time       `json:"requested_at"`
	StartedAt        *time.Time      `json:"started_at"`
	FinishedAt       *time.Time      `json:"finished_at"`
	// ClientID is the collection service's id of the endpoint. It is internal.
	ClientID string `json:"-"`
	// StartIntentAt is when the collector first recorded that it was about to
	// start a flow. It is internal.
	StartIntentAt *time.Time `json:"-"`
}

const collectionColumns = `c.id::text, c.case_id::text, c.endpoint_id::text, e.hostname, c.profile, c.status, c.flow_id,
	c.limits, c.stats, c.message, c.requested_by, c.requested_at, c.started_at, c.finished_at, e.collector_client_id, c.start_intent_at`
const collectionFrom = ` FROM collections c JOIN endpoints e ON e.id = c.endpoint_id`

func scanCollection(row pgx.Row) (Collection, error) {
	var c Collection
	var limits, stats []byte
	err := row.Scan(&c.ID, &c.CaseID, &c.EndpointID, &c.EndpointHostname, &c.Profile, &c.Status, &c.FlowID,
		&limits, &stats, &c.Message, &c.RequestedBy, &c.RequestedAt, &c.StartedAt, &c.FinishedAt, &c.ClientID, &c.StartIntentAt)
	if err != nil {
		return Collection{}, err
	}
	c.Limits = json.RawMessage(limits)
	if len(stats) > 0 {
		_ = json.Unmarshal(stats, &c.Stats)
	}
	c.RequestedAt = c.RequestedAt.UTC()
	if c.StartedAt != nil {
		t := c.StartedAt.UTC()
		c.StartedAt = &t
	}
	if c.FinishedAt != nil {
		t := c.FinishedAt.UTC()
		c.FinishedAt = &t
	}
	if c.StartIntentAt != nil {
		t := c.StartIntentAt.UTC()
		c.StartIntentAt = &t
	}
	return c, nil
}

// NewCollection is a request to collect.
type NewCollection struct {
	CaseID     string
	EndpointID string
	Profile    string
	Limits     json.RawMessage
	Actor      string
}

// CreateCollection records a request and queues its job, with an audit row and a
// case event, in one transaction. When the endpoint and profile already have an
// active collection in this case, that one is returned with created false and
// nothing is written. When another case holds it, ActiveElsewhereError says so.
func (db *DB) CreateCollection(ctx context.Context, n NewCollection) (Collection, bool, error) {
	if strings.HasPrefix(n.Profile, reach.BrokeredProfilePrefix) {
		return Collection{}, false, reach.ErrDenied
	}
	var out Collection
	var created bool
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockCase(ctx, tx, n.CaseID); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM endpoints WHERE id = $1)`, n.EndpointID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
		active, found, err := activeCollectionTx(ctx, tx, n.EndpointID, n.Profile)
		if err != nil {
			return err
		}
		if found {
			if active.CaseID != n.CaseID {
				return &ActiveElsewhereError{}
			}
			out, created = active, false
			return nil
		}
		at := now()
		id := NewID()
		if _, err := tx.Exec(ctx,
			`INSERT INTO collections (id, case_id, endpoint_id, profile, status, limits, stats, message, requested_by, requested_at)
			 VALUES ($1, $2, $3, $4, 'queued', $5, '{}', 'Waiting for the collection service to pick this up', $6, $7)`,
			id, n.CaseID, n.EndpointID, n.Profile, []byte(n.Limits), n.Actor, at); err != nil {
			return err
		}
		if _, err := enqueueJobTx(ctx, tx, &n.CaseID, JobCollect, map[string]string{"collection_id": id}, time.Time{}); err != nil {
			return err
		}
		if out, err = scanCollection(tx.QueryRow(ctx, `SELECT `+collectionColumns+collectionFrom+` WHERE c.id = $1`, id)); err != nil {
			return err
		}
		if err := writeAudit(ctx, tx, at, n.Actor, "collection.requested", "collection", id,
			map[string]any{"case_id": n.CaseID, "endpoint_id": n.EndpointID, "profile": n.Profile}); err != nil {
			return err
		}
		created = true
		if err := writeCollectionEvent(ctx, tx, out, at); err != nil {
			return err
		}
		_, err = appendGraphRevision(ctx, tx, n.CaseID, n.Actor, at, GraphMutation{})
		return err
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			// Two requests raced and the other won. Read what it made.
			active, found, rerr := db.activeCollection(ctx, n.EndpointID, n.Profile)
			if rerr == nil && found && active.CaseID == n.CaseID {
				return active, false, nil
			}
		}
		return Collection{}, false, err
	}
	return out, created, nil
}

func activeCollectionTx(ctx context.Context, tx pgx.Tx, endpointID, profile string) (Collection, bool, error) {
	c, err := scanCollection(tx.QueryRow(ctx,
		`SELECT `+collectionColumns+collectionFrom+` WHERE c.endpoint_id = $1 AND c.profile = $2 AND c.status = ANY($3)`,
		endpointID, profile, ActiveStatuses))
	if errors.Is(err, pgx.ErrNoRows) {
		return Collection{}, false, nil
	}
	return c, err == nil, err
}

func (db *DB) activeCollection(ctx context.Context, endpointID, profile string) (Collection, bool, error) {
	c, err := scanCollection(db.QueryRow(ctx,
		`SELECT `+collectionColumns+collectionFrom+` WHERE c.endpoint_id = $1 AND c.profile = $2 AND c.status = ANY($3)`,
		endpointID, profile, ActiveStatuses))
	if errors.Is(err, pgx.ErrNoRows) {
		return Collection{}, false, nil
	}
	return c, err == nil, err
}

func writeCollectionEvent(ctx context.Context, tx pgx.Tx, c Collection, at time.Time) error {
	return writeCaseEvent(ctx, tx, c.CaseID, at, "collection.updated", map[string]any{
		"collection_id": c.ID, "case_id": c.CaseID, "endpoint_id": c.EndpointID, "endpoint_hostname": c.EndpointHostname,
		"profile": c.Profile, "status": c.Status, "flow_id": c.FlowID, "message": c.Message, "stats": c.Stats,
		"started_at": c.StartedAt, "finished_at": c.FinishedAt,
	})
}

func (db *DB) GetCollection(ctx context.Context, id string) (Collection, error) {
	c, err := scanCollection(db.QueryRow(ctx, `SELECT `+collectionColumns+collectionFrom+` WHERE c.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Collection{}, ErrNotFound
	}
	return c, err
}

func (db *DB) ListCollections(ctx context.Context, caseID string) ([]Collection, error) {
	if _, err := db.GetCase(ctx, caseID); err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, `SELECT `+collectionColumns+collectionFrom+` WHERE c.case_id = $1 ORDER BY c.requested_at, c.id`, caseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Collection{}
	for rows.Next() {
		c, err := scanCollection(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

// CollectionChange is one step of a collection. It applies only while the status
// is one of From, so a worker that holds old news cannot undo a cancel. Nil
// pointers leave a value as it is.
type CollectionChange struct {
	From       []string
	Status     string
	FlowID     *string
	Message    *string
	FilesTotal *int
	Actor      string
	// CancelFlow queues a job that cancels the flow of the collection, in the same
	// transaction, when the change ends the collection and it has a flow. Set it
	// when the flow may still be running: a cancel, an expiry, a failure of the
	// collector. Do not set it when the flow ended on its own.
	CancelFlow bool
}

// UpdateCollection applies a change. It returns the collection as it is after
// the call and whether anything changed. A change that would leave every value
// as it is writes nothing and returns false.
func (db *DB) UpdateCollection(ctx context.Context, id string, ch CollectionChange) (Collection, bool, error) {
	var out Collection
	var changed bool
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var caseID string
		if err := tx.QueryRow(ctx, `SELECT case_id::text FROM collections WHERE id = $1`, id).Scan(&caseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if err := lockCase(ctx, tx, caseID); err != nil {
			return err
		}
		var err error
		out, changed, err = updateCollectionTx(ctx, tx, id, ch)
		return err
	})
	return out, changed, err
}

func updateCollectionTx(ctx context.Context, tx pgx.Tx, id string, ch CollectionChange) (Collection, bool, error) {
	current, err := scanCollection(tx.QueryRow(ctx, `SELECT `+collectionColumns+collectionFrom+` WHERE c.id = $1 FOR UPDATE OF c`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Collection{}, false, ErrNotFound
	}
	if err != nil {
		return Collection{}, false, err
	}
	if !slices.Contains(ch.From, current.Status) {
		return current, false, nil
	}
	next := current
	next.Status = ch.Status
	if ch.FlowID != nil {
		next.FlowID = ch.FlowID
	}
	if ch.Message != nil {
		next.Message = cleanText(*ch.Message)
	}
	if ch.FilesTotal != nil {
		next.Stats.FilesTotal = *ch.FilesTotal
	}
	at := now()
	if next.StartedAt == nil && (next.Status == StatusRunning || next.Status == StatusTransferring) {
		next.StartedAt = &at
	}
	if next.FinishedAt == nil && !isActive(next.Status) {
		next.FinishedAt = &at
	}
	if next.Status == current.Status && ptrEqual(next.FlowID, current.FlowID) && next.Message == current.Message &&
		next.Stats == current.Stats && ptrTimeEqual(next.StartedAt, current.StartedAt) {
		return current, false, nil
	}
	if _, err := tx.Exec(ctx,
		`UPDATE collections SET status = $2, flow_id = $3, message = $4, stats = $5, started_at = $6, finished_at = $7 WHERE id = $1`,
		id, next.Status, next.FlowID, next.Message, mustJSON(next.Stats), next.StartedAt, next.FinishedAt); err != nil {
		return Collection{}, false, err
	}
	actor := ch.Actor
	if actor == "" {
		actor = "collector"
	}
	if err := writeAudit(ctx, tx, at, actor, "collection."+next.Status, "collection", id,
		map[string]any{"case_id": next.CaseID, "from": current.Status, "message": next.Message}); err != nil {
		return Collection{}, false, err
	}
	if err := writeCollectionEvent(ctx, tx, next, at); err != nil {
		return Collection{}, false, err
	}
	if next.Status != current.Status || next.Message != current.Message {
		if _, err := appendGraphRevision(ctx, tx, next.CaseID, actor, at, GraphMutation{}); err != nil {
			return Collection{}, false, err
		}
	}
	if ch.CancelFlow && !isActive(next.Status) && next.FlowID != nil {
		if err := enqueueCancelTx(ctx, tx, next); err != nil {
			return Collection{}, false, err
		}
	}
	return next, true, nil
}

func ptrEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func ptrTimeEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// CancelCollection ends a collection that is not finished. The collector sees
// the status and cancels the flow on the server. It reports whether anything
// changed; a finished collection is returned as it is.
func (db *DB) CancelCollection(ctx context.Context, id, actor string) (Collection, bool, error) {
	message := "Cancelled by " + cleanText(actor)
	return db.UpdateCollection(ctx, id, CollectionChange{
		From: ActiveStatuses, Status: StatusCancelled, Message: &message, Actor: actor, CancelFlow: true})
}

// CollectionFile is what a collection did with one file or table.
type CollectionFile struct {
	Key          string
	OriginalPath string
	Status       string // stored or failed
	EvidenceID   *string
	SizeBytes    int64
	Reason       string
}

// CollectionFiles returns the files of a collection by key.
func (db *DB) CollectionFiles(ctx context.Context, collectionID string) (map[string]CollectionFile, error) {
	rows, err := db.Query(ctx,
		`SELECT key, original_path, status, evidence_id::text, size_bytes, reason FROM collection_files WHERE collection_id = $1`, collectionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	files := map[string]CollectionFile{}
	for rows.Next() {
		var f CollectionFile
		if err := rows.Scan(&f.Key, &f.OriginalPath, &f.Status, &f.EvidenceID, &f.SizeBytes, &f.Reason); err != nil {
			return nil, err
		}
		files[f.Key] = f
	}
	return files, rows.Err()
}

func refreshStats(ctx context.Context, tx pgx.Tx, collectionID string) error {
	_, err := tx.Exec(ctx,
		`UPDATE collections SET stats = jsonb_build_object(
		     'files_total', COALESCE((stats->>'files_total')::int, 0),
		     'files_done', (SELECT count(*) FROM collection_files WHERE collection_id = $1 AND status = 'stored'),
		     'files_failed', (SELECT count(*) FROM collection_files WHERE collection_id = $1 AND status = 'failed'),
		     'bytes_done', (SELECT COALESCE(sum(size_bytes), 0) FROM collection_files WHERE collection_id = $1 AND status = 'stored'))
		 WHERE id = $1`, collectionID)
	return err
}

// lockOpenCollection locks the case of the collection and returns the collection
// if it is still active. A finished collection gives ErrCollectionClosed.
func lockOpenCollection(ctx context.Context, tx pgx.Tx, collectionID string) (Collection, error) {
	var caseID string
	if err := tx.QueryRow(ctx, `SELECT case_id::text FROM collections WHERE id = $1`, collectionID).Scan(&caseID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Collection{}, ErrNotFound
		}
		return Collection{}, err
	}
	if err := lockCase(ctx, tx, caseID); err != nil {
		return Collection{}, err
	}
	c, err := scanCollection(tx.QueryRow(ctx, `SELECT `+collectionColumns+collectionFrom+` WHERE c.id = $1 FOR UPDATE OF c`, collectionID))
	if err != nil {
		return Collection{}, err
	}
	if !isActive(c.Status) {
		return c, ErrCollectionClosed
	}
	return c, nil
}

// AddCollectedFile stores one file or table of a collection as evidence. In one
// transaction it writes the evidence (row, custody entry, audit row, case event),
// the collection_files row and the new counts. When the key was already stored it
// returns that evidence with created false and writes nothing, so a collector
// that runs the same file twice after a crash stores it once. The bytes must
// already be in the evidence store under sha256.
func (db *DB) AddCollectedFile(ctx context.Context, collectionID, key string, meta EvidenceMeta, sha256 string, size int64) (EvidenceItem, bool, error) {
	if !evidence.ValidHash(sha256) {
		return EvidenceItem{}, false, evidence.ErrBadHash
	}
	var item EvidenceItem
	var created bool
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		col, err := lockOpenCollectionOrDone(ctx, tx, collectionID)
		if err != nil {
			return err
		}
		var evidenceID *string
		var status string
		err = tx.QueryRow(ctx, `SELECT status, evidence_id::text FROM collection_files WHERE collection_id = $1 AND key = $2`, collectionID, key).Scan(&status, &evidenceID)
		if err == nil && status == "stored" && evidenceID != nil {
			item, err = scanEvidence(tx.QueryRow(ctx, `SELECT `+evidenceColumns+` FROM evidence WHERE id = $1`, *evidenceID))
			return err
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if col.Status == "" {
			return ErrCollectionClosed
		}
		meta.OriginalName = cleanText(meta.OriginalName)
		item, created, err = addEvidenceTx(ctx, tx, db, col.CaseID, meta, sha256, size)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO collection_files (collection_id, key, original_path, status, evidence_id, size_bytes, reason, at)
			 VALUES ($1, $2, $3, 'stored', $4, $5, '', $6)
			 ON CONFLICT (collection_id, key) DO UPDATE SET status = 'stored', evidence_id = EXCLUDED.evidence_id,
			     size_bytes = EXCLUDED.size_bytes, reason = '', at = EXCLUDED.at`,
			collectionID, cleanText(key), cleanText(meta.OriginalName), item.ID, size, now()); err != nil {
			return err
		}
		if err := refreshStats(ctx, tx, collectionID); err != nil {
			return err
		}
		updated, err := scanCollection(tx.QueryRow(ctx, `SELECT `+collectionColumns+collectionFrom+` WHERE c.id = $1`, collectionID))
		if err != nil {
			return err
		}
		at := now()
		if err := writeCollectionEvent(ctx, tx, updated, at); err != nil {
			return err
		}
		// Capture the file and its collection link together, also when another
		// collection already supplied the same bytes.
		_, err = appendGraphRevision(ctx, tx, col.CaseID, meta.Actor, at, GraphMutation{})
		return err
	})
	if err != nil {
		return EvidenceItem{}, false, err
	}
	db.reconcileAnalysisCommit(ctx, item.CaseID, item.ID)
	return item, created, nil
}

// lockOpenCollectionOrDone is lockOpenCollection, except that a finished
// collection is returned with an empty Status marker so a file that was stored
// before the collection ended can still be read back. The caller decides.
func lockOpenCollectionOrDone(ctx context.Context, tx pgx.Tx, collectionID string) (Collection, error) {
	c, err := lockOpenCollection(ctx, tx, collectionID)
	if errors.Is(err, ErrCollectionClosed) {
		c.Status = ""
		return c, nil
	}
	return c, err
}

// FailCollectedFile records that one file of a collection was not stored and why.
// Nothing is added to the evidence. Repeating it changes nothing.
func (db *DB) FailCollectedFile(ctx context.Context, collectionID, key, originalPath, reason string) error {
	return db.inTx(ctx, func(tx pgx.Tx) error {
		col, err := lockOpenCollection(ctx, tx, collectionID)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx,
			`INSERT INTO collection_files (collection_id, key, original_path, status, size_bytes, reason, at)
			 VALUES ($1, $2, $3, 'failed', 0, $4, $5) ON CONFLICT (collection_id, key) DO NOTHING`,
			collectionID, cleanText(key), cleanText(originalPath), cleanText(reason), now())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		if err := refreshStats(ctx, tx, collectionID); err != nil {
			return err
		}
		col, err = scanCollection(tx.QueryRow(ctx, `SELECT `+collectionColumns+collectionFrom+` WHERE c.id = $1`, collectionID))
		if err != nil {
			return err
		}
		return writeCollectionEvent(ctx, tx, col, now())
	})
}

// CollectorState says whether the collection service can reach Velociraptor, and
// since when. Heartbeat is when the collector last wrote it; a stale heartbeat
// means the collector itself is not running.
type CollectorState struct {
	Reachable bool
	Since     *time.Time
	Heartbeat *time.Time
}

// SetCollectorState records what the collector found. Since moves only when the
// answer changes; the heartbeat moves on every call.
func (db *DB) SetCollectorState(ctx context.Context, reachable bool) error {
	return db.inTx(ctx, func(tx pgx.Tx) error {
		at := now().Format(time.RFC3339Nano)
		value := fmt.Sprint(reachable)
		var previous string
		err := tx.QueryRow(ctx, `SELECT value FROM ledger_meta WHERE key = 'collector.reachable' FOR UPDATE`).Scan(&previous)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && previous != value) {
			if err := upsertMeta(ctx, tx, "collector.since", at); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if err := upsertMeta(ctx, tx, "collector.reachable", value); err != nil {
			return err
		}
		return upsertMeta(ctx, tx, "collector.heartbeat", at)
	})
}

func upsertMeta(ctx context.Context, tx pgx.Tx, key, value string) error {
	_, err := tx.Exec(ctx, `INSERT INTO ledger_meta (key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, key, value)
	return err
}

// GetCollectorState reads the state. Without a record, Reachable is false and the times are nil.
func (db *DB) GetCollectorState(ctx context.Context) (CollectorState, error) {
	rows, err := db.Query(ctx, `SELECT key, value FROM ledger_meta WHERE key IN ('collector.reachable', 'collector.since', 'collector.heartbeat')`)
	if err != nil {
		return CollectorState{}, err
	}
	defer rows.Close()
	var state CollectorState
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return CollectorState{}, err
		}
		switch key {
		case "collector.reachable":
			state.Reachable = value == "true"
		case "collector.since", "collector.heartbeat":
			if t, err := time.Parse(time.RFC3339Nano, value); err == nil {
				t = t.UTC()
				if key == "collector.since" {
					state.Since = &t
				} else {
					state.Heartbeat = &t
				}
			}
		}
	}
	return state, rows.Err()
}

// SetMeta and GetMeta store small facts about the installation, such as the
// version of Velociraptor.
func (db *DB) SetMeta(ctx context.Context, key, value string) error {
	return db.inTx(ctx, func(tx pgx.Tx) error { return upsertMeta(ctx, tx, key, value) })
}

func (db *DB) GetMeta(ctx context.Context, key string) (string, error) {
	var value string
	err := db.QueryRow(ctx, `SELECT value FROM ledger_meta WHERE key = $1`, key).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return value, err
}

// CancelPayload is the payload of a JobCancelPending job. It names the flow
// itself, so the job needs nothing else from the ledger.
type CancelPayload struct {
	CollectionID string `json:"collection_id"`
	ClientID     string `json:"client_id"`
	FlowID       string `json:"flow_id"`
}

func enqueueCancelTx(ctx context.Context, tx pgx.Tx, c Collection) error {
	if c.FlowID == nil {
		return nil
	}
	_, err := enqueueJobTx(ctx, tx, &c.CaseID, JobCancelPending,
		CancelPayload{CollectionID: c.ID, ClientID: c.ClientID, FlowID: *c.FlowID}, time.Time{})
	return err
}

// MarkStartIntent records, before a flow is started, that the collector is about
// to start one, and returns when that was first recorded. A second call returns
// the first time, and already is true: an earlier attempt may have started a
// flow. After a crash between the start and the write of the flow id, that time
// bounds the search for the flow that may exist.
func (db *DB) MarkStartIntent(ctx context.Context, id string) (at time.Time, already bool, err error) {
	err = db.inTx(ctx, func(tx pgx.Tx) error {
		var previous *time.Time
		var status string
		var flow *string
		if err := tx.QueryRow(ctx, `SELECT start_intent_at, status, flow_id FROM collections WHERE id = $1 FOR UPDATE`, id).Scan(&previous, &status, &flow); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if !isActive(status) || flow != nil {
			return ErrCollectionClosed
		}
		if previous != nil {
			at, already = previous.UTC(), true
			return nil
		}
		at = now()
		_, err := tx.Exec(ctx, `UPDATE collections SET start_intent_at = $2 WHERE id = $1`, id, at)
		return err
	})
	return at, already, err
}

// AttachFlowToClosedCollection keeps the id of a flow that was started for a
// collection that ended before the id could be written (it was cancelled while
// the flow was being scheduled), and queues the job that cancels the flow. It
// does nothing when the collection is active or already has a flow id.
func (db *DB) AttachFlowToClosedCollection(ctx context.Context, id, flowID string) error {
	return db.inTx(ctx, func(tx pgx.Tx) error {
		var caseID string
		if err := tx.QueryRow(ctx, `SELECT case_id::text FROM collections WHERE id = $1`, id).Scan(&caseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if err := lockCase(ctx, tx, caseID); err != nil {
			return err
		}
		c, err := scanCollection(tx.QueryRow(ctx, `SELECT `+collectionColumns+collectionFrom+` WHERE c.id = $1 FOR UPDATE OF c`, id))
		if err != nil {
			return err
		}
		if isActive(c.Status) || c.FlowID != nil {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE collections SET flow_id = $2 WHERE id = $1`, id, flowID); err != nil {
			return err
		}
		c.FlowID = &flowID
		if err := writeAudit(ctx, tx, now(), "collector", "collection.flow_attached", "collection", id,
			map[string]any{"case_id": caseID, "flow_id": flowID, "status": c.Status}); err != nil {
			return err
		}
		return enqueueCancelTx(ctx, tx, c)
	})
}

// FlowRecorded reports whether any collection holds this flow id.
func (db *DB) FlowRecorded(ctx context.Context, flowID string) (bool, error) {
	var used bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM collections WHERE flow_id = $1)`, flowID).Scan(&used)
	return used, err
}

// EnqueueFlowCancel queues the job that cancels one flow that no collection
// holds (a flow found after a crash that could not be matched to one).
func (db *DB) EnqueueFlowCancel(ctx context.Context, caseID, collectionID, clientID, flowID string) error {
	_, err := db.EnqueueJob(ctx, &caseID, JobCancelPending, CancelPayload{CollectionID: collectionID, ClientID: clientID, FlowID: flowID}, time.Time{})
	return err
}
