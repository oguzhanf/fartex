package ledger

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	c "github.com/oguzhanf/fartex/internal/containment"
)

// Cursors are intentionally short-lived. A process restart or a change of
// session, case, actor, endpoint or delegation requires restarting the list.
type ContainmentCursor string

var containmentCursorCipher = sync.OnceValue(func() cipher.AEAD {
	var key [32]byte
	rand.Read(key[:])
	block, err := aes.NewCipher(key[:])
	if err != nil {
		panic(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic(err)
	}
	return aead
})

type ContainmentChoice struct {
	Target      c.TargetRef     `json:"target"`
	Definition  c.DefinitionRef `json:"definition"`
	EvidenceIDs []string        `json:"evidence_ids"`
}

type ContainmentAuditRow struct {
	ID                                          int64
	At                                          time.Time
	Event, Actor, Role, Outcome                 string
	RequestID, OperationID, ParentOperationID   string
	Revision, TargetRevision, AuthorityRevision int64
	Digest, PolicyDigest                        string
	Reconciliation                              bool
	EvidenceIDs                                 []string
}

// The SQL entry point binds every read to the hash of the live browser
// credential. No handler supplies session time, worker or operator identity.
type containmentPage struct {
	Scope string
	Login time.Time
	Rows  json.RawMessage
}

func (db *DB) readContainment(ctx context.Context, caseID, actorID, mode, selector, position string, n int) (containmentPage, error) {
	var page *containmentPage
	if ctx == nil || !ValidID(actorID) || mode != "stop" && !ValidID(caseID) {
		return containmentPage{}, ErrNotFound
	}
	token, _ := ctx.Value(containmentSessionKey{}).([]byte)
	if len(token) != sha256.Size {
		return containmentPage{}, ErrNotFound
	}
	var id any = caseID
	if mode == "stop" {
		id = nil
	}
	if err := db.QueryRow(ctx, "SELECT containment_read($1,$2,$3,$4,$5,$6,$7)", id, actorID, token, mode, selector, position, n).Scan(&page); err != nil {
		return containmentPage{}, err
	}
	if page == nil {
		return containmentPage{}, ErrNotFound
	}
	return *page, nil
}

func (db *DB) ContainmentScope(ctx context.Context, caseID, actorID string) (string, error) {
	page, err := db.readContainment(ctx, caseID, actorID, "scope", "", "", 1)
	return page.Scope, err
}

// This preflight identifies a missing target right without revealing whether
// the target exists. The transaction still acquires the full Task 3 guard.
func (db *DB) CanProposeContainment(ctx context.Context, caseID, actorID string, in c.ProposalInput) error {
	selector := mustJSON(map[string]any{"id": in.Target.ID, "definition": in.Definition})
	_, err := db.readContainment(ctx, caseID, actorID, "proposal", string(selector), "", 1)
	return err
}

func (db *DB) ContainmentEventVisible(ctx context.Context, caseID, actorID, requestID string) bool {
	if !ValidID(requestID) {
		return false
	}
	_, err := db.readContainment(ctx, caseID, actorID, "event", requestID, "", 1)
	return err == nil
}

func (db *DB) RecordContainmentRefusal(ctx context.Context, caseID, actorID string) error {
	token, _ := ctx.Value(containmentSessionKey{}).([]byte)
	_, err := db.Exec(ctx, "SELECT containment_refusal($1,$2,$3)", caseID, actorID, token)
	return err
}

// ContainmentActor returns only a server-derived identity. Admin registration
// and the deployment switch have their own explicit membership contracts.
func (db *DB) ContainmentActor(ctx context.Context, caseID, actorID string, admin bool) (c.Actor, string, error) {
	mode := "scope"
	if admin {
		mode = "admin"
	} else if caseID == "" {
		mode = "stop"
	}
	p, err := db.readContainment(ctx, caseID, actorID, mode, "", "", 1)
	if err != nil {
		return c.Actor{}, "", err
	}
	return c.Actor{OperatorID: actorID, ReauthenticatedAt: p.Login.UTC()}, p.Scope, nil
}

type containmentBinding struct {
	Scope    string
	Expected *c.DecisionInput
}

// The write transaction repeats these checks after obtaining the case lock.
func WithContainmentAccess(ctx context.Context, scope string, expected *c.DecisionInput) context.Context {
	return context.WithValue(ctx, containmentBindingKey{}, containmentBinding{scope, expected})
}

type containmentBindingKey struct{}

type containmentItem struct {
	Key, Requester, ProposalID, Tenant, OperationID string
	Proposal                                        c.ProposalInput
	Preview                                         c.Preview
	Revision                                        int64
	State                                           c.WorkflowState
	Permissions                                     []string
	Observed                                        c.ObservedState
	CanRecover, HasObservation                      bool
	Observation                                     *observationSnapshot
}

// ContainmentRequest resolves an authorized route and the inventory state
// for PrepareContainment. The observation never goes to the browser.
func (db *DB) ContainmentRequest(ctx context.Context, caseID, requestID, actorID string) (c.ObservedState, string, []string, error) {
	if !ValidID(requestID) {
		return c.ObservedState{}, "", nil, ErrNotFound
	}
	p, err := db.readContainment(ctx, caseID, actorID, "request", requestID, "", 1)
	if err != nil {
		return c.ObservedState{}, "", nil, err
	}
	var rows []containmentItem
	if json.Unmarshal(p.Rows, &rows) != nil || len(rows) != 1 {
		return c.ObservedState{}, "", nil, ErrNotFound
	}
	item := rows[0]
	if item.CanRecover {
		item.Permissions = append(item.Permissions, "recover")
	}
	return item.Observed, item.OperationID, item.Permissions, nil
}

func (db *DB) containmentList(ctx context.Context, caseID, actorID, mode string, after *ContainmentCursor, limit int) (containmentPage, *ContainmentCursor, error) {
	if limit < 1 || limit > 100 {
		return containmentPage{}, nil, ErrContainmentConflict
	}
	var cursor struct{ Key, Scope string }
	aead := containmentCursorCipher()
	binding := mustJSON([]string{caseID, actorID, mode})
	if after != nil {
		raw, err := base64.RawURLEncoding.Strict().DecodeString(string(*after))
		if err != nil || len(raw) > 512 {
			return containmentPage{}, nil, ErrContainmentConflict
		}
		data, err := aead.Open(nil, nil, raw, binding)
		if err != nil || json.Unmarshal(data, &cursor) != nil {
			return containmentPage{}, nil, ErrContainmentConflict
		}
	}
	page, err := db.readContainment(ctx, caseID, actorID, mode, "", cursor.Key, limit+1)
	if err != nil {
		return containmentPage{}, nil, err
	}
	if after != nil && cursor.Scope != page.Scope {
		return containmentPage{}, nil, ErrContainmentConflict
	}
	var rows []json.RawMessage
	if err = json.Unmarshal(page.Rows, &rows); err != nil {
		return containmentPage{}, nil, err
	}
	if len(rows) <= limit {
		return page, nil, nil
	}
	if err = json.Unmarshal(rows[limit-1], &cursor); err != nil {
		return containmentPage{}, nil, err
	}
	cursor.Scope = page.Scope
	next := ContainmentCursor(base64.RawURLEncoding.EncodeToString(aead.Seal(nil, nil, mustJSON(cursor), binding)))
	page.Rows = mustJSON(rows[:limit])
	return page, &next, nil
}

func (db *DB) ContainmentChoices(ctx context.Context, caseID, actorID string, after *ContainmentCursor, limit int) ([]ContainmentChoice, *ContainmentCursor, error) {
	p, next, err := db.containmentList(ctx, caseID, actorID, "choices", after, limit)
	if err != nil {
		return nil, nil, err
	}
	var rows []struct {
		Target      c.TargetRef
		Definition  c.DefinitionRef
		EvidenceIDs []string
	}
	if err = json.Unmarshal(p.Rows, &rows); err != nil {
		return nil, nil, err
	}
	out := make([]ContainmentChoice, 0, len(rows))
	for _, row := range rows {
		d, ok := c.Lookup(row.Definition)
		if !ok || d.TargetKind != row.Target.Kind || row.Target.Revision <= 0 {
			continue
		}
		out = append(out, ContainmentChoice(row))
	}
	return out, next, nil
}

func (db *DB) ContainmentViews(ctx context.Context, caseID, actorID string, after *ContainmentCursor, limit int) ([]c.View, *ContainmentCursor, error) {
	p, next, err := db.containmentList(ctx, caseID, actorID, "views", after, limit)
	if err != nil {
		return nil, nil, err
	}
	var rows []containmentItem
	if err = json.Unmarshal(p.Rows, &rows); err != nil {
		return nil, nil, err
	}
	out := make([]c.View, 0, len(rows))
	verified := make([]*verifiedObservation, len(rows))
	comparisons := make([][2]json.RawMessage, len(rows))
	for index, item := range rows {
		v := c.View{Preview: item.Preview, State: item.State, CanRecover: item.CanRecover}
		if v.Preview.Input.RequestID == "" {
			v.Preview.Input = c.PreviewInput{CaseID: caseID, RequestID: item.Key, TenantID: item.Tenant, ProposalID: item.ProposalID,
				RequesterID: item.Requester, Proposal: item.Proposal, Revision: item.Revision, ProposalRevision: 1}
			if _, err = c.ProposalDigest(v.Preview.Input); err != nil {
				return nil, nil, ErrContainmentConflict
			}
		} else if _, err = v.Preview.Digest(); err != nil || v.Preview.Input.CaseID != caseID || v.Preview.Input.RequestID != item.Key || v.Preview.Input.Revision != item.Revision {
			return nil, nil, ErrContainmentConflict
		}
		if item.HasObservation {
			if proof, verifyErr := item.Observation.verify(caseID, item.OperationID); verifyErr == nil {
				verified[index] = proof
				comparisons[index] = [2]json.RawMessage{item.Observation.Raw, mustJSON(proof.report)}
			}
		}
		if item.State == "proposed" && item.Requester == "" && slices.Contains(item.Permissions, "request") {
			v.Decisions = append(v.Decisions, c.Adopt)
		}
		if item.State == "awaiting_approval" && actorID != item.Requester && slices.Contains(item.Permissions, "approve") {
			v.Decisions = append(v.Decisions, c.Approve, c.Refuse)
		}
		if (item.State == "proposed" || item.State == "awaiting_approval" || item.State == "approved") && (slices.Contains(item.Permissions, "request") || slices.Contains(item.Permissions, "approve")) {
			v.Decisions = append(v.Decisions, c.Cancel)
		}
		out = append(out, v)
	}
	// One final snapshot rechecks access and compares every typed report to
	// its original JSONB. Sample database time after signature verification.
	token, _ := ctx.Value(containmentSessionKey{}).([]byte)
	var current *string
	var now time.Time
	var exact []bool
	if err := db.QueryRow(ctx, `SELECT containment_read($1,$2,$3,'scope','','',1)->>'Scope',clock_timestamp(),
		ARRAY(SELECT (pair->0)=(pair->1) FROM jsonb_array_elements($4::jsonb) WITH ORDINALITY AS pairs(pair,ord) ORDER BY ord)`,
		caseID, actorID, token, comparisons).Scan(&current, &now, &exact); err != nil {
		return nil, nil, err
	}
	if current == nil || *current != p.Scope || len(exact) != len(rows) {
		return nil, nil, ErrNotFound
	}
	for index, item := range rows {
		if !item.HasObservation {
			continue
		}
		v := &out[index]
		if proof := verified[index]; proof != nil && exact[index] {
			if verdict, err := proof.current(now); err == nil {
				v.Verdict, v.State = verdict, verdict.State
				continue
			}
		}
		v.Verdict = c.Verdict{State: "unknown", Gaps: []string{"observation_unavailable"}}
		v.State, v.CanRecover = v.Verdict.State, false
	}
	return out, next, nil
}

func (db *DB) ContainmentHistory(ctx context.Context, caseID, operationID, actorID string) ([]ContainmentAuditRow, error) {
	if !ValidID(operationID) && len(operationID) != 64 {
		return nil, ErrNotFound
	}
	p, err := db.readContainment(ctx, caseID, actorID, "history", operationID, "", 1)
	if err != nil {
		return nil, err
	}
	var rows []ContainmentAuditRow
	if err = json.Unmarshal(p.Rows, &rows); err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].At = rows[i].At.UTC()
		if rows[i].RequestID == "" {
			return nil, errors.New("missing request binding")
		}
	}
	return rows, nil
}
