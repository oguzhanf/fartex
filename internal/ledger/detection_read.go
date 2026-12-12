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

// queryer is what a pool and a transaction both offer.
type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// EntityBrief names an entity.
type EntityBrief struct {
	ID      string `json:"id"`
	Display string `json:"display"`
}

// FindingView is a finding as the case screen reads it: the M1a fields, which
// stay, and the fields of a rule match.
type FindingView struct {
	Finding
	Ref             *string      `json:"ref"`
	Kind            string       `json:"kind"`
	RuleID          *string      `json:"rule_id"`
	Tactics         []string     `json:"tactics"`
	Techniques      []string     `json:"techniques"`
	Host            *EntityBrief `json:"host"`
	EvidenceID      *string      `json:"evidence_id"`
	RunID           *string      `json:"run_id"`
	FirstSeen       *time.Time   `json:"first_seen"`
	LastSeen        *time.Time   `json:"last_seen"`
	OccurrenceCount int64        `json:"occurrence_count"`
	EngineVersion   *string      `json:"engine_version"`
	RulesetVersion  *string      `json:"ruleset_version"`
	// HostMismatch is true when the computer named in the event is not the endpoint
	// that the evidence was collected from.
	HostMismatch bool `json:"host_mismatch"`

	authors []string
	refs    []string
}

const findingViewColumns = `f.id::text, f.case_id::text, f.title, f.severity, f.certainty, f.summary, f.occurred_at, f.uncertainty_s,
	f.source, f.created_by, f.created_at,
	f.ref, f.kind, f.rule_id, f.tactics, f.techniques, f.rule_authors, f.rule_refs, f.host_entity_id::text, h.display,
	f.evidence_id::text, f.run_id::text, f.first_seen, f.last_seen, f.occurrence_count, r.engine_version, r.ruleset_version, f.host_mismatch`

const findingViewFrom = ` FROM findings f LEFT JOIN entities h ON h.id = f.host_entity_id LEFT JOIN detection_runs r ON r.id = f.run_id`

func scanFindingView(row pgx.Row) (FindingView, error) {
	var v FindingView
	var source []byte
	var hostID, hostDisplay *string
	err := row.Scan(&v.ID, &v.CaseID, &v.Title, &v.Severity, &v.Certainty, &v.Summary, &v.OccurredAt, &v.UncertaintyS,
		&source, &v.CreatedBy, &v.CreatedAt,
		&v.Ref, &v.Kind, &v.RuleID, &v.Tactics, &v.Techniques, &v.authors, &v.refs, &hostID, &hostDisplay,
		&v.EvidenceID, &v.RunID, &v.FirstSeen, &v.LastSeen, &v.OccurrenceCount, &v.EngineVersion, &v.RulesetVersion, &v.HostMismatch)
	if err != nil {
		return v, err
	}
	v.Source = json.RawMessage(source)
	v.CreatedAt = v.CreatedAt.UTC()
	v.OccurredAt, v.FirstSeen, v.LastSeen = utcPtr(v.OccurredAt), utcPtr(v.FirstSeen), utcPtr(v.LastSeen)
	v.Evidence = []FindingEvidence{}
	if v.Tactics == nil {
		v.Tactics = []string{}
	}
	if v.Techniques == nil {
		v.Techniques = []string{}
	}
	if hostID != nil {
		display := ""
		if hostDisplay != nil {
			display = *hostDisplay
		}
		v.Host = &EntityBrief{ID: *hostID, Display: display}
	}
	return v, nil
}

// loadEvidenceLinks fills the evidence links of many findings in one query.
func loadEvidenceLinks(ctx context.Context, q queryer, views []FindingView) error {
	if len(views) == 0 {
		return nil
	}
	index := make(map[string]int, len(views))
	ids := make([]string, len(views))
	for i, v := range views {
		index[v.ID] = i
		ids[i] = v.ID
	}
	rows, err := q.Query(ctx,
		`SELECT finding_id::text, evidence_id::text, locator FROM finding_evidence WHERE finding_id = ANY($1::uuid[]) ORDER BY finding_id, evidence_id`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var findingID string
		var link FindingEvidence
		var locator []byte
		if err := rows.Scan(&findingID, &link.EvidenceID, &locator); err != nil {
			return err
		}
		link.Locator = json.RawMessage(locator)
		views[index[findingID]].Evidence = append(views[index[findingID]].Evidence, link)
	}
	return rows.Err()
}

// PageKey is where a page of findings stops: the next page holds older rows.
type PageKey struct {
	At time.Time
	ID string
}

// FindingsQuery narrows the findings of a case. Zero values mean no filter.
type FindingsQuery struct {
	Severity string
	Text     string
	After    *PageKey
	Limit    int
}

// likePattern turns text into a pattern that matches it as it is: the wildcard
// characters of LIKE lose their meaning.
func likePattern(text string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + replacer.Replace(text) + "%"
}

// FindingsPage returns up to Limit findings of a case, newest first, and the key
// of the next page when there are more.
func (db *DB) FindingsPage(ctx context.Context, caseID string, q FindingsQuery) ([]FindingView, *PageKey, error) {
	views, next, _, err := db.FindingsSearch(ctx, caseID, q)
	return views, next, err
}

// MaxSearchedFindings is how many findings a text search looks at: the newest
// ones that match the other filters. A search over more is not run.
const MaxSearchedFindings = 5000

// FindingsSearch is FindingsPage that also says whether a text search was
// capped: capped is true when the case holds more than MaxSearchedFindings
// findings that match the other filters, so the older ones were not searched.
func (db *DB) FindingsSearch(ctx context.Context, caseID string, q FindingsQuery) (views []FindingView, next *PageKey, capped bool, err error) {
	if _, err := db.GetCase(ctx, caseID); err != nil {
		return nil, nil, false, err
	}
	if q.Limit <= 0 {
		q.Limit = 100
	}
	list := &sqlArgs{caseID} // see TestNoSQLArgumentListIsReadWhileItIsAppendedTo
	arg := list.add
	where := []string{"f.case_id = $1"}
	if q.Severity != "" {
		where = append(where, "f.severity = "+arg(q.Severity))
	}
	if q.Text != "" {
		// The text is matched in the newest findings only. The case and severity
		// choose them; the text and the page cursor then apply to that set.
		cand := `SELECT id::text FROM findings WHERE case_id = $1`
		if q.Severity != "" {
			cand += ` AND severity = $2`
		}
		cand += fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT %d`, MaxSearchedFindings+1)
		candArgs := []any{caseID}
		if q.Severity != "" {
			candArgs = append(candArgs, q.Severity)
		}
		rows, err := db.Query(ctx, cand, candArgs...)
		if err != nil {
			return nil, nil, false, err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, nil, false, err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, nil, false, err
		}
		if len(ids) > MaxSearchedFindings {
			ids, capped = ids[:MaxSearchedFindings], true
		}
		where = append(where, "f.id = ANY("+arg(ids)+"::uuid[])")
		p := arg(likePattern(q.Text))
		where = append(where, `(f.title ILIKE `+p+` ESCAPE '\' OR f.rule_id ILIKE `+p+` ESCAPE '\' OR f.ref ILIKE `+p+` ESCAPE '\' OR h.display ILIKE `+p+` ESCAPE '\')`)
	}
	if q.After != nil {
		at, id := arg(q.After.At), arg(q.After.ID)
		where = append(where, fmt.Sprintf("(f.created_at, f.id) < (%s, %s::uuid)", at, id))
	}
	query := `SELECT ` + findingViewColumns + findingViewFrom + ` WHERE ` + strings.Join(where, " AND ") +
		` ORDER BY f.created_at DESC, f.id DESC LIMIT ` + arg(q.Limit+1)
	rows, err := db.Query(ctx, query, []any(*list)...)
	if err != nil {
		return nil, nil, false, err
	}
	views = []FindingView{}
	for rows.Next() {
		v, err := scanFindingView(rows)
		if err != nil {
			rows.Close()
			return nil, nil, false, err
		}
		views = append(views, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, false, err
	}
	if len(views) > q.Limit {
		views = views[:q.Limit]
		last := views[len(views)-1]
		next = &PageKey{At: last.CreatedAt, ID: last.ID}
	}
	return views, next, capped, loadEvidenceLinks(ctx, db, views)
}

// FindingEntity is an entity that a finding involves, with its role.
type FindingEntity struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Display string `json:"display"`
	Role    string `json:"role"`
}

// EvidenceBrief names an evidence item.
type EvidenceBrief struct {
	ID           string `json:"id"`
	OriginalName string `json:"original_name"`
	SHA256       string `json:"sha256"`
	SizeBytes    int64  `json:"size_bytes"`
}

// FindingDetail is one finding with what a reader needs to check it. The first
// occurrences are added by the caller.
type FindingDetail struct {
	FindingView
	RuleAuthors    []string        `json:"rule_authors"`
	RuleReferences []string        `json:"rule_references"`
	Entities       []FindingEntity `json:"entities"`
	Hosts          []EntityBrief   `json:"hosts"`
	EvidenceItem   *EvidenceBrief  `json:"evidence_item"`
	RunStatus      *string         `json:"run_status"`
}

// webLinks keeps the references that are web links, a few, each of bounded length.
func webLinks(list []string) []string {
	out := []string{}
	for _, item := range list {
		lower := strings.ToLower(item)
		if (strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://")) && len(item) <= 2048 && !strings.ContainsAny(item, " \t\r\n\x00") {
			out = append(out, item)
		}
		if len(out) == MaxRuleReferences {
			break
		}
	}
	return out
}

// GetFindingDetail returns one finding, its rule credits, the entities it involves
// and its evidence item.
func (db *DB) GetFindingDetail(ctx context.Context, id string) (FindingDetail, error) {
	view, err := scanFindingView(db.QueryRow(ctx, `SELECT `+findingViewColumns+findingViewFrom+` WHERE f.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return FindingDetail{}, ErrNotFound
	}
	if err != nil {
		return FindingDetail{}, err
	}
	views := []FindingView{view}
	if err := loadEvidenceLinks(ctx, db, views); err != nil {
		return FindingDetail{}, err
	}
	d := FindingDetail{FindingView: views[0], RuleAuthors: view.authors,
		RuleReferences: webLinks(view.refs), Entities: []FindingEntity{}, Hosts: []EntityBrief{}}
	if d.RuleAuthors == nil {
		d.RuleAuthors = []string{}
	}
	rows, err := db.Query(ctx, `SELECT e.id::text, e.kind, e.display, fe.role FROM finding_entities fe JOIN entities e ON e.id = fe.entity_id
		WHERE fe.finding_id = $1 ORDER BY e.kind, e.display, fe.role LIMIT $2`, id, MaxEntityLinksPerFinding)
	if err != nil {
		return FindingDetail{}, err
	}
	seenHost := map[string]bool{}
	if d.Host != nil {
		seenHost[d.Host.ID] = true
		d.Hosts = append(d.Hosts, *d.Host)
	}
	for rows.Next() {
		var e FindingEntity
		if err := rows.Scan(&e.ID, &e.Kind, &e.Display, &e.Role); err != nil {
			rows.Close()
			return FindingDetail{}, err
		}
		d.Entities = append(d.Entities, e)
		if e.Kind == EntityHost && !seenHost[e.ID] {
			seenHost[e.ID] = true
			d.Hosts = append(d.Hosts, EntityBrief{ID: e.ID, Display: e.Display})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return FindingDetail{}, err
	}
	if d.EvidenceID != nil {
		var b EvidenceBrief
		err := db.QueryRow(ctx, `SELECT id::text, original_name, sha256, size_bytes FROM evidence WHERE id = $1`, *d.EvidenceID).
			Scan(&b.ID, &b.OriginalName, &b.SHA256, &b.SizeBytes)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return FindingDetail{}, err
		}
		if err == nil {
			d.EvidenceItem = &b
		}
	}
	if d.RunID != nil {
		var status string
		if err := db.QueryRow(ctx, `SELECT status FROM detection_runs WHERE id = $1`, *d.RunID).Scan(&status); err == nil {
			d.RunStatus = &status
		}
	}
	return d, nil
}

// Occurrence is one event that a rule matched, as kept for a finding.
type Occurrence struct {
	ID         int64  `json:"id"`
	FindingID  string `json:"finding_id"`
	EvidenceID string `json:"evidence_id"`
	Channel    string `json:"channel"`
	EventID    int    `json:"event_id"`
	// RecordID is the whole 64-bit record number. A JSON number loses digits above
	// 9007199254740991, so RecordIDText holds the same value as text: a reader uses it
	// when RecordID is larger than that.
	RecordID     uint64 `json:"record_id"`
	RecordIDText string `json:"record_id_text"`
	// TimeAsClaimed is the time as the log wrote it, kept only when the event has no
	// believable time of its own.
	TimeAsClaimed *string        `json:"time_as_claimed"`
	HappenedAt    *time.Time     `json:"happened_at"`
	Fields        map[string]any `json:"fields"`
}

func scanOccurrence(row pgx.Row, extra ...any) (Occurrence, error) {
	var o Occurrence
	var fields []byte
	dest := append([]any{&o.ID, &o.FindingID, &o.EvidenceID, &o.Channel, &o.EventID, &o.RecordIDText, &o.HappenedAt, &fields, &o.TimeAsClaimed}, extra...)
	if err := row.Scan(dest...); err != nil {
		return o, err
	}
	record, err := parseRecord(o.RecordIDText)
	if err != nil {
		return o, fmt.Errorf("record id %q: %w", o.RecordIDText, err)
	}
	o.RecordID = record
	o.HappenedAt = utcPtr(o.HappenedAt)
	o.Fields = map[string]any{}
	if len(fields) > 0 {
		if err := json.Unmarshal(fields, &o.Fields); err != nil || o.Fields == nil {
			o.Fields = map[string]any{}
		}
	}
	return o, nil
}

const occurrenceColumns = `o.id, o.finding_id::text, o.evidence_id::text, o.channel, o.event_id, o.record_id::text, o.happened_at, o.fields, o.time_as_claimed`

// OccurrencesPage returns up to limit occurrences of a finding after the given id,
// in id order, and whether there are more.
func (db *DB) OccurrencesPage(ctx context.Context, findingID string, after int64, limit int) ([]Occurrence, bool, error) {
	var exists bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM findings WHERE id = $1)`, findingID).Scan(&exists); err != nil {
		return nil, false, err
	}
	if !exists {
		return nil, false, ErrNotFound
	}
	rows, err := db.Query(ctx, `SELECT `+occurrenceColumns+` FROM finding_occurrences o WHERE o.finding_id = $1 AND o.id > $2 ORDER BY o.id LIMIT $3`,
		findingID, after, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	items := []Occurrence{}
	for rows.Next() {
		o, err := scanOccurrence(rows)
		if err != nil {
			return nil, false, err
		}
		items = append(items, o)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(items) > limit
	if more {
		items = items[:limit]
	}
	return items, more, nil
}

// TimelineEntry is an occurrence with the finding it belongs to.
type TimelineEntry struct {
	Occurrence
	FindingRef   *string `json:"finding_ref"`
	FindingTitle string  `json:"finding_title"`
	Severity     *string `json:"severity"`
	// Host is the host of the finding, as in a finding list; HostDisplay is the
	// same name as plain text (the field that Host replaced).
	Host        *EntityBrief `json:"host"`
	HostDisplay *string      `json:"host_display"`
}

// TimelineKey is where a page of the timeline stops. At is nil for an event
// without a time, which sorts last.
type TimelineKey struct {
	At *time.Time
	ID int64
}

// TimelineQuery narrows the timeline of a case.
type TimelineQuery struct {
	From, To *time.Time
	After    *TimelineKey
	Limit    int
}

// Timeline returns the occurrences of all findings of a case in time order, and
// whether there are more.
func (db *DB) Timeline(ctx context.Context, caseID string, q TimelineQuery) ([]TimelineEntry, bool, error) {
	if _, err := db.GetCase(ctx, caseID); err != nil {
		return nil, false, err
	}
	if q.Limit <= 0 {
		q.Limit = 200
	}
	// Two index-friendly queries, never one OR condition: first the events that
	// have a time, in the order of the index (case_id, happened_at, id), then the
	// events without one, in id order. A keyset that starts in the second part
	// skips the first.
	items := []TimelineEntry{}
	want := q.Limit + 1
	skipTimed := q.After != nil && q.After.At == nil
	if !skipTimed {
		timed, err := db.timelineQuery(ctx, caseID, q, want, true)
		if err != nil {
			return nil, false, err
		}
		items = append(items, timed...)
	}
	// The events without a time follow, unless a time filter excludes them.
	if len(items) < want && q.From == nil && q.To == nil {
		untimed, err := db.timelineQuery(ctx, caseID, q, want-len(items), false)
		if err != nil {
			return nil, false, err
		}
		items = append(items, untimed...)
	}
	more := len(items) > q.Limit
	if more {
		items = items[:q.Limit]
	}
	return items, more, nil
}

// timelineQuery reads one part of the timeline: the events with a time, or
// those without.
func (db *DB) timelineQuery(ctx context.Context, caseID string, q TimelineQuery, limit int, timed bool) ([]TimelineEntry, error) {
	sql, args := buildTimelineSQL(caseID, q, limit, timed)
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []TimelineEntry{}
	for rows.Next() {
		var e TimelineEntry
		var hostID *string
		o, err := scanOccurrence(rows, &e.FindingRef, &e.FindingTitle, &e.Severity, &hostID, &e.HostDisplay)
		if err != nil {
			return nil, err
		}
		if hostID != nil {
			display := ""
			if e.HostDisplay != nil {
				display = *e.HostDisplay
			}
			e.Host = &EntityBrief{ID: *hostID, Display: display}
		}
		e.Occurrence = o
		items = append(items, e)
	}
	return items, rows.Err()
}

// buildTimelineSQL is the text of one part of the timeline. Both parts order by
// (happened_at, id) with the nulls last, which is the order of the index
// finding_occurrences_time_idx (case_id, happened_at, id): a page is a bounded
// walk of the index from the cursor, and nothing is sorted.
func buildTimelineSQL(caseID string, q TimelineQuery, limit int, timed bool) (string, []any) {
	// The arguments are collected by a method. The text is built in a statement of its
	// own and the arguments are read after it: a return such as `text + arg(n), args`
	// reads args in the list that appends to it, and the Go specification leaves the
	// order of that read open (an earlier form failed in the pgx encoder under Go
	// 1.26.12 because of it). TestNoSQLArgumentListIsReadWhileItIsAppendedTo fails if
	// that form comes back.
	list := &sqlArgs{caseID}
	arg := list.add
	where := []string{"o.case_id = $1"}
	order := "o.happened_at ASC, o.id ASC"
	if timed {
		where = append(where, "o.happened_at IS NOT NULL")
		if q.From != nil {
			where = append(where, "o.happened_at >= "+arg(*q.From))
		}
		if q.To != nil {
			where = append(where, "o.happened_at <= "+arg(*q.To))
		}
		if q.After != nil && q.After.At != nil {
			where = append(where, fmt.Sprintf("(o.happened_at, o.id) > (%s, %s)", arg(*q.After.At), arg(q.After.ID)))
		}
	} else {
		where = append(where, "o.happened_at IS NULL")
		order = "o.id ASC" // the partial index finding_occurrences_untimed_idx
		if q.After != nil && q.After.At == nil {
			where = append(where, "o.id > "+arg(q.After.ID))
		}
	}
	// The page is cut from the index first; only its rows are joined and put in
	// order again, so the cost does not depend on the size of the case.
	text := `SELECT ` + occurrenceColumns + `, f.ref, f.title, f.severity, h.id::text, h.display
		FROM (SELECT * FROM finding_occurrences o WHERE ` + strings.Join(where, " AND ") + ` ORDER BY ` + order + ` LIMIT ` + arg(limit) + `) o
		JOIN findings f ON f.id = o.finding_id LEFT JOIN entities h ON h.id = f.host_entity_id
		ORDER BY ` + order
	return text, []any(*list)
}

// sqlArgs collects the arguments of one SQL text and names each one ($1, $2, ...).
type sqlArgs []any

func (a *sqlArgs) add(value any) string {
	*a = append(*a, value)
	return "$" + strconv.Itoa(len(*a))
}

// EvidenceAnalysis says where the analysis of an evidence item stands.
type EvidenceAnalysis struct {
	// Status is one of not_event_log, not_analysed, queued, running, done, partial, failed.
	Status   string  `json:"status"`
	Message  string  `json:"message"`
	Findings int     `json:"findings"`
	RunID    *string `json:"run_id"`
}

// MessageNotEventLog is what an evidence item that is not an event log says.
const MessageNotEventLog = "This file is not a Windows event log, so it was not analysed."

// EvidenceAnalyses returns the analysis state of each item, by evidence id.
func (db *DB) EvidenceAnalyses(ctx context.Context, items []EvidenceItem) (map[string]EvidenceAnalysis, error) {
	return evidenceAnalyses(ctx, db, items)
}

func evidenceAnalyses(ctx context.Context, q queryer, items []EvidenceItem) (map[string]EvidenceAnalysis, error) {
	out := make(map[string]EvidenceAnalysis, len(items))
	var ids []string
	for _, item := range items {
		if !item.EventLog {
			out[item.ID] = EvidenceAnalysis{Status: "not_event_log", Message: MessageNotEventLog}
			continue
		}
		ids = append(ids, item.ID)
	}
	if len(ids) == 0 {
		return out, nil
	}
	type latest struct {
		id, status, message string
		findings            int
	}
	runs := map[string]latest{}
	rows, err := q.Query(ctx, `SELECT DISTINCT ON (r.evidence_id) r.evidence_id::text, r.id::text, r.status, r.message,
			(SELECT count(*) FROM findings f WHERE f.run_id = r.id)
		FROM detection_runs r WHERE r.evidence_id = ANY($1::uuid[]) ORDER BY r.evidence_id, r.created_at DESC, r.id DESC`, ids)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var evidenceID string
		var l latest
		if err := rows.Scan(&evidenceID, &l.id, &l.status, &l.message, &l.findings); err != nil {
			rows.Close()
			return nil, err
		}
		runs[evidenceID] = l
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	active := map[string]bool{}
	rows, err = q.Query(ctx, `SELECT DISTINCT payload->>'evidence_id' FROM jobs
		WHERE kind = $1 AND status IN ('queued', 'running') AND payload->>'evidence_id' = ANY($2::text[])`, JobDetect, ids)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		active[id] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range ids {
		run, hasRun := runs[id]
		var runID *string
		if hasRun {
			rid := run.id
			runID = &rid
		}
		switch {
		case hasRun && run.status == RunRunning:
			out[id] = EvidenceAnalysis{Status: RunRunning, Message: "The analysis is running.", Findings: run.findings, RunID: runID}
		case active[id]:
			out[id] = EvidenceAnalysis{Status: RunQueued, Message: "The analysis is waiting.", Findings: run.findings, RunID: runID}
		case !hasRun:
			out[id] = EvidenceAnalysis{Status: "not_analysed", Message: "This event log was not analysed yet."}
		case run.status == RunDone:
			out[id] = EvidenceAnalysis{Status: RunDone, Message: "The analysis is complete.", Findings: run.findings, RunID: runID}
		case run.status == RunPartial:
			out[id] = EvidenceAnalysis{Status: RunPartial, Message: run.message, Findings: run.findings, RunID: runID}
		default:
			out[id] = EvidenceAnalysis{Status: RunFailed, Message: run.message, Findings: run.findings, RunID: runID}
		}
	}
	return out, nil
}

// DetectionRunView is a run as the case screen lists it.
type DetectionRunView struct {
	ID             string     `json:"id"`
	EvidenceID     string     `json:"evidence_id"`
	EvidenceName   string     `json:"evidence_name"`
	Status         string     `json:"status"`
	Message        string     `json:"message"`
	MatchedEvents  int        `json:"matched_events"`
	Findings       int        `json:"findings"`
	Engine         string     `json:"engine"`
	EngineVersion  string     `json:"engine_version"`
	RulesetVersion string     `json:"ruleset_version"`
	CreatedAt      time.Time  `json:"created_at"`
	StartedAt      *time.Time `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at"`
}

// WaitingAnalysis is an event log with a job in the queue and no run yet.
type WaitingAnalysis struct {
	EvidenceID   string `json:"evidence_id"`
	EvidenceName string `json:"evidence_name"`
}

// EngineInfo names the engine and ruleset that the detection service reported.
type EngineInfo struct {
	Name           string `json:"name"`
	Version        string `json:"version"`
	RulesetVersion string `json:"ruleset_version"`
}

// DetectionOverview is the state of detection in a case.
type DetectionOverview struct {
	Engine  *EngineInfo        `json:"engine"`
	Runs    []DetectionRunView `json:"runs"`
	Waiting []WaitingAnalysis  `json:"waiting"`
}

// Detection returns the runs of a case, newest first, and the event logs that wait.
func (db *DB) Detection(ctx context.Context, caseID string) (DetectionOverview, error) {
	if _, err := db.GetCase(ctx, caseID); err != nil {
		return DetectionOverview{}, err
	}
	overview := DetectionOverview{Runs: []DetectionRunView{}, Waiting: []WaitingAnalysis{}}
	engine, version, ruleset, known, err := db.DetectVersions(ctx)
	if err != nil {
		return overview, err
	}
	if known {
		overview.Engine = &EngineInfo{Name: engine, Version: version, RulesetVersion: ruleset}
	}
	rows, err := db.Query(ctx, `SELECT r.id::text, r.evidence_id::text, e.original_name, r.status, r.message, r.matched_events,
			(SELECT count(*) FROM findings f WHERE f.run_id = r.id), r.engine, r.engine_version, r.ruleset_version,
			r.created_at, r.started_at, r.finished_at
		FROM detection_runs r JOIN evidence e ON e.id = r.evidence_id WHERE r.case_id = $1 ORDER BY r.created_at DESC, r.id DESC LIMIT 500`, caseID)
	if err != nil {
		return overview, err
	}
	for rows.Next() {
		var v DetectionRunView
		if err := rows.Scan(&v.ID, &v.EvidenceID, &v.EvidenceName, &v.Status, &v.Message, &v.MatchedEvents, &v.Findings, &v.Engine,
			&v.EngineVersion, &v.RulesetVersion, &v.CreatedAt, &v.StartedAt, &v.FinishedAt); err != nil {
			rows.Close()
			return overview, err
		}
		v.CreatedAt, v.StartedAt, v.FinishedAt = v.CreatedAt.UTC(), utcPtr(v.StartedAt), utcPtr(v.FinishedAt)
		overview.Runs = append(overview.Runs, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return overview, err
	}
	rows, err = db.Query(ctx, `SELECT e.id::text, e.original_name FROM evidence e
		WHERE e.case_id = $1 AND e.event_log
		  AND NOT EXISTS (SELECT 1 FROM detection_runs r WHERE r.evidence_id = e.id)
		  AND EXISTS (SELECT 1 FROM jobs j WHERE j.kind = $2 AND j.status IN ('queued', 'running') AND j.payload->>'evidence_id' = e.id::text)
		ORDER BY e.added_at, e.id LIMIT 500`, caseID, JobDetect)
	if err != nil {
		return overview, err
	}
	defer rows.Close()
	for rows.Next() {
		var w WaitingAnalysis
		if err := rows.Scan(&w.EvidenceID, &w.EvidenceName); err != nil {
			return overview, err
		}
		overview.Waiting = append(overview.Waiting, w)
	}
	return overview, rows.Err()
}

// FindingCaseID returns the case that owns a finding, or ErrNotFound.
func (db *DB) FindingCaseID(ctx context.Context, id string) (string, error) {
	var caseID string
	err := db.QueryRow(ctx, `SELECT case_id::text FROM findings WHERE id = $1`, id).Scan(&caseID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return caseID, err
}
