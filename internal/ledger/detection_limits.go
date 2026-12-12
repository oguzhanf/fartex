package ledger

import (
	"sort"
	"time"
)

// groupKeyOf names the finding of a match before its entities are made: the rule
// and the host entity by kind and key.
func groupKeyOf(m DetectionMatch) string {
	key := m.RuleID + "\x00"
	if m.Host != nil {
		if hk := scrub(m.Host.Key, maxKeyBytes); hk != "" {
			key += m.Host.Kind + "\x00" + hk
		}
	}
	return key
}

// limitFindings applies the finding limit of the run. It returns the matches
// whose finding exists or may still be made. The matches of the groups that may
// not be made are left out and counted.
func (b *batch) limitFindings(candidates []DetectionMatch, result *AddMatchesResult) ([]DetectionMatch, error) {
	if len(candidates) == 0 {
		return candidates, nil
	}
	ruleSet := map[string]bool{}
	var ruleList []string
	for _, m := range candidates {
		if !ruleSet[m.RuleID] {
			ruleSet[m.RuleID] = true
			ruleList = append(ruleList, m.RuleID)
		}
	}
	rows, err := b.tx.Query(b.ctx,
		`SELECT f.rule_id, COALESCE(h.kind, ''), COALESCE(h.key, '') FROM findings f LEFT JOIN entities h ON h.id = f.host_entity_id
		 WHERE f.run_id = $1 AND f.rule_id = ANY($2)`, b.runID, ruleList)
	if err != nil {
		return nil, err
	}
	exists := map[string]bool{}
	for rows.Next() {
		var rule, kind, key string
		if err := rows.Scan(&rule, &kind, &key); err != nil {
			rows.Close()
			return nil, err
		}
		k := rule + "\x00"
		if key != "" {
			k += kind + "\x00" + key
		}
		exists[k] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	room := limits.FindingsPerRun - b.runFindings
	allowed := map[string]bool{}
	var kept []DetectionMatch
	for _, m := range candidates {
		k := groupKeyOf(m)
		switch {
		case exists[k], allowed[k]:
			kept = append(kept, m)
		case room > 0:
			room--
			allowed[k] = true
			kept = append(kept, m)
		default:
			result.FindingsLimited = true
			result.DroppedByFindingLimit++
		}
	}
	return kept, nil
}

// upsertEntities makes the entities of a batch and returns their ids by
// reference. The entities that exist are kept (their first display stays) and
// their times widen. New ones are made only while the run and the case are under
// their limits: limit is then the limit that stopped at least one new entity, or
// 0. An entity that was not made is missing from the returned map, and everything
// that needs it is left out.
func (b *batch) upsertEntities(aggs map[EntityRef]*entityAgg) (ids map[EntityRef]string, created int, limit int, err error) {
	ids = make(map[EntityRef]string, len(aggs))
	if len(aggs) == 0 {
		return ids, 0, 0, nil
	}
	refs := make([]EntityRef, 0, len(aggs))
	for ref := range aggs {
		refs = append(refs, ref)
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Kind != refs[j].Kind {
			return refs[i].Kind < refs[j].Kind
		}
		return refs[i].Key < refs[j].Key
	})
	kinds, keys := make([]string, len(refs)), make([]string, len(refs))
	for i, ref := range refs {
		kinds[i], keys[i] = ref.Kind, ref.Key
	}
	rows, err := b.tx.Query(b.ctx,
		`SELECT e.kind, e.key FROM entities e JOIN unnest($2::text[], $3::text[]) AS t(kind, key) ON e.kind = t.kind AND e.key = t.key
		 WHERE e.case_id = $1`, b.caseID, kinds, keys)
	if err != nil {
		return nil, 0, 0, err
	}
	existing := map[EntityRef]bool{}
	for rows.Next() {
		var ref EntityRef
		if err := rows.Scan(&ref.Kind, &ref.Key); err != nil {
			rows.Close()
			return nil, 0, 0, err
		}
		existing[ref] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, 0, err
	}
	var newRefs []EntityRef
	for _, ref := range refs {
		if !existing[ref] {
			newRefs = append(newRefs, ref)
		}
	}
	allowedNew := len(newRefs)
	if len(newRefs) > 0 {
		var inCase int
		if err := b.tx.QueryRow(b.ctx, `SELECT count(*) FROM (SELECT 1 FROM entities WHERE case_id = $1 LIMIT $2) x`,
			b.caseID, limits.EntitiesPerCase+1).Scan(&inCase); err != nil {
			return nil, 0, 0, err
		}
		roomNow, which := limits.NewEntitiesPerRun-b.runEntities, limits.NewEntitiesPerRun
		if caseRoom := limits.EntitiesPerCase - inCase; caseRoom < roomNow {
			roomNow, which = caseRoom, limits.EntitiesPerCase
		}
		if roomNow < 0 {
			roomNow = 0
		}
		if allowedNew > roomNow {
			allowedNew, limit = roomNow, which
		}
	}
	allowedSet := make(map[EntityRef]bool, len(refs))
	for _, ref := range refs {
		allowedSet[ref] = existing[ref]
	}
	for _, ref := range newRefs[:allowedNew] {
		allowedSet[ref] = true
	}
	var newIDs, kindList, keyList, displays, attrs []string
	var first, last []*time.Time
	for _, ref := range refs {
		if !allowedSet[ref] {
			continue
		}
		a := aggs[ref]
		newIDs, kindList, keyList, displays = append(newIDs, NewID()), append(kindList, ref.Kind), append(keyList, ref.Key), append(displays, a.in.Display)
		attrs = append(attrs, string(mustJSON(a.in.Attrs)))
		first, last = append(first, a.first), append(last, a.last)
	}
	if len(newIDs) == 0 {
		return ids, 0, limit, nil
	}
	rows, err = b.tx.Query(b.ctx,
		`INSERT INTO entities (id, case_id, kind, key, display, attrs, first_seen, last_seen)
		 SELECT t.id::uuid, $1, t.kind, t.key, t.display, t.attrs::jsonb, t.first_seen, t.last_seen
		 FROM unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::timestamptz[], $8::timestamptz[])
		      AS t(id, kind, key, display, attrs, first_seen, last_seen)
		 ON CONFLICT (case_id, kind, key) DO UPDATE
		     SET first_seen = LEAST(entities.first_seen, EXCLUDED.first_seen), last_seen = GREATEST(entities.last_seen, EXCLUDED.last_seen)
		 RETURNING id::text, kind, key, (xmax = 0)`,
		b.caseID, newIDs, kindList, keyList, displays, attrs, first, last)
	if err != nil {
		return nil, 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var ref EntityRef
		var isNew bool
		if err := rows.Scan(&id, &ref.Kind, &ref.Key, &isNew); err != nil {
			return nil, 0, 0, err
		}
		ids[ref] = id
		if isNew {
			created++
		}
	}
	return ids, created, limit, rows.Err()
}
