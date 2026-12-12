package ledger

import (
	"context"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
)

// AgentRunsPage reads a case's investigations in descending creation order.
func (db *DB) AgentRunsPage(ctx context.Context, caseID string, after *PageKey, limit int) ([]AgentRun, bool, error) {
	limit = clampPage(limit)
	args := sqlArgs{caseID}
	where := ` WHERE case_id = $1`
	if after != nil {
		where += ` AND (created_at, id) < (` + args.add(after.At) + `, ` + args.add(after.ID) + `::uuid)`
	}
	query := `SELECT ` + agentRunColumns + ` FROM agent_runs` + where +
		` ORDER BY created_at DESC, id DESC LIMIT ` + args.add(limit+1)
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	runs := make([]AgentRun, 0, limit)
	for rows.Next() {
		run, err := scanAgentRun(rows)
		if err != nil {
			return nil, false, err
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(runs) > limit {
		return runs[:limit], true, nil
	}
	return runs, false, nil
}

// AgentCaseNotesPage reads notes from every run of a case in creation order.
func (db *DB) AgentCaseNotesPage(ctx context.Context, caseID string, after *PageKey, limit int) ([]AgentNote, bool, error) {
	limit = clampPage(limit)
	args := sqlArgs{caseID}
	where := ` WHERE case_id = $1`
	if after != nil {
		where += ` AND (created_at, id) > (` + args.add(after.At) + `, ` + args.add(after.ID) + `::uuid)`
	}
	query := `SELECT ` + agentNoteColumns + ` FROM agent_notes` + where +
		` ORDER BY created_at, id LIMIT ` + args.add(limit+1)
	notes, err := db.readAPIAgentNotes(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	if len(notes) > limit {
		return notes[:limit], true, nil
	}
	return notes, false, nil
}

// AgentRunNotes reads up to limit notes in the order the run wrote them.
func (db *DB) AgentRunNotes(ctx context.Context, caseID, runID string, limit int) ([]AgentNote, error) {
	return db.readAPIAgentNotes(ctx, `SELECT `+agentNoteColumns+` FROM agent_notes
		WHERE case_id = $1 AND run_id = $2 ORDER BY seq LIMIT $3`, caseID, runID, limit)
}

func (db *DB) readAPIAgentNotes(ctx context.Context, query string, args ...any) ([]AgentNote, error) {
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	notes := []AgentNote{}
	for rows.Next() {
		note, err := scanAgentNote(rows)
		if err != nil {
			return nil, err
		}
		notes = append(notes, note)
	}
	return notes, rows.Err()
}

// AgentCitationTarget holds only the information needed to display a citation.
type AgentCitationTarget struct {
	Display    string
	Ref        *string
	EntityKind string
	FindingID  string
}

// AgentCitationTargets resolves a page of notes with up to one case-scoped query
// per kind. The map is keyed by the original citations.
func (db *DB) AgentCitationTargets(ctx context.Context, caseID string, notes []AgentNote) (map[Citation]AgentCitationTarget, error) {
	originals := make(map[Citation][]Citation)
	uuidIDs := make(map[string][]pgtype.UUID)
	occurrenceIDs := []int64{}
	for _, note := range notes {
		for _, cite := range note.Citations {
			key := Citation{Kind: cite.Kind, ID: strings.ToLower(cite.ID)}
			aliases, seen := originals[key]
			if !seen {
				switch cite.Kind {
				case CiteFinding, CiteEntity, CiteEvidence:
					var id pgtype.UUID
					if !ValidID(cite.ID) || id.Scan(cite.ID) != nil {
						continue
					}
					uuidIDs[cite.Kind] = append(uuidIDs[cite.Kind], id)
				case CiteOccurrence:
					id, err := strconv.ParseInt(cite.ID, 10, 64)
					if err != nil || id < 1 || strconv.FormatInt(id, 10) != cite.ID {
						continue
					}
					occurrenceIDs = append(occurrenceIDs, id)
				default:
					continue
				}
			}
			originals[key] = append(aliases, cite)
		}
	}

	out := make(map[Citation]AgentCitationTarget)
	lookups := []struct {
		kind  string
		query string
	}{
		{CiteFinding, `SELECT id::text, title, ref, '', '' FROM findings
			WHERE case_id = $1 AND id = ANY($2::uuid[])`},
		{CiteEntity, `SELECT id::text, display, NULL::text, kind, '' FROM entities
			WHERE case_id = $1 AND id = ANY($2::uuid[])`},
		{CiteEvidence, `SELECT id::text, original_name, NULL::text, '', '' FROM evidence
			WHERE case_id = $1 AND id = ANY($2::uuid[])`},
		{CiteOccurrence, `SELECT o.id::text, '', f.ref, '', f.id::text FROM finding_occurrences o
			JOIN findings f ON f.id = o.finding_id AND f.case_id = o.case_id
			WHERE o.case_id = $1 AND o.id = ANY($2::bigint[])`},
	}
	for _, lookup := range lookups {
		var ids any
		if lookup.kind == CiteOccurrence && len(occurrenceIDs) > 0 {
			ids = occurrenceIDs
		} else if uuid := uuidIDs[lookup.kind]; len(uuid) > 0 {
			ids = uuid
		}
		if ids == nil {
			continue
		}
		rows, err := db.Query(ctx, lookup.query, caseID, ids)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			var target AgentCitationTarget
			if err := rows.Scan(&id, &target.Display, &target.Ref, &target.EntityKind, &target.FindingID); err != nil {
				rows.Close()
				return nil, err
			}
			for _, cite := range originals[Citation{Kind: lookup.kind, ID: id}] {
				out[cite] = target
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
