package api

import (
	"crypto/sha256"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
)

func rosterFixture(t *testing.T, f *dbFixture) (caseID, actor, source, lead, child string) {
	t.Helper()
	caseID, actor = f.createCase("Roster")["id"].(string), m3RouteActor(t, f)
	execReachFixture(t, f, "UPDATE operators SET investigator=true WHERE id=$1", actor)
	source = m3RouteSource(t, f, caseID, actor, "roster", true).ID
	epoch := ledger.NewID()
	lead, child = ledger.NewID(), ledger.NewID()
	execReachFixture(t, f, `INSERT INTO agent_epochs(id,case_id,actor_id,deadline)
		VALUES ($1,$2,$3,now()+interval '20 minutes')`, epoch, caseID, actor)
	execReachFixture(t, f, `INSERT INTO agent_authorities(epoch_id,sources,entities,tools)
		VALUES ($1,$2,$3,'{case_summary,list_evidence}')`, epoch, []string{source}, []string{ledger.NewID()})
	execReachFixture(t, f, `INSERT INTO agent_workers(id,epoch_id,root_id,slot,role,deadline,scope)
		SELECT $1,epoch_id,$1,'lead','lead',now()+interval '10 minutes',jsonb_build_object(
		'TenantID','fixture','CaseID',$3::text,'Sources',sources,'Entities',entities,'Tools',tools,
		'Start',agent_utc(now()-interval '1 hour'),'End',agent_utc(now()),'ExpiresAt',agent_utc(now()+interval '20 minutes'),
		'Purpose','fixture','Residency','local','Retention','offline','AuthorityRevision',1,'ProjectionRevision',1)
		FROM agent_authorities WHERE epoch_id=$2`, lead, epoch, caseID)
	execReachFixture(t, f, "SELECT agent_fixture_spawn($1,1,$2,'identity')", lead, child)
	return
}

func TestM5RosterAuthorization(t *testing.T) {
	fastStream(t)
	f := newDBFixture(t)
	id, actor, _, lead, child := rosterFixture(t, f)
	base := "/api/v1/cases/" + id
	path := base + "/agent-roster"
	run := "/api/v1/investigations/" + lead
	other := f.createCase("Other")["id"].(string)
	old := investigationsPageSize
	investigationsPageSize = 1
	t.Cleanup(func() { investigationsPageSize = old })
	page := mustJSON(t, f, path)
	cursor := url.QueryEscape(page["next_cursor"].(string))
	next := mustJSON(t, f, path+"?cursor="+cursor)
	if list(t, next, "items")[0].(map[string]any)["id"] != child || next["next_cursor"] != nil {
		t.Fatalf("wrong continuation %v", next)
	}
	assertError(t, f.do("GET", "/api/v1/cases/"+other+"/agent-roster?cursor="+cursor, nil, ""), 400, "bad_request")
	assertError(t, f.do("GET", base+"/investigations?cursor="+cursor, nil, ""), 400, "bad_request")
	assertError(t, doRequest(f.server, "GET", path, "", nil, true), 401, "unauthorized")
	revision := list(t, page, "items")[0].(map[string]any)["revision"].(string)
	body := `{"case_id":"` + id + `","playbook_step":"triage","expected_revision":"` + revision + `"}`
	outsider := secondReachSession(t, f, ledger.NewID())
	for _, uri := range []string{path, path + "?cursor=" + cursor, run} {
		assertError(t, doRequest(f.server, "GET", uri, "", outsider, true), 404, "not_found")
	}
	assertError(t, doRequest(f.server, "POST", run+"/redirect", body, outsider, true), 404, "not_found")
	assertError(t, doRequest(f.server, "POST", run+"/stop", `{"case_id":"`+id+`"}`, outsider, true), 404, "not_found")
	assertError(t, doRequest(f.server, "POST", run+"/redirect", body, f.cookie, false), 403, "request_header")
	assertError(t, f.postJSON(run+"/redirect", strings.Replace(body, id, other, 1)), 404, "not_found")
	assertError(t, f.postJSON(run+"/stop", `{"case_id":"`+other+`"}`), 404, "not_found")
	assertError(t, f.postJSON(run+"/redirect", strings.Replace(body, revision, strings.Repeat("0", 32), 1)), 409, "stale_revision")
	for _, bad := range []string{"{}", body + "{}", body[:len(body)-1] + `,"actor_id":"` + actor + `"}`} {
		assertError(t, f.postJSON(run+"/redirect", bad), 400, "bad_request")
	}
	for _, field := range []string{
		`"sources":null`, `"Sources":[]`, `"sources":[]`, `"entities":[1]`, `"tools":[null]`,
		`"tools":["list_evidence"],"tools":["case_summary"]`, `"tools":["outside"]`,
	} {
		assertError(t, f.postJSON(run+"/redirect", body[:len(body)-1]+","+field+"}"), 400, "bad_request")
	}

	// A replay frame on another case must not expose even a run invalidation.
	emit := func(c string) {
		execReachFixture(t, f, `INSERT INTO case_events(case_id,at,type,payload)
			VALUES ($1,now(),'agent.run',jsonb_build_object('run_id',$2::text,'reasoning','private-marker'))`, c, lead)
	}
	emit(other)
	var checkpoint string
	if err := f.db.QueryRow(t.Context(), "SELECT max(id)::text FROM case_events WHERE case_id=$1", id).Scan(&checkpoint); err != nil {
		t.Fatal(err)
	}
	emit(id)
	f.start(10*time.Second, 10*time.Second)
	original := f.cookie
	f.cookie = outsider
	denied := f.openStream(id, "")
	f.cookie = original
	denied.cancel()
	if denied.response.StatusCode != 404 {
		t.Fatal("foreign operator opened stream")
	}
	foreign := f.openStream(other, "")
	defer foreign.cancel()
	if event, ok := foreign.next(t, time.Second); !ok || event.Type != "case.created" {
		t.Fatalf("foreign stream start %v", event)
	}
	if event, ok := foreign.next(t, 250*time.Millisecond); ok {
		t.Fatalf("foreign event %v", event)
	}
	stream := f.openStream(id, checkpoint)
	defer stream.cancel()
	for {
		event, ok := stream.next(t, 2*time.Second)
		if !ok {
			t.Fatal("missing roster invalidation")
		}
		if event.Type == "agent.run" {
			if event.Data != "{}" {
				t.Fatalf("leaked payload %s", event.Data)
			}
			break
		}
	}
	execReachFixture(t, f, "UPDATE agent_authorities SET revoked=true")
	emit(id)
	for {
		event, ok := stream.next(t, 2*time.Second)
		if event.Type == "analysis.updated" {
			continue
		}
		if !ok || event.Type != "reach.access_changed" || event.Data != "{}" {
			t.Fatalf("missing withdrawal %v", event)
		}
		break
	}
	for _, uri := range []string{path, path + "?cursor=" + cursor, run} {
		assertError(t, f.do("GET", uri, nil, ""), 404, "not_found")
	}
	assertError(t, f.postJSON(run+"/stop", `{"case_id":"`+id+`"}`), 404, "not_found")
	assertError(t, f.postJSON(run+"/redirect", body), 404, "not_found")
	if f.count("SELECT count(*) FROM agent_workers WHERE active") != 2 {
		t.Fatal("unauthorized control changed the tree")
	}
	execReachFixture(t, f, "UPDATE agent_authorities SET revoked=false")
	execReachFixture(t, f, "UPDATE operators SET investigator=false WHERE id=$1", actor)
	assertError(t, f.do("GET", path, nil, ""), 404, "not_found")
}

func TestM5RosterRedirectWithdrawnEvidence(t *testing.T) {
	f := newDBFixture(t)
	id, actor, source, lead, _ := rosterFixture(t, f)
	page := mustJSON(t, f, "/api/v1/cases/"+id+"/agent-roster")
	revision := list(t, page, "items")[0].(map[string]any)["revision"].(string)
	m3RouteGrant(t, f, id, source, actor, false)
	body := `{"case_id":"` + id + `","playbook_step":"triage","expected_revision":"` + revision + `"}`
	assertError(t, f.postJSON("/api/v1/investigations/"+lead+"/redirect", body), 404, "not_found")
	if f.count("SELECT count(*) FROM agent_workers") != 2 || f.count("SELECT count(*) FROM agent_workers WHERE active") != 2 ||
		f.count("SELECT count(*) FROM audit_log WHERE action='agent.redirect'") != 0 {
		t.Fatal("withdrawn evidence allowed a redirect or changed the current branch")
	}
}

func TestM5RosterRedirectAndStop(t *testing.T) {
	f := newDBFixture(t)
	id, _, source, lead, _ := rosterFixture(t, f)
	path := "/api/v1/cases/" + id + "/agent-roster"
	page := mustJSON(t, f, path)
	revision := list(t, page, "items")[0].(map[string]any)["revision"].(string)
	body := `{"case_id":"` + id + `","playbook_step":"triage","sources":["` + source + `"],"expected_revision":"` + revision + `"}`
	res := f.postJSON("/api/v1/investigations/"+lead+"/redirect", body)
	if res.Code != 201 {
		t.Fatalf("redirect %d %s", res.Code, res.Body)
	}
	fork := decodeJSON(t, res)["id"].(string)
	if !ledger.ValidID(fork) || fork == lead || f.count("SELECT count(*) FROM agent_workers WHERE active AND id<>$1", fork) != 0 {
		t.Fatal("redirect did not fence old branch")
	}
	res = f.postJSON("/api/v1/investigations/"+fork+"/stop", `{"case_id":"`+id+`"}`)
	if res.Code != 200 || decodeJSON(t, res)["status"] != "stopped" || f.count("SELECT count(*) FROM agent_workers WHERE active") != 0 {
		t.Fatalf("stop %d %s", res.Code, res.Body)
	}
}

func TestM5RosterState(t *testing.T) {
	ctx := t.Context()
	f := newDBFixture(t)
	id, actor, source, lead, child := rosterFixture(t, f)
	path := "/api/v1/cases/" + id + "/agent-roster"
	db := m5ServiceRole(t, f, "fartex_gateway")
	lease, scope, err := db.AgentLease(ctx, lead, 1)
	if err != nil {
		t.Fatal(err)
	}
	in := ledger.AgentTurnAdmission{Lease: lease, Scope: scope, Operation: "generate", RouteID: "fixture",
		TurnID: ledger.NewID(), Digest: sha256.Sum256([]byte("private-marker")), Attempt: 1,
		InputTokens: 80, OutputTokens: 20, SpendMicros: 100, Deadline: lease.Deadline.Add(-time.Second)}
	p, err := db.ReserveAgentTurn(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ConsumeAgentTurn(ctx, p.ID, in.Digest); err != nil {
		t.Fatal(err)
	}
	if err := db.SettleAgentTurn(ctx, p.ID, ledger.AgentTurnReceipt{Disposition: "settled", Provider: "openai_compatible",
		Model: "fixture", Outcome: "refusal", InputTokens: 5, OutputTokens: 2, SpendMicros: 7}); err != nil {
		t.Fatal(err)
	}
	if err := db.PauseAgentRun(ctx, lease, ledger.AgentHandoff{Reason: "refusal", NextAction: "review"}); err != nil {
		t.Fatal(err)
	}
	execReachFixture(t, f, `UPDATE agent_handoffs SET item=item || '{"reasoning":"private-marker","diagnostic":"private-marker"}'::jsonb`)
	res := f.do("GET", path, nil, "")
	if res.Code != 200 || strings.Contains(res.Body.String(), "private-marker") || strings.Contains(res.Body.String(), p.ID) {
		t.Fatalf("unexpected roster %d %s", res.Code, res.Body)
	}
	items := list(t, decodeJSON(t, res), "items")
	if len(items) != 2 {
		t.Fatal(items)
	}
	root, branch := items[0].(map[string]any), items[1].(map[string]any)
	if root["id"] != lead || root["role"] != "lead" || root["status"] != "paused" || root["provider"] != "openai_compatible" ||
		root["model"] != "fixture" || root["qualification"] != "unverified" || root["tokens_in"] != float64(5) || root["tokens_out"] != float64(2) ||
		branch["parent_id"] != lead || branch["id"] != child || branch["role"] != "analysis" || branch["status"] != "stopped" || branch["handoff"] != nil {
		t.Fatalf("wrong state %v", items)
	}
	handoff := root["handoff"].(map[string]any)
	cite := list(t, root, "citations")[0].(map[string]any)
	if handoff["reason"] != "refusal" || handoff["next_action"] != "review" || cite["id"] != source ||
		cite["href"] != "/api/v1/evidence/"+source || cite["label"] != "analysis.txt" {
		t.Fatalf("wrong handoff %v", root)
	}
	for _, row := range []map[string]any{root, branch} {
		run := "/api/v1/investigations/" + row["id"].(string)
		body := `{"case_id":"` + id + `","expected_revision":"` + row["revision"].(string) + `","playbook_step":"` + row["objective"].(string) + `"}`
		assertError(t, f.postJSON(run+"/redirect", body), 409, "agent_unavailable")
		assertError(t, f.postJSON(run+"/stop", `{"case_id":"`+id+`"}`), 409, "agent_unavailable")
	}
	m3RouteGrant(t, f, id, source, actor, false)
	res = f.do("GET", path, nil, "")
	if res.Code != 200 || strings.Contains(res.Body.String(), source) || strings.Contains(res.Body.String(), "analysis.txt") {
		t.Fatalf("withdrawn citation %d %s", res.Code, res.Body)
	}
}
