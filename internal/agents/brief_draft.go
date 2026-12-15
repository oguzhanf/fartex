package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/oguzhanf/fartex/internal/briefs"
	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/safetext"
)

type BriefDraft struct {
	Mode        string              `json:"mode"`
	ReasonCode  string              `json:"reason_code"`
	Suggestions []gateway.BriefHint `json:"suggestions,omitempty"`
}

type pendingBriefReview struct {
	Claim     briefs.ClaimKey
	Canonical safetext.Text
	Proposed  safetext.Text
}

// draftBriefReview keeps the private review index in the same call as the
// fixture projection. A handle cannot be resolved against a later snapshot.
func draftBriefReview(ctx context.Context, g *briefFixtureTurn, claims []briefs.Claim, timeout time.Duration) (BriefDraft, []pendingBriefReview) {
	invalid := BriefDraft{Mode: "plain", ReasonCode: "invalid_context"}
	in, err := gateway.ProjectBriefContext(claims)
	if err != nil {
		return invalid, nil
	}
	byHandle := make(map[string]pendingBriefReview, len(claims))
	seen := make(map[string]bool, len(claims))
	for i, c := range claims {
		text, err := safetext.Project(c.Text, 4096, 4096*10)
		if err != nil || text.Truncated || strings.TrimSpace(c.Text) == "" || c.ID == "" || seen[c.ID] || c.Revision < 1 {
			return invalid, nil
		}
		seen[c.ID] = true
		byHandle[in.Facts[i].Handle] = pendingBriefReview{
			Claim: briefs.ClaimKey{ID: c.ID, Revision: c.Revision}, Canonical: text,
		}
	}
	draft := DraftBrief(ctx, g, in, timeout)
	var pairs []pendingBriefReview
	for _, hint := range draft.Suggestions {
		pair := byHandle[hint.Handle]
		pair.Proposed, err = safetext.Project(hint.Wording, 512, 512*10)
		if err != nil || pair.Proposed.Truncated {
			return invalid, nil
		}
		pairs = append(pairs, pair)
	}
	return draft, pairs
}

// Provisional, awaiting owner. The only admitted gateway is a package-local,
// single-use fixture. No provider, credentials, cache or live route. The M5
// investigation replay corpus stays pinned to its own role and schema.
type briefFixtureTurn struct {
	mu      sync.Mutex
	route   string
	allowed bool
	request []byte
	result  gateway.TurnResult
	record  []byte
	err     error
	used    bool
}

var errBriefAdmission = errors.New("draft fixture unavailable")

func (g *briefFixtureTurn) Turn(ctx context.Context, req gateway.TurnRequest, timeout time.Duration) (gateway.TurnResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	wire, err := json.Marshal(req)
	if err != nil || !g.allowed || g.used || (g.route != "fake" && g.route != "replay") ||
		!bytes.Equal(wire, g.request) || timeout <= 0 {
		return gateway.TurnResult{}, errBriefAdmission
	}
	if err := ctx.Err(); err != nil {
		return gateway.TurnResult{}, err
	}
	g.used = true
	if g.err != nil {
		return gateway.TurnResult{}, g.err
	}
	if g.route == "replay" {
		// A recorded body is inert bytes, including intentionally malformed
		// outputs. It must undergo exactly the same validation as a fake turn.
		return gateway.TurnResult{StopReason: g.result.StopReason, StructuredOutput: bytes.Clone(g.record)}, nil
	}
	return g.result, nil
}

// DraftBrief returns review candidates only. The caller retains the original
// snapshot, pairs handles by position and uses DraftPlain unchanged on fallback.
// Accepting new wording needs a separate ledger edit and review.
func DraftBrief(ctx context.Context, g Gateway, in gateway.BriefContext, timeout time.Duration) BriefDraft {
	plain := func(reason string) BriefDraft { return BriefDraft{Mode: "plain", ReasonCode: reason} }
	fixture, ok := g.(*briefFixtureTurn)
	if !ok || fixture == nil {
		return plain("unqualified")
	}
	req, err := gateway.BriefTurn(in)
	if err != nil {
		return plain("invalid_context")
	}
	if timeout <= 0 {
		return plain("timeout")
	}
	timeout = min(timeout, 30*time.Second)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := g.Turn(ctx, req, timeout)
	switch {
	case errors.Is(err, errBriefAdmission):
		return plain("unqualified")
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		return plain("timeout")
	case err != nil:
		return plain("unavailable")
	case result.StopReason == gateway.StopRefused || result.StopReason == gateway.StopFiltered:
		return plain("refused")
	case result.StopReason == gateway.StopMaxTokens:
		return plain("truncated")
	}
	var out struct {
		Suggestions []gateway.BriefHint `json:"suggestions"`
	}
	body := result.StructuredOutput
	if result.StopReason != gateway.StopEnd || len(result.Blocks) != 0 || len(body) > 32<<10 ||
		result.ValidateMetadata() != nil || gateway.ValidateStrictObject(req.OutputSchema, body) != nil ||
		json.Unmarshal(body, &out) != nil || len(out.Suggestions) == 0 || len(out.Suggestions) > len(in.Facts) {
		return plain("invalid_output")
	}
	available := make(map[string]bool, len(in.Facts))
	for _, f := range in.Facts {
		available[f.Handle] = true
	}
	for _, hint := range out.Suggestions {
		if !available[hint.Handle] || !briefWording(hint.Wording) {
			return plain("invalid_output")
		}
		delete(available, hint.Handle)
	}
	return BriefDraft{Mode: "model_assisted", ReasonCode: "pending_review", Suggestions: out.Suggestions}
}

func briefWording(s string) bool {
	if len(s) > 512 || strings.TrimSpace(s) == "" {
		return false
	}
	// Only plain prose is eligible in this fixture. Exclude active delimiters,
	// controls and invisible formatting before exposing a review suggestion.
	for i, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			continue
		}
		if i == 0 || !(strings.ContainsRune(" ,!?'-()", r) || r == '.' && (i+1 == len(s) || s[i+1] == ' ')) {
			return false
		}
	}
	return true
}
