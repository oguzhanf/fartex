package ledger

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/reach"
)

// BrokeredLedger exposes guarded execution and custody entry points. The
// custody service uses its own connection and a trusted verification key.
type BrokeredLedger struct {
	authority  *ReachLedger
	custodyKey evidence.CustodyVerificationKey
}

func NewBrokered(db *DB, policy reach.Evaluator, approvalKey []byte, custodyKey evidence.CustodyVerificationKey) *BrokeredLedger {
	custodyKey.PublicKey = bytes.Clone(custodyKey.PublicKey)
	return &BrokeredLedger{authority: NewReach(db, policy, approvalKey), custodyKey: custodyKey}
}

type brokeredGrant struct {
	Rejected          bool                          `json:"rejected"`
	CaseID            string                        `json:"case_id"`
	CollectionID      string                        `json:"collection_id"`
	JobID             string                        `json:"job_id"`
	Generation        int                           `json:"generation"`
	RequestID         string                        `json:"request_id"`
	Revision          int64                         `json:"revision"`
	Scope             reach.Scope                   `json:"scope"`
	RequesterID       string                        `json:"requester_id"`
	RunID             string                        `json:"run_id"`
	RequesterRevision int64                         `json:"requester_revision"`
	AuthorityRecord   string                        `json:"authority_record"`
	AuthorityDigest   string                        `json:"authority_digest"`
	SourceOwner       string                        `json:"source_owner"`
	ApproverID        string                        `json:"approver_id"`
	Binding           []byte                        `json:"binding"`
	Current           reach.Snapshot                `json:"current"`
	Deadline          time.Time                     `json:"deadline"`
	Usage             reach.Usage                   `json:"usage"`
	Checkpoint        *reach.Checkpoint             `json:"checkpoint"`
	CheckpointReceipt *evidence.SignedCustodyRecord `json:"checkpoint_receipt"`
	CommittedObjects  int64                         `json:"committed_objects"`
}

func (b *BrokeredLedger) verify(ctx context.Context, g brokeredGrant, e reach.Execution) error {
	p := reach.Request{
		ID: g.RequestID, Revision: g.Revision, Scope: g.Scope,
		Requester: reach.Actor{ID: g.RequesterID, RunID: g.RunID}, RequesterRevision: g.RequesterRevision,
		AuthorityRecord: g.AuthorityRecord, AuthorityDigest: g.AuthorityDigest, SourceOwner: g.SourceOwner,
	}
	grant := reach.Grant{RequestID: g.RequestID, CollectionID: e.CollectionID, JobID: e.JobID, Binding: g.Binding}
	return b.authority.verifyReachBinding(ctx, p, g.Current, g.ApproverID, grant)
}

func (b *BrokeredLedger) ClaimBrokered(ctx context.Context, worker string) (*reach.Attempt, error) {
	if !validBrokeredWorker(worker) {
		return nil, reach.ErrDenied
	}
	var attempt *reach.Attempt
	var rejection error
	err := b.authority.db.inTx(ctx, func(tx pgx.Tx) error {
		var g *brokeredGrant
		if err := tx.QueryRow(ctx, "SELECT brokered_claim($1)", worker).Scan(&g); err != nil || g == nil {
			return err
		}
		if g.Rejected {
			rejection = reach.ErrDenied
			return nil
		}
		e := reach.Execution{CollectionID: g.CollectionID, JobID: g.JobID, Worker: worker, LeaseGeneration: g.Generation}
		// Commit the failure and its audit record before reporting the denial.
		reject := func(reason error) error {
			rejection = reason
			_, err := tx.Exec(ctx, `SELECT brokered_operate($1,$2,$3,$4,$5,'reject_claim',NULL,0,0,0,0)`,
				g.CaseID, e.CollectionID, e.JobID, worker, e.LeaseGeneration)
			return err
		}
		if err := b.verify(ctx, *g, e); err != nil {
			return reject(err)
		}
		if e.LeaseGeneration > 1 {
			if g.Checkpoint == nil || g.CheckpointReceipt == nil {
				return reject(evidence.ErrCustodyVerification)
			}
			c, err := b.verifyCheckpoint(*g.Checkpoint, *g.CheckpointReceipt)
			if err != nil || c.CaseID != g.CaseID || c.TenantID != g.Scope.TenantID || c.RequestID != g.RequestID ||
				c.CollectionID != e.CollectionID || c.JobID != e.JobID || c.LeaseGeneration >= e.LeaseGeneration {
				return reject(evidence.ErrCustodyVerification)
			}
		}
		attempt = &reach.Attempt{CaseID: g.CaseID, Execution: e, Scope: g.Scope, Previous: g.Checkpoint, Usage: g.Usage, Deadline: g.Deadline,
			RequestID: g.RequestID, AuthorityRecord: g.AuthorityRecord, AuthorityDigest: g.AuthorityDigest, ApproverID: g.ApproverID,
			RequesterID: g.RequesterID, SourceOwner: g.SourceOwner, ExpectedCoverage: g.Current.Authority.ExpectedCoverage,
			HasEvidence: g.CommittedObjects > 0}
		return nil
	})
	if err != nil {
		return nil, brokeredError(err)
	}
	return attempt, brokeredError(rejection)
}

func (b *BrokeredLedger) VerifyReach(ctx context.Context, caseID string, e reach.Execution) (reach.Scope, error) {
	var scope reach.Scope
	err := b.live(ctx, caseID, e, func(_ pgx.Tx, g brokeredGrant) error {
		scope = g.Scope
		return nil
	})
	return scope, err
}

func (b *BrokeredLedger) TouchBrokered(ctx context.Context, caseID string, e reach.Execution) error {
	return b.operate(ctx, caseID, e, "touch", nil, reach.Usage{})
}

func (b *BrokeredLedger) BeginBrokeredSession(ctx context.Context, caseID string, e reach.Execution, accessUntil time.Time) error {
	return b.operate(ctx, caseID, e, "begin", &accessUntil, reach.Usage{})
}

func (b *BrokeredLedger) ReserveBrokered(ctx context.Context, caseID string, e reach.Execution, usage reach.Usage) error {
	return b.operate(ctx, caseID, e, "reserve", nil, usage)
}

func (b *BrokeredLedger) operate(ctx context.Context, caseID string, e reach.Execution, operation string, accessUntil *time.Time, usage reach.Usage) error {
	return b.live(ctx, caseID, e, func(tx pgx.Tx, _ brokeredGrant) error {
		_, err := tx.Exec(ctx, "SELECT brokered_operate($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)",
			caseID, e.CollectionID, e.JobID, e.Worker, e.LeaseGeneration, operation, accessUntil, usage.Requests, usage.Pages, usage.Objects, usage.Bytes)
		return err
	})
}

func (b *BrokeredLedger) EndBrokeredSession(ctx context.Context, caseID string, e reach.Execution) error {
	if !validBrokeredExecution(caseID, e) {
		return reach.ErrDenied
	}
	_, err := b.authority.db.Exec(ctx, "SELECT brokered_end($1,$2,$3,$4,$5)", caseID, e.CollectionID, e.JobID, e.Worker, e.LeaseGeneration)
	return brokeredError(err)
}

func (b *BrokeredLedger) CommitBrokered(ctx context.Context, caseID string, e reach.Execution, receipt evidence.SignedCustodyRecord) error {
	m, err := receipt.VerifyManifest(b.custodyKey)
	if err != nil || m.Status != "received" {
		return evidence.ErrCustodyVerification
	}
	if err := b.record(ctx, caseID, e, receipt, nil); err != nil {
		return err
	}
	if analysisDeploymentEnabled() && m.Object != nil && m.Object.Restricted == nil {
		check, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		_, _ = b.authority.db.Exec(check, `SELECT analysis_reconcile_brokered($1,$2,$3)`, caseID, e.CollectionID, m.Object.SHA256)
	}
	return nil
}

func (b *BrokeredLedger) CheckpointBrokered(ctx context.Context, caseID string, e reach.Execution, checkpoint reach.Checkpoint, receipt evidence.SignedCustodyRecord) error {
	if _, err := b.verifyCheckpoint(checkpoint, receipt); err != nil {
		return err
	}
	return b.record(ctx, caseID, e, receipt, &checkpoint)
}

func (b *BrokeredLedger) verifyCheckpoint(checkpoint reach.Checkpoint, receipt evidence.SignedCustodyRecord) (evidence.CheckpointReceipt, error) {
	c, err := receipt.VerifyCheckpoint(b.custodyKey)
	digest := sha256.Sum256([]byte(checkpoint.Cursor))
	if err != nil || c.CursorSHA256 != hex.EncodeToString(digest[:]) || len(checkpoint.Cursor) > 8192 || !reflect.DeepEqual(c.Coverage, checkpoint.Coverage) {
		return evidence.CheckpointReceipt{}, evidence.ErrCustodyVerification
	}
	return c, nil
}

func (b *BrokeredLedger) FinishBrokered(ctx context.Context, caseID string, e reach.Execution, result reach.Outcome, receipt evidence.SignedCustodyRecord) error {
	m, err := receipt.VerifyManifest(b.custodyKey)
	if err != nil || m.Status == "received" || m.Status != string(result.State) || !reflect.DeepEqual(m.Coverage, result.Coverage) {
		return evidence.ErrCustodyVerification
	}
	return b.record(ctx, caseID, e, receipt, nil)
}

func (b *BrokeredLedger) record(ctx context.Context, caseID string, e reach.Execution, receipt evidence.SignedCustodyRecord, checkpoint *reach.Checkpoint) error {
	return b.live(ctx, caseID, e, func(tx pgx.Tx, _ brokeredGrant) error {
		_, err := tx.Exec(ctx, "SELECT brokered_record($1,$2,$3,$4,$5,$6,$7,$8)",
			caseID, e.CollectionID, e.JobID, e.Worker, e.LeaseGeneration, receipt, json.RawMessage(receipt.Payload), checkpoint)
		return err
	})
}

func (b *BrokeredLedger) live(ctx context.Context, caseID string, e reach.Execution, next func(pgx.Tx, brokeredGrant) error) error {
	if !validBrokeredExecution(caseID, e) {
		return reach.ErrDenied
	}
	err := b.authority.db.inTx(ctx, func(tx pgx.Tx) error {
		var g brokeredGrant
		err := tx.QueryRow(ctx, "SELECT brokered_live($1,$2,$3,$4,$5)", caseID, e.CollectionID, e.JobID, e.Worker, e.LeaseGeneration).Scan(&g)
		if err != nil {
			return err
		}
		if err := b.verify(ctx, g, e); err != nil {
			return err
		}
		return next(tx, g)
	})
	return brokeredError(err)
}

func validBrokeredExecution(caseID string, e reach.Execution) bool {
	return ValidID(caseID) && ValidID(e.CollectionID) && ValidID(e.JobID) && e.LeaseGeneration > 0 &&
		validBrokeredWorker(e.Worker)
}

func validBrokeredWorker(worker string) bool {
	return len(worker) <= 128 && strings.TrimSpace(worker) != "" && !strings.ContainsRune(worker, 0)
}

var errBrokeredStorage = errors.New("collection ledger unavailable")

func brokeredError(err error) error {
	if err == nil || errors.Is(err, reach.ErrDenied) || errors.Is(err, evidence.ErrCustodyVerification) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var dbError *pgconn.PgError
	if errors.As(err, &dbError) && dbError.Code == "22003" {
		return reach.ErrBounds
	}
	if errors.Is(reachError(err), reach.ErrDenied) {
		return reach.ErrDenied
	}
	return errBrokeredStorage
}
