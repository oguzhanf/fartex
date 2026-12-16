package api

import (
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// Keep the HTTP projection independent of worker leases and provider records.
type rosterItem struct {
	ID            string           `json:"id"`
	CaseID        string           `json:"case_id"`
	RootID        string           `json:"root_id"`
	ParentID      string           `json:"parent_id"`
	PredecessorID string           `json:"predecessor_id"`
	Role          string           `json:"role"`
	Objective     string           `json:"objective"`
	Status        string           `json:"status"`
	Why           string           `json:"why"`
	Found         string           `json:"found"`
	Provider      string           `json:"provider"`
	Model         string           `json:"model"`
	Qualification string           `json:"qualification"`
	Revision      string           `json:"revision"`
	CreatedAt     time.Time        `json:"created_at"`
	Deadline      time.Time        `json:"deadline"`
	TokensIn      int64            `json:"tokens_in"`
	TokensOut     int64            `json:"tokens_out"`
	Attempts      int64            `json:"attempts"`
	Handoff       *rosterHandoff   `json:"handoff"`
	Citations     []map[string]any `json:"citations"`
}

type rosterHandoff struct {
	Reason        string    `json:"reason"`
	NextAction    string    `json:"next_action"`
	BlockedAt     time.Time `json:"blocked_at"`
	RetryEligible bool      `json:"retry_eligible"`
}

func (s *Server) listAgentRoster(w http.ResponseWriter, r *http.Request) {
	caseID, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	after, ok := investigationCasePageKey(r, caseID, "agent-roster")
	if !ok {
		badRequest(w, cursorMessage)
		return
	}
	ctx := r.Context()
	actor := sessionFrom(ctx).Operator.ID
	rows, more, err := s.backend.Ledger.AgentRosterPageForActor(ctx, caseID, actor, after, investigationsPageSize)
	if err != nil {
		writeRosterError(w, err)
		return
	}
	// Only the current actor's authorized, resolved evidence IDs make it out
	// of the ledger. Reuse the case-scoped label lookup for the whole page.
	notes := make([]ledger.AgentNote, len(rows))
	for i, row := range rows {
		notes[i].Citations = row.Citations
	}
	targets, err := s.backend.Ledger.AgentCitationTargets(ctx, caseID, notes)
	if err != nil {
		writeRosterError(w, err)
		return
	}
	page := investigationPage[rosterItem]{Items: make([]rosterItem, len(rows))}
	for i, row := range rows {
		item := rosterItem{
			ID: row.ID, CaseID: row.CaseID, RootID: row.RootID, ParentID: row.ParentID, PredecessorID: row.PredecessorID,
			Role: showText(row.Role), Objective: showText(row.Objective), Status: showText(row.Status),
			Why: showText(row.Why), Found: showText(row.Found), Provider: showText(row.Provider), Model: showText(row.Model),
			Qualification: showText(row.Qualification), Revision: row.Revision, CreatedAt: row.CreatedAt, Deadline: row.Deadline,
			TokensIn: row.TokensIn, TokensOut: row.TokensOut, Attempts: row.Attempts, Citations: []map[string]any{},
		}
		if h := row.Handoff; h != nil {
			item.Handoff = &rosterHandoff{Reason: showText(string(h.Reason)), NextAction: showText(string(h.NextAction)),
				BlockedAt: h.BlockedAt, RetryEligible: h.RetryEligible}
		}
		for _, cite := range notes[i].Citations {
			if target, found := targets[cite]; found && cite.Kind == ledger.CiteEvidence {
				item.Citations = append(item.Citations, investigationCitation(cite, target, true))
			}
		}
		page.Items[i] = item
	}
	if more {
		last := rows[len(rows)-1]
		cursor := encodeCursor(caseID, "agent-roster", formatTime(last.CreatedAt), last.ID)
		page.NextCursor = &cursor
	}
	writeJSON(w, http.StatusOK, page)
}

type rosterStop struct {
	CaseID string `json:"case_id"`
}

// A scoped worker has no public step payload. Keep the investigation response
// shape while returning only its display metadata.
func (s *Server) rosterInvestigation(w http.ResponseWriter, r *http.Request, id string, stop bool) {
	ctx := r.Context()
	actor := sessionFrom(ctx).Operator.ID
	row, err := s.backend.Ledger.AgentRosterRun(ctx, id, actor)
	if err != nil {
		writeRosterError(w, err)
		return
	}
	if stop {
		var cmd rosterStop
		if r.URL.RawQuery != "" || !briefBody(w, r, &cmd) {
			badRequest(w, "Supply the case ID for the selected agent.")
			return
		}
		if cmd.CaseID != row.CaseID {
			writeNotFound(w, "investigation")
			return
		}
		if err := s.backend.Ledger.StopAgentBranch(ctx, row.CaseID, id, actor); err != nil {
			writeRosterError(w, err)
			return
		}
		row, err = s.backend.Ledger.AgentRosterRun(ctx, id, actor)
		if err != nil {
			writeRosterError(w, err)
			return
		}
	}
	run := ledger.AgentRun{ID: row.ID, CaseID: row.CaseID, Role: row.Role, Status: row.Status,
		CreatedAt: row.CreatedAt, TokensIn: row.TokensIn, TokensOut: row.TokensOut, Turns: int(row.Attempts)}
	if row.Provider != "" && row.Model != "" {
		run.ModelFamily, run.ModelID = &row.Provider, &row.Model
	}
	if stop {
		writeJSON(w, http.StatusOK, investigationRunOf(run))
		return
	}
	writeJSON(w, http.StatusOK, investigationDetail{Run: investigationRunOf(run),
		Steps: investigationPage[investigationStep]{Items: []investigationStep{}}, Notes: []investigationNote{}})
}

var rosterRevision = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (s *Server) redirectInvestigation(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "investigation")
	if !ok || !s.ledgerReady(w) {
		return
	}
	var cmd struct {
		CaseID           string   `json:"case_id"`
		PlaybookStep     string   `json:"playbook_step"`
		ExpectedRevision string   `json:"expected_revision"`
		Sources          []string `json:"sources,omitempty"`
		Entities         []string `json:"entities,omitempty"`
		Tools            []string `json:"tools,omitempty"`
	}
	if r.URL.RawQuery != "" || !briefBody(w, r, &cmd) || !ledger.ValidID(cmd.CaseID) || !rosterRevision.MatchString(cmd.ExpectedRevision) {
		badRequest(w, "Supply a case, playbook step and current agent revision.")
		return
	}
	actor := sessionFrom(r.Context()).Operator.ID
	run, err := s.backend.Ledger.RedirectAgentRun(r.Context(), cmd.CaseID, id, actor, ledger.AgentRedirect{
		PlaybookStep: cmd.PlaybookStep, ExpectedRevision: cmd.ExpectedRevision,
		Sources: cmd.Sources, Entities: cmd.Entities, Tools: cmd.Tools,
	})
	if err != nil {
		writeRosterError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, investigationRunOf(run))
}

func writeRosterError(w http.ResponseWriter, err error) {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "42501", "P0002":
			writeNotFound(w, "investigation")
			return
		case "22023":
			badRequest(w, "Check the agent's playbook step and scope.")
			return
		case "P0001":
			writeError(w, http.StatusConflict, "agent_unavailable", "Refresh the roster before trying again.")
			return
		}
	}
	switch {
	case errors.Is(err, ledger.ErrAgentRevision):
		writeError(w, http.StatusConflict, "stale_revision", "This agent changed. Refresh the roster and review it again.")
	case errors.Is(err, pgx.ErrNoRows):
		writeNotFound(w, "investigation")
	case errors.Is(err, ledger.ErrBadCursor):
		badRequest(w, cursorMessage)
	default:
		writeLedgerError(w, err, "investigation")
	}
}
