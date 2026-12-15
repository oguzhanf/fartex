package agents

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/briefs"
	"github.com/oguzhanf/fartex/internal/gateway"
)

type forbiddenBriefGateway struct{ t *testing.T }

func (g forbiddenBriefGateway) Turn(context.Context, gateway.TurnRequest, time.Duration) (gateway.TurnResult, error) {
	g.t.Fatal("unqualified gateway called")
	return gateway.TurnResult{}, nil
}

func TestM7DraftRefusalAndMalformedFallback(t *testing.T) {
	in, err := gateway.ProjectBriefContext([]briefs.Claim{{TopicKey: "impact", Certainty: "reported", Support: []briefs.EvidenceRef{{ID: "a"}}}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := gateway.BriefTurn(in)
	if err != nil {
		t.Fatal(err)
	}
	wire, _ := json.Marshal(req)
	const valid = `{"suggestions":[{"handle":"f1","wording":"Unsupported assertion"}]}`
	checkPlain := func(d BriefDraft, reason string) {
		t.Helper()
		if d.Mode != "plain" || d.ReasonCode != reason || len(d.Suggestions) != 0 {
			t.Fatalf("want plain %s, got %+v", reason, d)
		}
	}
	for _, g := range []Gateway{nil, forbiddenBriefGateway{t}} {
		checkPlain(DraftBrief(t.Context(), g, in, time.Second), "unqualified")
	}
	for _, route := range []string{"fake", "replay"} {
		for _, tc := range []struct {
			stop   gateway.StopReason
			body   string
			err    error
			reason string
		}{
			{gateway.StopEnd, valid, nil, "pending_review"},
			{gateway.StopRefused, valid, nil, "refused"},
			{gateway.StopMaxTokens, valid, nil, "truncated"},
			{gateway.StopToolUse, valid, nil, "invalid_output"},
			{gateway.StopEnd, valid[:len(valid)-1], nil, "invalid_output"},
			{gateway.StopEnd, strings.Replace(valid, "f1", "f2", 1), nil, "invalid_output"},
			{gateway.StopEnd, strings.Replace(valid, "}]}", `},{"handle":"f1","wording":"Other"}]}`, 1), nil, "invalid_output"},
			{gateway.StopEnd, strings.Replace(valid, `"handle"`, `"handle":"f2","handle"`, 1), nil, "invalid_output"},
			{gateway.StopEnd, strings.Replace(valid, "wording", "Wording", 1), nil, "invalid_output"},
			{gateway.StopEnd, strings.Replace(valid, "Unsupported assertion", strings.Repeat("x", 513), 1), nil, "invalid_output"},
			{gateway.StopEnd, strings.Replace(valid, "Unsupported assertion", "  ", 1), nil, "invalid_output"},
			{gateway.StopEnd, strings.Replace(valid, "Unsupported assertion", "<img>", 1), nil, "invalid_output"},
			{gateway.StopEnd, strings.Replace(valid, "Unsupported assertion", "unsafe.example", 1), nil, "invalid_output"},
			{gateway.StopEnd, strings.Replace(valid, "Unsupported assertion", "hidden\u202econtrol", 1), nil, "invalid_output"},
			{gateway.StopEnd, strings.Replace(valid, "}]}", `,"approve":true}]}`, 1), nil, "invalid_output"},
			{gateway.StopEnd, `{"suggestions":[]}`, nil, "invalid_output"},
			{gateway.StopEnd, valid, context.DeadlineExceeded, "timeout"},
			{gateway.StopEnd, valid, errors.New("secret-credential"), "unavailable"},
		} {
			g := &briefFixtureTurn{route: route, allowed: true, request: wire,
				result: gateway.TurnResult{StopReason: tc.stop, StructuredOutput: json.RawMessage(tc.body)}, err: tc.err}
			if route == "replay" {
				g.record = []byte(tc.body)
				g.result.StructuredOutput = nil
			}
			d := DraftBrief(t.Context(), g, in, time.Second)
			if !g.used {
				t.Fatalf("%s fixture never consumed", route)
			}
			if tc.reason == "pending_review" {
				if d.Mode != "model_assisted" || d.ReasonCode != tc.reason || len(d.Suggestions) != 1 ||
					d.Suggestions[0] != (gateway.BriefHint{Handle: "f1", Wording: "Unsupported assertion"}) {
					t.Fatalf("expected review-only candidate: %+v", d)
				}
			} else {
				checkPlain(d, tc.reason)
			}
			checkPlain(DraftBrief(t.Context(), g, in, time.Second), "unqualified")
		}
	}
	claims := []briefs.Claim{
		{ID: "first", Revision: 1, Text: "Reviewed status", TopicKey: "status", Certainty: "reported", Support: []briefs.EvidenceRef{{ID: "b"}}},
		{ID: "second", Revision: 7, Text: "Reviewed\u202e impact", TopicKey: "impact", Certainty: "confirmed", Support: []briefs.EvidenceRef{{ID: "c"}}},
	}
	two, err := gateway.ProjectBriefContext(claims)
	if err != nil {
		t.Fatal(err)
	}
	twoReq, _ := gateway.BriefTurn(two)
	twoWire, _ := json.Marshal(twoReq)
	g := &briefFixtureTurn{route: "fake", allowed: true, request: twoWire,
		result: gateway.TurnResult{StopReason: gateway.StopEnd, StructuredOutput: json.RawMessage(
			`{"suggestions":[{"handle":"f1","wording":"First"},{"handle":"f1","wording":"Second"}]}`)}}
	checkPlain(DraftBrief(t.Context(), g, two, time.Second), "invalid_output")
	g = &briefFixtureTurn{route: "replay", allowed: true, request: twoWire,
		result: gateway.TurnResult{StopReason: gateway.StopEnd},
		record: []byte(`{"suggestions":[{"handle":"f2","wording":"Proposed impact"},{"handle":"f1","wording":"Proposed status"}]}`)}
	draft, pairs := draftBriefReview(t.Context(), g, claims, time.Second)
	if draft.ReasonCode != "pending_review" || len(pairs) != 2 ||
		pairs[0].Claim != (briefs.ClaimKey{ID: "second", Revision: 7}) || pairs[0].Canonical.String() != "Reviewed[U+202E] impact" ||
		pairs[0].Proposed.String() != "Proposed impact" || pairs[1].Claim.ID != "first" || pairs[1].Canonical.String() != "Reviewed status" ||
		pairs[1].Proposed.String() != "Proposed status" || claims[1].Text != "Reviewed\u202e impact" {
		t.Fatal("suggestion must remain pending alongside its exact reviewed claim")
	}
	claims[1].ID = claims[0].ID
	g = &briefFixtureTurn{route: "fake", allowed: true, request: twoWire}
	draft, pairs = draftBriefReview(t.Context(), g, claims, time.Second)
	checkPlain(draft, "invalid_context")
	if g.used || len(pairs) != 0 {
		t.Fatal("ambiguous canonical identity reached dispatch")
	}
	g = &briefFixtureTurn{route: "fake", allowed: true, request: wire,
		result: gateway.TurnResult{StopReason: gateway.StopEnd, StructuredOutput: json.RawMessage(valid),
			Blocks: []gateway.Block{{Kind: gateway.BlockProviderState, State: json.RawMessage(`{}`)}}}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	checkPlain(DraftBrief(ctx, g, in, time.Second), "timeout")
	if g.used {
		t.Fatal("cancelled draft consumed a turn")
	}
	checkPlain(DraftBrief(t.Context(), g, in, time.Second), "invalid_output")
	for _, g := range []*briefFixtureTurn{
		{route: "fake", request: wire},
		{route: "live", allowed: true, request: wire},
		{route: "replay", allowed: true, request: []byte("different")},
	} {
		checkPlain(DraftBrief(t.Context(), g, in, time.Second), "unqualified")
		if g.used {
			t.Fatal("dispatched after revocation or route/request drift")
		}
	}
}
