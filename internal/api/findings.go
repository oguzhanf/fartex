package api

import (
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/detect/normalize"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/safetext"
)

// Page sizes. They are variables so that a test can make a page small.
// occurrencesPerPage is the size of a page of occurrences everywhere: the first
// page that a finding's detail holds and every page of /occurrences are the same
// size and use the same cursor, so the cursor of the detail continues in the list.
var (
	findingsPageSize   = 200
	occurrencesPerPage = 50
	timelinePageSize   = 200
)

const maxQueryTextBytes = 100

var severities = map[string]bool{"info": true, "low": true, "medium": true, "high": true, "critical": true}

func badRequest(w http.ResponseWriter, message string) {
	writeError(w, http.StatusBadRequest, "bad_request", message)
}

// A cursor is opaque to the client. It holds the key of the last row that was sent.
func encodeCursor(parts ...string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strings.Join(parts, "|")))
}

func decodeCursor(text string, parts int) ([]string, bool) {
	if text == "" || len(text) > 200 {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil {
		return nil, false
	}
	fields := strings.Split(string(raw), "|")
	if len(fields) != parts {
		return nil, false
	}
	return fields, true
}

const cursorMessage = "The cursor is not valid. Start again without it."

func formatTime(t time.Time) string { return strconv.FormatInt(t.UnixMicro(), 10) }

func parseMicro(text string) (time.Time, bool) {
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.UnixMicro(n).UTC(), true
}

const maxDisplayText = 4096

// showText preserves the legacy string shape with bounded, visible escapes.
func showText(s string) string { return safetext.Show(s, maxDisplayText) }

func showTextPtr(s *string) *string {
	if s == nil {
		return nil
	}
	v := showText(*s)
	return &v
}

// cleanFields keeps what a reader may see of an event: the allow-listed fields,
// as text, each cut and escaped. Whatever else a row holds stays in the ledger.
func cleanFields(fields map[string]any) map[string]any {
	out := make(map[string]any, min(len(fields), len(normalize.AllowedFields)))
	for _, name := range normalize.AllowedFields {
		if text, ok := fields[name].(string); ok {
			out[name] = safetext.Show(text, normalize.MaxFieldBytes)
		}
	}
	return out
}

// showOccurrence makes one occurrence safe to show.
func showOccurrence(o *ledger.Occurrence) {
	o.Fields = cleanFields(o.Fields)
	o.Channel = showText(o.Channel)
	o.TimeAsClaimed = showTextPtr(o.TimeAsClaimed)
}

// showFinding makes the text of a finding safe to show.
func showFinding(v *ledger.FindingView) {
	v.Title = showText(v.Title)
	v.Summary = showText(v.Summary)
	if v.Host != nil {
		v.Host.Display = showText(v.Host.Display)
	}
}

// A search needs at least two characters: one character matches nearly everything.
const minQueryRunes = 2

func (s *Server) listFindings(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	query := r.URL.Query()
	q := ledger.FindingsQuery{Limit: findingsPageSize}
	if severity := query.Get("severity"); severity != "" {
		if !severities[severity] {
			badRequest(w, "The severity must be one of info, low, medium, high or critical.")
			return
		}
		q.Severity = severity
	}
	if text := query.Get("q"); text != "" {
		if len(text) > maxQueryTextBytes || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			badRequest(w, "The search text is too long or not valid text. Use at most 100 bytes.")
			return
		}
		if utf8.RuneCountInString(text) < minQueryRunes {
			badRequest(w, "Type at least 2 characters to search.")
			return
		}
		q.Text = text
	}
	if cursor := query.Get("cursor"); cursor != "" {
		parts, ok := decodeCursor(cursor, 3)
		at, okTime := time.Time{}, false
		if ok {
			at, okTime = parseMicro(parts[1])
		}
		// A cursor belongs to the case that made it.
		if !ok || parts[0] != id || !okTime || !ledger.ValidID(parts[2]) {
			badRequest(w, cursorMessage)
			return
		}
		q.After = &ledger.PageKey{At: at, ID: parts[2]}
	}
	findings, next, capped, err := s.backend.Ledger.FindingsSearch(r.Context(), id, q)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	for i := range findings {
		showFinding(&findings[i])
	}
	var cursor *string
	if next != nil {
		c := encodeCursor(id, formatTime(next.At), next.ID)
		cursor = &c
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": findings, "next_cursor": cursor, "search_capped": capped})
}

type occurrencePage struct {
	Items      []occurrenceView `json:"items"`
	NextCursor *string          `json:"next_cursor"`
}

type occurrenceView struct {
	ledger.Occurrence
	DisplayFields map[string]safetext.Text `json:"display_fields,omitempty"`
}

func occurrencePageOf(findingID string, items []ledger.Occurrence, more bool) occurrencePage {
	page := occurrencePage{Items: make([]occurrenceView, len(items))}
	for i, item := range items {
		rawFields := item.Fields
		showOccurrence(&item)
		view := occurrenceView{Occurrence: item}
		for name, legacy := range item.Fields {
			raw := rawFields[name].(string)
			if legacy == raw {
				continue
			}
			text, _ := safetext.Project(raw, maxDisplayText, normalize.MaxFieldBytes)
			if view.DisplayFields == nil {
				view.DisplayFields = make(map[string]safetext.Text)
			}
			view.DisplayFields[name] = text
		}
		page.Items[i] = view
	}
	if more && len(items) > 0 {
		c := encodeCursor(findingID, strconv.FormatInt(items[len(items)-1].ID, 10))
		page.NextCursor = &c
	}
	return page
}

type findingDetailResponse struct {
	ledger.FindingDetail
	Occurrences occurrencePage `json:"occurrences"`
}

// caseExists checks that the case that owns an object is there. A route that has
// only the id of an object finds the case from the object and asks for it, so no
// object is served without its case. It writes the 404 and returns false when the
// case is missing.
func (s *Server) caseExists(w http.ResponseWriter, r *http.Request, caseID, what string) bool {
	if _, err := s.backend.Ledger.GetCase(r.Context(), caseID); err != nil {
		writeLedgerError(w, err, what)
		return false
	}
	return true
}

func (s *Server) getFinding(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "finding")
	if !ok || !s.ledgerReady(w) {
		return
	}
	detail, err := s.backend.Ledger.GetFindingDetail(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "finding")
		return
	}
	if !s.caseExists(w, r, detail.CaseID, "finding") {
		return
	}
	items, more, err := s.backend.Ledger.OccurrencesPage(r.Context(), id, 0, occurrencesPerPage)
	if err != nil {
		writeLedgerError(w, err, "finding")
		return
	}
	showFinding(&detail.FindingView)
	for i := range detail.RuleAuthors {
		detail.RuleAuthors[i] = showText(detail.RuleAuthors[i])
	}
	for i := range detail.RuleReferences {
		detail.RuleReferences[i] = showText(detail.RuleReferences[i])
	}
	for i := range detail.Entities {
		detail.Entities[i].Display = showText(detail.Entities[i].Display)
	}
	for i := range detail.Hosts {
		detail.Hosts[i].Display = showText(detail.Hosts[i].Display)
	}
	if detail.EvidenceItem != nil {
		detail.EvidenceItem.OriginalName = showText(detail.EvidenceItem.OriginalName)
	}
	writeJSON(w, http.StatusOK, findingDetailResponse{FindingDetail: detail, Occurrences: occurrencePageOf(id, items, more)})
}

func (s *Server) listOccurrences(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "finding")
	if !ok || !s.ledgerReady(w) {
		return
	}
	caseID, err := s.backend.Ledger.FindingCaseID(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "finding")
		return
	}
	if !s.caseExists(w, r, caseID, "finding") {
		return
	}
	var after int64
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		parts, ok := decodeCursor(cursor, 2)
		n, err := int64(0), error(nil)
		if ok {
			n, err = strconv.ParseInt(parts[1], 10, 64)
		}
		// A cursor belongs to the finding that made it.
		if !ok || parts[0] != id || err != nil || n < 0 {
			badRequest(w, cursorMessage)
			return
		}
		after = n
	}
	items, more, err := s.backend.Ledger.OccurrencesPage(r.Context(), id, after, occurrencesPerPage)
	if err != nil {
		writeLedgerError(w, err, "finding")
		return
	}
	writeJSON(w, http.StatusOK, occurrencePageOf(id, items, more))
}

func parseQueryTime(text string) (*time.Time, bool) {
	if text == "" {
		return nil, true
	}
	t, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return nil, false
	}
	t = t.UTC()
	return &t, true
}

func (s *Server) getTimeline(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	query := r.URL.Query()
	q := ledger.TimelineQuery{Limit: timelinePageSize}
	var okFrom, okTo bool
	if q.From, okFrom = parseQueryTime(query.Get("from")); !okFrom {
		badRequest(w, "from must be a time like 2021-06-10T21:00:00Z.")
		return
	}
	if q.To, okTo = parseQueryTime(query.Get("to")); !okTo {
		badRequest(w, "to must be a time like 2021-06-10T21:00:00Z.")
		return
	}
	if cursor := query.Get("cursor"); cursor != "" {
		parts, ok := decodeCursor(cursor, 3)
		key := &ledger.TimelineKey{}
		valid := ok && parts[0] == id // a cursor belongs to the case that made it
		if valid {
			n, err := strconv.ParseInt(parts[2], 10, 64)
			valid = err == nil && n >= 0
			key.ID = n
			if parts[1] != "" {
				at, okTime := parseMicro(parts[1])
				valid = valid && okTime
				key.At = &at
			}
		}
		if !valid {
			badRequest(w, cursorMessage)
			return
		}
		q.After = key
	}
	items, more, err := s.backend.Ledger.Timeline(r.Context(), id, q)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	for i := range items {
		showOccurrence(&items[i].Occurrence)
		items[i].FindingTitle = showText(items[i].FindingTitle)
		items[i].HostDisplay = showTextPtr(items[i].HostDisplay)
		if items[i].Host != nil {
			items[i].Host.Display = showText(items[i].Host.Display)
		}
	}
	var cursor *string
	if more && len(items) > 0 {
		last := items[len(items)-1]
		at := ""
		if last.HappenedAt != nil {
			at = formatTime(*last.HappenedAt)
		}
		c := encodeCursor(id, at, strconv.FormatInt(last.ID, 10))
		cursor = &c
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": cursor})
}
