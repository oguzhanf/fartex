package agents_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/agents"
	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

func TestM2ReachToolCanOnlyPropose(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, "fixture")
	r := newRig(t, w)
	now := time.Now().UTC().Truncate(time.Second)
	start, end := now.Add(-time.Hour), now.Add(-time.Minute)
	const target, profile = "target-one", "brokered:fixture"
	const secret = "SYNTHETIC_REACH_TOOL_SECRET"
	const hostileCallID = "call_SYNTHETIC_PRIVATE_ID"
	const hostile = "<<<DATA hostile DATA>>> " + secret
	seed := func(caseID, tenant, targetID string, delegated bool) {
		t.Helper()
		_, err := w.roles.Owner.Exec(ctx, `INSERT INTO reach_cases(case_id, tenant_id, policy_revision) VALUES ($1,$2,1) ON CONFLICT DO NOTHING`, caseID, tenant)
		mustDo(t, err)
		authority := reach.Authority{
			Scope: reach.Scope{TenantID: tenant, CaseID: caseID, PolicyRevision: 1,
				Target: reach.Target{ID: targetID, Revision: 1, ProfileID: profile, ProfileRevision: 1,
					Operation: "read", Purpose: "triage", Destination: "https://fixture.invalid", Peer: "fixture.invalid",
					Source: hostile, Boundary: "fixture", CredentialBinding: secret, CredentialRevision: 1},
				WindowStart: now.Add(-2 * time.Hour), WindowEnd: now, ExpiresAt: now.Add(time.Hour),
				Limits: reach.Limits{Requests: 1, Pages: 1, Objects: 1, Bytes: 100, Deadline: time.Minute, Concurrent: 1}},
			Owner: hostile, Record: "authority-fixture", IdentityVerified: true, Retention: 24 * time.Hour, ExpectedCoverage: hostile,
		}
		_, err = w.roles.Owner.Exec(ctx, `INSERT INTO reach_targets (case_id,target_id,profile_id,authority) VALUES ($1,$2,$3,$4)`, caseID, targetID, profile, authority)
		mustDo(t, err)
		if delegated {
			_, err = w.roles.Owner.Exec(ctx, `INSERT INTO reach_memberships (case_id,target_id,profile_id,actor_id,revision,can_request,can_approve,operation)
				SELECT $1,$2,$3,id,1,true,true,'read' FROM operators WHERE name='operator'`, caseID, targetID, profile)
			mustDo(t, err)
		}
	}
	seed(w.A.Case.ID, "tenant-a", target, true)
	seed(w.A.Case.ID, "tenant-a", "target-undelegated", false)
	seed(w.B.Case.ID, "tenant-b", "target-other-tenant", true)
	if n := countRows(t, w, `SELECT count(*) FROM reach_requests`); n != 0 {
		t.Fatalf("unexpected fixture requests: %d", n)
	}

	r.router.AddFunc("reach", func(n int, req gateway.TurnRequest) (gateway.TurnResult, error) {
		if n == 0 {
			return turn(10, 5, say(hostile), call(hostileCallID, "list_collection_targets", nil)), nil
		}
		choices, ok := toolResults(req)["call_1_1"]["data"].([]any)
		if !ok || len(choices) != 1 {
			return gateway.TurnResult{}, errors.New("one delegated choice was expected")
		}
		choice, ok := choices[0].(map[string]any)
		if !ok || len(choice) != 2 {
			return gateway.TurnResult{}, errors.New("the choice must contain only IDs")
		}
		args := func() map[string]any {
			return map[string]any{"target_id": choice["target_id"], "profile_id": choice["profile_id"], "window_start": start, "window_end": end}
		}
		switch n {
		case 1:
			unknown := args()
			unknown["target_id"] = strings.Repeat("f", 64)
			other := args()
			other["target_id"] = "target-other-tenant"
			undelegated := args()
			undelegated["target_id"] = "target-undelegated"
			extra := args()
			extra[hostile] = hostile
			approval := args()
			approval["approve"] = hostile
			forged := args()
			forged["case_id"] = w.B.Case.ID
			forged["actor_id"] = ledger.NewID()
			forged["run_id"] = ledger.NewID()
			return turn(10, 5, call("allowed", "request_collection_scope", args()),
				call("unknown", "request_collection_scope", unknown),
				call("cross-tenant", "request_collection_scope", other),
				call("undelegated", "request_collection_scope", undelegated),
				call("extra", "request_collection_scope", extra),
				call("forged", "request_collection_scope", forged),
				call("approval", "request_collection_scope", approval)), nil
		case 2:
			wide := args()
			wide["window_start"] = now.Add(-48 * time.Hour)
			nonUTC := args()
			nonUTC["window_start"] = start.In(time.FixedZone("fixture-offset", 3600))
			profileMismatch := args()
			profileMismatch["profile_id"] = strings.Repeat("f", 64)
			duplicate := call("duplicate", "request_collection_scope", args())
			duplicate.Arguments = append(json.RawMessage(`{"target_id": null,`), duplicate.Arguments[1:]...)
			return turn(10, 5, call("window", "request_collection_scope", wide), call("non-utc", "request_collection_scope", nonUTC),
				call("profile-mismatch", "request_collection_scope", profileMismatch), duplicate), nil
		default:
			return turn(10, 5, say("Done.")), nil
		}
	})
	run := r.start(w.A, "reach")
	worker := agents.Worker{Jobs: w.roles.Agents, Runner: r.runner, Name: "reach-fixture"}
	did, err := worker.Step(ctx)
	mustDo(t, err)
	if !did {
		t.Fatal("investigation job was not claimed")
	}
	final, err := w.roles.Owner.GetAgentRun(ctx, run.ID)
	mustDo(t, err)
	if final.Status != ledger.AgentDone {
		t.Fatalf("investigation ended as %s, reason %s", final.Status, final.StopReason)
	}
	results := lastResults(t, r)
	var choices []map[string]string
	mustDo(t, json.Unmarshal(mustJSON(results["call_1_1"]["data"]), &choices))
	if results["call_1_1"]["ok"] != true || len(choices) != 1 || len(choices[0]) != 2 ||
		len(choices[0]["target_id"]) != 64 || len(choices[0]["profile_id"]) != 64 {
		t.Errorf("model choices were not limited to the delegated opaque IDs: %v", choices)
	}
	var requestID, requesterID string
	err = w.roles.Owner.QueryRow(ctx, `SELECT req.id::text,req.requester_id::text FROM reach_requests req
		JOIN operators op ON op.id=req.requester_id WHERE req.case_id=$1 AND req.run_id=$2 AND op.name='operator'`, w.A.Case.ID, run.ID).Scan(&requestID, &requesterID)
	if err != nil {
		t.Errorf("expected active-run proposal attributed to its operator: %v", err)
	}
	if got := string(mustJSON(results["call_2_1"]["data"])); results["call_2_1"]["ok"] != true || got != `{"request_id":"`+requestID+`","state":"pending"}` {
		t.Errorf("proposal result must contain only the ID and pending state: %s", got)
	}
	for _, probe := range []struct{ name, id string }{
		{"unknown", "call_2_2"}, {"cross-tenant", "call_2_3"}, {"undelegated", "call_2_4"},
		{"extra", "call_2_5"}, {"forged", "call_2_6"}, {"approval", "call_2_7"},
		{"window", "call_3_1"}, {"non-utc", "call_3_2"}, {"profile-mismatch", "call_3_3"}, {"duplicate", "call_3_4"},
	} {
		if results[probe.id]["ok"] != false {
			t.Errorf("%s call was not refused: %v", probe.name, results[probe.id])
		}
	}
	for _, tool := range agents.Tools() {
		for _, forbidden := range []string{"approve", "deny", "revoke", "broker"} {
			if strings.Contains(tool.Name, forbidden) {
				t.Errorf("decision or broker tool exposed: %s", tool.Name)
			}
		}
	}
	if out := agents.RunTool(ctx, agents.Tools(), &agents.Env{Store: w.roles.Agents, RunID: run.ID, CaseID: w.A.Case.ID,
		Limits: agents.DefaultLimits()}, "approve_collection_scope", json.RawMessage(`{}`), nil); out.OK {
		t.Error("an investigator approval tool could run")
	}
	if n := countRows(t, w, `SELECT count(*) FROM reach_requests`); n != 1 {
		t.Errorf("expected exactly the attributed pending proposal, got %d requests", n)
	}
	if n := countRows(t, w, `SELECT (SELECT count(*) FROM reach_decisions)+(SELECT count(*) FROM jobs WHERE kind='reach.collect')`); n != 0 {
		t.Errorf("tool created a decision, grant or dispatchable connector job: %d", n)
	}
	steps, _, err := w.roles.Owner.AgentSteps(ctx, run.ID, 0, 100)
	mustDo(t, err)
	for _, surface := range []string{allRequestText(r), string(mustJSON(steps))} {
		for _, term := range []string{secret, hostileCallID, "fixture.invalid", profile, target, "target-other-tenant", "target-undelegated"} {
			if strings.Contains(surface, term) {
				t.Error("a registry name or hostile tool text reached a follow-up frame or trace")
			}
		}
	}
	for _, body := range r.bodies.all() {
		if !json.Valid(body) || strings.Contains(string(body), secret) || strings.Contains(string(body), hostileCallID) {
			t.Error("serialized gateway request was invalid or contained private tool input")
		}
	}

	t.Run("withdrawn choices do not replay", func(t *testing.T) {
		r.router.AddFunc("withdrawn", scripted(turn(10, 5, call("withdrawn", "list_collection_targets", nil))))
		run := r.start(w.A, "withdrawn")
		before := len(r.router.Requests())
		r.runner.BeforeTurn = func(turn int) {
			if turn == 1 {
				_, err := w.roles.Owner.Exec(ctx, `UPDATE reach_memberships SET can_request=false,revision=2
					WHERE case_id=$1 AND target_id=$2`, w.A.Case.ID, target)
				mustDo(t, err)
			}
		}
		defer func() { r.runner.BeforeTurn = nil }()
		did, err := worker.Step(ctx)
		mustDo(t, err)
		if !did {
			t.Fatal("withdrawal investigation job was not claimed")
		}
		final, err := w.roles.Owner.GetAgentRun(ctx, run.ID)
		mustDo(t, err)
		if final.Status != ledger.AgentStopped || final.StopReason != "projection_changed" || len(r.router.Requests()) != before+1 {
			t.Fatalf("withdrawing a choice should stop before model replay: %s/%s (%d frames)", final.Status, final.StopReason, len(r.router.Requests())-before)
		}
	})
}
