package ledger

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	data "github.com/oguzhanf/fartex/deploy/containment"
	"github.com/oguzhanf/fartex/internal/auth"
	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/reach"
)

type containmentSessionKey struct{}

// ErrContainmentConflict identifies transaction conflicts without disclosing
// SQL diagnostics. No decision can be inferred from a failed transaction.
var ErrContainmentConflict = errors.New("containment_conflict")

// ErrContainmentUnavailable hides database and signer diagnostics from the API.
var ErrContainmentUnavailable = errors.New("containment_unavailable")

// ContainmentSigner must honor cancellation. A late signature is discarded.
type ContainmentSigner func(context.Context, c.Grant) ([]byte, error)

// Provisional limit on holding the case lock for signing, awaiting owner review.
const containmentSigningTimeout = 2 * time.Second

type containmentSigningError struct{ error }

func (e containmentSigningError) Unwrap() error { return e.error }

// WithContainmentSession binds the authenticated credential to this call.
// Neither the asserted operator nor a client-provided timestamp proves login.
func WithContainmentSession(ctx context.Context, token string) context.Context {
	if ctx == nil {
		return nil
	}
	if token == "" {
		return context.WithValue(ctx, containmentSessionKey{}, []byte(nil))
	}
	return context.WithValue(ctx, containmentSessionKey{}, auth.HashToken(token))
}

// The caller references independent inventory, never supplies classification,
// a mechanism, observation profile, signing material or policy facts.
type ContainmentTargetRegistration struct {
	ReceiptID        string
	Target           c.TargetRef
	Definition       c.DefinitionRef
	ExpectedRevision int64
}

type ContainmentDelegationChange struct {
	OperatorID, TargetID, Class, Right string
	Definition                         c.DefinitionRef
	ExpectedRevision                   int64
	// A zero expiry revokes an existing right at the expected revision.
	ExpiresAt time.Time
}

type containmentTx struct {
	pgx.Tx
	ctx                                           context.Context
	caseID, tenant, session, request, incarnation string
	actor                                         c.Actor
	until                                         time.Time
	input                                         c.PreviewInput
	status                                        c.WorkflowState
	policy                                        c.PolicyInput
	public                                        []byte
	retirePreview                                 bool
}

func (x *containmentTx) clock() error {
	var stamp time.Time
	err := x.QueryRow(x.ctx, "SELECT clock_timestamp()").Scan(&stamp)
	x.policy.Now = stamp.UTC()
	return err
}

func (x *containmentTx) log(action, id string) error {
	// containment_guard holds the case lock. Suppress repeated failed calls
	// before they allocate an audit ID, journal entry or SSE invalidation.
	// A real preview retirement always records its own revision and digest.
	if action == "drift" {
		var repeated bool
		if err := x.QueryRow(x.ctx, `SELECT EXISTS(SELECT FROM containment_audit
			WHERE event='drift' AND actor=$1 AND case_id=$2
			AND source_at>=date_trunc('minute',$3::timestamptz))`,
			x.actor.OperatorID, x.caseID, x.policy.Now).Scan(&repeated); err != nil || repeated {
			return err
		}
	}
	detail := map[string]string{"case_id": x.caseID, "session_id": x.session}
	if action == "preview" || action == "proposed" || action == "adopted" {
		var hash [32]byte
		var err error
		if action == "preview" {
			hash, err = x.policy.Preview.Digest()
		} else {
			hash, err = c.ProposalDigest(x.input)
		}
		if err != nil {
			return err
		}
		detail["digest"] = hex.EncodeToString(hash[:])
	}
	return writeAudit(x.ctx, x.Tx, x.policy.Now, x.actor.OperatorID, "containment."+action, "containment_request", id, detail)
}

// Read only the routing tuple before authorization. Load the full request
// again under the case lock. A stale incarnation never establishes authority.
func (db *DB) containmentTx(ctx context.Context, caseID string, actor c.Actor, capability, request string, proposal c.ProposalInput, fn func(*containmentTx) error) error {
	if ctx == nil {
		return reach.ErrContainmentDenied
	}
	token, _ := ctx.Value(containmentSessionKey{}).([]byte)
	if len(token) != sha256.Size || !ValidID(caseID) || !ValidID(actor.OperatorID) || actor.RunID != "" || actor.WorkerID != "" || actor.LeaseGeneration != 0 ||
		actor.ReauthenticatedAt.Location() != time.UTC || actor.ReauthenticatedAt.Nanosecond()%1000 != 0 || (request != "" && !ValidID(request)) {
		return reach.ErrContainmentDenied
	}
	var refused bool
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		x := &containmentTx{Tx: tx, ctx: ctx, caseID: caseID, request: request, actor: actor}
		var lockedTenant string
		if request != "" {
			if err := tx.QueryRow(ctx, "SELECT proposal FROM containment_requests WHERE case_id=$1 AND id=$2", caseID, request).Scan(&proposal); err != nil {
				return err
			}
		}
		if request != "" || proposal.Definition.Direction == c.Recover && capability == "request" {
			// Never hold the global switch while waiting on an executor's
			// tenant, operator or case. Fence the decision after those locks.
			if capability != "cancel" {
				if err := tx.QueryRow(ctx, `SELECT incarnation FROM containment_stop_state
					WHERE NOT active AND incarnation=credential_broker_incarnation()`).Scan(&x.incarnation); err != nil {
					return err
				}
				if err := tx.QueryRow(ctx, `SELECT k.tenant_id FROM containment_control k
					JOIN reach_cases rc ON rc.tenant_id=k.tenant_id WHERE rc.case_id=$1
					AND k.armed AND k.incarnation=$2 FOR SHARE OF k`, caseID, x.incarnation).Scan(&lockedTenant); err != nil {
					return err
				}
			}
		}
		args := struct {
			At         time.Time
			Age        int
			Definition c.DefinitionRef
		}{actor.ReauthenticatedAt, int(c.ReauthenticationInterval / time.Second), proposal.Definition}
		var at time.Time
		err := tx.QueryRow(ctx, `SELECT session_id::text,tenant,authenticated,valid_until FROM containment_guard($1,$2,$3,$4,$5,$6)`,
			caseID, actor.OperatorID, token, capability, proposal.Target.ID, args).Scan(&x.session, &x.tenant, &at, &x.until)
		if err != nil {
			return err
		}
		if lockedTenant != "" && x.tenant != lockedTenant {
			return reach.ErrContainmentDenied
		}
		x.actor.ReauthenticatedAt = at.UTC()
		x.until = x.until.UTC()
		binding, scoped := ctx.Value(containmentBindingKey{}).(containmentBinding)
		if scoped {
			// Serialize case membership withdrawal with this write. The
			// decision authority already holds the operator and case locks.
			if _, err = tx.Exec(ctx, `SELECT 1 FROM reach_memberships m JOIN reach_targets t
				USING(case_id,target_id,profile_id) WHERE m.case_id=$1 AND m.actor_id=$2 FOR SHARE OF m,t NOWAIT`, caseID, actor.OperatorID); err != nil {
				return err
			}
			mode := "scope"
			if capability == "admin" {
				mode = "admin"
			}
			var scope *string
			if err = tx.QueryRow(ctx, `SELECT coalesce(page->>'Scope','') FROM
				(SELECT containment_read($1,$2,$3,$4,'','',1) page) p WHERE page IS NOT NULL`,
				caseID, actor.OperatorID, token, mode).Scan(&scope); err != nil {
				return err
			}
			if scope == nil || *scope != binding.Scope {
				return reach.ErrContainmentDenied
			}
		}
		if err = x.clock(); err != nil {
			return err
		}
		if !x.policy.Now.Before(x.until) || x.policy.Now.Sub(x.actor.ReauthenticatedAt) >= c.ReauthenticationInterval {
			return reach.ErrContainmentDenied
		}
		if request != "" {
			p := &x.input
			var requesterSession string
			err = tx.QueryRow(ctx, `SELECT proposal,coalesce(run_id,id)::text,coalesce(requester_id::text,''),coalesce(session_id::text,''),
				revision,incarnation,status,coalesce(preview,'{}'),coalesce(requester_revision,0),coalesce(owner_revision,0),coalesce(stop_generation,0)
				FROM containment_requests WHERE case_id=$1 AND id=$2 AND incarnation=credential_broker_incarnation() FOR UPDATE`, caseID, request).
				Scan(&p.Proposal, &p.ProposalID, &p.RequesterID, &requesterSession, &p.Revision, &x.incarnation, &x.status,
					&x.policy.Preview, &x.policy.RequesterRevision, &x.policy.OwnerRevision, &x.policy.StopGeneration)
			if err != nil {
				return err
			}
			p.CaseID, p.TenantID, p.RequestID, p.ProposalRevision = caseID, x.tenant, request, 1
			if !reflect.DeepEqual(proposal, p.Proposal) {
				return reach.ErrContainmentDenied
			}
			if expected := binding.Expected; expected != nil {
				var digest [32]byte
				if x.status == "proposed" {
					digest, err = c.ProposalDigest(*p)
				} else {
					digest, err = x.policy.Preview.Digest()
				}
				if err != nil || expected.RequestID != request || expected.Revision != p.Revision || expected.Digest != digest {
					refused = true
					return x.log("drift", request)
				}
			}
			if capability == "request" && p.RequesterID != "" && (p.RequesterID != actor.OperatorID || requesterSession != x.session) {
				return reach.ErrContainmentDenied
			}
		}
		// Commit a bounded denial receipt but never a partially issued grant.
		// A savepoint also isolates a denial after a late signing callback.
		err = pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error { x.Tx = inner; return fn(x) })
		x.Tx = tx
		var signing containmentSigningError
		if scoped && errors.As(err, &signing) {
			return err
		}
		if errors.Is(err, reach.ErrContainmentDenied) || errors.Is(err, pgx.ErrNoRows) {
			refused = true
			// The request lock predates the savepoint. A confirmed drift and
			// its audit receipt commit together, even after issuance rolls back.
			if x.retirePreview && x.status == "awaiting_approval" {
				// Snapshot the superseded, locked preview before removing it.
				if err := x.log("preview_retired", request); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE containment_requests SET status='proposed',
					revision=revision+1,preview=NULL,requester_revision=NULL,owner_revision=NULL,
					stop_generation=NULL WHERE id=$1 AND case_id=$2`, request, caseID); err != nil {
					return err
				}
				return nil
			}
			id := request
			if id == "" {
				id = caseID
			}
			return x.log("drift", id)
		}
		if err == nil && lockedTenant != "" {
			err = tx.QueryRow(ctx, `SELECT incarnation FROM containment_stop_state
				WHERE NOT active AND incarnation=$1 FOR SHARE NOWAIT`, x.incarnation).Scan(&x.incarnation)
		}
		return err
	})
	if err == nil && !refused {
		return nil
	}
	// A recovery may retry a busy parent even outside an HTTP call.
	var sqlErr *pgconn.PgError
	if proposal.Definition.Direction == c.Recover && errors.As(err, &sqlErr) && sqlErr.Code == "55P03" {
		return ErrContainmentConflict
	}
	return containmentDecisionFailure(ctx, err)
}

// Keep the original internal decision contract. For API calls distinguish
// operational failure from denied authority without exposing diagnostics.
func containmentDecisionFailure(ctx context.Context, err error) error {
	_, scoped := ctx.Value(containmentBindingKey{}).(containmentBinding)
	var signerErr containmentSigningError
	if errors.As(err, &signerErr) {
		if scoped {
			return ErrContainmentUnavailable
		}
		return signerErr.error
	}
	if scoped && ctx.Err() != nil {
		return ErrContainmentUnavailable
	}
	var sqlErr *pgconn.PgError
	if errors.As(err, &sqlErr) {
		switch sqlErr.Code {
		case "40P01", "40001":
			return ErrContainmentConflict
		case "55P03", "23505":
			if scoped {
				return ErrContainmentConflict
			}
		case "42501", "P0002", "P6001":
			return reach.ErrContainmentDenied
		default:
			if scoped {
				return ErrContainmentUnavailable
			}
		}
		return reach.ErrContainmentDenied
	}
	if scoped && err != nil && !errors.Is(err, reach.ErrContainmentDenied) && !errors.Is(err, pgx.ErrNoRows) {
		return ErrContainmentUnavailable
	}
	return reach.ErrContainmentDenied
}

func (db *DB) RegisterContainmentTarget(ctx context.Context, caseID string, actor c.Actor, in ContainmentTargetRegistration) (c.TargetRef, error) {
	p := c.ProposalInput{Target: in.Target, Definition: in.Definition}
	err := db.containmentTx(ctx, caseID, actor, "admin", "", p, func(x *containmentTx) error {
		d, ok := c.Lookup(in.Definition)
		if !ok || !ValidID(in.ReceiptID) || in.ExpectedRevision < 0 || in.Target.Revision != in.ExpectedRevision+1 || in.Target.Kind != d.TargetKind {
			return reach.ErrContainmentDenied
		}
		i := &x.policy
		err := x.QueryRow(ctx, `SELECT scope,observed,protection,receipt FROM containment_inventory WHERE case_id=$1 AND id=$2 FOR SHARE`,
			caseID, in.ReceiptID).Scan(&i.Scope, &i.Current, &i.Inventory, &i.Receipt)
		if err != nil {
			return err
		}
		if err = x.clock(); err != nil {
			return err
		}
		i.Preview.Input = c.PreviewInput{CaseID: caseID, TenantID: x.tenant}
		if !i.Now.Before(i.Scope.CaseExpiresAt) || !i.Now.Before(i.Scope.AuthorityExpiresAt) ||
			!i.Now.Before(i.Scope.IdentityExpiresAt) || !i.Now.Before(i.Scope.CredentialExpiresAt) ||
			i.Scope.CaseID != caseID || i.Scope.TenantID != x.tenant || i.Scope.Target != in.Target || i.Current.Target != in.Target ||
			!i.Current.Identity.ValidFor(in.Definition, in.Target) ||
			i.Scope.Definition != in.Definition || !i.Scope.Verified || i.Scope.Revoked || !i.Scope.ReadAuthorized || !i.Scope.Connected ||
			i.Receipt.Definition != in.Definition || i.Receipt.Profile != d.QualificationProfile || i.Receipt.Digest == [32]byte{} ||
			!reach.EligibleContainmentAsset(*i) {
			return reach.ErrContainmentDenied
		}
		tag, err := x.Exec(ctx, `INSERT INTO containment_targets AS t(case_id,target_id,definition,revision,receipt_id,class,identity_binding,qualification,observer)
			SELECT $1,$2,$3,$4,$5,$6,i.observed->'Identity',i.receipt,i.observer FROM containment_inventory i
			WHERE i.id=$5 AND ($4::bigint=1 OR EXISTS(SELECT FROM containment_targets WHERE case_id=$1 AND target_id=$2 AND definition=$3))
			ON CONFLICT(case_id,target_id,definition) DO UPDATE SET revision=excluded.revision,receipt_id=excluded.receipt_id,class=excluded.class,
				identity_binding=excluded.identity_binding,qualification=excluded.qualification,observer=excluded.observer
			WHERE t.revision=excluded.revision-1`, caseID, in.Target.ID, in.Definition, in.Target.Revision, in.ReceiptID, i.Inventory.Class)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return reach.ErrContainmentDenied
		}
		return x.log("registered", in.ReceiptID)
	})
	if err != nil {
		return c.TargetRef{}, err
	}
	return in.Target, nil
}

func (db *DB) SetContainmentDelegation(ctx context.Context, caseID string, actor c.Actor, in ContainmentDelegationChange) error {
	p := c.ProposalInput{Target: c.TargetRef{ID: in.TargetID}, Definition: in.Definition}
	return db.containmentTx(ctx, caseID, actor, "admin", "", p, func(x *containmentTx) error {
		if !ValidID(in.OperatorID) || strings.EqualFold(in.OperatorID, actor.OperatorID) || in.ExpectedRevision < 0 ||
			(in.Right != "request" && in.Right != "approve" && in.Right != "clear") || in.ExpiresAt.Location() != time.UTC || in.ExpiresAt.Nanosecond()%1000 != 0 {
			return reach.ErrContainmentDenied
		}
		if in.ExpiresAt.IsZero() {
			// Retain the revision fence so a stale issuance cannot resurrect the right.
			err := x.QueryRow(ctx, `UPDATE containment_delegations SET expires_at=clock_timestamp(),revision=revision+1
				WHERE case_id=$1 AND target_id=$2 AND definition=$3 AND operator_id=$4 AND permission=$5
					AND class=$6 AND revision=$7 RETURNING expires_at`,
				caseID, in.TargetID, in.Definition, in.OperatorID, in.Right, in.Class, in.ExpectedRevision).Scan(&in.ExpiresAt)
			if err != nil {
				return err
			}
			return writeAudit(ctx, x.Tx, x.policy.Now, actor.OperatorID, "containment.revoked", "operator", in.OperatorID,
				map[string]any{"case_id": caseID, "target_id": in.TargetID, "definition": in.Definition, "right": in.Right, "revision": in.ExpectedRevision + 1, "expires_at": in.ExpiresAt.UTC()})
		}
		tag, err := x.Exec(ctx, `INSERT INTO containment_delegations AS d(case_id,target_id,definition,operator_id,permission,class,revision,granted_by,expires_at)
			SELECT t.case_id,t.target_id,t.definition,o.id,$5,t.class,$7::bigint+1,a.id,$9
			FROM containment_targets t JOIN containment_members m ON m.case_id=t.case_id
			JOIN operators o ON o.id=m.operator_id JOIN operators a ON a.id=$8
			WHERE t.case_id=$1 AND t.target_id=$2 AND t.definition=$3 AND o.id=$4 AND t.class=$6
				AND m.named_human AND m.human_id IS NOT NULL AND o.disabled_at IS NULL
				AND lower(btrim(o.name,E' \t\n\r\f\013')) NOT IN ('','operator',lower(btrim(a.name,E' \t\n\r\f\013')))
				AND m.expires_at>clock_timestamp() AND $9::timestamptz>clock_timestamp()
				AND ($7=0 OR EXISTS(SELECT FROM containment_delegations WHERE case_id=$1 AND target_id=$2 AND definition=$3 AND operator_id=$4 AND permission=$5))
			ON CONFLICT(case_id,target_id,definition,operator_id,permission) DO UPDATE SET class=excluded.class,
				revision=excluded.revision,granted_by=excluded.granted_by,expires_at=excluded.expires_at WHERE d.revision=$7`,
			caseID, in.TargetID, in.Definition, in.OperatorID, in.Right, in.Class, in.ExpectedRevision, actor.OperatorID, in.ExpiresAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return reach.ErrContainmentDenied
		}
		return writeAudit(ctx, x.Tx, x.policy.Now, actor.OperatorID, "containment.delegated", "operator", in.OperatorID,
			map[string]any{"case_id": caseID, "target_id": in.TargetID, "definition": in.Definition, "right": in.Right, "revision": in.ExpectedRevision + 1, "expires_at": in.ExpiresAt})
	})
}

func (db *DB) ProposeContainment(ctx context.Context, caseID string, actor c.Actor, in c.ProposalInput) (c.View, error) {
	id := NewID()
	p := c.PreviewInput{CaseID: caseID, RequestID: id, ProposalID: id, Revision: 1, ProposalRevision: 1}
	if ctx == nil || !ValidID(caseID) || in.Definition.Direction != c.Apply || json.Unmarshal(mustJSON(in), &p.Proposal) != nil {
		return c.View{}, reach.ErrContainmentDenied
	}
	slices.Sort(p.Proposal.EvidenceIDs)
	if actor.RunID != "" {
		if actor.OperatorID != "" || !actor.ReauthenticatedAt.IsZero() || !ValidID(actor.RunID) || actor.WorkerID == "" || actor.LeaseGeneration <= 0 {
			return c.View{}, reach.ErrContainmentDenied
		}
		p.ProposalID = actor.RunID
		if err := db.QueryRow(ctx, "SELECT containment_propose($1,$2,$3,$4,$5,$6)", caseID, id, actor.RunID, actor.WorkerID, actor.LeaseGeneration, p.Proposal).Scan(&p.TenantID); err != nil {
			return c.View{}, reach.ErrContainmentDenied
		}
		return c.View{State: "proposed", Preview: c.Preview{Input: p}}, nil
	}
	err := db.containmentTx(ctx, caseID, actor, "request", "", p.Proposal, func(x *containmentTx) error {
		p.TenantID, p.RequesterID = x.tenant, actor.OperatorID
		if _, err := c.ProposalDigest(p); err != nil {
			return reach.ErrContainmentDenied
		}
		tag, err := x.Exec(ctx, `INSERT INTO containment_requests(id,case_id,proposal,requester_id,session_id,status)
			SELECT $1,$2,$3,$4,$5,'proposed' FROM containment_targets t JOIN containment_inventory i ON i.id=t.receipt_id
			WHERE t.case_id=$2 AND t.target_id=$6 AND t.definition=$7 AND t.revision=$8
				AND i.observer=t.observer AND i.receipt=t.qualification AND i.observed->'Identity'=t.identity_binding
				AND i.scope->>'ReadAuthorized'='true' AND i.scope->>'Revoked'='false'
				AND i.scope->>'CaseOpen'='true' AND i.scope->>'Verified'='true' AND i.scope->>'Connected'='true'
				AND (i.scope->>'CaseExpiresAt')::timestamptz>clock_timestamp()
				AND (i.scope->>'AuthorityExpiresAt')::timestamptz>clock_timestamp()
				AND (i.scope->>'IdentityExpiresAt')::timestamptz>clock_timestamp()
				AND (i.scope->>'CredentialExpiresAt')::timestamptz>clock_timestamp()
				AND (i.protection->>'ValidUntil')::timestamptz>clock_timestamp()
				AND i.observed->'EvidenceIDs' @> ($3::jsonb->'evidence_ids')`, id, caseID, p.Proposal, actor.OperatorID, x.session, in.Target.ID, in.Definition, in.Target.Revision)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return reach.ErrContainmentDenied
		}
		x.input = p
		return x.log("proposed", id)
	})
	if err != nil {
		return c.View{}, err
	}
	return c.View{State: "proposed", Preview: c.Preview{Input: p}}, nil
}

func (db *DB) AdoptContainment(ctx context.Context, caseID string, actor c.Actor, in c.DecisionInput) (c.View, error) {
	var v c.View
	if in.Kind != c.Adopt || !ValidID(in.RequestID) {
		return v, reach.ErrContainmentDenied
	}
	err := db.containmentTx(ctx, caseID, actor, "request", in.RequestID, c.ProposalInput{}, func(x *containmentTx) error {
		p := x.input
		digest, err := c.ProposalDigest(p)
		if err != nil || digest != in.Digest || in.Revision != p.Revision || x.status != "proposed" || p.RequesterID != "" || p.Proposal.Definition.Direction != c.Apply {
			return reach.ErrContainmentDenied
		}
		_, err = x.Exec(ctx, `UPDATE containment_requests SET requester_id=$2,session_id=$3,revision=revision+1 WHERE id=$1`, in.RequestID, actor.OperatorID, x.session)
		if err != nil {
			return err
		}
		p.RequesterID = actor.OperatorID
		p.Revision++
		v = c.View{State: "proposed", Preview: c.Preview{Input: p}}
		x.input = p
		return x.log("adopted", in.RequestID)
	})
	if err != nil {
		return c.View{}, err
	}
	return v, nil
}

type containmentIdentity struct {
	operatorID, humanID, name string
}

func (a containmentIdentity) samePerson(b containmentIdentity) bool {
	return strings.EqualFold(a.operatorID, b.operatorID) || a.humanID == b.humanID ||
		strings.EqualFold(strings.TrimSpace(a.name), strings.TrimSpace(b.name))
}

func (x *containmentTx) delegation(id, session, permission string) (c.Delegation, containmentIdentity, error) {
	var at, until time.Time
	person := containmentIdentity{operatorID: id}
	p := x.input.Proposal
	d := c.Delegation{TenantID: x.tenant, CaseID: x.caseID, Class: x.policy.Inventory.Class, Permission: permission, Definition: p.Definition}
	// Disable locks an operator before invalidating its requests. Never wait
	// for that operator while holding the request lock in the opposite order.
	err := x.QueryRow(x.ctx, `SELECT o.name,m.human_id::text,s.created_at,least(d.expires_at,m.expires_at,s.expires_at,grantor.expires_at),d.revision
		FROM containment_delegations d JOIN containment_members m USING(case_id,operator_id)
		JOIN operators o ON o.id=d.operator_id JOIN operators admin ON admin.id=d.granted_by
		JOIN containment_members grantor ON grantor.case_id=d.case_id AND grantor.operator_id=admin.id
		JOIN sessions s ON s.operator_id=o.id
		WHERE d.case_id=$1 AND o.id=$2 AND s.id=$3 AND d.target_id=$4 AND d.definition=$5
			AND d.permission=$6 AND d.class=$7 AND m.named_human AND o.disabled_at IS NULL
			AND admin.disabled_at IS NULL AND grantor.administrator AND grantor.named_human
			AND grantor.expires_at>clock_timestamp() AND grantor.human_id<>m.human_id
			AND lower(btrim(o.name,E' \t\n\r\f\013')) NOT IN ('','operator',lower(btrim(admin.name,E' \t\n\r\f\013')))
			AND lower(btrim(admin.name,E' \t\n\r\f\013')) NOT IN ('','operator')
			AND NOT EXISTS (SELECT FROM containment_members peer JOIN operators po ON po.id=peer.operator_id
				WHERE peer.case_id=d.case_id AND po.id NOT IN (o.id,admin.id)
					AND lower(btrim(po.name,E' \t\n\r\f\013')) IN
						(lower(btrim(o.name,E' \t\n\r\f\013')),lower(btrim(admin.name,E' \t\n\r\f\013'))))
			AND s.revoked_at IS NULL
		FOR SHARE OF d,m,o,s,admin,grantor NOWAIT`, x.caseID, id, session, p.Target.ID, p.Definition, permission, d.Class).
		Scan(&person.name, &person.humanID, &at, &until, &d.Revision)
	if err != nil {
		return c.Delegation{}, containmentIdentity{}, err
	}
	d.Actor = c.Actor{OperatorID: id, ReauthenticatedAt: at.UTC()}
	d.ExpiresAt = until.UTC()
	d.NamedHuman, d.Member, d.IndependentGrant = true, true, true
	return d, person, nil
}

// Every decision phase reloads the independent projections under locks. Only
// after the last lock is held is database time sampled for the policy.
func (x *containmentTx) facts(approval bool) error {
	p, i := x.input.Proposal, &x.policy
	var armed bool
	var generation int64
	var requesterSession string
	var requester, approver containmentIdentity
	err := x.QueryRow(x.ctx, `SELECT i.scope,i.observed,i.protection,i.receipt,k.armed,k.generation,k.verification_key,q.session_id::text
		FROM containment_targets t JOIN containment_inventory i ON i.id=t.receipt_id AND i.case_id=t.case_id
		JOIN containment_control k ON k.tenant_id=$1 AND k.incarnation=credential_broker_incarnation()
		JOIN containment_requests q ON q.case_id=t.case_id AND q.id=$2
		WHERE t.target_id=$3 AND t.definition=$4 AND t.revision=$5 AND t.class=i.protection->>'Class'
			AND i.observer=t.observer AND i.receipt=t.qualification AND i.observed->'Identity'=t.identity_binding
		FOR SHARE OF t,i,k NOWAIT`, x.tenant, x.request, p.Target.ID, p.Definition, p.Target.Revision).
		Scan(&i.Scope, &i.Current, &i.Inventory, &i.Receipt, &armed, &generation, &x.public, &requesterSession)
	if err != nil {
		x.retirePreview = approval && errors.Is(err, pgx.ErrNoRows)
		return err
	}
	if !armed || generation != i.Scope.StopGeneration {
		x.retirePreview = approval
		return reach.ErrContainmentDenied
	}
	i.Requester, requester, err = x.delegation(x.input.RequesterID, requesterSession, "request")
	if err != nil {
		x.retirePreview = approval && errors.Is(err, pgx.ErrNoRows)
		return err
	}
	i.Phase = "preview"
	if approval {
		i.Phase = "approval"
		i.ApproverID = x.actor.OperatorID
		i.Approver, approver, err = x.delegation(i.ApproverID, x.session, "approve")
		if err != nil {
			return err
		}
		if requester.samePerson(approver) {
			return reach.ErrContainmentDenied
		}
		i.ApproverRevision = i.Approver.Revision
	}
	if p.Definition.Direction == c.Recover {
		if approval {
			i.Phase = "recovery"
		}
		var session string
		var owner containmentIdentity
		err = x.QueryRow(x.ctx, `SELECT p.applied_effect,l.clearance,l.session_id::text
			FROM containment_parents p JOIN containment_clearances l USING(case_id,operation_id)
			WHERE p.case_id=$1 AND p.operation_id=$2 FOR SHARE OF p,l`, x.caseID, p.ParentOperationID).
			Scan(&i.Parent, &i.CurrentClearance, &session)
		if err != nil {
			x.retirePreview = approval && errors.Is(err, pgx.ErrNoRows)
			return err
		}
		if !ValidID(i.CurrentClearance.OwnerID) {
			x.retirePreview = approval
			return reach.ErrContainmentDenied
		}
		i.Owner, owner, err = x.delegation(i.CurrentClearance.OwnerID, session, "clear")
		if err != nil {
			x.retirePreview = approval && errors.Is(err, pgx.ErrNoRows)
			return err
		}
		if owner.samePerson(requester) || (approval && owner.samePerson(approver)) {
			return reach.ErrContainmentDenied
		}
		if err = x.verifyRecovery(); err != nil {
			x.retirePreview = approval
			return err
		}
	}
	if !approval {
		i.RequesterRevision, i.OwnerRevision, i.StopGeneration = i.Requester.Revision, i.Owner.Revision, generation
	}
	return x.clock()
}

type containmentEvaluator func(context.Context, *reach.GoPolicy, c.PolicyInput, c.PolicyRules) error

func containmentDeadline(now, expires time.Time) bool { return now.Before(expires) }
func (x *containmentTx) evaluate(r c.PolicyRules, eval containmentEvaluator) error {
	i := x.policy
	expired := !containmentDeadline(i.Now, i.Preview.Input.ApprovalExpiresAt) || i.Inventory.ValidUntil.Before(i.Preview.Input.ApprovalExpiresAt)
	p := &reach.GoPolicy{Revision: r.Revision}
	if expired || eval(x.ctx, p, i, r) != nil {
		// Only stale preview facts can retire an otherwise valid request.
		// A caller-specific refusal or missing production trust cannot.
		if i.Phase != "preview" && x.ctx.Err() == nil {
			i.Phase, i.Approver, i.ApproverID, i.ApproverRevision = "preview", c.Delegation{}, "", 0
			x.retirePreview = expired || reach.ValidateContainmentFacts(x.ctx, p, i, r) != nil
		}
		return reach.ErrContainmentDenied
	}
	return nil
}

func (db *DB) PrepareContainment(ctx context.Context, caseID, requestID string, actor c.Actor, state c.ObservedState) (c.Preview, error) {
	return db.prepareContainment(ctx, caseID, requestID, actor, state, reach.EvaluateContainment)
}

func (db *DB) prepareContainment(ctx context.Context, caseID, requestID string, actor c.Actor, state c.ObservedState, eval containmentEvaluator) (c.Preview, error) {
	var preview c.Preview
	if !ValidID(requestID) {
		return preview, reach.ErrContainmentDenied
	}
	rules, err := reach.ParseContainmentRules(data.Policy())
	if err != nil {
		return preview, err
	}
	err = db.containmentTx(ctx, caseID, actor, "request", requestID, c.ProposalInput{}, func(x *containmentTx) error {
		if (x.status != "proposed" && x.status != "awaiting_approval") || x.input.RequesterID != actor.OperatorID {
			return reach.ErrContainmentDenied
		}
		if err := x.facts(false); err != nil {
			return err
		}
		i := &x.policy
		if !reflect.DeepEqual(i.Current, state) {
			return reach.ErrContainmentDenied
		}
		if err := x.buildContainmentPreview(rules, eval); err != nil {
			return err
		}
		preview = i.Preview
		_, err := x.Exec(ctx, `UPDATE containment_requests SET status='awaiting_approval',revision=$2,preview=$3,
			requester_revision=$4,owner_revision=$5,stop_generation=$6 WHERE id=$1`, requestID, preview.Input.Revision, preview, i.RequesterRevision, i.OwnerRevision, i.StopGeneration)
		if err != nil {
			return err
		}
		return x.log("preview", requestID)
	})
	if err != nil {
		return c.Preview{}, err
	}
	return preview, nil
}

func (x *containmentTx) buildContainmentPreview(rules c.PolicyRules, eval containmentEvaluator) error {
	i := &x.policy
	s, p := i.Scope, x.input
	p.Revision++
	p.Observed, p.CreatedAt, p.Clearance = i.Current, i.Now, i.CurrentClearance
	p.AuthorityRevision, p.CredentialRevision = s.AuthorityRevision, s.CredentialRevision
	p.CaseExpiresAt, p.AuthorityExpiresAt, p.CredentialExpiresAt, p.IdentityExpiresAt = s.CaseExpiresAt, s.AuthorityExpiresAt, s.CredentialExpiresAt, s.IdentityExpiresAt
	p.PolicyDigest, p.CatalogueDigest, p.QualificationDigest = rules.Digest, c.CatalogueDigest(), i.Receipt.Digest
	end := i.Now.Add(5 * time.Minute) // D3, independent of the provisional login interval.
	limits := []time.Time{s.CaseExpiresAt, s.AuthorityExpiresAt, s.CredentialExpiresAt, s.IdentityExpiresAt, i.Inventory.ValidUntil, i.Requester.ExpiresAt}
	if p.Proposal.Definition.Direction == c.Recover {
		limits = append(limits, i.Owner.ExpiresAt, p.Clearance.ExpiresAt)
	}
	for _, limit := range limits {
		if limit.Before(end) {
			end = limit
		}
	}
	p.ApprovalExpiresAt, p.DispatchExpiresAt = end, end
	var err error
	i.Preview, err = c.BuildPreview(p)
	if err != nil {
		return reach.ErrContainmentDenied
	}
	i.ExpectedDigest, err = i.Preview.Digest()
	if err != nil {
		return reach.ErrContainmentDenied
	}
	return x.evaluate(rules, eval)
}

func (db *DB) DecideContainment(ctx context.Context, caseID string, actor c.Actor, in c.DecisionInput, sign ContainmentSigner) (c.View, error) {
	return db.decideContainment(ctx, caseID, actor, in, sign, reach.EvaluateContainment)
}

func (db *DB) decideContainment(ctx context.Context, caseID string, actor c.Actor, in c.DecisionInput, sign ContainmentSigner, eval containmentEvaluator) (c.View, error) {
	var result c.View
	capability := "approve"
	switch in.Kind {
	case c.Cancel:
		capability = "cancel"
	case c.Approve, c.Refuse:
	default:
		return result, reach.ErrContainmentDenied
	}
	if !ValidID(in.RequestID) {
		return result, reach.ErrContainmentDenied
	}
	err := db.containmentTx(ctx, caseID, actor, capability, in.RequestID, c.ProposalInput{}, func(x *containmentTx) error {
		i, p := &x.policy, x.input
		if in.Revision != p.Revision || (x.status != "awaiting_approval" && !(in.Kind == c.Cancel && (x.status == "approved" || x.status == "proposed"))) {
			return reach.ErrContainmentDenied
		}
		var digest [32]byte
		var err error
		if x.status == "proposed" {
			digest, err = c.ProposalDigest(p)
		} else {
			v := i.Preview.Input
			if v.CaseID != caseID || v.RequestID != in.RequestID || v.Revision != in.Revision || v.RequesterID != p.RequesterID || v.ProposalID != p.ProposalID ||
				v.ProposalRevision != p.ProposalRevision || !reflect.DeepEqual(v.Proposal, p.Proposal) {
				return reach.ErrContainmentDenied
			}
			digest, err = i.Preview.Digest()
		}
		if err != nil || digest != in.Digest {
			return reach.ErrContainmentDenied
		}
		i.ExpectedDigest = digest
		var grant c.Grant
		var rules c.PolicyRules
		result = c.View{Preview: i.Preview, State: "refused"}
		if x.status == "proposed" {
			result.Preview.Input = p
		}
		switch in.Kind {
		case c.Approve:
			rules, err = reach.ParseContainmentRules(data.Policy())
			if err != nil {
				return err
			}
			grant, err = x.issue(sign, eval, rules)
			if err != nil {
				return err
			}
			result.State = "approved"
		case c.Refuse:
			if err = x.facts(true); err != nil {
				return err
			}
		case c.Cancel:
			result.State = "cancelled"
			if err = x.clock(); err != nil {
				return err
			}
		}
		// Record the actual approval session and the locked registry, including
		// the key used at issuance. A new observation may advance independently.
		targetDigest, effectDigest := containmentIntentDigests(grant.Preview, i.ExpectedDigest)
		if _, err = x.Exec(ctx, `INSERT INTO containment_decisions(request_id,kind,actor_id,at,revision,digest,session_id,authority)
			VALUES($1,$2,$3,$4,$5,$6,$7,CASE WHEN $2='approve' THEN (
				SELECT jsonb_build_object('Key',encode(k.verification_key,'hex'),'Target',to_jsonb(t),'Inventory',to_jsonb(i)-'observed',
					'GrantDigest',encode(sha256(convert_to(($8::jsonb)::text,'UTF8')),'hex'),
					'TargetDigest',$9::jsonb,'EffectDigest',$10::jsonb)
				FROM containment_requests r JOIN containment_targets t ON t.case_id=r.case_id
					AND t.target_id=r.proposal#>>'{target,id}' AND t.definition=r.proposal->'definition'
				JOIN containment_inventory i ON i.id=t.receipt_id
				JOIN containment_control k ON k.tenant_id=i.scope->>'TenantID' WHERE r.id=$1) END)`,
			in.RequestID, string(in.Kind), actor.OperatorID, i.Now, in.Revision, in.Digest[:], x.session,
			grant, targetDigest, effectDigest); err != nil {
			return err
		}
		if in.Kind == c.Approve {
			if _, err = x.Exec(ctx, `INSERT INTO containment_grants(request_id,operation_id,job_id,binding,expires_at) VALUES($1,$2,$3,$4,$5)`,
				in.RequestID, grant.OperationID, grant.JobID, grant, grant.ExpiresAt); err != nil {
				return err
			}
			if _, err = x.Exec(ctx, "INSERT INTO containment_jobs(job_id) VALUES($1)", grant.JobID); err != nil {
				return err
			}
		}
		if in.Kind == c.Cancel {
			if _, err = x.Exec(ctx, `UPDATE containment_jobs j SET status='cancelled' FROM containment_grants g
				WHERE g.request_id=$1 AND j.job_id=g.job_id AND j.status='queued'`, in.RequestID); err != nil {
				return err
			}
		}
		if _, err = x.Exec(ctx, `UPDATE containment_requests SET status=$2 WHERE id=$1`, in.RequestID, string(result.State)); err != nil {
			return err
		}
		action := "containment." + string(result.State)
		if err = x.log(string(result.State), in.RequestID); err != nil {
			return err
		}
		if err = writeCaseEvent(ctx, x.Tx, caseID, i.Now, action, map[string]string{"request_id": in.RequestID}); err != nil {
			return err
		}
		if in.Kind == c.Approve {
			if err = x.clock(); err != nil {
				return err
			}
			return x.evaluate(rules, eval)
		}
		return nil
	})
	if err != nil {
		return c.View{}, err
	}
	return result, nil
}

// Do not let a non-cooperative callback retain the transaction. It receives
// only the detached grant and a bounded context, never the transaction.
func signContainment(ctx context.Context, sign ContainmentSigner, unsigned c.Grant) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, containmentSigningTimeout)
	defer cancel()
	type result struct {
		signature []byte
		err       error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if recover() != nil {
				done <- result{err: reach.ErrContainmentDenied}
			}
		}()
		sig, err := sign(ctx, unsigned)
		done <- result{sig, err}
	}()
	select {
	case <-ctx.Done():
		return nil, containmentSigningError{reach.ErrContainmentDenied}
	case r := <-done:
		if ctx.Err() != nil {
			return nil, containmentSigningError{reach.ErrContainmentDenied}
		}
		if r.err != nil {
			return nil, containmentSigningError{r.err}
		}
		return r.signature, nil
	}
}

// The canonical digest covers tenant, exact request, direction and target.
func containmentOperationID(digest [32]byte) string {
	return c.OperationID(digest)
}

func (x *containmentTx) issue(sign ContainmentSigner, eval containmentEvaluator, rules c.PolicyRules) (c.Grant, error) {
	var empty c.Grant
	if sign == nil {
		return empty, reach.ErrContainmentDenied
	}
	if err := x.facts(true); err != nil {
		return empty, err
	}
	if err := x.evaluate(rules, eval); err != nil {
		return empty, err
	}
	i := &x.policy
	g := c.Grant{Preview: i.Preview, Approver: i.Approver.Actor, RequesterDelegationRevision: i.RequesterRevision,
		OwnerDelegationRevision:    i.OwnerRevision,
		ApproverDelegationRevision: i.ApproverRevision, OperationID: containmentOperationID(i.ExpectedDigest), JobID: NewID(),
		Incarnation: x.incarnation, StopGeneration: i.StopGeneration, ExpiresAt: i.Preview.Input.ApprovalExpiresAt}
	// Do not expose shared slice storage to the callback.
	var unsigned c.Grant
	if err := json.Unmarshal(mustJSON(g), &unsigned); err != nil {
		return empty, err
	}
	sig, err := signContainment(x.ctx, sign, unsigned)
	if err != nil {
		return empty, err
	}
	g.SignedBinding = slices.Clone(sig)
	if c.VerifyGrant(ed25519.PublicKey(x.public), g) != nil {
		return empty, reach.ErrContainmentDenied
	}
	// The callback may wait while all authority rows remain locked.
	if err = x.clock(); err != nil {
		return empty, err
	}
	if err = x.evaluate(rules, eval); err != nil {
		return empty, err
	}
	return g, nil
}
