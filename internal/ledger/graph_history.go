package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// GraphRevision is ordered within one case. Zero selects the committed head.
type GraphRevision int64

type GraphCoverage struct {
	SourceID, State, ReasonCode string
	Evidence                    []SupportRef
	Detail                      json.RawMessage `json:",omitempty"`
}

// GraphReceipt preserves the detector's physical source and pin independently
// of the compatibility finding, which can be shared by multiple engines.
type GraphReceipt struct {
	FindingID, RuleID, RuleVersion, RuleDigest, Engine, JobID, RunID string
	Source                                                           SupportRef
}

type GraphMutation struct {
	Nodes                             []GraphNode
	Assertions                        []AssertionInput
	RemoveNodeIDs, RemoveAssertionIDs []string
	CaseStatus                        *string
	Coverage                          []GraphCoverage
}

// GraphSnapshot has no heartbeat or progress fields. Reconstructed identifies
// cases whose history begins at upgrade, including on subsequent reads.
type GraphSnapshot struct {
	CaseID        string
	Revision      GraphRevision
	RecordedAt    time.Time
	Reconstructed bool
	CaseStatus    string
	Nodes         []GraphNode
	Edges         []GraphEdge
	Coverage      []GraphCoverage
	Receipts      []GraphReceipt
	Assertions    []Assertion
}

func graphHead(ctx context.Context, tx pgx.Tx, caseID string) (GraphRevision, error) {
	var head GraphRevision
	err := tx.QueryRow(ctx, `SELECT graph_head($1)`, caseID).Scan(&head)
	return head, err
}

// checkpointGraphs runs inside the migration transaction. Lock before reading
// legacy lineage so both sides of the reconstruction see the same case.
func checkpointGraphs(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT id::text FROM cases ORDER BY id FOR UPDATE`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		inputs, coverage, err := legacyAssertions(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := appendGraphRevision(ctx, tx, id, "migration", now(), GraphMutation{Assertions: inputs, Coverage: coverage}); err != nil {
			return err
		}
	}
	return nil
}

func appendGraphRevision(ctx context.Context, tx pgx.Tx, caseID, actorID string, at time.Time, change GraphMutation) (GraphRevision, error) {
	// Migration fixtures exercise writers against earlier schema versions.
	var installed bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('graph_revisions') IS NOT NULL`).Scan(&installed); err != nil || !installed {
		return 0, err
	}
	if err := lockCase(ctx, tx, caseID); err != nil {
		return 0, err
	}
	for i := range change.Nodes {
		n := &change.Nodes[i]
		n.Progress, n.Connected = nil, nil
		if n.Kind == NodeEndpoint {
			n.LastSeen = nil
		}
	}
	// Only the assertion store holds raw citations. Capture their presence to
	// allocate a revision even when there were no durable source changes.
	inputs := change.Assertions
	change.Assertions = nil
	body, err := json.Marshal(struct {
		GraphMutation
		HasAssertions bool
	}{change, len(inputs) != 0})
	if err != nil {
		return 0, err
	}
	var rev GraphRevision
	if err := tx.QueryRow(ctx, `SELECT graph_capture($1,$2,$3,$4)`, caseID, actorID, at, body).Scan(&rev); err != nil {
		return 0, err
	}
	if len(inputs) != 0 {
		if err := storeAssertions(ctx, tx, caseID, actorID, at, rev, inputs); err != nil {
			return 0, err
		}
	}
	return rev, nil
}

// GraphAt reads the checkpoint, deltas and assertions under one access snapshot.
// graph_history applies current evidence grants before returning any item.
func (db *DB) GraphAt(ctx context.Context, caseID, actorID string, at GraphRevision) (GraphSnapshot, error) {
	var snapshot GraphSnapshot
	err := pgx.BeginTxFunc(ctx, db.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return loadGraphAt(ctx, tx, caseID, actorID, at, &snapshot)
	})
	if err != nil {
		return GraphSnapshot{}, err
	}
	return snapshot, nil
}

func loadGraphAt(ctx context.Context, tx pgx.Tx, caseID, actorID string, at GraphRevision, snapshot *GraphSnapshot) error {
	var body []byte
	err := tx.QueryRow(ctx, `SELECT * FROM graph_history($1,$2,$3)`, caseID, actorID, at).
		Scan(&snapshot.Revision, &snapshot.RecordedAt, &snapshot.Reconstructed, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, snapshot); err != nil {
		return err
	}
	snapshot.RecordedAt = snapshot.RecordedAt.UTC()
	snapshot.CaseID = caseID
	snapshot.Assertions, err = readAssertions(ctx, tx, caseID, actorID, snapshot.Revision)
	if err != nil {
		return err
	}
	aliases, err := identityProjection(ctx, tx, caseID, actorID, snapshot.Revision)
	if err != nil {
		return err
	}
	snapshot.projectEdges(aliases)
	return nil
}
