package ledger

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/oguzhanf/fartex/internal/reach"
)

// ReachLedger binds a ledger to its deployed evaluator and approval key.
// The key is supplied by the service and is kept in process memory.
type ReachLedger struct {
	db     *DB
	policy reach.Evaluator
	key    []byte
}

func NewReach(db *DB, policy reach.Evaluator, key []byte) *ReachLedger {
	return &ReachLedger{db: db, policy: policy, key: bytes.Clone(key)}
}

func (r *ReachLedger) RequestReach(ctx context.Context, scope reach.Scope, actor reach.Actor, reason string) (reach.Request, error) {
	if !ValidID(scope.CaseID) || !ValidID(actor.ID) ||
		(actor.RunID != "" && (!ValidID(actor.RunID) || strings.TrimSpace(actor.Worker) == "" || actor.LeaseGeneration <= 0)) ||
		(actor.RunID == "" && (actor.Worker != "" || actor.LeaseGeneration != 0)) {
		return reach.Request{}, reach.ErrDenied
	}
	request := reach.Request{ID: NewID(), Revision: 1, Scope: scope, Requester: actor, Reason: scrub(reason, 1000)}
	err := r.db.inTx(ctx, func(tx pgx.Tx) error {
		current, err := reachCurrent(ctx, tx, scope, actor, "")
		if err != nil {
			return err
		}
		if err := reach.Evaluate(ctx, r.policy, scope, current, actor.ID, ""); err != nil {
			return err
		}
		request.RequesterRevision = current.Requester.Revision
		request.AuthorityRecord = current.Authority.Record
		request.AuthorityDigest = current.AuthorityDigest
		request.SourceOwner = current.Authority.Owner
		_, err = tx.Exec(ctx, `SELECT reach_propose($1,$2,$3,$4,$5,$6,$7)`, request.ID, scope, actor.ID,
			reachOptional(actor.RunID), actor.Worker, actor.LeaseGeneration, request.Reason)
		return err
	})
	if err != nil {
		return reach.Request{}, reachError(err)
	}
	return request, nil
}

func (r *ReachLedger) ApproveReach(ctx context.Context, caseID, requestID string, revision int64, actor reach.Actor) (reach.Grant, error) {
	if !validReachDecision(caseID, requestID, revision, actor) {
		return reach.Grant{}, reach.ErrDenied
	}
	grant := reach.Grant{RequestID: requestID, CollectionID: NewID(), JobID: NewID()}
	err := r.db.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockCase(ctx, tx, caseID); err != nil {
			return err
		}
		preview, err := reachPreview(ctx, tx, caseID, requestID, revision)
		if err != nil {
			return err
		}
		current, err := reachCurrent(ctx, tx, preview.Scope, reach.Actor{ID: preview.Requester.ID}, actor.ID)
		if err != nil {
			return err
		}
		if err := r.evaluate(ctx, preview, current, actor.ID); err != nil {
			return err
		}
		binding := reachBinding(preview, current, grant)
		grant.Binding, err = binding.Sign(r.key)
		if err != nil {
			return err
		}
		grant.ExpiresAt = preview.Scope.ExpiresAt
		_, err = tx.Exec(ctx, `SELECT reach_record_decision($1,$2,$3,$4,'approved',$5,$6,$7)`,
			caseID, requestID, revision, actor.ID, grant.CollectionID, grant.JobID, grant.Binding)
		return err
	})
	if err != nil {
		return reach.Grant{}, reachError(err)
	}
	return grant, nil
}

func (r *ReachLedger) DenyReach(ctx context.Context, caseID, requestID string, revision int64, actor reach.Actor) error {
	return r.endReach(ctx, caseID, requestID, revision, actor, "denied")
}

func (r *ReachLedger) RevokeReach(ctx context.Context, caseID, requestID string, revision int64, actor reach.Actor) error {
	return r.endReach(ctx, caseID, requestID, revision, actor, "revoked")
}

func (r *ReachLedger) endReach(ctx context.Context, caseID, requestID string, revision int64, actor reach.Actor, kind string) error {
	if !validReachDecision(caseID, requestID, revision, actor) {
		return reach.ErrDenied
	}
	_, err := r.db.Exec(ctx, `SELECT reach_record_decision($1,$2,$3,$4,$5,NULL,NULL,NULL)`, caseID, requestID, revision, actor.ID, kind)
	return reachError(err)
}

// VerifyReach is the ledger-side check for later credential users. It locks
// the case, authority and live lease until verification ends. The caller must
// repeat the check at each admission or commit boundary.
func (r *ReachLedger) VerifyReach(ctx context.Context, caseID string, e reach.Execution) (reach.Scope, error) {
	if !ValidID(caseID) || !ValidID(e.JobID) || !ValidID(e.CollectionID) || strings.TrimSpace(e.Worker) == "" || e.LeaseGeneration <= 0 {
		return reach.Scope{}, reach.ErrDenied
	}
	var scope reach.Scope
	err := r.db.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockCase(ctx, tx, caseID); err != nil {
			return err
		}
		grant := reach.Grant{CollectionID: e.CollectionID, JobID: e.JobID}
		var revision int64
		var approver string
		var approverRevision int64
		var lockedAt time.Time
		err := tx.QueryRow(ctx, `
			SELECT req.id::text, req.revision, d.actor_id::text, d.approver_revision, d.binding, j.locked_at
			FROM reach_decisions d JOIN reach_requests req ON req.id=d.request_id
			JOIN jobs j ON j.id=d.job_id AND j.case_id=req.case_id
			WHERE req.case_id=$1 AND d.kind='approved' AND d.collection_id=$2 AND d.job_id=$3
				AND j.kind='reach.collect' AND j.payload=jsonb_build_object('collection_id', d.collection_id)
				AND j.status='running' AND j.locked_by=$4 AND j.attempts=$5 AND j.locked_at IS NOT NULL
				AND NOT EXISTS (SELECT 1 FROM reach_decisions stop WHERE stop.request_id=req.id AND stop.kind='revoked')
				AND EXISTS (SELECT 1 FROM case_events c WHERE c.case_id=req.case_id AND c.at=d.at AND c.type='reach.approved'
					AND c.payload=jsonb_build_object('request_id',req.id,'collection_id',d.collection_id))
				AND EXISTS (SELECT 1 FROM audit_log a WHERE a.at=d.at AND a.actor=d.actor_id::text AND a.action='reach.approved'
					AND a.object_type='reach_request' AND a.object_id=req.id::text
					AND a.detail=jsonb_build_object('request_id',req.id,'collection_id',d.collection_id))
			FOR SHARE OF j`, caseID, e.CollectionID, e.JobID, e.Worker, e.LeaseGeneration).
			Scan(&grant.RequestID, &revision, &approver, &approverRevision, &grant.Binding, &lockedAt)
		if err != nil {
			return err
		}
		preview, err := reachPreview(ctx, tx, caseID, grant.RequestID, revision)
		if err != nil {
			return err
		}
		current, err := reachCurrent(ctx, tx, preview.Scope, reach.Actor{ID: preview.Requester.ID}, approver)
		if err != nil {
			return err
		}
		if current.Approver.Revision != approverRevision {
			return reach.ErrDenied
		}
		if err := r.verifyReachBinding(ctx, preview, current, approver, grant); err != nil {
			return err
		}
		var live bool
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp() < LEAST($1::timestamptz, $2::timestamptz + make_interval(secs => $3))`,
			preview.Scope.ExpiresAt, lockedAt, JobVisibilityTimeout.Seconds()).Scan(&live); err != nil {
			return err
		}
		if !live {
			return reach.ErrDenied
		}
		scope = preview.Scope
		return nil
	})
	if err != nil {
		return reach.Scope{}, reachError(err)
	}
	return scope, nil
}

func (r *ReachLedger) verifyReachBinding(ctx context.Context, preview reach.Request, current reach.Snapshot, approver string, grant reach.Grant) error {
	if err := r.evaluate(ctx, preview, current, approver); err != nil {
		return err
	}
	return reachBinding(preview, current, grant).Verify(r.key, grant.Binding)
}

func reachCurrent(ctx context.Context, tx pgx.Tx, scope reach.Scope, requester reach.Actor, approver string) (reach.Snapshot, error) {
	var current reach.Snapshot
	err := tx.QueryRow(ctx, `SELECT reach_current($1,$2,$3,$4,$5,$6)`, scope, requester.ID,
		reachOptional(approver), reachOptional(requester.RunID), requester.Worker, requester.LeaseGeneration).Scan(&current)
	return current, err
}

func reachPreview(ctx context.Context, tx pgx.Tx, caseID, requestID string, revision int64) (reach.Request, error) {
	preview := reach.Request{ID: requestID, Revision: revision}
	err := tx.QueryRow(ctx, `SELECT requester_id::text, COALESCE(run_id::text,''), requester_revision, authority_record, authority_digest, source_owner, scope
		FROM reach_requests WHERE case_id=$1 AND id=$2 AND revision=$3`, caseID, requestID, revision).
		Scan(&preview.Requester.ID, &preview.Requester.RunID, &preview.RequesterRevision, &preview.AuthorityRecord, &preview.AuthorityDigest, &preview.SourceOwner, &preview.Scope)
	return preview, err
}

func (r *ReachLedger) evaluate(ctx context.Context, preview reach.Request, current reach.Snapshot, approver string) error {
	if preview.RequesterRevision != current.Requester.Revision || preview.AuthorityRecord != current.Authority.Record ||
		preview.SourceOwner != current.Authority.Owner || preview.AuthorityDigest != current.AuthorityDigest {
		return reach.ErrDenied
	}
	return reach.Evaluate(ctx, r.policy, preview.Scope, current, preview.Requester.ID, approver)
}

func reachBinding(preview reach.Request, current reach.Snapshot, grant reach.Grant) reach.Binding {
	return reach.Binding{
		RequestID: preview.ID, Revision: preview.Revision, Scope: preview.Scope,
		Requester: current.Requester, RequesterRunID: preview.Requester.RunID, Approver: current.Approver,
		AuthorityRecord: preview.AuthorityRecord, AuthorityDigest: preview.AuthorityDigest, SourceOwner: preview.SourceOwner,
		CollectionID: grant.CollectionID, JobID: grant.JobID,
	}
}

func reachOptional(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}

func validReachDecision(caseID, requestID string, revision int64, actor reach.Actor) bool {
	return ValidID(caseID) && ValidID(requestID) && revision > 0 &&
		ValidID(actor.ID) && actor.RunID == "" && actor.Worker == "" && actor.LeaseGeneration == 0
}

func reachError(err error) error {
	var pgErr *pgconn.PgError
	if errors.Is(err, ErrNotFound) || errors.Is(err, pgx.ErrNoRows) ||
		(errors.As(err, &pgErr) && (pgErr.Code == "42501" || pgErr.Code == "23505")) {
		return reach.ErrDenied
	}
	return err
}
