package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Case is a row of cases. Field names equal column names in JSON.
type Case struct {
	ID            string    `json:"id"`
	Ref           string    `json:"ref"`
	Title         string    `json:"title"`
	Status        string    `json:"status"`
	CreatedBy     string    `json:"created_by"`
	CreatedByName string    `json:"created_by_name"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

const caseColumns = `c.id::text, c.ref, c.title, c.status, c.created_by::text, o.name, c.created_at, c.updated_at`
const caseFrom = ` FROM cases c JOIN operators o ON o.id = c.created_by`

func scanCase(row pgx.Row) (Case, error) {
	var c Case
	err := row.Scan(&c.ID, &c.Ref, &c.Title, &c.Status, &c.CreatedBy, &c.CreatedByName, &c.CreatedAt, &c.UpdatedAt)
	c.CreatedAt, c.UpdatedAt = c.CreatedAt.UTC(), c.UpdatedAt.UTC()
	return c, err
}

// CreateCase opens a case. The ref (C-0001, C-0002, ...) comes from a sequence.
func (db *DB) CreateCase(ctx context.Context, operatorID, actor, title string) (Case, error) {
	var created Case
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var number int64
		if err := tx.QueryRow(ctx, `SELECT nextval('case_ref_seq')`).Scan(&number); err != nil {
			return err
		}
		at := now()
		id, ref := NewID(), fmt.Sprintf("C-%04d", number)
		if _, err := tx.Exec(ctx,
			`INSERT INTO cases (id, ref, title, status, created_by, created_at, updated_at) VALUES ($1, $2, $3, 'open', $4, $5, $5)`,
			id, ref, title, operatorID, at); err != nil {
			return err
		}
		var err error
		if created, err = scanCase(tx.QueryRow(ctx, `SELECT `+caseColumns+caseFrom+` WHERE c.id = $1`, id)); err != nil {
			return err
		}
		if err := writeAudit(ctx, tx, at, actor, "case.created", "case", id, map[string]any{"ref": ref}); err != nil {
			return err
		}
		if err := writeCaseEvent(ctx, tx, id, at, "case.created", map[string]any{"case_id": id, "ref": ref, "title": title}); err != nil {
			return err
		}
		_, err = appendGraphRevision(ctx, tx, id, operatorID, at, GraphMutation{})
		return err
	})
	return created, err
}

// SetCaseStatus records an actual status transition and its history atomically.
func (db *DB) SetCaseStatus(ctx context.Context, caseID, actorID, status string) error {
	if !ValidID(caseID) || !ValidID(actorID) {
		return ErrNotFound
	}
	switch status {
	case "open", "contained", "closed":
	default:
		return errors.New("unknown case status")
	}
	return db.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockCase(ctx, tx, caseID); err != nil {
			return err
		}
		visible, err := graphVisible(ctx, tx, caseID, actorID, "")
		if err != nil {
			return err
		}
		if !visible {
			return ErrNotFound
		}
		var previous string
		if err := tx.QueryRow(ctx, `SELECT status FROM cases WHERE id=$1 AND created_by=$2`, caseID, actorID).Scan(&previous); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if status == previous {
			return nil
		}
		at := now()
		if _, err := tx.Exec(ctx, `UPDATE cases SET status=$2, updated_at=$3 WHERE id=$1`, caseID, status, at); err != nil {
			return err
		}
		if err := writeAudit(ctx, tx, at, actorID, "case.status", "case", caseID, map[string]string{"from": previous, "to": status}); err != nil {
			return err
		}
		_, err = appendGraphRevision(ctx, tx, caseID, actorID, at, GraphMutation{CaseStatus: &status})
		return err
	})
}

func (db *DB) ListCases(ctx context.Context) ([]Case, error) {
	rows, err := db.Query(ctx, `SELECT `+caseColumns+caseFrom+` ORDER BY c.created_at DESC, c.ref DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cases := []Case{}
	for rows.Next() {
		c, err := scanCase(rows)
		if err != nil {
			return nil, err
		}
		cases = append(cases, c)
	}
	return cases, rows.Err()
}

func (db *DB) GetCase(ctx context.Context, id string) (Case, error) {
	c, err := scanCase(db.QueryRow(ctx, `SELECT `+caseColumns+caseFrom+` WHERE c.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Case{}, ErrNotFound
	}
	return c, err
}

// FindingEvidence links a finding to evidence.
type FindingEvidence struct {
	EvidenceID string          `json:"evidence_id"`
	Locator    json.RawMessage `json:"locator"`
}

// Finding is a row of findings. Later parts of M1 write findings; M1a reads them.
type Finding struct {
	ID           string            `json:"id"`
	CaseID       string            `json:"case_id"`
	Title        string            `json:"title"`
	Severity     *string           `json:"severity"`
	Certainty    *string           `json:"certainty"`
	Summary      string            `json:"summary"`
	OccurredAt   *time.Time        `json:"occurred_at"`
	UncertaintyS int               `json:"uncertainty_s"`
	Source       json.RawMessage   `json:"source"`
	CreatedBy    string            `json:"created_by"`
	CreatedAt    time.Time         `json:"created_at"`
	Evidence     []FindingEvidence `json:"evidence"`
}

const findingColumns = `id::text, case_id::text, title, severity, certainty, summary, occurred_at, uncertainty_s, source, created_by, created_at`

func scanFinding(row pgx.Row) (Finding, error) {
	var f Finding
	var source []byte
	err := row.Scan(&f.ID, &f.CaseID, &f.Title, &f.Severity, &f.Certainty, &f.Summary, &f.OccurredAt,
		&f.UncertaintyS, &source, &f.CreatedBy, &f.CreatedAt)
	f.Source = json.RawMessage(source)
	f.CreatedAt = f.CreatedAt.UTC()
	if f.OccurredAt != nil {
		t := f.OccurredAt.UTC()
		f.OccurredAt = &t
	}
	f.Evidence = []FindingEvidence{}
	return f, err
}

func (db *DB) loadFindingEvidence(ctx context.Context, f *Finding) error {
	rows, err := db.Query(ctx, `SELECT evidence_id::text, locator FROM finding_evidence WHERE finding_id = $1 ORDER BY evidence_id`, f.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var link FindingEvidence
		var locator []byte
		if err := rows.Scan(&link.EvidenceID, &locator); err != nil {
			return err
		}
		link.Locator = json.RawMessage(locator)
		f.Evidence = append(f.Evidence, link)
	}
	return rows.Err()
}

func (db *DB) ListFindings(ctx context.Context, caseID string) ([]Finding, error) {
	if _, err := db.GetCase(ctx, caseID); err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, `SELECT `+findingColumns+` FROM findings WHERE case_id = $1 ORDER BY created_at, id`, caseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	findings := []Finding{}
	for rows.Next() {
		f, err := scanFinding(rows)
		if err != nil {
			return nil, err
		}
		findings = append(findings, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i := range findings {
		if err := db.loadFindingEvidence(ctx, &findings[i]); err != nil {
			return nil, err
		}
	}
	return findings, nil
}

func (db *DB) GetFinding(ctx context.Context, id string) (Finding, error) {
	f, err := scanFinding(db.QueryRow(ctx, `SELECT `+findingColumns+` FROM findings WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Finding{}, ErrNotFound
	}
	if err != nil {
		return Finding{}, err
	}
	return f, db.loadFindingEvidence(ctx, &f)
}
