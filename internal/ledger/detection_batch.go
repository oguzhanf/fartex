package ledger

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/safetext"
)

// AddMatchesResult says what one batch changed.
type AddMatchesResult struct {
	// NewMatches were written. SkippedKnown were already written by this run: a
	// retry sent them again.
	NewMatches   int
	SkippedKnown int
	// DroppedByLimit were not written because the run holds its limit of events.
	DroppedByLimit  int
	Limited         bool
	NewFindings     int
	UpdatedFindings int
	NewEntities     int
	ChangedEdges    int
	// Rejected were not written because the event id is not a Windows event id
	// (0 to 65535).
	Rejected int
	// GraphLimited is true when entities or edges were not created because a limit
	// was reached; GraphLimit is that limit (for example 20000). Findings are still
	// recorded.
	GraphLimited bool
	GraphLimit   int
	// FindingsLimited is true when findings were not created because the run holds
	// MaxFindingsPerRun; DroppedByFindingLimit is the number of matches left out.
	FindingsLimited       bool
	DroppedByFindingLimit int
}

type eventKey struct {
	channel string
	record  uint64
}

type matchKey struct {
	rule string
	eventKey
}

func keyOf(m DetectionMatch) matchKey {
	return matchKey{rule: m.RuleID, eventKey: eventKey{channel: m.Channel, record: m.RecordID}}
}

// recordText is the decimal text of a record id. Record ids are 64-bit unsigned
// numbers. They travel to the database as text and are cast to numeric(20,0) there.
func recordText(id uint64) string { return strconv.FormatUint(id, 10) }

func recordTexts(ids []uint64) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = recordText(id)
	}
	return out
}

func parseRecord(text string) (uint64, error) { return strconv.ParseUint(text, 10, 64) }

// The range of event times that is believed. An event time outside it is kept as
// the log wrote it (time_as_claimed) and the event has no time of its own.
var (
	earliestEventTime = time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC)
	latestEventSlack  = 48 * time.Hour
)

// maxEventID is the largest Windows event id.
const maxEventID = 65535

type entityAgg struct {
	in          EntityInput
	first, last *time.Time
}

type findingGroup struct {
	rule     string
	hostKey  EntityRef
	hasHost  bool
	first    DetectionMatch
	matches  []DetectionMatch
	firstAt  *time.Time
	lastAt   *time.Time
	id       string
	refText  string
	existing bool
	before   int64 // occurrence_count before this batch
}

const maxKeyBytes = 1024

// AddDetectionMatches writes one batch of matches of a running run in one
// transaction, with the case events that tell the portal. It is safe to send the
// same match again: a match is known by (run, rule, channel, record id), and a
// known one is skipped. So a worker that stops between batches and starts again
// writes nothing twice. maxEvents bounds the distinct events of the run.
//
// Within the transaction it records the findings (one per run, rule and host,
// with an exact count and at most MaxOccurrencesPerFinding sample events), the
// entities and edges, and applies the edges of an event only the first time that
// event is seen for this evidence.
func (db *DB) AddDetectionMatches(ctx context.Context, runID string, matches []DetectionMatch, maxEvents int) (AddMatchesResult, error) {
	var result AddMatchesResult
	if len(matches) == 0 {
		return result, nil
	}
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		result = AddMatchesResult{}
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
		b := &batch{ctx: ctx, tx: tx, caseID: caseID, runID: runID, at: now()}
		var status string
		var matchedEvents int
		if err := tx.QueryRow(ctx,
			`SELECT evidence_id::text, status, matched_events, ruleset_version, engine, engine_version, new_entities, new_edges, finding_count
			 FROM detection_runs WHERE id = $1`, runID).
			Scan(&b.evidenceID, &status, &matchedEvents, &b.rulesetVersion, &b.engine, &b.engineVersion, &b.runEntities, &b.runEdges, &b.runFindings); err != nil {
			return err
		}
		if status != RunRunning {
			return ErrRunNotActive
		}
		return b.write(matches, matchedEvents, maxEvents, &result)
	})
	return result, err
}

type batch struct {
	ctx            context.Context
	tx             pgx.Tx
	caseID         string
	evidenceID     string
	runID          string
	rulesetVersion string
	engine         string
	engineVersion  string
	at             time.Time
	support        map[matchKey]SupportRef
	change         GraphMutation
	// What the run has made so far, for its limits.
	runEntities, runEdges, runFindings int
}

func cleanMatch(m DetectionMatch) DetectionMatch {
	m.RuleID = scrub(m.RuleID, 200)
	m.Title = scrub(m.Title, 512)
	m.Channel = scrub(m.Channel, 512)
	m.Authors = scrubList(m.Authors, 20, 512)
	m.References = scrubList(m.References, MaxRuleReferences, 512)
	m.Tactics = scrubList(m.Tactics, 20, 100)
	m.Techniques = scrubList(m.Techniques, 30, 100)
	m.TimeAsClaimed = scrub(m.TimeAsClaimed, 64)
	if !m.HappenedAt.IsZero() {
		t := m.HappenedAt.UTC()
		if t.Before(earliestEventTime) || t.After(time.Now().UTC().Add(latestEventSlack)) {
			if m.TimeAsClaimed == "" {
				m.TimeAsClaimed = scrub(t.Format(time.RFC3339Nano), 64)
			}
			m.HappenedAt = time.Time{}
		}
	}
	if len(m.Fields) > 0 {
		fields := make(map[string]string, len(m.Fields))
		for k, v := range m.Fields {
			fields[scrub(k, 100)] = scrub(v, 4096)
		}
		m.Fields = fields
	}
	return m
}

func (b *batch) write(input []DetectionMatch, matchedEvents, maxEvents int, result *AddMatchesResult) error {
	ctx, tx := b.ctx, b.tx

	// 1. Clean the matches and drop repeats within the batch.
	seen := map[matchKey]bool{}
	var candidates []DetectionMatch
	for _, m := range input {
		m = cleanMatch(m)
		if m.RuleID == "" || m.Channel == "" || seen[keyOf(m)] {
			continue
		}
		if m.EventID < 0 || m.EventID > maxEventID {
			result.Rejected++
			continue
		}
		seen[keyOf(m)] = true
		candidates = append(candidates, m)
	}

	// 1b. The finding limit of the run. A (rule, host) group that has no finding yet
	// is made only while the run holds fewer findings than the limit. The matches of
	// the other groups are left out whole, and no key is written for them, so a
	// retry sees the same.
	candidates, err := b.limitFindings(candidates, result)
	if err != nil {
		return err
	}

	// 2. The limit on the distinct events of the run.
	eventsKnown := map[eventKey]bool{}
	{
		var channels []string
		var records []uint64
		listed := map[eventKey]bool{}
		for _, m := range candidates {
			if k := (eventKey{m.Channel, m.RecordID}); !listed[k] {
				listed[k] = true
				channels, records = append(channels, k.channel), append(records, k.record)
			}
		}
		rows, err := tx.Query(ctx,
			`SELECT DISTINCT k.channel, k.record_id::text FROM detection_match_keys k
			 JOIN unnest($2::text[], $3::text[]) AS e(channel, record_id) ON k.channel = e.channel AND k.record_id = e.record_id::numeric
			 WHERE k.run_id = $1`, b.runID, channels, recordTexts(records))
		if err != nil {
			return err
		}
		for rows.Next() {
			var k eventKey
			var text string
			if err := rows.Scan(&k.channel, &text); err != nil {
				rows.Close()
				return err
			}
			if k.record, err = parseRecord(text); err != nil {
				rows.Close()
				return err
			}
			eventsKnown[k] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	room := maxEvents - matchedEvents
	accepted := map[eventKey]bool{}
	var kept []DetectionMatch
	for _, m := range candidates {
		k := eventKey{m.Channel, m.RecordID}
		switch {
		case eventsKnown[k] || accepted[k]:
			kept = append(kept, m)
		case room > 0:
			room--
			accepted[k] = true
			kept = append(kept, m)
		default:
			result.DroppedByLimit++
		}
	}
	result.Limited = result.DroppedByLimit > 0
	candidates = kept
	if len(candidates) == 0 {
		return nil
	}

	// 3. Keys: the matches that are new to this run.
	rules, channels, records := make([]string, len(candidates)), make([]string, len(candidates)), make([]uint64, len(candidates))
	for i, m := range candidates {
		rules[i], channels[i], records[i] = m.RuleID, m.Channel, m.RecordID
	}
	rows, err := tx.Query(ctx,
		`INSERT INTO detection_match_keys (run_id, rule_id, channel, record_id)
		 SELECT $1, t.rule_id, t.channel, t.record_id::numeric FROM unnest($2::text[], $3::text[], $4::text[]) AS t(rule_id, channel, record_id)
		 ON CONFLICT DO NOTHING RETURNING rule_id, channel, record_id::text`, b.runID, rules, channels, recordTexts(records))
	if err != nil {
		return err
	}
	inserted := map[matchKey]bool{}
	for rows.Next() {
		var k matchKey
		var text string
		if err := rows.Scan(&k.rule, &k.channel, &text); err != nil {
			rows.Close()
			return err
		}
		if k.record, err = parseRecord(text); err != nil {
			rows.Close()
			return err
		}
		inserted[k] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var fresh []DetectionMatch
	for _, m := range candidates {
		if inserted[keyOf(m)] {
			fresh = append(fresh, m)
		}
	}
	result.NewMatches = len(fresh)
	result.SkippedKnown = len(candidates) - len(fresh)
	if len(fresh) == 0 {
		return nil
	}
	newEvents := 0
	counted := map[eventKey]bool{}
	for _, m := range fresh {
		k := eventKey{m.Channel, m.RecordID}
		if !eventsKnown[k] && !counted[k] {
			counted[k] = true
			newEvents++
		}
	}

	// 4. The events whose entities and edges are not in the graph yet.
	var eventChannels []string
	var eventRecords []uint64
	firstOfEvent := map[eventKey]string{}
	for _, m := range fresh {
		k := eventKey{m.Channel, m.RecordID}
		if _, ok := firstOfEvent[k]; !ok {
			firstOfEvent[k] = m.RuleID
			eventChannels, eventRecords = append(eventChannels, k.channel), append(eventRecords, k.record)
		}
	}
	rows, err = tx.Query(ctx,
		`INSERT INTO graph_events (evidence_id, channel, record_id)
		 SELECT $1, t.channel, t.record_id::numeric FROM unnest($2::text[], $3::text[]) AS t(channel, record_id)
		 ON CONFLICT DO NOTHING RETURNING channel, record_id::text`, b.evidenceID, eventChannels, recordTexts(eventRecords))
	if err != nil {
		return err
	}
	graphNew := map[eventKey]bool{}
	for rows.Next() {
		var k eventKey
		var text string
		if err := rows.Scan(&k.channel, &text); err != nil {
			rows.Close()
			return err
		}
		if k.record, err = parseRecord(text); err != nil {
			rows.Close()
			return err
		}
		graphNew[k] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	// 5. Entities.
	aggs := map[EntityRef]*entityAgg{}
	addEntity := func(e EntityInput, at *time.Time) {
		e.Key, e.Display = scrub(e.Key, maxKeyBytes), scrub(e.Display, 512)
		if e.Key == "" {
			return
		}
		ref := EntityRef{Kind: e.Kind, Key: e.Key}
		if a, ok := aggs[ref]; ok {
			a.first, a.last = earlier(a.first, at), later(a.last, at)
			return
		}
		aggs[ref] = &entityAgg{in: e, first: at, last: at}
	}
	for _, m := range fresh {
		at := timePtr(m.HappenedAt)
		if m.Host != nil {
			addEntity(*m.Host, at)
		}
		for _, l := range m.Links {
			addEntity(l.Entity, at)
		}
	}
	entityIDs, newEntities, entityLimit, err := b.upsertEntities(aggs)
	if err != nil {
		return err
	}
	result.NewEntities = newEntities
	if entityLimit > 0 {
		result.GraphLimited, result.GraphLimit = true, entityLimit
	}

	// 6. Findings: one per run, rule and host.
	hostRef := func(m DetectionMatch) (EntityRef, bool) {
		if m.Host == nil {
			return EntityRef{}, false
		}
		ref := EntityRef{Kind: m.Host.Kind, Key: scrub(m.Host.Key, maxKeyBytes)}
		_, ok := entityIDs[ref]
		return ref, ok
	}
	groups := map[string]*findingGroup{}
	var groupOrder []*findingGroup
	groupOf := make([]*findingGroup, len(fresh))
	for i, m := range fresh {
		ref, has := hostRef(m)
		gk := m.RuleID + "\x00"
		if has {
			gk += entityIDs[ref]
		}
		g, ok := groups[gk]
		if !ok {
			g = &findingGroup{rule: m.RuleID, hostKey: ref, hasHost: has, first: m}
			groups[gk] = g
			groupOrder = append(groupOrder, g)
		}
		at := timePtr(m.HappenedAt)
		g.matches = append(g.matches, m)
		g.firstAt, g.lastAt = earlier(g.firstAt, at), later(g.lastAt, at)
		groupOf[i] = g
	}
	if err := b.resolveFindings(groupOrder, entityIDs, result); err != nil {
		return err
	}

	// 7. A bounded sample of the events of each finding, and its entities.
	if err := b.writeOccurrences(groupOrder); err != nil {
		return err
	}
	if err := b.writeFindingEntities(fresh, groupOf, entityIDs, hostRef); err != nil {
		return err
	}

	// 8. Keep a citation per rule and version, but count legacy events only once.
	changed, createdEdges, edgeLimited, err := b.writeEdges(fresh, firstOfEvent, graphNew, entityIDs)
	if err != nil {
		return err
	}
	result.ChangedEdges = changed
	if edgeLimited {
		if !result.GraphLimited {
			result.GraphLimit = limits.NewEdgesPerRun
		}
		result.GraphLimited = true
	}

	// 9. The run, the case and the events.
	if _, err := tx.Exec(ctx,
		`UPDATE detection_runs SET matched_events = matched_events + $2, new_entities = new_entities + $3,
		        new_edges = new_edges + $4, finding_count = finding_count + $5 WHERE id = $1`,
		b.runID, newEvents, newEntities, createdEdges, result.NewFindings); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE cases SET updated_at = $2 WHERE id = $1`, b.caseID, b.at); err != nil {
		return err
	}
	for _, g := range groupOrder {
		if g.existing {
			continue
		}
		if err := writeCaseEvent(ctx, tx, b.caseID, b.at, "finding.recorded", map[string]any{
			"finding_id": g.id, "ref": g.refText, "title": g.first.Title, "severity": severityOf(g.first.Severity),
			"rule_id": g.rule, "evidence_id": b.evidenceID, "run_id": b.runID, "occurrence_count": len(g.matches),
		}); err != nil {
			return err
		}
	}
	for _, g := range groupOrder {
		if !g.existing {
			continue
		}
		if err := writeCaseEvent(ctx, tx, b.caseID, b.at, "finding.updated", map[string]any{
			"finding_id": g.id, "occurrence_count": g.before + int64(len(g.matches)),
		}); err != nil {
			return err
		}
	}
	if result.NewEntities > 0 || result.ChangedEdges > 0 {
		if err := writeCaseEvent(ctx, tx, b.caseID, b.at, "graph.updated",
			map[string]any{"new_entities": result.NewEntities, "changed_edges": result.ChangedEdges}); err != nil {
			return err
		}
	}
	if newEvents > 0 {
		if err := writeCaseEvent(ctx, tx, b.caseID, b.at, "detection.updated", map[string]any{
			"run_id": b.runID, "evidence_id": b.evidenceID, "status": RunRunning, "matched_events": matchedEvents + newEvents,
			"ruleset_version": b.rulesetVersion,
		}); err != nil {
			return err
		}
	}
	if result.GraphLimited {
		b.change.Coverage = append(b.change.Coverage, GraphCoverage{
			SourceID: "evidence:" + b.evidenceID, State: "partial", ReasonCode: "graph_limit",
		})
	}
	rev, err := appendGraphRevision(ctx, tx, b.caseID, "detect", b.at, b.change)
	if err != nil || rev == 0 {
		return err
	}
	return b.writeDirectoryAliases(rev, fresh, entityIDs)
}

// Read aliases from each observation before the entity's first display
// spelling obscures renames, including multiple names within one batch.
func (b *batch) writeDirectoryAliases(rev GraphRevision, fresh []DetectionMatch, entityIDs map[EntityRef]string) error {
	var aliases []IdentityClaim
	for _, m := range fresh {
		for _, link := range m.Links {
			e := link.Entity
			authority, _ := e.Attrs["directory_authority"].(string)
			if e.Kind != EntityAccount || authority == "" {
				continue
			}
			id, ok := entityIDs[EntityRef{Kind: e.Kind, Key: e.Key}]
			if !ok {
				continue // Entity limit reached.
			}
			aliases = append(aliases, IdentityClaim{
				EntityID: "entity:" + id, Kind: "account", Value: scrub(e.Display, 512),
				Scope: IdentityScope{Authority: authority}, Evidence: b.support[keyOf(m)],
			})
		}
	}
	if len(aliases) == 0 {
		return nil
	}
	_, err := b.tx.Exec(b.ctx, `SELECT identity_detect_claims($1,$2,$3)`, b.caseID, rev, aliases)
	return err
}

// resolveFindings finds the finding of each group or creates it, and adds the
// count of the new matches to a finding that exists.
func (b *batch) resolveFindings(groups []*findingGroup, entityIDs map[EntityRef]string, result *AddMatchesResult) error {
	ctx, tx := b.ctx, b.tx
	ruleSet := map[string]bool{}
	var ruleList []string
	for _, g := range groups {
		if !ruleSet[g.rule] {
			ruleSet[g.rule] = true
			ruleList = append(ruleList, g.rule)
		}
	}
	rows, err := tx.Query(ctx,
		`SELECT id::text, rule_id, COALESCE(host_entity_id::text, ''), occurrence_count FROM findings WHERE run_id = $1 AND rule_id = ANY($2)`, b.runID, ruleList)
	if err != nil {
		return err
	}
	type found struct {
		id     string
		before int64
	}
	existing := map[string]found{}
	for rows.Next() {
		var id, rule, host string
		var n int64
		if err := rows.Scan(&id, &rule, &host, &n); err != nil {
			rows.Close()
			return err
		}
		existing[rule+"\x00"+host] = found{id, n}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var created []*findingGroup
	for _, g := range groups {
		host := ""
		if g.hasHost {
			host = entityIDs[g.hostKey]
		}
		if f, ok := existing[g.rule+"\x00"+host]; ok {
			g.id, g.existing, g.before = f.id, true, f.before
			continue
		}
		g.id = NewID()
		created = append(created, g)
	}
	result.NewFindings, result.UpdatedFindings = len(created), len(groups)-len(created)

	if len(created) > 0 {
		var seq int64
		if err := tx.QueryRow(ctx, `UPDATE cases SET finding_seq = finding_seq + $2 WHERE id = $1 RETURNING finding_seq`, b.caseID, len(created)).Scan(&seq); err != nil {
			return err
		}
		pending := &pgx.Batch{}
		for i, g := range created {
			g.refText = fmt.Sprintf("F-%04d", seq-int64(len(created))+int64(i)+1)
			m := g.first
			var hostID *string
			if g.hasHost {
				id := entityIDs[g.hostKey]
				hostID = &id
			}
			provenance := map[string]any{"engine": "chainsaw", "engine_version": b.engineVersion, "ruleset_version": b.rulesetVersion,
				"rule_id": g.rule, "run_id": b.runID}
			switch m.HostComparison {
			case "same", "different", "unknown":
				provenance["sender_host"] = safetext.Display(m.SenderHost)
				provenance["event_host"] = safetext.Display(m.EventHost)
				provenance["host_comparison"] = m.HostComparison
				m.HostMismatch = m.HostComparison == "different"
			}
			source := mustJSON(provenance)
			pending.Queue(
				`INSERT INTO findings (id, case_id, ref, kind, title, severity, certainty, summary, occurred_at, uncertainty_s, source, created_by, created_at,
				                       rule_id, rule_authors, rule_refs, tactics, techniques, host_entity_id, evidence_id, run_id, first_seen, last_seen, occurrence_count, host_mismatch)
				 VALUES ($1, $2, $3, 'rule_match', $4, $5, 'observed', $6, $7, 0, $8, 'detect', $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)`,
				g.id, b.caseID, g.refText, m.Title, severityOf(m.Severity), "Rule matched: "+m.Title, g.firstAt, source, b.at,
				g.rule, m.Authors, m.References, m.Tactics, m.Techniques, hostID, b.evidenceID, b.runID, g.firstAt, g.lastAt, int64(len(g.matches)), m.HostMismatch)
			pending.Queue(`INSERT INTO finding_evidence (finding_id, evidence_id, locator) VALUES ($1, $2, $3)`,
				g.id, b.evidenceID, mustJSON(map[string]any{"type": "event_log", "run_id": b.runID}))
		}
		if err := sendBatch(ctx, tx, pending); err != nil {
			return err
		}
	}
	// The findings that exist take the new count and times.
	var ids []string
	var counts []int64
	var first, last []*time.Time
	for _, g := range groups {
		if g.existing {
			ids, counts = append(ids, g.id), append(counts, int64(len(g.matches)))
			first, last = append(first, g.firstAt), append(last, g.lastAt)
		}
	}
	if len(ids) > 0 {
		if _, err := tx.Exec(ctx,
			`UPDATE findings f SET occurrence_count = f.occurrence_count + t.n,
			        first_seen = LEAST(f.first_seen, t.first_seen), last_seen = GREATEST(f.last_seen, t.last_seen)
			 FROM unnest($1::text[], $2::bigint[], $3::timestamptz[], $4::timestamptz[]) AS t(id, n, first_seen, last_seen)
			 WHERE f.id = t.id::uuid`, ids, counts, first, last); err != nil {
			return err
		}
	}
	return nil
}

func sendBatch(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) error {
	results := tx.SendBatch(ctx, batch)
	for i := 0; i < batch.Len(); i++ {
		if _, err := results.Exec(); err != nil {
			results.Close()
			return err
		}
	}
	return results.Close()
}

// writeOccurrences keeps a bounded sample of the events of each finding. A finding
// that already holds MaxOccurrencesPerFinding gets no more; its count still rises.
func (b *batch) writeOccurrences(groups []*findingGroup) error {
	b.support = make(map[matchKey]SupportRef)
	rules := make(map[string]string, len(groups))
	var findingIDs, channels, fields, claimed []string
	var eventIDs []int32
	var records []uint64
	var times []*time.Time
	for _, g := range groups {
		rules[g.id] = g.rule
		room := int64(MaxOccurrencesPerFinding) - g.before
		for _, m := range g.matches {
			// A retained match key still identifies the native record when the
			// occurrence sample is full. Never invent an occurrence ID.
			if len(m.Edges) != 0 || len(m.Links) != 0 {
				b.support[keyOf(m)] = SupportRef{Kind: "match", ObjectID: b.runID + ":" + m.RuleID, EvidenceID: b.evidenceID, Locator: m.Channel + ":" + recordText(m.RecordID)}
			}
			if room <= 0 {
				continue
			}
			room--
			findingIDs, channels, eventIDs, records = append(findingIDs, g.id), append(channels, m.Channel), append(eventIDs, int32(m.EventID)), append(records, m.RecordID)
			times = append(times, timePtr(m.HappenedAt))
			claimed = append(claimed, m.TimeAsClaimed)
			fields = append(fields, string(mustJSON(m.Fields)))
		}
	}
	if len(findingIDs) == 0 {
		return nil
	}
	rows, err := b.tx.Query(b.ctx,
		`INSERT INTO finding_occurrences (finding_id, case_id, evidence_id, channel, event_id, record_id, happened_at, fields, time_as_claimed)
		 SELECT t.finding_id::uuid, $1, $2, t.channel, t.event_id, t.record_id::numeric, t.happened_at, t.fields::jsonb, NULLIF(t.claimed, '')
		 FROM unnest($3::text[], $4::text[], $5::int[], $6::text[], $7::timestamptz[], $8::text[], $9::text[])
		      AS t(finding_id, channel, event_id, record_id, happened_at, fields, claimed)
		 ON CONFLICT DO NOTHING RETURNING id::text, finding_id::text, channel, record_id::text`,
		b.caseID, b.evidenceID, findingIDs, channels, eventIDs, recordTexts(records), times, fields, claimed)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, finding, channel, text string
		if err := rows.Scan(&id, &finding, &channel, &text); err != nil {
			return err
		}
		record, err := parseRecord(text)
		if err != nil {
			return err
		}
		key := matchKey{rules[finding], eventKey{channel, record}}
		if source, ok := b.support[key]; ok {
			source.Kind, source.ObjectID = "occurrence", id
			b.support[key] = source
		}
	}
	return rows.Err()
}

func (b *batch) writeFindingEntities(fresh []DetectionMatch, groupOf []*findingGroup, entityIDs map[EntityRef]string, hostRef func(DetectionMatch) (EntityRef, bool)) error {
	type link struct{ finding, entity, role string }
	seen := map[link]bool{}
	var findingIDs, entities, roles []string
	add := func(g *findingGroup, ref EntityRef, role string) {
		id, ok := entityIDs[ref]
		if !ok {
			return
		}
		l := link{g.id, id, scrub(role, 50)}
		if seen[l] {
			return
		}
		seen[l] = true
		findingIDs, entities, roles = append(findingIDs, l.finding), append(entities, l.entity), append(roles, l.role)
	}
	for i, m := range fresh {
		g := groupOf[i]
		if ref, ok := hostRef(m); ok {
			add(g, ref, "host")
		}
		for _, l := range m.Links {
			add(g, EntityRef{Kind: l.Entity.Kind, Key: scrub(l.Entity.Key, maxKeyBytes)}, l.Role)
		}
	}
	if len(findingIDs) == 0 {
		return nil
	}
	// At most MaxEntityLinksPerFinding rows per finding, counting those that exist.
	_, err := b.tx.Exec(b.ctx,
		`INSERT INTO finding_entities (finding_id, entity_id, role)
		 SELECT x.finding_id, x.entity_id, x.role FROM (
		     SELECT t.finding_id::uuid AS finding_id, t.entity_id::uuid AS entity_id, t.role,
		            row_number() OVER (PARTITION BY t.finding_id ORDER BY t.ord) + COALESCE(c.n, 0) AS rn
		     FROM unnest($1::text[], $2::text[], $3::text[]) WITH ORDINALITY AS t(finding_id, entity_id, role, ord)
		     LEFT JOIN (SELECT finding_id::text AS fid, count(*) AS n FROM finding_entities WHERE finding_id = ANY($4::uuid[]) GROUP BY finding_id) c
		            ON c.fid = t.finding_id
		 ) x WHERE x.rn <= $5
		 ON CONFLICT DO NOTHING`,
		findingIDs, entities, roles, uniqueStrings(findingIDs), MaxEntityLinksPerFinding)
	return err
}

type edgeKey struct{ src, dst, kind string }

type edgeSource struct {
	channel string
	record  uint64
	at      *time.Time
}

type edgeAgg struct {
	count       int64
	first, last *time.Time
	sources     []edgeSource
	certainty   string
	assertions  []AssertionInput
}

func (b *batch) edgeAssertion(m DetectionMatch, key edgeKey, certainty string) AssertionInput {
	source := b.support[keyOf(m)]
	// Source identity deliberately excludes the run and occurrence IDs.
	digest := sha256.Sum256(mustJSON([]string{b.evidenceID, source.Locator, key.src, key.dst, key.kind, certainty,
		b.engine, b.engineVersion, m.RuleID, b.rulesetVersion}))
	id := fmt.Sprintf("detection:%x", digest)
	clock := m.EventTime
	if clock == (analysis.EventTime{}) {
		clock = analysis.EventTime{Claimed: m.TimeAsClaimed, Basis: "evtx", IngestedAt: b.at}
		if !m.HappenedAt.IsZero() {
			utc := m.HappenedAt.UTC()
			clock.BestUTC = &utc
			if clock.Claimed == "" {
				clock.Claimed = m.HappenedAt.Format(time.RFC3339Nano)
			}
		}
	}
	explanation := "The cited event records this relationship."
	if certainty != "observed" {
		explanation = "The detector linked the two entities using fields in the cited event. Verify their identities against the original record."
	}
	return AssertionInput{
		ID: id, IdempotencyKey: id, SourceID: "entity:" + key.src, TargetID: "entity:" + key.dst,
		Predicate: key.kind, Certainty: Certainty(certainty), Review: "unreviewed",
		EventTime: clock, Evidence: []SupportRef{source},
		Reason: &Reasoning{RuleID: m.RuleID, Version: b.rulesetVersion, Explanation: explanation},
	}
}

func certaintyRank(c string) int {
	switch c {
	case "observed":
		return 3
	case "inferred":
		return 2
	}
	return 1
}

// writeEdges applies the edges of the events that are new to the graph. It
// returns how many edges it created or raised, how many it created, and whether
// the limit of new edges of the run stopped some. An edge that exists is raised
// even at the limit. Within a certainty, observed wins over inferred.
func (b *batch) writeEdges(matches []DetectionMatch, firstOfEvent map[eventKey]string, graphNew map[eventKey]bool, entityIDs map[EntityRef]string) (changed, created int, limited bool, err error) {
	aggs := map[edgeKey]*edgeAgg{}
	var keys []edgeKey
	for _, m := range matches {
		k := eventKey{m.Channel, m.RecordID}
		at := timePtr(m.HappenedAt)
		seen := make(map[string]bool)
		for _, e := range m.Edges {
			c := e.Certainty
			switch c {
			case "":
				c = "observed"
			case "observed", "inferred", "possible":
			default:
				return 0, 0, false, errors.New("unknown detection edge certainty")
			}
			src, ok1 := entityIDs[EntityRef{Kind: e.Src.Kind, Key: scrub(e.Src.Key, maxKeyBytes)}]
			dst, ok2 := entityIDs[EntityRef{Kind: e.Dst.Kind, Key: scrub(e.Dst.Key, maxKeyBytes)}]
			if !ok1 || !ok2 || src == dst {
				continue
			}
			ek := edgeKey{src, dst, e.Kind}
			a, ok := aggs[ek]
			if !ok {
				a = &edgeAgg{}
				aggs[ek] = a
				keys = append(keys, ek)
			}
			// Keep each source's own certainty, before the legacy display
			// combines multiple events and truncates its source sample.
			assertion := b.edgeAssertion(m, ek, c)
			if !seen[assertion.ID] {
				a.assertions = append(a.assertions, assertion)
				seen[assertion.ID] = true
			}
			if !graphNew[k] || firstOfEvent[k] != m.RuleID {
				continue
			}
			if a.count == 0 || certaintyRank(c) > certaintyRank(a.certainty) {
				a.certainty = c
			}
			a.count++
			a.first, a.last = earlier(a.first, at), later(a.last, at)
			if len(a.sources) < MaxEdgeSources {
				a.sources = append(a.sources, edgeSource{m.Channel, m.RecordID, at})
			}
		}
	}
	if len(keys) == 0 {
		return 0, 0, false, nil
	}
	sort.Slice(keys, func(i, j int) bool {
		a, c := keys[i], keys[j]
		if a.src != c.src {
			return a.src < c.src
		}
		if a.dst != c.dst {
			return a.dst < c.dst
		}
		return a.kind < c.kind
	})
	// The limit of new edges of the run.
	{
		var srcs, dsts, kinds []string
		for _, k := range keys {
			srcs, dsts, kinds = append(srcs, k.src), append(dsts, k.dst), append(kinds, k.kind)
		}
		rows, err := b.tx.Query(b.ctx,
			`SELECT e.src_entity_id::text, e.dst_entity_id::text, e.kind FROM edges e
			 JOIN unnest($2::text[], $3::text[], $4::text[]) AS t(src, dst, kind)
			   ON e.src_entity_id = t.src::uuid AND e.dst_entity_id = t.dst::uuid AND e.kind = t.kind
			 WHERE e.case_id = $1`, b.caseID, srcs, dsts, kinds)
		if err != nil {
			return 0, 0, false, err
		}
		exists := map[edgeKey]bool{}
		for rows.Next() {
			var k edgeKey
			if err := rows.Scan(&k.src, &k.dst, &k.kind); err != nil {
				rows.Close()
				return 0, 0, false, err
			}
			exists[k] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, 0, false, err
		}
		room := limits.NewEdgesPerRun - b.runEdges
		var kept []edgeKey
		for _, k := range keys {
			a := aggs[k]
			// A secondary rule or rescan can supply citations without an
			// aggregate write. Only new rows in edges spend this budget.
			if a.count > 0 && !exists[k] {
				if room <= 0 {
					limited = true
					continue
				}
				room--
				created++
			}
			b.change.Assertions = append(b.change.Assertions, a.assertions...)
			if a.count > 0 {
				kept = append(kept, k)
			}
		}
		keys = kept
	}
	if len(keys) == 0 {
		return 0, created, limited, nil
	}
	var ids, srcs, dsts, kinds, certainties []string
	var counts []int64
	var first, last []*time.Time
	for _, k := range keys {
		a := aggs[k]
		ids, srcs, dsts, kinds = append(ids, NewID()), append(srcs, k.src), append(dsts, k.dst), append(kinds, k.kind)
		counts, first, last = append(counts, a.count), append(first, a.first), append(last, a.last)
		certainties = append(certainties, a.certainty)
	}
	rows, err := b.tx.Query(b.ctx,
		`INSERT INTO edges (id, case_id, src_entity_id, dst_entity_id, kind, certainty, first_seen, last_seen, count)
		 SELECT t.id::uuid, $1, t.src::uuid, t.dst::uuid, t.kind, t.certainty, t.first_seen, t.last_seen, t.n
		 FROM unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::timestamptz[], $8::timestamptz[], $9::bigint[])
		      AS t(id, src, dst, kind, certainty, first_seen, last_seen, n)
		 ON CONFLICT (case_id, src_entity_id, dst_entity_id, kind) DO UPDATE
		     SET count = edges.count + EXCLUDED.count,
		         first_seen = LEAST(edges.first_seen, EXCLUDED.first_seen), last_seen = GREATEST(edges.last_seen, EXCLUDED.last_seen),
		         certainty = CASE WHEN (CASE EXCLUDED.certainty WHEN 'observed' THEN 3 WHEN 'inferred' THEN 2 ELSE 1 END)
		                         > (CASE edges.certainty WHEN 'observed' THEN 3 WHEN 'inferred' THEN 2 ELSE 1 END)
		                    THEN EXCLUDED.certainty ELSE edges.certainty END
		 RETURNING id::text, src_entity_id::text, dst_entity_id::text, kind`,
		b.caseID, ids, srcs, dsts, kinds, certainties, first, last, counts)
	if err != nil {
		return 0, 0, false, err
	}
	edgeIDs := map[edgeKey]string{}
	for rows.Next() {
		var id string
		var k edgeKey
		if err := rows.Scan(&id, &k.src, &k.dst, &k.kind); err != nil {
			rows.Close()
			return 0, 0, false, err
		}
		edgeIDs[k] = id
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, false, err
	}
	var edgeList, channels []string
	var records []uint64
	var times []*time.Time
	for _, k := range keys {
		for _, s := range aggs[k].sources {
			edgeList, channels, records, times = append(edgeList, edgeIDs[k]), append(channels, s.channel), append(records, s.record), append(times, s.at)
		}
	}
	_, err = b.tx.Exec(b.ctx,
		`INSERT INTO edge_sources (edge_id, evidence_id, channel, record_id, happened_at)
		 SELECT x.edge_id, $1, x.channel, x.record_id, x.happened_at FROM (
		     SELECT t.edge_id::uuid AS edge_id, t.channel, t.record_id::numeric AS record_id, t.happened_at,
		            row_number() OVER (PARTITION BY t.edge_id ORDER BY t.ord) + COALESCE(c.n, 0) AS rn
		     FROM unnest($2::text[], $3::text[], $4::text[], $5::timestamptz[]) WITH ORDINALITY AS t(edge_id, channel, record_id, happened_at, ord)
		     LEFT JOIN (SELECT edge_id::text AS eid, count(*) AS n FROM edge_sources WHERE edge_id = ANY($6::uuid[]) GROUP BY edge_id) c
		            ON c.eid = t.edge_id
		 ) x WHERE x.rn <= $7
		 ON CONFLICT DO NOTHING`,
		b.evidenceID, edgeList, channels, recordTexts(records), times, uniqueStrings(edgeList), MaxEdgeSources)
	return len(keys), created, limited, err
}
