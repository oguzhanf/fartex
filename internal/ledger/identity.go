package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

type MergeInput struct {
	LeftID, RightID, Reason, IdempotencyKey string
	Expected                                GraphRevision
	Evidence                                []SupportRef
}

type MergeRecord struct {
	ID, CanonicalID, ActorID string
	Input                    MergeInput
	Revision                 GraphRevision
	ReversedAt               *GraphRevision
}

// The definer function checks both the current access scope and the review
// decision under the case lock. A retry must pass the same visibility checks.
func (db *DB) identityChange(ctx context.Context, caseID, actorID, op string, input any) (MergeRecord, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return MergeRecord{}, err
	}
	var result MergeRecord
	err = db.QueryRow(ctx, `SELECT identity_change($1,$2,$3,$4)`, caseID, actorID, op, body).Scan(&result)
	if err != nil {
		return MergeRecord{}, err
	}
	return result, nil
}

func (db *DB) RecordIdentityClaims(ctx context.Context, caseID, actorID string, claims []IdentityClaim) (GraphRevision, error) {
	if len(claims) == 0 {
		return 0, errors.New("missing identity claims")
	}
	for _, claim := range claims {
		if strings.TrimSpace(claim.Value) == "" || len(claim.Value) > 1024 {
			return 0, errors.New("invalid identity value")
		}
	}
	result, err := db.identityChange(ctx, caseID, actorID, "claims", claims)
	return result.Revision, err
}

func (db *DB) MergeEntities(ctx context.Context, caseID, actorID string, input MergeInput) (MergeRecord, error) {
	if strings.TrimSpace(input.Reason) == "" || strings.TrimSpace(input.IdempotencyKey) == "" {
		return MergeRecord{}, errors.New("missing merge reason or delivery key")
	}
	input.Evidence = distinctReferences(input.Evidence)
	return db.identityChange(ctx, caseID, actorID, "merge", input)
}

func (db *DB) ReverseEntityMerge(ctx context.Context, caseID, actorID, mergeID string, expected GraphRevision, reason string) (MergeRecord, error) {
	if strings.TrimSpace(reason) == "" {
		return MergeRecord{}, errors.New("missing reversal reason")
	}
	return db.identityChange(ctx, caseID, actorID, "reverse", struct {
		ID, Reason string
		Expected   GraphRevision
	}{mergeID, reason, expected})
}

// Rebuild from the visible links at this revision. A hidden or reversed link
// must never leave a shortcut between otherwise disconnected components.
func identityProjection(ctx context.Context, tx pgx.Tx, caseID, actorID string, rev GraphRevision) (map[string]string, error) {
	var installed bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('identity_merges') IS NOT NULL`).Scan(&installed); err != nil || !installed {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT * FROM identity_visible_merges($1,$2,$3)`, caseID, actorID, rev)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	parent := make(map[string]string)
	find := func(id string) string {
		root := id
		for parent[root] != "" && parent[root] != root {
			root = parent[root]
		}
		for id != root {
			next := parent[id]
			parent[id] = root
			id = next
		}
		return root
	}
	for rows.Next() {
		var left, right string
		if err := rows.Scan(&left, &right); err != nil {
			return nil, err
		}
		a, b := find(left), find(right)
		parent[max(a, b)] = min(a, b)
	}
	for id := range parent {
		parent[id] = find(id)
	}
	return parent, rows.Err()
}
