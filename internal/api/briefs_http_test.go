package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oguzhanf/fartex/internal/briefs"
	"github.com/oguzhanf/fartex/internal/ledger"
)

func TestM7HTTPStaleAndSafeResponse(t *testing.T) {
	t.Run("judgement and clock", briefJudgementAndClock)
	f := newBriefHTTP(t)
	r := f.call("GET", "", nil, 200)
	view := decodeJSON(t, r)
	claim := view["claims"].([]any)[0].(map[string]any)
	if view["work_revision"] != "1" || claim["revision"] != "1" || claim["state"] != "pending" || len(claim["allowed_actions"].([]any)) != 3 || strings.Contains(claim["text"].(string), "<script>") || !strings.Contains(claim["text"].(string), "Synthetic impact") {
		t.Fatal("unsafe work", view)
	}
	link := "/citations/observation/alpha?revision=1&digest=" + f.claim.Support[0].Digest
	if !strings.Contains(f.call("GET", link, nil, 200).Body.String(), "Synthetic impact") {
		t.Fatal("missing support")
	}
	f.call("GET", "?limit=9999999", nil, 400)
	f.call("GET", "?cursor=01", nil, 400)
	body, _ := json.Marshal(f.review())
	for _, bad := range []string{string(body) + " {}", strings.Replace(string(body), `"1"`, `"01"`, 1), strings.Replace(string(body), `"1"`, `1`, 1),
		`{"actor_id":"secret_sentinel",` + string(body[1:]), `{"action":"reject",` + string(body[1:]), `{"ACTION":"reject",` + string(body[1:]), strings.Repeat(" ", 1<<20) + string(body)} {
		f.call("POST", "/reviews", bad, 400)
	}
	req := f.promote()
	f.call("POST", "/reviews", f.review(), 404)
	key := req["record"].(map[string]any)
	key["case_id"] = ledger.NewID()
	f.call("POST", "/previews", req, 400)
	key["case_id"] = f.id
	schedule := ledger.NewID()
	cfg := map[string]any{"expected_revision": "0", "audience_id": "team", "audience_revision": "1", "starts_at": time.Now().UTC().Truncate(time.Microsecond), "first_after_seconds": 60, "every_seconds": 120, "enabled": true}
	if decodeJSON(t, f.call("PUT", "/schedules/"+schedule, cfg, 200))["id"] != schedule {
		t.Fatal("schedule identity")
	}
	f.call("PUT", "/schedules/"+schedule, cfg, 404)
	approval := f.stage(req)
	approval["expected_version"] = "2"
	f.call("POST", "/releases", approval, 404)
	approval["expected_version"] = "1"
	execReachFixture(t, f.dbFixture, "UPDATE brief_sources SET restricted=true")
	f.call("POST", "/releases", approval, 404)
	f.cookie = f.proposer
	f.call("GET", link, nil, 404)
	stale := f.do("GET", f.base, nil, "")
	if stale.Code != 200 && stale.Code != 404 || strings.Contains(stale.Body.String(), "Synthetic impact") || strings.Contains(stale.Body.String(), f.claim.ID) {
		t.Fatal("revoked data", stale.Body)
	}
}

func TestM7HTTPWorkerAdmission(t *testing.T) {
	f := newBriefHTTP(t)
	req := f.promote()
	req["formats"] = []string{"pdf"}
	f.call("POST", "/previews", req, 400)
	if !strings.Contains(f.call("GET", "", nil, 200).Body.String(), "Synthetic impact") {
		t.Fatal("failed draft hid case")
	}
	req["formats"] = []string{"txt"}
	req["bytes"] = "secret_sentinel"
	f.call("POST", "/previews", req, 400)
	delete(req, "bytes")
	approval := f.stage(req)
	cfg := f.db.Config().Copy()
	cfg.ConnConfig.RuntimeParams["role"] = ledger.RoleBriefWorker
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	worker := &ledger.DB{Pool: pool}
	var role string
	if err := worker.QueryRow(t.Context(), "SELECT current_user").Scan(&role); err != nil || role != ledger.RoleBriefWorker {
		t.Fatal("worker identity", err, role)
	}
	cmd := briefs.ApproveCommand{CaseID: f.id, PreviewID: approval["preview_id"].(string), ExpectedVersion: 1, ExpectedBindingDigest: approval["expected_binding_digest"].(string)}
	if _, err := worker.ApproveBriefRelease(t.Context(), f.signer, cmd, f.server.backend.BriefKey); err == nil {
		t.Fatal("worker approved")
	}
	if got := doRequest(f.server, "POST", f.base+"/releases", `{"actor":"worker"}`, nil, true); got.Code != 401 {
		t.Fatal("worker admitted", got.Code)
	}
	f.cookie = f.proposer
	f.call("POST", "/releases", approval, 404)
	f.cookie = f.approver
	approval["artifact"] = "secret_sentinel"
	f.call("POST", "/releases", approval, 400)
	delete(approval, "artifact")
	f.call("POST", "/releases", `{"bytes":"secret_sentinel"}`, 400)
	if f.count("SELECT count(*) FROM brief_releases") != 0 {
		t.Fatal("unapproved issue")
	}
	// Lose the response after commit, then retry the identical decision.
	f.call("POST", "/releases", approval, 200)
	retried := decodeJSON(t, f.call("POST", "/releases", approval, 200))
	if retried["version"] != "1" || retried["approver_id"] != f.signer || retried["binding_digest"] != approval["expected_binding_digest"] || f.count("SELECT count(*) FROM brief_releases WHERE id=$1", retried["id"]) != 1 || f.count("SELECT count(*) FROM audit_log WHERE action='brief.issue'") != 1 {
		t.Fatal("changed or duplicate issue", retried)
	}
}

func briefJudgementAndClock(t *testing.T) {
	f := newBriefHTTP(t)
	edit := f.review()
	edit["action"] = "edit"
	edit["replacement"] = map[string]any{"text": "Edited", "qualifiers": []string{"uncertain"}, "certainty": "reported", "support": edit["checked_support"], "contrary": []string{}}
	f.call("POST", "/reviews", edit, 200)
	judgement := map[string]any{"claim_id": f.claim.ID, "claim_revision": "2", "expected_work_revision": "2", "certainty": "judgement", "rationale": "Reviewed rationale<script>", "support": edit["checked_support"]}
	ref := decodeJSON(t, f.call("POST", "/judgements", judgement, 200))
	if ref["kind"] != "judgement" || ref["locator"] != "" {
		t.Fatal("unsafe judgement", ref)
	}
	link := "/citations/judgement/" + ref["id"].(string) + "?revision=1&digest=" + ref["digest"].(string)
	text := decodeJSON(t, f.call("GET", link, nil, 200))["text"].(string)
	if !strings.Contains(text, "Reviewed rationale") || strings.Contains(text, "<script>") {
		t.Fatal("unsafe citation", text)
	}
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	execReachFixture(t, f.dbFixture, `INSERT INTO brief_sources(case_id,kind,source_id,revision,digest,locator,topic_key,recorded_at,body)
 VALUES($1,'event_awareness','clock',1,repeat('b',64),'private_locator','status',$2,'Fixture')`, f.id, at)
	basis := briefs.EvidenceRef{Kind: "event_awareness", ID: "clock", Revision: 1, Digest: strings.Repeat("b", 64)}
	bounds := briefs.TimeRange{Earliest: &at, Latest: &at, Zone: "UTC", Precision: "second", OriginalOffset: "+00:00"}
	var trigger briefs.Trigger
	if err := json.Unmarshal(f.call("POST", "/triggers", map[string]any{"kind": "awareness", "at": bounds, "basis": basis}, 200).Body.Bytes(), &trigger); err != nil || trigger.ID == "" || trigger.Basis != basis {
		t.Fatal("trigger", err, trigger)
	}
	trigger.Basis.Locator = "private_locator"
	rule := briefs.Rule{Ref: briefs.RuleRef{ID: "fixture", Revision: 1}, Regime: "fixture", RecipientKind: "authority", TriggerKind: "awareness", WindowKind: "elapsed_hours", Amount: 72, Zone: "UTC", TZRevision: "fixed", SourceURL: "https://example.invalid", EffectiveFrom: at.Add(-time.Hour)}
	in := briefs.DeadlineInput{CaseID: f.id, DecisionID: "fixture1", Rule: rule.Ref, Applicability: "applies", TriggerID: trigger.ID}
	estimate, err := briefs.ComputeDeadline(rule, &trigger, briefs.Calendar{}, in, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	execReachFixture(t, f.dbFixture, `INSERT INTO brief_clock_choices(case_id,actor_id,choice,profile,lane,estimate) VALUES($1,$2,$3,$4,'notice',$5)`, f.id, f.actor, in, rule, estimate)
	request := map[string]any{"decision_id": in.DecisionID, "rule": in.Rule, "applicability": in.Applicability, "trigger_id": in.TriggerID}
	d := decodeJSON(t, f.call("POST", "/deadlines", request, 200))
	if d["state"] != "estimate" || d["trigger_id"] != trigger.ID || d["basis"] != nil || len(decodeJSON(t, f.call("GET", "", nil, 200))["deadlines"].([]any)) != 1 {
		t.Fatal("clock", d)
	}
	execReachFixture(t, f.dbFixture, "REVOKE EXECUTE ON FUNCTION brief_clock(uuid,uuid,text,jsonb) FROM fartex_api")
	view := decodeJSON(t, f.call("GET", "", nil, 200))
	if len(view["deadlines"].([]any)) != 0 || len(view["claims"].([]any)) == 0 {
		t.Fatal("clock failure exposed deadlines or hid reviewer claims")
	}
}
