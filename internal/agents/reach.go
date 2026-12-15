package agents

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"time"

	"github.com/oguzhanf/fartex/internal/reach"
)

const (
	listReachTargets  = "list_collection_targets"
	requestReachScope = "request_collection_scope"
	maxReachChoices   = 50
	reachIDPattern    = `^[0-9a-f]{64}$`
	utcTimePattern    = `^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,6})?Z$`
)

var (
	reachIDRE = regexp.MustCompile(reachIDPattern)
	utcTimeRE = regexp.MustCompile(utcTimePattern)
)

func reachTools() []Tool {
	return []Tool{
		{
			Name:        listReachTargets,
			Description: "List up to 50 target and profile ID pairs that this investigation can propose for collection.",
			run:         toolListReachTargets,
		},
		{
			Name:        requestReachScope,
			Description: "Propose collection from one listed target and profile for a bounded UTC window. A pending proposal requires a separate operator decision.",
			Params: []param{
				{Name: "target_id", Kind: pReachID, Required: true, Desc: "The opaque target ID from list_collection_targets."},
				{Name: "profile_id", Kind: pReachID, Required: true, Desc: "The matching opaque profile ID from list_collection_targets."},
				{Name: "window_start", Kind: pUTCTime, Required: true, Desc: "Inclusive UTC RFC 3339 start (Z, at most six fractional digits)."},
				{Name: "window_end", Kind: pUTCTime, Required: true, Desc: "Exclusive UTC RFC 3339 end (Z, at most six fractional digits)."},
			},
			run: toolRequestReachScope,
		},
	}
}

func isReachTool(name string) bool { return name == listReachTargets || name == requestReachScope }

type reachChoice struct {
	TargetID  string `json:"target_id"`
	ProfileID string `json:"profile_id"`
}

// reachChoiceFor hides registry names even if a label is also used as a
// registered ID. The key only lives in memory for this run. Including the target
// in the profile handle prevents a valid profile from being paired with another
// target by copying its handle.
func reachChoiceFor(key []byte, target reach.Target) reachChoice {
	handle := func(kind string, fields ...string) string {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(kind))
		for _, field := range fields {
			mac.Write([]byte{0})
			mac.Write([]byte(field))
		}
		return hex.EncodeToString(mac.Sum(nil))
	}
	return reachChoice{
		TargetID: handle("target", target.ID, strconv.FormatInt(target.Revision, 10)),
		ProfileID: handle("profile", target.ID, target.ProfileID,
			strconv.FormatInt(target.ProfileRevision, 10), strconv.FormatInt(target.CredentialRevision, 10)),
	}
}

func toolListReachTargets(ctx context.Context, env *Env, _ Args) (any, error) {
	if len(env.reachKey) == 0 || env.reachActor.RunID != env.RunID {
		return nil, reach.ErrDenied
	}
	rows, err := env.Store.AgentReachChoices(ctx, env.reachActor)
	if err != nil {
		return nil, err
	}
	choices := make([]reachChoice, 0, min(maxReachChoices, len(rows)))
	for _, row := range rows {
		if row.CanRequest {
			choices = append(choices, reachChoiceFor(env.reachKey, row.Authority.Scope.Target))
			if len(choices) == maxReachChoices {
				break
			}
		}
	}
	return choices, nil
}

func toolRequestReachScope(ctx context.Context, env *Env, a Args) (any, error) {
	start, end := a["window_start"].(time.Time), a["window_end"].(time.Time)
	if len(env.reachKey) == 0 || env.reachActor.RunID != env.RunID || env.reachRequests == nil || !start.Before(end) {
		return nil, reach.ErrDenied
	}
	rows, err := env.Store.AgentReachChoices(ctx, env.reachActor)
	if err != nil {
		return nil, err
	}
	choice := reachChoice{TargetID: a.str("target_id"), ProfileID: a.str("profile_id")}
	for _, row := range rows {
		target := row.Authority.Scope.Target
		if row.CanRequest && choice == reachChoiceFor(env.reachKey, target) {
			scope, err := env.Store.AgentReachScope(ctx, env.reachActor, target.ID, target.ProfileID, start, end)
			if err != nil {
				return nil, err
			}
			// Never widen a model proposal to the authority's default window.
			// M2 rechecks expiry against database time at proposal and decision.
			if scope.CaseID != env.CaseID || choice != reachChoiceFor(env.reachKey, scope.Target) ||
				!scope.WindowStart.Equal(start) || !scope.WindowEnd.Equal(end) || end.After(scope.ExpiresAt) {
				return nil, reach.ErrDenied
			}
			request, err := env.reachRequests.RequestReach(ctx, scope, env.reachActor, "")
			if err != nil {
				return nil, err
			}
			return map[string]string{"request_id": request.ID, "state": "pending"}, nil
		}
	}
	return nil, reach.ErrDenied
}
