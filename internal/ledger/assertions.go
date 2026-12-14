package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/oguzhanf/fartex/internal/analysis"
)

type Certainty string
type ReviewState string

type SupportRef struct {
	Kind, ObjectID, EvidenceID, Locator string
}

type Reasoning struct {
	RuleID, Version, Explanation string
	Premises                     []SupportRef
}

type AssertionInput struct {
	ID, SourceID, TargetID, Predicate, IdempotencyKey string
	Certainty                                         Certainty
	Review                                            ReviewState
	EventTime                                         analysis.EventTime
	Evidence                                          []SupportRef
	Reason                                            *Reasoning
	Expected                                          GraphRevision
}

type Assertion struct {
	AssertionInput
	CaseID, ActorID string
	Revision        GraphRevision
	RecordedAt      time.Time
	SupportCount    int
}

// Multiple rules and projections may cite the same original record. Keep all
// validated citations for attribution but count its immutable locator once.
func (a *Assertion) countSupport() {
	families := make(map[[2]string]struct{})
	add := func(refs []SupportRef) {
		for _, r := range refs {
			families[[2]string{r.EvidenceID, r.Locator}] = struct{}{}
		}
	}
	add(a.Evidence)
	if a.Reason != nil {
		add(a.Reason.Premises)
	}
	a.SupportCount = len(families)
}

func graphVisible(ctx context.Context, tx pgx.Tx, caseID, actorID, evidenceID string) (bool, error) {
	var visible bool
	err := tx.QueryRow(ctx, `SELECT graph_visible($1,$2,NULLIF($3,'')::uuid)`, caseID, actorID, evidenceID).Scan(&visible)
	return visible, err
}

// Retain different citation objects for audit. Identical repeat deliveries
// must not inflate support or change the idempotency comparison.
func distinctReferences(refs []SupportRef) []SupportRef {
	seen := make(map[SupportRef]bool)
	var out []SupportRef
	for _, ref := range refs {
		if !seen[ref] {
			out = append(out, ref)
			seen[ref] = true
		}
	}
	return out
}

func assertionBody(input AssertionInput) ([]byte, error) {
	if strings.TrimSpace(input.ID) == "" || strings.TrimSpace(input.IdempotencyKey) == "" ||
		strings.TrimSpace(input.Predicate) == "" {
		return nil, errors.New("missing assertion identity or predicate")
	}
	input.Evidence = distinctReferences(input.Evidence)
	if input.Reason != nil {
		reason := *input.Reason
		reason.Premises = distinctReferences(reason.Premises)
		input.Reason = &reason
		if input.Certainty != "observed" && (strings.TrimSpace(reason.RuleID) == "" ||
			strings.TrimSpace(reason.Version) == "" || strings.TrimSpace(reason.Explanation) == "") {
			return nil, errors.New("missing assertion reasoning")
		}
	}
	return json.Marshal(input)
}

// RecordAssertions serializes retry detection and optimistic corrections with
// the revision commit. A changed payload cannot reuse a prior delivery key.
func (db *DB) RecordAssertions(ctx context.Context, caseID, actorID string, inputs []AssertionInput) (GraphRevision, error) {
	if len(inputs) == 0 {
		return 0, errors.New("empty assertion batch")
	}
	var rev GraphRevision
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockCase(ctx, tx, caseID); err != nil {
			return err
		}
		allowed, err := graphVisible(ctx, tx, caseID, actorID, "")
		if err != nil {
			return err
		}
		if !allowed {
			return ErrNotFound
		}
		var pending []AssertionInput
		seen := make(map[string]string)
		for _, in := range inputs {
			body, err := assertionBody(in)
			if err != nil {
				return err
			}
			if prior, ok := seen[in.IdempotencyKey]; ok {
				if prior != string(body) {
					return errors.New("conflicting assertion delivery")
				}
				continue
			}
			seen[in.IdempotencyKey] = string(body)
			var previous GraphRevision
			if err := tx.QueryRow(ctx, `SELECT coalesce(graph_retry($1,$2,$3),0)`, caseID, actorID, body).Scan(&previous); err != nil {
				return err
			}
			if previous == 0 {
				pending = append(pending, in)
			}
			rev = max(rev, previous)
		}
		if len(pending) == 0 {
			return nil
		}
		rev, err = appendGraphRevision(ctx, tx, caseID, actorID, now(), GraphMutation{Assertions: pending})
		return err
	})
	if err != nil {
		return 0, err
	}
	return rev, nil
}

func storeAssertions(ctx context.Context, tx pgx.Tx, caseID, actorID string, _ time.Time, rev GraphRevision, inputs []AssertionInput) error {
	var batch pgx.Batch
	for _, input := range inputs {
		body, err := assertionBody(input)
		if err != nil {
			return err
		}
		batch.Queue(`SELECT graph_store_assertion($1,$2,$3,$4)`, caseID, rev, actorID, body)
	}
	return tx.SendBatch(ctx, &batch).Close()
}

func readAssertions(ctx context.Context, tx pgx.Tx, caseID, actorID string, at GraphRevision) ([]Assertion, error) {
	rows, err := tx.Query(ctx, `SELECT * FROM graph_read_assertions($1,$2,$3)`, caseID, actorID, at)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Assertion, error) {
		a := Assertion{CaseID: caseID}
		if err := row.Scan(&a.AssertionInput, &a.ActorID, &a.Revision, &a.RecordedAt); err != nil {
			return Assertion{}, err
		}
		a.RecordedAt = a.RecordedAt.UTC()
		a.countSupport()
		return a, nil
	})
}

func (db *DB) ReadAssertion(ctx context.Context, caseID, actorID, id string, at GraphRevision) (Assertion, error) {
	a := Assertion{CaseID: caseID}
	err := db.QueryRow(ctx, `SELECT * FROM graph_read_assertions($1,$2,CASE WHEN $3::bigint=0 THEN graph_head($1) ELSE $3 END)
		WHERE body->>'ID'=$4`, caseID, actorID, at, id).Scan(&a.AssertionInput, &a.ActorID, &a.Revision, &a.RecordedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Assertion{}, ErrNotFound
	}
	if err != nil {
		return Assertion{}, err
	}
	a.RecordedAt = a.RecordedAt.UTC()
	a.countSupport()
	return a, nil
}

// The legacy count is not evidence. Only retained edge sources resolve to
// exact events. Preserve gaps when a sample was lost or direction is invalid.
func legacyAssertions(ctx context.Context, tx pgx.Tx, caseID string) ([]AssertionInput, []GraphCoverage, error) {
	rows, err := tx.Query(ctx, `SELECT x.id::text,x.src_entity_id::text,x.dst_entity_id::text,x.kind,x.certainty,x.count,
		coalesce(graph_direction(x.kind,s.kind,d.kind),false) AND s.id<>d.id,
		coalesce(e.id::text,''),coalesce(r.channel||':'||r.record_id::text,'')
		FROM edges x LEFT JOIN entities s ON s.id=x.src_entity_id AND s.case_id=x.case_id
		LEFT JOIN entities d ON d.id=x.dst_entity_id AND d.case_id=x.case_id
		LEFT JOIN edge_sources r ON r.edge_id=x.id LEFT JOIN evidence e ON e.id=r.evidence_id AND e.case_id=x.case_id
		WHERE x.case_id=$1 ORDER BY x.id,e.id,r.channel,r.record_id`, caseID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var inputs []AssertionInput
	var coverage []GraphCoverage
	var current AssertionInput
	var count int64
	var directionValid bool
	flush := func() {
		if current.ID == "" {
			return
		}
		// The old aggregate retained the strongest certainty for the
		// entire edge. No individual record inherits it on a mixed edge.
		if !directionValid || current.Certainty != "observed" || count != 1 || len(current.Evidence) != 1 {
			source := "legacy"
			if len(current.Evidence) > 0 {
				source = current.ID
			}
			coverage = append(coverage, GraphCoverage{SourceID: source, State: "gap", ReasonCode: "legacy_lineage_missing", Evidence: current.Evidence})
		} else {
			inputs = append(inputs, current)
		}
	}
	for rows.Next() {
		var id, src, dst, predicate, certainty, evidence, locator string
		var valid bool
		var total int64
		if err := rows.Scan(&id, &src, &dst, &predicate, &certainty, &total, &valid, &evidence, &locator); err != nil {
			return nil, nil, err
		}
		if current.ID != "legacy:"+id {
			flush()
			count, directionValid = total, valid
			current = AssertionInput{
				ID: "legacy:" + id, IdempotencyKey: "legacy:" + id, Predicate: predicate,
				SourceID: nodeID(NodeEntity, src), TargetID: nodeID(NodeEntity, dst),
				Certainty: Certainty(certainty), Review: "unreviewed",
			}
		}
		if evidence != "" && locator != "" {
			current.Evidence = append(current.Evidence, SupportRef{Kind: "edge_source", ObjectID: id, EvidenceID: evidence, Locator: locator})
		}
	}
	flush()
	return inputs, coverage, rows.Err()
}
