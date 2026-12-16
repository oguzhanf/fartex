package ledger

import (
	"sort"
	"time"
)

// groupKeyOf names the finding of a match before its entities are made: the rule
// and the host entity by kind and key.
func groupKeyOf(m DetectionMatch, plan *entityPlan) string {
	key := m.RuleID + "\x00"
	if m.Host != nil {
		if hk := scrub(m.Host.Key, maxKeyBytes); hk != "" && (plan == nil || plan.allowed[EntityRef{Kind: m.Host.Kind, Key: hk}]) {
			key += m.Host.Kind + "\x00" + hk
		}
	}
	return key
}

// limitMatches reserves event and finding slots together. An omitted match
// consumes neither budget and leaves no key behind.
func (b *batch) limitMatches(candidates []DetectionMatch, known map[eventKey]bool, eventRoom int, result *AddMatchesResult) ([]DetectionMatch, error) {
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
	accepted := map[eventKey]bool{}
	groups := map[string]bool{}
	kept := make([]bool, len(candidates))
	var omitted []int
	admit := func(i int, m DetectionMatch) {
		g := groupKeyOf(m, b.entityPlan)
		e := eventKey{m.Channel, m.RecordID}
		newGroup := !exists[g] && !groups[g]
		newEvent := !known[e] && !accepted[e]
		if newGroup && len(groups) >= room {
			omitted = append(omitted, i)
			return
		}
		if newEvent && len(accepted) >= eventRoom {
			result.DroppedByLimit++
			return
		}
		if newGroup {
			groups[g] = true
		}
		if newEvent {
			accepted[e] = true
		}
		kept[i] = true
	}
	for i, m := range candidates {
		admit(i, m)
	}
	if len(omitted) > 0 {
		// Plan only the entities admitted above, but look up existing
		// entities of omitted matches too. Once the graph is full, absent
		// hosts of the same rule share one hostless finding. Freeze the
		// original allocation so reconsidered matches cannot displace it.
		refs := map[EntityRef]bool{}
		for i, m := range candidates {
			include := func(e EntityInput) {
				r := EntityRef{Kind: e.Kind, Key: scrub(e.Key, maxKeyBytes)}
				if r.Key != "" {
					refs[r] = refs[r] || kept[i]
				}
			}
			if m.Host != nil {
				include(*m.Host)
			}
			for _, link := range m.Links {
				include(link.Entity)
			}
		}
		plan, err := b.planEntities(refs)
		if err != nil {
			return nil, err
		}
		b.entityPlan = plan
		if plan.full != 0 {
			clear(groups)
			for i, m := range candidates {
				if g := groupKeyOf(m, plan); kept[i] && !exists[g] {
					groups[g] = true
				}
			}
			retry := omitted
			omitted = nil
			for _, i := range retry {
				admit(i, candidates[i])
			}
		}
	}
	result.Limited = result.DroppedByLimit > 0
	result.DroppedByFindingLimit = len(omitted)
	result.FindingsLimited = len(omitted) > 0
	out := candidates[:0]
	for i, m := range candidates {
		if kept[i] {
			out = append(out, m)
		}
	}
	return out, nil
}

type entityPlan struct {
	refs    []EntityRef
	allowed map[EntityRef]bool
	full    int // binding limit, even if the last available slot was filled exactly
}

// A false value requests an existence check without reserving a new entity.
func (b *batch) planEntities(requested map[EntityRef]bool) (*entityPlan, error) {
	if len(requested) == 0 {
		return &entityPlan{}, nil
	}
	refs := make([]EntityRef, 0, len(requested))
	for ref := range requested {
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
		return nil, err
	}
	existing := map[EntityRef]bool{}
	for rows.Next() {
		var ref EntityRef
		if err := rows.Scan(&ref.Kind, &ref.Key); err != nil {
			rows.Close()
			return nil, err
		}
		existing[ref] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var newRefs []EntityRef
	for _, ref := range refs {
		if requested[ref] && !existing[ref] {
			newRefs = append(newRefs, ref)
		}
	}
	allowedNew := len(newRefs)
	var full int
	if len(existing) < len(refs) {
		var inCase int
		if err := b.tx.QueryRow(b.ctx, `SELECT count(*) FROM (SELECT 1 FROM entities WHERE case_id = $1 LIMIT $2) x`,
			b.caseID, limits.EntitiesPerCase+1).Scan(&inCase); err != nil {
			return nil, err
		}
		roomNow, which := limits.NewEntitiesPerRun-b.runEntities, limits.NewEntitiesPerRun
		if caseRoom := limits.EntitiesPerCase - inCase; caseRoom < roomNow {
			roomNow, which = caseRoom, limits.EntitiesPerCase
		}
		if roomNow < 0 {
			roomNow = 0
		}
		if allowedNew >= roomNow {
			allowedNew, full = roomNow, which
		}
	}
	for _, ref := range newRefs[:allowedNew] {
		existing[ref] = true
	}
	return &entityPlan{refs: refs, allowed: existing, full: full}, nil
}

// upsertEntities writes only entities of admitted matches. Existing entities
// retain their first display and widen their time range.
func (b *batch) upsertEntities(aggs map[EntityRef]*entityAgg) (ids map[EntityRef]string, created int, limit int, err error) {
	ids = make(map[EntityRef]string, len(aggs))
	if len(aggs) == 0 {
		return ids, 0, 0, nil
	}
	plan := b.entityPlan
	if plan == nil {
		requested := make(map[EntityRef]bool, len(aggs))
		for ref := range aggs {
			requested[ref] = true
		}
		plan, err = b.planEntities(requested)
		if err != nil {
			return nil, 0, 0, err
		}
	}
	var newIDs, kindList, keyList, displays, attrs []string
	var first, last []*time.Time
	for _, ref := range plan.refs {
		a := aggs[ref]
		if a == nil {
			continue
		}
		if !plan.allowed[ref] {
			limit = plan.full
			continue
		}
		newIDs, kindList, keyList, displays = append(newIDs, NewID()), append(kindList, ref.Kind), append(keyList, ref.Key), append(displays, a.in.Display)
		attrs = append(attrs, string(mustJSON(a.in.Attrs)))
		first, last = append(first, a.first), append(last, a.last)
	}
	if len(newIDs) == 0 {
		return ids, 0, limit, nil
	}
	rows, err := b.tx.Query(b.ctx,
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
