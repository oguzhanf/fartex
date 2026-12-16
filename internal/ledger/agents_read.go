package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// WithLegacyRun binds the read to a run, independently of the case and cursor
// parameters. SQL derives the permitted case from the current run row. No
// connection-local state is shared between concurrent or pooled requests.
func WithLegacyRun(ctx context.Context, runID string) context.Context {
	return context.WithValue(ctx, legacyRunKey{}, runID)
}

type legacyRunKey struct{}

func legacyRunID(ctx context.Context) string {
	id, _ := ctx.Value(legacyRunKey{}).(string)
	if !ValidID(id) {
		return nilUUID
	}
	return id
}

const nilUUID = "00000000-0000-0000-0000-000000000000"

// AgentCaseSummary is the first look at a case.
type AgentCaseSummary struct {
	ModelRestricted bool      `json:"-"`
	ProjectionEpoch string    `json:"-"`
	ID              string    `json:"id"`
	Ref             string    `json:"ref"`
	Title           string    `json:"title"`
	Status          string    `json:"status"`
	CreatedAt       time.Time `json:"created_at"`
	// GraphVersion is the newest case event: the version of the graph that is read now.
	GraphVersion int64 `json:"graph_version"`
	Findings     int   `json:"findings"`
	// FindingsBySeverity counts findings by severity ("unrated" when there is none).
	FindingsBySeverity map[string]int `json:"findings_by_severity"`
	Entities           map[string]int `json:"entities_by_kind"`
	Evidence           int            `json:"evidence"`
	EvidenceEventLogs  int            `json:"evidence_event_logs"`
	Collections        int            `json:"collections"`
	CollectionsByState map[string]int `json:"collections_by_status"`
	AnalysisByState    map[string]int `json:"analyses_by_status"`
}

func (db *DB) AgentCaseSummary(ctx context.Context, caseID string) (AgentCaseSummary, error) {
	if !ValidID(caseID) {
		return AgentCaseSummary{}, ErrNotFound
	}
	var s AgentCaseSummary
	err := pgx.BeginTxFunc(ctx, db.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		s = AgentCaseSummary{FindingsBySeverity: map[string]int{}, Entities: map[string]int{}, CollectionsByState: map[string]int{}, AnalysisByState: map[string]int{}}
		err := tx.QueryRow(ctx, `SELECT id::text, ref, title, status, created_at, model_restricted, projection_epoch,
			CASE WHEN model_restricted THEN 0 ELSE COALESCE((SELECT max(id) FROM legacy_events($1) WHERE case_id = $2), 0) END
			FROM legacy_cases($1) WHERE id = $2`, legacyRunID(ctx), caseID).
			Scan(&s.ID, &s.Ref, &s.Title, &s.Status, &s.CreatedAt, &s.ModelRestricted, &s.ProjectionEpoch, &s.GraphVersion)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		s.CreatedAt = s.CreatedAt.UTC()
		groups := []struct {
			query string
			into  map[string]int
			total *int
		}{
			{`SELECT COALESCE(severity, 'unrated'), count(*) FROM legacy_findings($1) WHERE case_id = $2 GROUP BY 1`, s.FindingsBySeverity, &s.Findings},
			{`SELECT kind, count(*) FROM legacy_entities($1) WHERE case_id = $2 GROUP BY 1`, s.Entities, nil},
			{`SELECT status, count(*) FROM legacy_collections($1) WHERE case_id = $2 GROUP BY 1`, s.CollectionsByState, &s.Collections},
			{`SELECT status, count(*) FROM legacy_analyses($1) WHERE case_id = $2 GROUP BY 1`, s.AnalysisByState, nil},
		}
		for _, g := range groups {
			rows, err := tx.Query(ctx, g.query, legacyRunID(ctx), caseID)
			if err != nil {
				return err
			}
			for rows.Next() {
				var key string
				var n int
				if err := rows.Scan(&key, &n); err != nil {
					rows.Close()
					return err
				}
				g.into[key] = n
				if g.total != nil {
					*g.total += n
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE event_log) FROM legacy_evidence($1) WHERE case_id = $2`, legacyRunID(ctx), caseID).
			Scan(&s.Evidence, &s.EvidenceEventLogs)
	})
	return s, err
}

// AgentProjectionEpoch is an internal fence for conversation replay. It changes
// when brokered custody or source enrolment can withdraw previously visible data.
func (db *DB) AgentProjectionEpoch(ctx context.Context, caseID string) (string, error) {
	if !ValidID(caseID) {
		return "", ErrNotFound
	}
	var epoch string
	err := db.QueryRow(ctx, `SELECT projection_epoch FROM legacy_cases($1) WHERE id=$2`, legacyRunID(ctx), caseID).Scan(&epoch)
	return epoch, err
}

// AgentCaseChanged says whether the case changed since a graph version, not
// counting the investigator's own events. It also returns the newest event id.
func (db *DB) AgentCaseChanged(ctx context.Context, caseID string, since int64) (bool, int64, error) {
	var changed bool
	var newest int64
	err := db.QueryRow(ctx, `SELECT NOT model_restricted AND EXISTS
		(SELECT 1 FROM legacy_events($1) WHERE case_id = $2 AND id > $3 AND changed),
		CASE WHEN model_restricted THEN 0 ELSE COALESCE((SELECT max(id) FROM legacy_events($1) WHERE case_id = $2), 0) END
		FROM legacy_cases($1) WHERE id=$2`, legacyRunID(ctx), caseID, since).Scan(&changed, &newest)
	return changed, newest, err
}

// AgentFinding is a finding as the investigator reads it.
type AgentFinding struct {
	ID              string     `json:"id"`
	Ref             *string    `json:"ref"`
	Kind            string     `json:"kind"`
	Title           string     `json:"title"`
	RuleID          *string    `json:"rule_id"`
	Severity        *string    `json:"severity"`
	Certainty       *string    `json:"certainty"`
	Summary         string     `json:"summary"`
	OccurredAt      *time.Time `json:"occurred_at"`
	Tactics         []string   `json:"tactics"`
	Techniques      []string   `json:"techniques"`
	HostID          *string    `json:"host_id"`
	HostDisplay     *string    `json:"host_display"`
	EvidenceID      *string    `json:"evidence_id"`
	FirstSeen       *time.Time `json:"first_seen"`
	LastSeen        *time.Time `json:"last_seen"`
	OccurrenceCount int64      `json:"occurrence_count"`
	HostMismatch    bool       `json:"host_mismatch"`
	CreatedAt       time.Time  `json:"created_at"`
}

const agentFindingColumns = `f.id::text, f.ref, f.kind, f.title, f.rule_id, f.severity, f.certainty, f.summary, f.occurred_at,
	f.tactics, f.techniques, h.id::text, h.display, f.evidence_id::text, f.first_seen, f.last_seen,
	f.occurrence_count, f.host_mismatch, f.created_at`

const agentFindingFrom = ` FROM legacy_findings($1) f LEFT JOIN legacy_entities($1) h ON h.id = f.host_entity_id AND h.case_id = f.case_id`

func scanAgentFinding(row pgx.Row) (AgentFinding, error) {
	var f AgentFinding
	err := row.Scan(&f.ID, &f.Ref, &f.Kind, &f.Title, &f.RuleID, &f.Severity, &f.Certainty, &f.Summary, &f.OccurredAt,
		&f.Tactics, &f.Techniques, &f.HostID, &f.HostDisplay, &f.EvidenceID, &f.FirstSeen, &f.LastSeen,
		&f.OccurrenceCount, &f.HostMismatch, &f.CreatedAt)
	f.CreatedAt = f.CreatedAt.UTC()
	f.OccurredAt, f.FirstSeen, f.LastSeen = utcPtr(f.OccurredAt), utcPtr(f.FirstSeen), utcPtr(f.LastSeen)
	if f.Tactics == nil {
		f.Tactics = []string{}
	}
	if f.Techniques == nil {
		f.Techniques = []string{}
	}
	return f, err
}

// AgentFindingsQuery narrows a page of findings. After is the id of the last
// finding of the page before.
type AgentFindingsQuery struct {
	Severity string
	After    string
	Limit    int
}

// AgentFindings returns a page of the findings of a case, newest first.
func (db *DB) AgentFindings(ctx context.Context, caseID string, q AgentFindingsQuery) ([]AgentFinding, bool, error) {
	limit := clampPage(q.Limit)
	switch q.Severity {
	case "", "info", "low", "medium", "high", "critical":
	default:
		return nil, false, errors.New("the severity is not one of info, low, medium, high, critical")
	}
	args := sqlArgs{legacyRunID(ctx), caseID}
	where := ` WHERE f.case_id = $2`
	if q.Severity != "" {
		where += ` AND f.severity = ` + args.add(q.Severity)
	}
	if q.After != "" {
		if !ValidID(q.After) {
			return nil, false, ErrBadCursor
		}
		var at time.Time
		err := db.QueryRow(ctx, `SELECT created_at FROM legacy_findings($1) WHERE id = $2 AND case_id = $3`, legacyRunID(ctx), q.After, caseID).Scan(&at)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, ErrBadCursor
		}
		if err != nil {
			return nil, false, err
		}
		where += ` AND (f.created_at, f.id) < (` + args.add(at) + `, ` + args.add(q.After) + `::uuid)`
	}
	query := `SELECT ` + agentFindingColumns + agentFindingFrom + where +
		` ORDER BY f.created_at DESC, f.id DESC LIMIT ` + args.add(limit+1)
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []AgentFinding
	for rows.Next() {
		f, err := scanAgentFinding(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, f)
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

// AgentFindingEntity is an entity that a finding involves.
type AgentFindingEntity struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Display string `json:"display"`
	Role    string `json:"role"`
}

// AgentFindingDetail is a finding with the ids of its evidence and its entities.
type AgentFindingDetail struct {
	AgentFinding
	Evidence []string             `json:"evidence_ids"`
	Entities []AgentFindingEntity `json:"entities"`
}

const maxFindingEntities = 100

// AgentFinding reads one finding of the case. ErrNotFound when the case has none
// with this id.
func (db *DB) AgentFinding(ctx context.Context, caseID, id string) (AgentFindingDetail, error) {
	if !ValidID(id) || !ValidID(caseID) {
		return AgentFindingDetail{}, ErrNotFound
	}
	var d AgentFindingDetail
	err := pgx.BeginTxFunc(ctx, db.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		f, err := scanAgentFinding(tx.QueryRow(ctx, `SELECT `+agentFindingColumns+agentFindingFrom+` WHERE f.case_id = $2 AND f.id = $3`, legacyRunID(ctx), caseID, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		d = AgentFindingDetail{AgentFinding: f, Evidence: []string{}, Entities: []AgentFindingEntity{}}
		rows, err := tx.Query(ctx, `SELECT fe.evidence_id::text FROM legacy_finding_evidence($1) fe JOIN legacy_evidence($1) e ON e.id = fe.evidence_id
			WHERE fe.finding_id = $2 AND e.case_id = $3 ORDER BY fe.evidence_id::text LIMIT 100`, legacyRunID(ctx), id, caseID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var ev string
			if err := rows.Scan(&ev); err != nil {
				rows.Close()
				return err
			}
			d.Evidence = append(d.Evidence, ev)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT en.id::text, en.kind, en.display, CASE WHEN c.model_restricted THEN '' ELSE fe.role END
			FROM legacy_finding_entities($1) fe JOIN legacy_entities($1) en ON en.id = fe.entity_id
			JOIN legacy_cases($1) c ON c.id=en.case_id WHERE fe.finding_id = $2 AND en.case_id = $3
			ORDER BY en.kind, en.display, en.id LIMIT $4`, legacyRunID(ctx), id, caseID, maxFindingEntities)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e AgentFindingEntity
			if err := rows.Scan(&e.ID, &e.Kind, &e.Display, &e.Role); err != nil {
				return err
			}
			d.Entities = append(d.Entities, e)
		}
		return rows.Err()
	})
	return d, err
}

// AgentOccurrence is one event that a rule matched.
type AgentOccurrence struct {
	ID         int64   `json:"id"`
	FindingID  string  `json:"finding_id"`
	FindingRef *string `json:"finding_ref,omitempty"`
	EvidenceID string  `json:"evidence_id"`
	Channel    string  `json:"channel"`
	EventID    int     `json:"event_id"`
	// RecordID is the record number as text: it can be larger than a JSON number holds.
	RecordID      string         `json:"record_id"`
	HappenedAt    *time.Time     `json:"happened_at"`
	TimeAsClaimed *string        `json:"time_as_claimed"`
	Fields        map[string]any `json:"fields"`
}

const agentOccurrenceColumns = `o.id, o.finding_id::text, f.ref, o.evidence_id::text, o.channel, o.event_id, o.record_id::text,
	o.happened_at, o.time_as_claimed, o.fields`

const agentOccurrenceFrom = ` FROM legacy_occurrences($1) o JOIN legacy_findings($1) f ON f.id = o.finding_id AND f.case_id = o.case_id`

func scanAgentOccurrence(row pgx.Row) (AgentOccurrence, error) {
	var o AgentOccurrence
	var fields []byte
	err := row.Scan(&o.ID, &o.FindingID, &o.FindingRef, &o.EvidenceID, &o.Channel, &o.EventID, &o.RecordID, &o.HappenedAt, &o.TimeAsClaimed, &fields)
	if err != nil {
		return o, err
	}
	o.HappenedAt = utcPtr(o.HappenedAt)
	o.Fields = map[string]any{}
	if len(fields) > 0 {
		if json.Unmarshal(fields, &o.Fields) != nil || o.Fields == nil {
			o.Fields = map[string]any{}
		}
	}
	return o, nil
}

func (db *DB) collectOccurrences(ctx context.Context, query string, args []any, limit int) ([]AgentOccurrence, bool, error) {
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []AgentOccurrence
	for rows.Next() {
		o, err := scanAgentOccurrence(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, o)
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

// AgentOccurrences returns a page of the kept events of a finding of the case, in
// id order, after the given id. ErrNotFound when the case has no such finding.
func (db *DB) AgentOccurrences(ctx context.Context, caseID, findingID string, after int64, limit int) ([]AgentOccurrence, bool, error) {
	limit = clampPage(limit)
	if !ValidID(findingID) || !ValidID(caseID) {
		return nil, false, ErrNotFound
	}
	var exists bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM legacy_findings($1) WHERE id = $2 AND case_id = $3)`, legacyRunID(ctx), findingID, caseID).Scan(&exists); err != nil {
		return nil, false, err
	}
	if !exists {
		return nil, false, ErrNotFound
	}
	if after > 0 {
		if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM legacy_occurrences($1) WHERE id=$2 AND case_id=$3 AND finding_id=$4)`,
			legacyRunID(ctx), after, caseID, findingID).Scan(&exists); err != nil {
			return nil, false, err
		}
		if !exists {
			return nil, false, ErrBadCursor
		}
	}
	return db.collectOccurrences(ctx, `SELECT `+agentOccurrenceColumns+agentOccurrenceFrom+
		` WHERE o.case_id = $2 AND o.finding_id = $3 AND o.id > $4 ORDER BY o.id LIMIT $5`, []any{legacyRunID(ctx), caseID, findingID, after, limit + 1}, limit)
}

// AgentTimelineQuery pages the events of a case in time order. After is the id of
// the last occurrence of the page before. Events without a believed time come last.
type AgentTimelineQuery struct {
	After int64
	Since *time.Time
	Until *time.Time
	Limit int
}

// AgentTimeline returns a page of the kept events of the whole case in time order.
func (db *DB) AgentTimeline(ctx context.Context, caseID string, q AgentTimelineQuery) ([]AgentOccurrence, bool, error) {
	limit := clampPage(q.Limit)
	args := sqlArgs{legacyRunID(ctx), caseID}
	where := ` WHERE o.case_id = $2`
	if q.Since != nil {
		where += ` AND o.happened_at >= ` + args.add(q.Since.UTC())
	}
	if q.Until != nil {
		where += ` AND o.happened_at < ` + args.add(q.Until.UTC())
	}
	if q.After > 0 {
		var at *time.Time
		err := db.QueryRow(ctx, `SELECT happened_at FROM legacy_occurrences($1) WHERE id = $2 AND case_id = $3`, legacyRunID(ctx), q.After, caseID).Scan(&at)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, ErrBadCursor
		}
		if err != nil {
			return nil, false, err
		}
		id := args.add(q.After)
		if at != nil {
			t := args.add(at.UTC())
			where += ` AND (o.happened_at > ` + t + ` OR (o.happened_at = ` + t + ` AND o.id > ` + id + `) OR o.happened_at IS NULL)`
		} else {
			where += ` AND (o.happened_at IS NULL AND o.id > ` + id + `)`
		}
	}
	query := `SELECT ` + agentOccurrenceColumns + agentOccurrenceFrom + where +
		` ORDER BY o.happened_at ASC NULLS LAST, o.id LIMIT ` + args.add(limit+1)
	return db.collectOccurrences(ctx, query, args, limit)
}

// AgentEntity is an entity of the case.
type AgentEntity struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	Display    string          `json:"display"`
	Attrs      json.RawMessage `json:"attrs"`
	FirstSeen  *time.Time      `json:"first_seen"`
	LastSeen   *time.Time      `json:"last_seen"`
	Findings   int             `json:"findings"`
	Neighbours int             `json:"neighbours"`
}

// AgentEntity reads one entity of the case, with how many findings involve it and
// how many edges join it. ErrNotFound when the case has no such entity.
func (db *DB) AgentEntity(ctx context.Context, caseID, id string) (AgentEntity, error) {
	if !ValidID(id) || !ValidID(caseID) {
		return AgentEntity{}, ErrNotFound
	}
	var e AgentEntity
	var attrs []byte
	err := db.QueryRow(ctx, `SELECT en.id::text, en.kind, en.display, en.attrs, en.first_seen, en.last_seen,
		(SELECT count(*) FROM legacy_findings($1) f WHERE f.case_id=en.case_id AND (f.host_entity_id=en.id OR EXISTS
		    (SELECT 1 FROM legacy_finding_entities($1) fe WHERE fe.finding_id=f.id AND fe.entity_id=en.id))),
		(SELECT count(*) FROM legacy_edges($1) WHERE case_id = en.case_id AND (src_entity_id = en.id OR dst_entity_id = en.id))
		FROM legacy_entities($1) en WHERE en.id = $2 AND en.case_id = $3`, legacyRunID(ctx), id, caseID).
		Scan(&e.ID, &e.Kind, &e.Display, &attrs, &e.FirstSeen, &e.LastSeen, &e.Findings, &e.Neighbours)
	if errors.Is(err, pgx.ErrNoRows) {
		return AgentEntity{}, ErrNotFound
	}
	if err != nil {
		return AgentEntity{}, err
	}
	e.Attrs = json.RawMessage(attrs)
	if len(e.Attrs) == 0 {
		e.Attrs = json.RawMessage(`{}`)
	}
	e.FirstSeen, e.LastSeen = utcPtr(e.FirstSeen), utcPtr(e.LastSeen)
	return e, nil
}

// AgentNeighbour is an edge that joins an entity to another one.
type AgentNeighbour struct {
	EdgeID    string `json:"edge_id"`
	Direction string `json:"direction"` // out: the entity is the source; in: it is the target
	Kind      string `json:"kind"`
	Certainty string `json:"certainty"`
	Count     int64  `json:"count"`
	Other     struct {
		ID      string `json:"id"`
		Kind    string `json:"kind"`
		Display string `json:"display"`
	} `json:"other"`
	FirstSeen *time.Time `json:"first_seen"`
	LastSeen  *time.Time `json:"last_seen"`
}

// AgentNeighbours returns a page of the edges of an entity of the case, in edge id
// order after the given edge id.
func (db *DB) AgentNeighbours(ctx context.Context, caseID, entityID, after string, limit int) ([]AgentNeighbour, bool, error) {
	limit = clampPage(limit)
	if !ValidID(entityID) || !ValidID(caseID) {
		return nil, false, ErrNotFound
	}
	var exists bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM legacy_entities($1) WHERE id = $2 AND case_id = $3)`, legacyRunID(ctx), entityID, caseID).Scan(&exists); err != nil {
		return nil, false, err
	}
	if !exists {
		return nil, false, ErrNotFound
	}
	if after == "" {
		after = nilUUID
	}
	if !ValidID(after) {
		return nil, false, ErrBadCursor
	}
	rows, err := db.Query(ctx, `SELECT e.id::text, (e.src_entity_id = $3), e.kind, e.certainty, e.count, e.first_seen, e.last_seen,
		o.id::text, o.kind, o.display
		FROM legacy_edges($1) e JOIN legacy_entities($1) o ON o.id = CASE WHEN e.src_entity_id = $3 THEN e.dst_entity_id ELSE e.src_entity_id END AND o.case_id = $2
		WHERE e.case_id = $2 AND (e.src_entity_id = $3 OR e.dst_entity_id = $3) AND e.id > $4::uuid
		ORDER BY e.id LIMIT $5`, legacyRunID(ctx), caseID, entityID, after, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []AgentNeighbour
	for rows.Next() {
		var n AgentNeighbour
		var outgoing bool
		if err := rows.Scan(&n.EdgeID, &outgoing, &n.Kind, &n.Certainty, &n.Count, &n.FirstSeen, &n.LastSeen,
			&n.Other.ID, &n.Other.Kind, &n.Other.Display); err != nil {
			return nil, false, err
		}
		n.Direction = "in"
		if outgoing {
			n.Direction = "out"
		}
		n.FirstSeen, n.LastSeen = utcPtr(n.FirstSeen), utcPtr(n.LastSeen)
		out = append(out, n)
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

// AgentEvidence is an evidence item as the investigator reads it: what it is, not
// its content or where it is stored.
type AgentEvidence struct {
	ID           string     `json:"id"`
	SHA256       string     `json:"sha256"`
	SizeBytes    int64      `json:"size_bytes"`
	Kind         string     `json:"kind"`
	OriginalName string     `json:"original_name"`
	CollectedAt  *time.Time `json:"collected_at"`
	AddedAt      time.Time  `json:"added_at"`
	EventLog     bool       `json:"event_log"`
}

// AgentEvidenceList returns a page of the evidence of a case, oldest first.
func (db *DB) AgentEvidenceList(ctx context.Context, caseID, after string, limit int) ([]AgentEvidence, bool, error) {
	limit = clampPage(limit)
	args := sqlArgs{legacyRunID(ctx), caseID}
	where := ` WHERE case_id = $2`
	if after != "" {
		at, err := db.cursorTime(ctx, `SELECT added_at FROM legacy_evidence($1) WHERE id = $2 AND case_id = $3`, after, caseID)
		if err != nil {
			return nil, false, err
		}
		where += ` AND (added_at, id) > (` + args.add(at) + `, ` + args.add(after) + `::uuid)`
	}
	query := `SELECT id::text, sha256, size_bytes, kind, original_name, collected_at, added_at, event_log FROM legacy_evidence($1)` + where +
		` ORDER BY added_at, id LIMIT ` + args.add(limit+1)
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []AgentEvidence
	for rows.Next() {
		var e AgentEvidence
		if err := rows.Scan(&e.ID, &e.SHA256, &e.SizeBytes, &e.Kind, &e.OriginalName, &e.CollectedAt, &e.AddedAt, &e.EventLog); err != nil {
			return nil, false, err
		}
		e.AddedAt, e.CollectedAt = e.AddedAt.UTC(), utcPtr(e.CollectedAt)
		out = append(out, e)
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

// cursorTime reads the sort time of the row that a cursor names. A cursor that is
// not an id, or names no row of the case, is ErrBadCursor.
func (db *DB) cursorTime(ctx context.Context, query, id, caseID string) (time.Time, error) {
	if !ValidID(id) {
		return time.Time{}, ErrBadCursor
	}
	var at time.Time
	err := db.QueryRow(ctx, query, legacyRunID(ctx), id, caseID).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrBadCursor
	}
	return at.UTC(), err
}

// AgentCollection is a collection of a case, with the host name and the operating
// system of its endpoint.
type AgentCollection struct {
	ID               string          `json:"id"`
	EndpointID       string          `json:"endpoint_id"`
	EndpointHostname string          `json:"endpoint_hostname"`
	EndpointOS       string          `json:"endpoint_os"`
	Profile          string          `json:"profile"`
	Status           string          `json:"status"`
	Message          string          `json:"message"`
	Stats            CollectionStats `json:"stats"`
	RequestedAt      time.Time       `json:"requested_at"`
	StartedAt        *time.Time      `json:"started_at"`
	FinishedAt       *time.Time      `json:"finished_at"`
}

// AgentCollectionList returns a page of the collections of a case, oldest first.
func (db *DB) AgentCollectionList(ctx context.Context, caseID, after string, limit int) ([]AgentCollection, bool, error) {
	limit = clampPage(limit)
	args := sqlArgs{legacyRunID(ctx), caseID}
	where := ` WHERE c.case_id = $2`
	if after != "" {
		at, err := db.cursorTime(ctx, `SELECT requested_at FROM legacy_collections($1) WHERE id = $2 AND case_id = $3`, after, caseID)
		if err != nil {
			return nil, false, err
		}
		where += ` AND (c.requested_at, c.id) > (` + args.add(at) + `, ` + args.add(after) + `::uuid)`
	}
	query := `SELECT c.id::text, c.endpoint_id::text, c.hostname, c.os, c.profile, c.status, c.message, c.stats,
		c.requested_at, c.started_at, c.finished_at FROM legacy_collections($1) c` + where +
		` ORDER BY c.requested_at, c.id LIMIT ` + args.add(limit+1)
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []AgentCollection
	for rows.Next() {
		var c AgentCollection
		var stats []byte
		if err := rows.Scan(&c.ID, &c.EndpointID, &c.EndpointHostname, &c.EndpointOS, &c.Profile, &c.Status, &c.Message, &stats,
			&c.RequestedAt, &c.StartedAt, &c.FinishedAt); err != nil {
			return nil, false, err
		}
		if len(stats) > 0 {
			_ = json.Unmarshal(stats, &c.Stats)
		}
		c.RequestedAt, c.StartedAt, c.FinishedAt = c.RequestedAt.UTC(), utcPtr(c.StartedAt), utcPtr(c.FinishedAt)
		out = append(out, c)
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
