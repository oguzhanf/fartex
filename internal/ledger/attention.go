package ledger

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

type AttentionKind string
type AttentionItem struct {
	ID        string        `json:"id"`
	CaseID    string        `json:"caseId"`
	TargetID  string        `json:"targetId"`
	Title     string        `json:"title"`
	Kind      AttentionKind `json:"kind"`
	Urgency   int           `json:"urgency"`
	Impact    int           `json:"impact"`
	Revision  GraphRevision `json:"revision,string"`
	OpenedAt  time.Time     `json:"openedAt"`
	DueAt     *time.Time    `json:"dueAt"`
	Interrupt bool          `json:"interrupt"`
}

type AttentionPage struct {
	Items      []AttentionItem
	NextCursor string
}

// Provisional classification pending owner review. Only a request's actual
// expiry can activate an interrupt. A worker deadline is not a review deadline.
func (item *AttentionItem) classify() {
	item.ID = fmt.Sprintf("%x", sha256.Sum256([]byte(item.CaseID+"/"+string(item.Kind)+"/"+item.TargetID)))
	item.OpenedAt = item.OpenedAt.UTC()
	item.Urgency = 1
	switch item.Kind {
	case "approval":
		item.Title, item.Impact = "Review collection request", 3
		if item.Interrupt {
			item.Urgency = 2
		}
	case "contradiction":
		item.Title, item.Impact = "Review conflicting evidence", 2
	case "blocked_agent":
		item.Title, item.Impact = "Review paused investigation", 1
	}
}

type attentionCase struct {
	ID, Scope                     string
	Graph, Approver, Roster, Open bool
}

type attentionReader interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// Provisional two-second discovery cache for the global first page. Only
// candidate IDs are retained. New cases can wait one TTL, while revocations,
// decisions and evidence permissions are read afresh even on a hit.
type attentionCacheKey struct {
	db    *DB
	actor string
}

type attentionCandidates struct {
	ids   []string
	until time.Time
}

var attentionCache = struct {
	sync.Mutex
	entries map[attentionCacheKey]attentionCandidates
}{entries: make(map[attentionCacheKey]attentionCandidates)}

func (k attentionCacheKey) lookup() []string {
	attentionCache.Lock()
	defer attentionCache.Unlock()
	entry := attentionCache.entries[k]
	if time.Now().Before(entry.until) {
		return entry.ids
	}
	return nil
}

func (k attentionCacheKey) remember(cases []attentionCase) {
	if len(cases) > 4096 {
		return
	}
	ids := make([]string, len(cases))
	for i, c := range cases {
		ids[i] = c.ID
	}
	attentionCache.Lock()
	defer attentionCache.Unlock()
	now := time.Now()
	for key, entry := range attentionCache.entries {
		if !now.Before(entry.until) {
			delete(attentionCache.entries, key)
		}
	}
	if len(attentionCache.entries) < 128 {
		attentionCache.entries[k] = attentionCandidates{ids, now.Add(2 * time.Second)}
	}
}

// A collection approver need not be an investigator. Graph and roster
// visibility remain independent of the permission to review a request.
func attentionCases(ctx context.Context, tx attentionReader, actorID, caseID string, candidates []string) ([]attentionCase, error) {
	rows, err := tx.Query(ctx, `WITH members AS MATERIALIZED (
		SELECT c.id,c.status,o.approver
		FROM cases c JOIN operators o ON o.id=$1 AND o.disabled_at IS NULL
		WHERE ($3::uuid[] IS NULL OR c.id=ANY($3))
		AND CASE WHEN $2::uuid IS NOT NULL THEN c.id=$2
			ELSE c.status<>'closed' AND (graph_visible(c.id,$1,NULL)
				OR (o.approver AND EXISTS (
					SELECT FROM reach_requests q
					CROSS JOIN LATERAL reach_read_requests(c.id,$1,q.id,NULL) r
					WHERE q.case_id=c.id AND q.requester_id<>$1 AND q.expires_at>transaction_timestamp()
					AND r.can_approve AND r.state='pending'))) END
	)
	SELECT c.id::text,s.fingerprint,graph_visible(c.id,$1,NULL),
		s.registered AND c.approver, NOT s.registered AND agent_roster_access(c.id,$1),c.status<>'closed'
		FROM members c
		CROSS JOIN LATERAL reach_case_access(c.id,$1) s
		WHERE CASE WHEN s.registered THEN s.fingerprint<>'' AND (c.approver OR graph_visible(c.id,$1,NULL))
			ELSE graph_visible(c.id,$1,NULL) END ORDER BY c.id`, actorID, reachOptional(caseID), candidates)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[attentionCase])
}

func (db *DB) AttentionCaseAccess(ctx context.Context, actorID, caseID string) error {
	if !ValidID(actorID) || !ValidID(caseID) {
		return ErrNotFound
	}
	cases, err := attentionCases(ctx, db.Pool, actorID, caseID, nil)
	if err != nil {
		return err
	}
	if len(cases) == 0 {
		return ErrNotFound
	}
	return nil
}

// Use the same scoped read as ReachRequests, by request ID to avoid its
// latest-100 list cap. Never return previews, destinations or reasons.
func approvalAttention(ctx context.Context, tx attentionReader, caseID, actorID, requestID string) ([]AttentionItem, error) {
	rows, err := tx.Query(ctx, `WITH targets AS MATERIALIZED (
		SELECT encode(sha256(convert_to(authority::text,'UTF8')),'hex') digest
		FROM reach_read_targets($1,$2) WHERE can_approve)
		SELECT DISTINCT q.id::text,q.revision,q.at,q.expires_at,transaction_timestamp()
		FROM reach_requests q JOIN cases c ON c.id=q.case_id AND c.status<>'closed'
		JOIN operators o ON o.id=$2 AND o.approver AND o.disabled_at IS NULL
		CROSS JOIN LATERAL reach_read_requests($1,$2,q.id,NULL) r
		WHERE q.case_id=$1 AND ($3::uuid IS NULL OR q.id=$3)
		AND q.requester_id<>$2 AND q.expires_at>transaction_timestamp()
		AND r.can_approve AND r.state='pending' AND r.revision=q.revision
		AND (q.authority_digest IN (SELECT digest FROM targets)
			OR (q.scope#>>'{target,profile_id}'='brokered:import-native-export'
			AND reach_resolve_import($1,q.requester_id,q.scope#>>'{target,id}')=q.scope))`, caseID, actorID, reachOptional(requestID))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AttentionItem, error) {
		item := AttentionItem{CaseID: caseID, Kind: "approval"}
		var due, now time.Time
		err := row.Scan(&item.TargetID, &item.Revision, &item.OpenedAt, &due, &now)
		due = due.UTC()
		item.DueAt = &due
		item.Interrupt = due.Sub(now) <= 5*time.Minute
		return item, err
	})
}

// ReadAttentionPreview checks current eligibility again after loading the
// scoped request. Neither a previous page nor its cursor grants review access.
func (db *DB) ReadAttentionPreview(ctx context.Context, actorID, caseID, requestID string, revision GraphRevision) (AttentionItem, ReachRequestView, error) {
	if !ValidID(requestID) || revision <= 0 {
		return AttentionItem{}, ReachRequestView{}, ErrGraphQuery
	}
	row, err := db.ReachRequest(ctx, caseID, requestID, actorID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			err = ErrGraphReset
		}
		return AttentionItem{}, ReachRequestView{}, err
	}
	if !row.CanApprove || row.State != "pending" || row.Requester.ID == actorID || row.Revision != int64(revision) || row.Scope.CaseID != caseID {
		return AttentionItem{}, ReachRequestView{}, ErrGraphReset
	}
	items, err := approvalAttention(ctx, db.Pool, caseID, actorID, requestID)
	if err != nil {
		return AttentionItem{}, ReachRequestView{}, err
	}
	if len(items) != 1 || items[0].Revision != revision || items[0].TargetID != requestID || !items[0].DueAt.Equal(row.Scope.ExpiresAt) {
		return AttentionItem{}, ReachRequestView{}, ErrGraphReset
	}
	items[0].classify()
	return items[0], row, nil
}

func disputedAttention(ctx context.Context, tx pgx.Tx, caseID, actorID string) ([]AttentionItem, error) {
	// A dispute alone, or the word "contradiction" in prose, is insufficient.
	rows, err := tx.Query(ctx, `SELECT body->>'ID',revision,recorded_at
 FROM graph_read_assertions($1,$2,graph_head($1))
 WHERE body->>'Review'='disputed' AND body#>>'{Reason,RuleID}'='contradiction'
 AND btrim(body#>>'{Reason,Explanation}')<>'' AND btrim(body#>>'{Reason,Version}')<>''
 AND jsonb_array_length(NULLIF(body#>'{Reason,Premises}','null'::jsonb))>0`, caseID, actorID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AttentionItem, error) {
		item := AttentionItem{CaseID: caseID, Kind: "contradiction"}
		err := row.Scan(&item.TargetID, &item.Revision, &item.OpenedAt)
		return item, err
	})
}

func agentAttention(ctx context.Context, tx pgx.Tx, caseID, actorID string) ([]AttentionItem, error) {
	// AgentRunsPage has no decision field. Use the actor-bound roster's
	// immutable one-per-root handoff, never a status or message by itself.
	var items []AttentionItem
	var at, id any
	for {
		rows, err := tx.Query(ctx, "SELECT agent_roster_page($1,$2,NULL,$3,$4,100)", caseID, actorID, at, id)
		if err != nil {
			return nil, err
		}
		runs, err := pgx.CollectRows(rows, pgx.RowTo[AgentRosterRow])
		if err != nil {
			return nil, err
		}
		for _, run := range runs {
			h := run.Handoff
			if run.Status == "paused" && h != nil && h.NextAction == "review" && !h.BlockedAt.IsZero() {
				items = append(items, AttentionItem{CaseID: caseID, TargetID: run.ID, Kind: "blocked_agent", Revision: GraphRevision(h.BlockedAt.UnixMicro()), OpenedAt: h.BlockedAt})
			}
		}
		if len(runs) < 100 {
			return items, nil
		}
		last := runs[len(runs)-1]
		at, id = last.CreatedAt, last.ID
	}
}

func (db *DB) ReadAttention(ctx context.Context, actorID, caseID, cursor string, limit int) (AttentionPage, error) {
	if !ValidID(actorID) || caseID != "" && !ValidID(caseID) {
		return AttentionPage{}, ErrNotFound
	}
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 100 {
		return AttentionPage{}, ErrGraphQuery
	}
	var cases []attentionCase
	key := attentionCacheKey{db, actorID}
	var candidates []string
	if caseID == "" && cursor == "" {
		candidates = key.lookup()
	}
	var rankedAt time.Time
	items := []AttentionItem{}
	err := pgx.BeginTxFunc(ctx, db.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		if err := tx.QueryRow(ctx, "SELECT transaction_timestamp()").Scan(&rankedAt); err != nil {
			return err
		}
		cases, err = attentionCases(ctx, tx, actorID, caseID, candidates)
		if err != nil {
			return err
		}
		if caseID != "" && len(cases) == 0 {
			return ErrNotFound
		}
		for _, c := range cases {
			if !c.Open {
				continue
			}
			if c.Graph {
				disputes, err := disputedAttention(ctx, tx, c.ID, actorID)
				if err != nil {
					return err
				}
				items = append(items, disputes...)
			}
			if c.Approver {
				approvals, err := approvalAttention(ctx, tx, c.ID, actorID, "")
				if err != nil {
					return err
				}
				items = append(items, approvals...)
			} else if c.Roster {
				agents, err := agentAttention(ctx, tx, c.ID, actorID)
				if err != nil {
					return err
				}
				items = append(items, agents...)
			}
		}
		return nil
	})
	if err != nil {
		return AttentionPage{}, err
	}
	for i := range items {
		items[i].classify()
	}
	// Authenticate the live decision set in identity order. The first page's
	// signed clock pins ordering only. Urgency and interrupts stay current.
	slices.SortFunc(items, func(a, b AttentionItem) int { return strings.Compare(a.ID, b.ID) })
	mac := hmac.New(sha256.New, graphKey)
	enc := json.NewEncoder(mac)
	if err := enc.Encode([]any{"attention-v2", actorID, caseID, cases}); err != nil {
		return AttentionPage{}, err
	}
	for _, item := range items {
		if err := enc.Encode([]any{item.ID, item.Revision, item.OpenedAt, item.DueAt}); err != nil {
			return AttentionPage{}, err
		}
	}
	scope := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	// Reuse the graph cursor's authenticated revision slot for the rank clock.
	position := func(offset int) string {
		return graphCursor(GraphQuery{Limit: limit}, GraphProjection{Scope: scope, Revision: GraphRevision(rankedAt.UnixMicro())}, offset)
	}
	start := 0
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || len(raw) != 16+sha256.Size {
			return AttentionPage{}, ErrGraphReset
		}
		rankedAt = time.UnixMicro(int64(binary.BigEndian.Uint64(raw[:8])))
		start = int(binary.BigEndian.Uint64(raw[8:16]))
		if start <= 0 || start >= len(items) || !hmac.Equal([]byte(cursor), []byte(position(start))) {
			return AttentionPage{}, ErrGraphReset
		}
	}
	urgent := func(item AttentionItem) bool {
		return item.DueAt != nil && item.DueAt.Sub(rankedAt) <= 5*time.Minute
	}
	slices.SortFunc(items, func(a, b AttentionItem) int {
		if urgent(a) != urgent(b) {
			if urgent(a) {
				return -1
			}
			return 1
		}
		if a.Impact != b.Impact {
			return b.Impact - a.Impact
		}
		if n := a.OpenedAt.Compare(b.OpenedAt); n != 0 {
			return n
		}
		return strings.Compare(a.ID, b.ID)
	})
	end := min(start+limit, len(items))
	page := AttentionPage{Items: items[start:end]}
	if end < len(items) {
		page.NextCursor = position(end)
	}
	// The original transaction may span several cases. Recheck the complete
	// actor scope outside its snapshot before returning any ranked rows.
	current, err := attentionCases(ctx, db.Pool, actorID, caseID, candidates)
	if err != nil {
		return AttentionPage{}, err
	}
	if !slices.Equal(cases, current) {
		if caseID != "" && len(current) == 0 {
			return AttentionPage{}, ErrNotFound
		}
		return AttentionPage{}, ErrGraphReset
	}
	if err := db.recheckAttentionEvidence(ctx, actorID, items); err != nil {
		return AttentionPage{}, err
	}
	if caseID == "" && cursor == "" && candidates == nil {
		key.remember(cases)
	}
	return page, nil
}

// Case membership can survive the loss of a premise or endpoint. Check all
// disputes that contributed to the rank or cursor in one fresh statement.
func (db *DB) recheckAttentionEvidence(ctx context.Context, actor string, items []AttentionItem) error {
	var cases, ids []string
	var revisions []int64
	for _, item := range items {
		if item.Kind == "contradiction" {
			cases = append(cases, item.CaseID)
			ids = append(ids, item.TargetID)
			revisions = append(revisions, int64(item.Revision))
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var visible bool
	err := db.QueryRow(ctx, `WITH expected AS (
		SELECT * FROM unnest($1::uuid[], $2::text[], $3::bigint[]) AS x(c,id,rev)
	)
	SELECT NOT EXISTS (
		SELECT * FROM expected EXCEPT
		SELECT c,a.body->>'ID',a.revision FROM (SELECT DISTINCT c FROM expected) cases
		CROSS JOIN LATERAL graph_read_assertions(c,$4,graph_head(c)) a
	)`, cases, ids, revisions, actor).Scan(&visible)
	if err != nil {
		return err
	}
	if !visible {
		return ErrGraphReset
	}
	return nil
}
