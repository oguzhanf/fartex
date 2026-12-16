package ledger

import (
	"bytes"
	"context"
	"encoding/json"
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
			WHERE req.case_id=$1 AND reach_request_current(req.id) AND d.kind='approved' AND d.collection_id=$2 AND d.job_id=$3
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

// ReachTargetChoice is a delegated registry entry. The API and investigator
// project their own allowlists from it before crossing a client boundary.
type ReachTargetChoice struct {
	TenantID       string
	PolicyRevision int64
	Authority      reach.Authority
	CanRequest     bool
	CanApprove     bool
}

func (db *DB) ReachTargets(ctx context.Context, caseID string, actor reach.Actor) ([]ReachTargetChoice, error) {
	if !ValidID(caseID) || !ValidID(actor.ID) {
		return nil, reach.ErrDenied
	}
	return db.reachChoices(ctx, `SELECT * FROM reach_read_targets($1,$2)`, caseID, actor.ID)
}

func (db *DB) ReachCaseAccess(ctx context.Context, caseID, actorID string) (registered bool, fingerprint string, err error) {
	if !ValidID(caseID) || !ValidID(actorID) {
		return false, "", reach.ErrDenied
	}
	err = db.QueryRow(ctx, `SELECT * FROM reach_case_access($1,$2)`, caseID, actorID).Scan(&registered, &fingerprint)
	return registered, fingerprint, reachError(err)
}

// AgentReachLease takes the current lease snapshot once, when the run begins.
// The discovery and proposal paths both require that same lease to remain live.
func (db *DB) AgentReachLease(ctx context.Context, runID string) (reach.Actor, error) {
	if !ValidID(runID) {
		return reach.Actor{}, reach.ErrDenied
	}
	actor := reach.Actor{RunID: runID}
	err := db.QueryRow(ctx, `SELECT actor_id::text,worker,generation FROM reach_agent_lease($1,NULL,NULL,NULL)`, runID).
		Scan(&actor.ID, &actor.Worker, &actor.LeaseGeneration)
	if err != nil {
		return reach.Actor{}, reachError(err)
	}
	return actor, nil
}

func (db *DB) AgentReachChoices(ctx context.Context, actor reach.Actor) ([]ReachTargetChoice, error) {
	if !validAgentReachLease(actor) {
		return nil, reach.ErrDenied
	}
	return db.reachChoices(ctx, `SELECT * FROM reach_read_agent_targets($1,$2,$3,$4,NULL,NULL)`,
		actor.RunID, actor.ID, actor.Worker, actor.LeaseGeneration)
}

func (db *DB) AgentReachScope(ctx context.Context, actor reach.Actor, targetID, profileID string, start, end time.Time) (reach.Scope, error) {
	if !validAgentReachLease(actor) || targetID == "" || profileID == "" || len(targetID) > 64 || len(profileID) > 73 {
		return reach.Scope{}, reach.ErrDenied
	}
	choices, err := db.reachChoices(ctx, `SELECT * FROM reach_read_agent_targets($1,$2,$3,$4,$5,$6)`,
		actor.RunID, actor.ID, actor.Worker, actor.LeaseGeneration, targetID, profileID)
	if err != nil {
		return reach.Scope{}, err
	}
	if len(choices) != 1 {
		return reach.Scope{}, reach.ErrDenied
	}
	scope := choices[0].Authority.Scope
	scope.WindowStart, scope.WindowEnd = start, end
	return scope, nil
}

func validAgentReachLease(actor reach.Actor) bool {
	return ValidID(actor.ID) && ValidID(actor.RunID) && actor.Worker != "" && actor.LeaseGeneration == 1
}

func (db *DB) reachChoices(ctx context.Context, query string, args ...any) ([]ReachTargetChoice, error) {
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, reachError(err)
	}
	defer rows.Close()
	choices := []ReachTargetChoice{}
	for rows.Next() {
		var choice ReachTargetChoice
		if err := rows.Scan(&choice.TenantID, &choice.PolicyRevision, &choice.Authority, &choice.CanRequest, &choice.CanApprove); err != nil {
			return nil, reachError(err)
		}
		choices = append(choices, choice)
	}
	return choices, reachError(rows.Err())
}

type ReachRequestView struct {
	reach.Request
	State, CollectionID, JobStatus, OutcomeStatus string
	At                                            time.Time
	CanRequest, CanApprove                        bool
	Coverage                                      *ReachCoverageView
	Evidence                                      []ReachEvidenceReceipt
}

type ReachCoverageView struct {
	State       string         `json:"state"`
	WindowStart *time.Time     `json:"window_start"`
	WindowEnd   *time.Time     `json:"window_end"`
	Gaps        []ReachGapView `json:"gaps"`
}

type ReachGapView struct {
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
	Reason      string    `json:"reason"`
}

type ReachEvidenceReceipt struct {
	ID        string `json:"id"`
	SizeBytes int64  `json:"size_bytes"`
}

func (db *DB) ReachRequests(ctx context.Context, caseID, actorID string) ([]ReachRequestView, error) {
	return db.reachReadRequests(ctx, caseID, actorID, "", "")
}

func (db *DB) ReachRequest(ctx context.Context, caseID, requestID, actorID string) (ReachRequestView, error) {
	if !ValidID(requestID) {
		return ReachRequestView{}, ErrNotFound
	}
	return onlyReachRequest(db.reachReadRequests(ctx, caseID, actorID, requestID, ""))
}

func (db *DB) ReachRequestByCollection(ctx context.Context, caseID, collectionID, actorID string) (ReachRequestView, error) {
	if !ValidID(collectionID) {
		return ReachRequestView{}, ErrNotFound
	}
	return onlyReachRequest(db.reachReadRequests(ctx, caseID, actorID, "", collectionID))
}

func onlyReachRequest(views []ReachRequestView, err error) (ReachRequestView, error) {
	if err != nil {
		return ReachRequestView{}, err
	}
	if len(views) != 1 {
		return ReachRequestView{}, ErrNotFound
	}
	return views[0], nil
}

func (db *DB) reachReadRequests(ctx context.Context, caseID, actorID, requestID, collectionID string) ([]ReachRequestView, error) {
	if !ValidID(caseID) || !ValidID(actorID) {
		return nil, reach.ErrDenied
	}
	rows, err := db.Query(ctx, `SELECT id::text,revision,scope,requester_id::text,COALESCE(run_id::text,''),reason,source_owner,at,state,
		COALESCE(collection_id::text,''),job_status,outcome_status,coverage,evidence,can_request,can_approve
		FROM reach_read_requests($1,$2,$3,$4)`, caseID, actorID, reachOptional(requestID), reachOptional(collectionID))
	if err != nil {
		return nil, reachError(err)
	}
	defer rows.Close()
	views := []ReachRequestView{}
	for rows.Next() {
		var v ReachRequestView
		var coverage []byte
		if err := rows.Scan(&v.ID, &v.Revision, &v.Scope, &v.Requester.ID, &v.Requester.RunID, &v.Reason, &v.SourceOwner, &v.At, &v.State,
			&v.CollectionID, &v.JobStatus, &v.OutcomeStatus, &coverage, &v.Evidence, &v.CanRequest, &v.CanApprove); err != nil {
			return nil, reachError(err)
		}
		v.Coverage = reachCoverageView(coverage, v.Scope)
		views = append(views, v)
	}
	return views, reachError(rows.Err())
}

func reachCoverageView(raw []byte, scope reach.Scope) *ReachCoverageView {
	var coverage reach.Coverage
	if len(raw) == 0 || json.Unmarshal(raw, &coverage) != nil {
		return nil
	}
	switch coverage.State {
	case reach.CoverageUnknown, reach.CoveragePartial, reach.CoverageVerified:
	default:
		return nil
	}
	view := &ReachCoverageView{State: string(coverage.State), Gaps: []ReachGapView{}}
	if !coverage.WindowStart.Before(coverage.WindowEnd) || coverage.WindowStart.Before(scope.WindowStart) || coverage.WindowEnd.After(scope.WindowEnd) {
		return view
	}
	start, end := coverage.WindowStart.UTC(), coverage.WindowEnd.UTC()
	view.WindowStart, view.WindowEnd = &start, &end
	for _, reason := range coverage.Gaps[:min(len(coverage.Gaps), 12)] {
		switch reason {
		case reach.GapAccessDenied, reach.GapQueryFailed, reach.GapTruncated, reach.GapUnavailable, reach.GapRetention, reach.GapVerificationFailed:
			view.Gaps = append(view.Gaps, ReachGapView{WindowStart: start, WindowEnd: end, Reason: reason})
		}
	}
	return view
}

// ReachEvidenceVisible filters a page of legacy IDs for a caller that has
// already passed the case access check. Brokered custody never joins the
// legacy evidence catalogue, even if an original also exists in that store.
func (db *DB) ReachEvidenceVisible(ctx context.Context, caseID string, evidenceIDs []string) (map[string]bool, error) {
	if !ValidID(caseID) {
		return nil, reach.ErrDenied
	}
	visible := make(map[string]bool, len(evidenceIDs))
	if len(evidenceIDs) == 0 {
		return visible, nil
	}
	rows, err := db.Query(ctx, `SELECT id::text FROM reach_evidence_visible($1,$2::text[]::uuid[]) AS permitted(id)`, caseID, evidenceIDs)
	if err != nil {
		return nil, reachError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, reachError(err)
		}
		visible[id] = true
	}
	return visible, reachError(rows.Err())
}
