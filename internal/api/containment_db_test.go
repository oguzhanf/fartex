package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
	c "github.com/oguzhanf/fartex/internal/containment"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

type streamAccessProbe struct {
	auth.Store
	checks  int
	revoked bool
}

func (p *streamAccessProbe) SessionByTokenHash(ctx context.Context, token []byte, now time.Time) (auth.Session, error) {
	p.checks++
	if p.revoked {
		return auth.Session{}, auth.ErrNoSession
	}
	return p.Store.SessionByTokenHash(ctx, token, now)
}

type slowStreamWriter struct {
	*httptest.ResponseRecorder
	probe     *streamAccessProbe
	sent      []int
	deadline  time.Time
	unbounded bool
}

func (w *slowStreamWriter) SetWriteDeadline(at time.Time) error {
	w.deadline = at
	return nil
}

func (w *slowStreamWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(b)
	if strings.HasPrefix(string(b), "id: ") {
		if w.deadline.IsZero() || time.Until(w.deadline) > 500*time.Millisecond {
			w.unbounded = true
		}
		w.sent = append(w.sent, w.probe.checks)
		if len(w.sent) == 5 {
			w.probe.revoked = true
			time.Sleep(550 * time.Millisecond)
		}
	}
	return n, err
}

func TestM6ContainmentHTTPStreamBatch(t *testing.T) {
	f := newDBFixture(t)
	id := f.createCase("Batch")["id"].(string)
	actor := ledger.NewID()
	cookie := secondReachSession(t, f, actor)
	seedReachTarget(t, f, reach.Scope{CaseID: id, TenantID: "example-tenant", PolicyRevision: 1, Target: reach.Target{ID: "fixture", ProfileID: "brokered:fixture", Operation: "read"}}, actor, actor)
	var last int64
	if err := f.db.QueryRow(t.Context(), "SELECT max(id) FROM case_events WHERE case_id=$1", id).Scan(&last); err != nil {
		t.Fatal(err)
	}
	execReachFixture(t, f, `INSERT INTO case_events(case_id,type,payload) SELECT $1,'case.created','{}' FROM generate_series(1,6)`, id)
	old := eventBatchSize
	eventBatchSize = 3
	defer func() { eventBatchSize = old }()
	probe := &streamAccessProbe{Store: f.service.Store}
	f.service.Store = probe
	w := &slowStreamWriter{ResponseRecorder: httptest.NewRecorder(), probe: probe}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, "GET", "/api/v1/cases/"+id+"/events", nil)
	r.Host = "127.0.0.1"
	r.AddCookie(cookie)
	r.Header.Set("Last-Event-ID", fmt.Sprint(last))
	f.server.ServeHTTP(w, r)
	// Middleware authenticates once, then one check per three-event batch.
	if w.unbounded || !slices.Equal(w.sent, []int{2, 2, 2, 3, 3}) || !strings.Contains(w.Body.String(), "event: session.ended") {
		t.Fatalf("session checks by delivered frame %v, response %s", w.sent, w.Body)
	}
}

func TestM6ContainmentHTTPRejectsStalePreview(t *testing.T) {
	f := newDBFixture(t)
	id := f.createCase("Fixture")["id"].(string)
	user, reviewer, admin := ledger.NewID(), ledger.NewID(), ledger.NewID()
	cookie, approve, owner := secondReachSession(t, f, user), secondReachSession(t, f, reviewer), secondReachSession(t, f, admin)
	seedReachTarget(t, f, reach.Scope{CaseID: id, TenantID: "example-tenant", PolicyRevision: 1, Target: reach.Target{ID: "fixture", ProfileID: "brokered:fixture", Operation: "read"}}, user, reviewer)
	execReachFixture(t, f, `INSERT INTO reach_memberships(case_id,target_id,profile_id,actor_id,revision,can_request,can_approve,operation)
 VALUES($1,'fixture','brokered:fixture',$2,1,true,false,'read')`, id, admin)
	execReachFixture(t, f, `INSERT INTO containment_members(case_id,operator_id,human_id,named_human,administrator,expires_at)
 SELECT $1,id,gen_random_uuid(),true,id=$2,now()+interval '15 minutes' FROM operators WHERE id IN ($2,$3,$4)`, id, admin, user, reviewer)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	execReachFixture(t, f, "UPDATE containment_stop_state SET active=false")
	execReachFixture(t, f, "INSERT INTO containment_control(tenant_id,armed,generation,verification_key) VALUES ('example-tenant',true,1,$1)", []byte(pub))
	f.server.backend.ContainmentAuthority = f.db
	calls := 0
	f.server.backend.ContainmentSigner = func(ctx context.Context, g c.Grant) ([]byte, error) { calls++; return c.SignGrant(key, g) }
	base := "/api/v1/cases/" + id + "/containment"
	send := func(method, path, body string, who *http.Cookie, want int) string {
		t.Helper()
		res := doRequest(f.server, method, path, body, who, true)
		if res.Code != want {
			t.Fatalf("%s %s = %d want %d %s", method, path, res.Code, want, res.Body)
		}
		for _, marker := range []string{"example-peer", "example-client", "example-boot", "example-observer", "credential", "private-error", "verification_key", "signedbinding", "signature", "protectionsnapshot"} {
			if strings.Contains(strings.ToLower(res.Body.String()), marker) {
				t.Fatal("exposed", marker)
			}
		}
		return res.Body.String()
	}
	send("GET", base, "", cookie, 404)
	send("GET", base, "", f.cookie, 404)
	if r := doRequest(f.server, "POST", base, "{}", cookie, false); r.Code != http.StatusForbidden {
		t.Fatal("missing header", r.Code)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	until := now.Add(10 * time.Minute)
	ref := c.DefinitionRef{Kind: c.IsolateHost, Direction: c.Apply, Platform: c.Windows, Version: 1}
	d, _ := c.Lookup(ref)
	target := c.TargetRef{ID: "example-asset", Revision: 1, Kind: c.Endpoint}
	identity := c.Identity{Kind: c.Endpoint, PeerID: "example-peer", ConfigDigest: [32]byte{1}, Endpoint: c.EndpointIdentity{
		AssetID: target.ID, ClientID: "example-client", OSBuild: "example-build", BootID: "example-boot", BootGeneration: 1, EnrolmentGeneration: 1}}
	protection := c.Protection{TenantID: "example-tenant", CaseID: id, Target: target, Identity: identity, Class: "windows_client", HostClass: "windows_client",
		Revision: 1, Independent: true, OwnerEnrolled: true, GroupsComplete: true, DependenciesClear: true, ObservedAt: now, ValidUntil: until,
		TransitivePrivilege: c.Clear, PrimaryGroupPrivilege: c.Clear, DomainController: c.Clear, FartexHost: c.Clear, ControlPlane: c.Clear,
		EndpointAgent: c.Clear, Responder: c.Clear, EmergencyAccess: c.Clear, Privileged: c.Clear, ServiceIdentity: c.Clear}
	h, _ := protection.Digest()
	visibleEvidence, hiddenEvidence := ledger.NewID(), ledger.NewID()
	execReachFixture(t, f, `INSERT INTO evidence(id,case_id,sha256,size_bytes,kind,original_name,source,stored_at,added_by)
		VALUES ($1,$2,repeat('a',64),12,'file','fixture','{"type":"upload"}','fixture','fixture')`, visibleEvidence, id)
	state := c.ObservedState{Target: target, Identity: identity, Control: d.Before, PathID: "example-path", StateDigest: [32]byte{2}, ObservedAt: now,
		ProtectRevision: 1, ProtectionDigest: h, EvidenceIDs: []string{visibleEvidence, hiddenEvidence, "example-evidence"}, DependencyIDs: []string{"example-dependency"}, ExceptionIDs: []string{"example-exception"}}
	slices.Sort(state.EvidenceIDs)
	scope := c.PolicyScope{TenantID: "example-tenant", CaseID: id, Target: target, Definition: ref, AuthorityRevision: 1, CredentialRevision: 1,
		Connected: true, Verified: true, ReadAuthorized: true, CaseOpen: true, Armed: true, StopGeneration: 1, CaseExpiresAt: until, IdentityExpiresAt: until, AuthorityExpiresAt: until, CredentialExpiresAt: until}
	receipt := ledger.NewID()
	execReachFixture(t, f, `INSERT INTO containment_inventory(id,case_id,scope,observed,protection,receipt,observer)
 VALUES($1,$2,$3,$4,$5,$6,'example-observer')`, receipt, id, scope, state, protection, c.QualificationReceipt{Definition: ref, Profile: d.QualificationProfile, Digest: [32]byte{3}})
	encode := func(v any) string {
		b, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}
		return string(b)
	}
	reg := encode(map[string]any{"receipt_id": receipt, "target": target, "definition": ref, "expected_revision": 0})
	send("POST", base+"/targets", reg, cookie, 404)
	send("POST", base+"/targets", reg, owner, 201)
	delegate := func(person, right string, revision int, expires time.Time) {
		send("POST", base+"/delegations", encode(map[string]any{"operator_id": person, "target_id": target.ID, "class": protection.Class, "definition": ref, "right": right, "expires_at": expires, "expected_revision": revision}), owner, 204)
	}
	delegate(user, "request", 0, until)
	send("GET", base, "", approve, 404)
	delegate(reviewer, "approve", 0, until)
	send("GET", base, "", nil, 401)
	execReachFixture(t, f, "UPDATE operators SET name=' OPERATOR ' WHERE id=$1", reviewer)
	send("GET", base, "", approve, 404)
	execReachFixture(t, f, "UPDATE operators SET name='example-reviewer' WHERE id=$1", reviewer)
	execReachFixture(t, f, "INSERT INTO containment_admission_profiles(receipt) SELECT receipt FROM containment_inventory")
	if body := send("GET", base+"/targets", "", cookie, 200); !strings.Contains(body, target.ID) {
		t.Fatal("missing qualified choice", body)
	}
	for _, path := range []string{base, base + "/targets"} {
		for _, query := range []string{"limit=0", "limit=101", "limit=x", "limit=1&limit=2", "after=", "after=" + strings.Repeat("a", 513), "other=x"} {
			send("GET", path+"?"+query, "", cookie, 400)
		}
		send("GET", path+"?limit=100", "", cookie, 200)
		send("GET", path+"?after="+strings.Repeat("a", 512), "", cookie, 409)
		send("DELETE", path, "", cookie, 405)
	}
	send("GET", "/api/v1/cases/not-a-uuid/containment", "", cookie, 404)
	send("GET", base+"/not-an-operation/history", "", cookie, 404)
	send("POST", base+"/not-a-uuid/adopt", "{}", cookie, 404)
	send("GET", base+"/"+ledger.NewID()+"/decision", "", cookie, 405)
	send("POST", base+"/targets", strings.Replace(reg, receipt, "invalid", 1), owner, 400)
	proposal := c.ProposalInput{Definition: ref, Target: target, Reason: c.HarmfulPath, EvidenceIDs: state.EvidenceIDs}
	denials := func() int {
		t.Helper()
		var n int
		if err := f.db.QueryRow(t.Context(), "SELECT count(*) FROM containment_audit WHERE event='scope_denied'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := denials()
	send("POST", base, encode(proposal), approve, 404)
	if denials() != before+1 {
		t.Fatal("missing approval-only scope refusal")
	}
	other := proposal
	other.Target.ID = "example-other"
	send("POST", base, encode(other), cookie, 404)
	if err := f.db.QueryRow(t.Context(), "SELECT count(*) FROM containment_audit WHERE event='scope_denied' AND actor=$1", user).Scan(&before); err != nil || before == 0 {
		t.Fatal("missing out-of-scope target refusal")
	}
	for _, method := range []string{"POST", "GET"} {
		body := ""
		want := 200
		if method == "POST" {
			body, want = encode(proposal), 201
		}
		data := send(method, base, body, cookie, want)
		if !strings.Contains(data, visibleEvidence) || strings.Contains(data, hiddenEvidence) || strings.Contains(data, "example-evidence") {
			t.Fatal("wrong proposal evidence visibility", method, data)
		}
	}
	var request string
	if err = f.db.QueryRow(t.Context(), "SELECT id FROM containment_requests WHERE case_id=$1", id).Scan(&request); err != nil {
		t.Fatal(err)
	}
	path := base + "/" + request
	stale := fmt.Sprintf(`{"revision":2,"digest":"%064x"}`, 1)
	proposalDigest, err := c.ProposalDigest(c.PreviewInput{TenantID: scope.TenantID, CaseID: id, RequestID: request, ProposalID: request, Revision: 1, ProposalRevision: 1, Proposal: proposal})
	if err != nil {
		t.Fatal(err)
	}
	send("POST", path+"/preview", fmt.Sprintf(`{"revision":2,"digest":"%x"}`, proposalDigest), cookie, 409)
	send("POST", path+"/preview", strings.Replace(stale, `"revision":2`, `"revision":1`, 1), cookie, 409)
	send("POST", path+"/preview", stale, cookie, 409)
	send("POST", path+"/decision", strings.Replace(stale, "{", `{"kind":"approve",`, 1), approve, 409)
	preview, err := c.BuildPreview(c.PreviewInput{Proposal: proposal, TenantID: scope.TenantID, CaseID: id, RequestID: request, RequesterID: user, ProposalID: request, Revision: 2, ProposalRevision: 1, Observed: state, PolicyDigest: [32]byte{1}, CatalogueDigest: c.CatalogueDigest(), QualificationDigest: [32]byte{3}, AuthorityRevision: 1, CredentialRevision: 1, CreatedAt: now, ApprovalExpiresAt: now.Add(time.Minute), DispatchExpiresAt: now.Add(time.Minute), CaseExpiresAt: until, AuthorityExpiresAt: until, IdentityExpiresAt: until, CredentialExpiresAt: until})
	if err != nil {
		t.Fatal(err)
	}
	execReachFixture(t, f, "UPDATE containment_requests SET preview=$1,revision=2,requester_revision=1,status='awaiting_approval',stop_generation=1 WHERE id=$2", preview, request)
	send("GET", base, "", approve, 200)
	send("GET", path+"/history", "", approve, 200)
	decision := strings.Replace(stale, "{", `{"kind":"approve",`, 1)
	send("POST", path+"/decision", decision, approve, 409)
	digest, _ := preview.Digest()
	decision = fmt.Sprintf(`{"kind":"approve","revision":2,"digest":"%x"}`, digest)
	send("POST", path+"/decision", strings.Replace(decision, `"revision":2`, `"revision":1`, 1), approve, 409)
	send("POST", path+"/decision", strings.Replace(decision, "{", `{"revision":1,`, 1), approve, 400)
	send("POST", path+"/decision", strings.Replace(decision, "{", `{"url":"https://example.invalid",`, 1), approve, 400)
	signer := f.server.backend.ContainmentSigner
	f.server.backend.ContainmentSigner = nil
	send("POST", path+"/decision", decision, approve, 503)
	var n int
	if err = f.db.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM containment_jobs)+(SELECT count(*) FROM containment_grants)+(SELECT count(*) FROM containment_decisions)+(SELECT count(*) FROM containment_dispatches)`).Scan(&n); err != nil || n != 0 || calls != 0 {
		t.Fatal("stale request reached signer or executor", err, n, calls)
	}
	refusal := strings.Replace(decision, "approve", "refuse", 1)
	send("POST", path+"/decision", strings.Replace(refusal, `"revision":2`, `"revision":1`, 1), approve, 409)
	send("POST", path+"/decision", strings.Replace(refusal, fmt.Sprintf("%x", digest), fmt.Sprintf("%064x", 1), 1), approve, 409)
	send("POST", path+"/decision", refusal, approve, 200)
	var original, cancelled struct {
		ID       string `json:"request_id"`
		Revision int64  `json:"revision"`
		Digest   string `json:"digest"`
	}
	if err = json.Unmarshal([]byte(send("POST", base, encode(proposal), cookie, 201)), &original); err != nil || original.ID == "" || original.Digest == "" || original.Revision != 1 {
		t.Fatal("missing proposal binding", err)
	}
	cancel := encode(map[string]any{"kind": "cancel", "revision": original.Revision, "digest": original.Digest})
	if err = json.Unmarshal([]byte(send("POST", base+"/"+original.ID+"/decision", cancel, cookie, 200)), &cancelled); err != nil || cancelled != original {
		t.Fatal("lost cancellation binding", err, cancelled)
	}
	f.server.backend.ContainmentSigner = signer
	var page struct {
		Next string `json:"next"`
	}
	if err = json.Unmarshal([]byte(send("GET", base+"?limit=1", "", cookie, 200)), &page); err != nil || len(page.Next) < 2 {
		t.Fatal("missing continuation", err)
	}
	send("GET", base+"?after="+page.Next, "", cookie, 200)
	replacement := "A"
	if page.Next[0] == 'A' {
		replacement = "B"
	}
	send("GET", base+"?after="+replacement+page.Next[1:], "", cookie, 409)
	send("GET", base+"/targets?after="+page.Next, "", cookie, 409)
	send("GET", base+"?after="+page.Next, "", approve, 409)
	checkContainmentTransitions(t, f, preview, user, reviewer, cookie, approve, send)
	checkContainmentReplyScope(t, f, id, user, cookie, visibleEvidence)
	if err = f.db.QueryRow(t.Context(), `SELECT count(*) FROM case_events WHERE case_id=$1 AND type='containment.updated'`, id).Scan(&n); err != nil || n == 0 {
		t.Fatal("missing invalidations", err)
	}
	fastStream(t)
	// Neither an undelegated target nor a request from a different case
	// can yield even an empty invalidation during replay.
	otherCase := f.createCase("Other")["id"].(string)
	seedReachTarget(t, f, reach.Scope{CaseID: otherCase, TenantID: "example-tenant", PolicyRevision: 1, Target: reach.Target{ID: "fixture", ProfileID: "brokered:fixture", Operation: "read"}}, user, reviewer)
	for _, hidden := range []struct {
		caseID string
		input  c.ProposalInput
	}{{id, other}, {otherCase, proposal}} {
		hiddenID := ledger.NewID()
		execReachFixture(t, f, `INSERT INTO containment_requests(id,case_id,proposal,requester_id,session_id,status)
			VALUES($1,$2,$3,$4,gen_random_uuid(),'proposed')`, hiddenID, hidden.caseID, hidden.input, user)
		execReachFixture(t, f, `INSERT INTO case_events(case_id,type,payload) VALUES($1,'containment.updated',$2)`, id, map[string]string{"request_id": hiddenID})
		send("GET", base+"/"+hiddenID+"/history", "", approve, 404)
	}
	execReachFixture(t, f, `INSERT INTO case_events(case_id,type,payload) VALUES($1,'case.created','{}')`, id)
	f.cookie = approve
	f.start(0, 0)
	stream := f.openStream(id, "")
	nextContainment := func(stream *sseStream, want string) {
		t.Helper()
		timeout := time.After(3 * time.Second)
		for {
			select {
			case msg, open := <-stream.events:
				if !open {
					t.Fatal("early end of stream")
				}
				if strings.HasPrefix(msg.Type, "containment.") {
					if msg.Type != want || msg.Data != "{}" {
						t.Fatalf("unexpected event %+v", msg)
					}
					return
				}
			case <-timeout:
				t.Fatal("missing", want)
			}
		}
	}
	for range n {
		nextContainment(stream, "containment.updated")
	}
	if msg, ok := stream.next(t, 3*time.Second); !ok || msg.Type != "case.created" {
		t.Fatal("unexpected replay before case marker", msg)
	}
	delegate(reviewer, "approve", 1, time.Time{})
	nextContainment(stream, "containment.access_changed")
	replay := f.openStream(id, "1")
	if replay.response.StatusCode != 200 {
		t.Fatal("lost ordinary case access")
	}
	select {
	case <-time.After(150 * time.Millisecond):
	case msg := <-replay.events:
		if msg.Type != "reach.access_changed" {
			t.Fatal(msg)
		}
	}
	for {
		msg, ok := replay.next(t, 250*time.Millisecond)
		if !ok {
			break
		}
		if strings.HasPrefix(msg.Type, "containment.") {
			t.Fatal("revoked replay", msg)
		}
	}
	replay.cancel()
	send("GET", path+"/history", "", approve, 404)
	send("POST", path+"/decision", decision, approve, 404)
	switchURL := "/api/v1/containment/stop"
	stop := `{"phase":"stop","expected_generation":1}`
	propose := `{"phase":"propose_rearm","expected_generation":2}`
	send("POST", switchURL, stop, cookie, 404)
	send("POST", switchURL, propose, cookie, 404)
	execReachFixture(t, f, `INSERT INTO containment_stop_operators(operator_id,human_id,can_stop,can_rearm,owner_delegate,expires_at)
 SELECT operator_id,human_id,true,true,administrator,expires_at FROM containment_members WHERE operator_id IN ($1,$2)`, admin, reviewer)
	execReachFixture(t, f, "ALTER TABLE containment_audit ADD CONSTRAINT fixture_stop_outage CHECK(event<>'stop') NOT VALID")
	send("POST", switchURL, stop, owner, 200)
	execReachFixture(t, f, "ALTER TABLE containment_audit DROP CONSTRAINT fixture_stop_outage")
	execReachFixture(t, f, "INSERT INTO containment_reviews(generation,protection_current,uncertain_reviewed,expires_at) VALUES(2,true,true,now()+interval '1 minute')")
	var proposalID struct {
		ID string `json:"proposal_id"`
	}
	repair := `{"phase":"propose_audit_repair","expected_generation":2}`
	send("POST", switchURL, repair, cookie, 404)
	send("POST", switchURL, propose, approve, 409)
	if err = json.Unmarshal([]byte(send("POST", switchURL, repair, approve, 200)), &proposalID); err != nil || !ledger.ValidID(proposalID.ID) {
		t.Fatal("missing repair proposal", err)
	}
	confirm := fmt.Sprintf(`{"phase":"audit_repair","expected_generation":2,"proposal_id":"%s"}`, proposalID.ID)
	send("POST", switchURL, confirm, approve, 409)
	if body := send("POST", switchURL, confirm, owner, 200); !strings.Contains(body, `"active":true`) || !strings.Contains(body, `"generation":2`) {
		t.Fatal("repair must preserve stop", body)
	}
	proposalID.ID = ""
	if err = json.Unmarshal([]byte(send("POST", switchURL, propose, approve, 200)), &proposalID); err != nil || proposalID.ID == "" {
		t.Fatal("missing rearm proposal", err)
	}
	rearm := fmt.Sprintf(`{"phase":"rearm","expected_generation":2,"proposal_id":"%s"}`, proposalID.ID)
	send("POST", switchURL, rearm, cookie, 404)
	send("POST", switchURL, rearm, approve, 409)
	send("POST", switchURL, rearm, owner, 200)
	if err = f.db.QueryRow(t.Context(), "SELECT count(*) FROM containment_audit WHERE event='scope_denied'").Scan(&n); err != nil || n == 0 {
		t.Fatal("missing refusal", err)
	}
	execReachFixture(t, f, "REVOKE EXECUTE ON FUNCTION reach_evidence_visible(uuid,uuid[]) FROM fartex_api")
	send("GET", base, "", cookie, 503)
	execReachFixture(t, f, "GRANT EXECUTE ON FUNCTION reach_evidence_visible(uuid,uuid[]) TO fartex_api")
	execReachFixture(t, f, "REVOKE EXECUTE ON FUNCTION containment_read(uuid,uuid,bytea,text,text,text,integer) FROM fartex_api")
	send("GET", base, "", cookie, 503)
}

func checkContainmentReplyScope(t *testing.T, f *dbFixture, id, user string, cookie *http.Cookie, evidenceID string) {
	t.Helper()
	ctx := context.WithValue(t.Context(), sessionKey{}, auth.Session{Operator: auth.Operator{ID: user}})
	call := func(method, mode string) containmentCall {
		r := httptest.NewRequestWithContext(ctx, method, "/", nil)
		r.SetPathValue("id", id)
		r.AddCookie(cookie)
		x, ok := f.server.containmentCall(httptest.NewRecorder(), r, mode)
		if !ok || x.scope == "" {
			t.Fatal("missing authority")
		}
		return x
	}
	read, write := call("GET", "read"), call("POST", "write")
	execReachFixture(t, f, "UPDATE containment_inventory SET scope=jsonb_set(scope,'{AuthorityRevision}','2') WHERE case_id=$1", id)
	w := httptest.NewRecorder()
	read.reply(w, 200, "private-error", nil)
	if w.Code != 404 || strings.Contains(w.Body.String(), "private-error") {
		t.Error("read ignored scope change")
	}
	w = httptest.NewRecorder()
	write.reply(w, 200, "committed", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "committed") {
		t.Error("committed command masked by later scope change")
	}
	hidden := ledger.NewID()
	view := c.View{State: "approved", Verdict: c.Verdict{State: "unknown", EvidenceIDs: []string{evidenceID, hidden}}}
	w = httptest.NewRecorder()
	write.replyMutation(w, 200, view, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), evidenceID) || strings.Contains(w.Body.String(), hidden) {
		t.Fatal("incorrect verdict links", w.Body)
	}
	cancelled, cancel := context.WithCancel(write.Context)
	cancel()
	write.Context = cancelled
	w = httptest.NewRecorder()
	write.replyMutation(w, 200, view, nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), evidenceID) || strings.Contains(w.Body.String(), hidden) {
		t.Error("failed link lookup must preserve outcome and withhold references", w.Body)
	}
}

// Qualification is disabled. Use only the narrow test authority for these
// three successful responses. All routing, sessions, request selection,
// adoption and target permissions still use the real database.
type fixtureHTTPAuthority struct {
	ContainmentAuthority
	preview             c.Preview
	reviewer, clearance string
}

func (a fixtureHTTPAuthority) PrepareContainment(_ context.Context, id, request string, actor c.Actor, observed c.ObservedState) (c.Preview, error) {
	p := a.preview.Input
	if id != p.CaseID || request != p.RequestID || actor.OperatorID != p.RequesterID || observed.Target != p.Proposal.Target {
		return c.Preview{}, errors.New("private-error: wrong preview binding")
	}
	return a.preview, nil
}

func (a fixtureHTTPAuthority) DecideContainment(ctx context.Context, id string, actor c.Actor, in c.DecisionInput, signer ledger.ContainmentSigner) (c.View, error) {
	p := a.preview.Input
	h, err := a.preview.Digest()
	if err != nil || id != p.CaseID || actor.OperatorID != a.reviewer || in.Kind != c.Approve || in.RequestID != p.RequestID || in.Revision != p.Revision || in.Digest != h || signer == nil {
		return c.View{}, errors.New("private-error: wrong approval binding")
	}
	_, err = signer(ctx, c.Grant{Preview: a.preview, Approver: actor, OperationID: c.OperationID(h), JobID: ledger.NewID(),
		Incarnation: "fixture", StopGeneration: 1, ExpiresAt: p.ApprovalExpiresAt, RequesterDelegationRevision: 1, ApproverDelegationRevision: 1})
	return c.View{Preview: a.preview, State: "approved"}, err
}

func (a fixtureHTTPAuthority) RequestContainmentRecovery(_ context.Context, id, op string, actor c.Actor, clearance string) (c.View, error) {
	p := a.preview.Input
	h, _ := a.preview.Digest()
	if id != p.CaseID || actor.OperatorID != p.RequesterID || op != c.OperationID(h) || clearance != a.clearance {
		return c.View{}, errors.New("private-error: wrong recovery binding")
	}
	p.Proposal.Definition.Direction, p.Proposal.Reason, p.Proposal.ParentOperationID = c.Recover, c.OwnerClearance, op
	request := ledger.NewID()
	return c.View{State: "proposed", Preview: c.Preview{Input: c.PreviewInput{RequestID: request, ProposalID: request, RequesterID: actor.OperatorID,
		Proposal: p.Proposal, CaseID: id, TenantID: p.TenantID, Revision: 1, ProposalRevision: 1}}}, nil
}

func checkContainmentTransitions(t *testing.T, f *dbFixture, template c.Preview, user, reviewer string, cookie, approve *http.Cookie, send func(string, string, string, *http.Cookie, int) string) {
	t.Helper()
	p := template.Input
	id, request, run := p.CaseID, ledger.NewID(), ledger.NewID()
	execReachFixture(t, f, `INSERT INTO agent_runs(id,case_id,requested_by,status,finished_at) VALUES($1,$2,'operator','done',now())`, run, id)
	execReachFixture(t, f, `INSERT INTO containment_requests(id,case_id,proposal,run_id,lease_generation,status)
		VALUES($1,$2,$3,$4,1,'proposed')`, request, id, p.Proposal, run)
	p.RequestID, p.ProposalID, p.Revision = request, run, 1
	path := "/api/v1/cases/" + id + "/containment/" + request
	h, _ := c.ProposalDigest(p)
	body := send("POST", path+"/adopt", fmt.Sprintf(`{"revision":1,"digest":"%x"}`, h), cookie, 200)
	p.Revision++
	h, _ = c.ProposalDigest(p)
	if !strings.Contains(body, fmt.Sprintf("%x", h)) || !strings.Contains(body, user) {
		t.Fatal("wrong adoption", body)
	}
	p.Revision++
	preview, err := c.BuildPreview(p)
	if err != nil {
		t.Fatal(err)
	}
	clearance := ledger.NewID()
	backend := &f.server.backend
	authority, signer := backend.ContainmentAuthority, backend.ContainmentSigner
	defer func() { backend.ContainmentAuthority, backend.ContainmentSigner = authority, signer }()
	backend.ContainmentAuthority = fixtureHTTPAuthority{authority, preview, reviewer, clearance}
	body = send("POST", path+"/preview", fmt.Sprintf(`{"revision":2,"digest":"%x"}`, h), cookie, 200)
	h, _ = preview.Digest()
	if !strings.Contains(body, fmt.Sprintf("%x", h)) || !strings.Contains(body, "awaiting_approval") {
		t.Fatal("wrong preview", body)
	}
	execReachFixture(t, f, "UPDATE containment_requests SET preview=$1,revision=3,requester_revision=1,status='awaiting_approval',stop_generation=1 WHERE id=$2", preview, request)
	decision := fmt.Sprintf(`{"kind":"approve","revision":3,"digest":"%x"}`, h)
	backend.ContainmentSigner = func(context.Context, c.Grant) ([]byte, error) { return nil, errors.New("private-error") }
	send("POST", path+"/decision", decision, approve, 503)
	backend.ContainmentSigner = signer
	op := c.OperationID(h)
	if body = send("POST", path+"/decision", decision, approve, 200); !strings.Contains(body, op) || !strings.Contains(body, "approved") {
		t.Fatal("wrong approval", body)
	}
	// Model the persisted parent and owner receipt for the HTTP reader.
	// No job, admission, endpoint or executor is involved.
	execReachFixture(t, f, "INSERT INTO containment_decisions(request_id,kind,actor_id,at,revision,digest) VALUES($1,'approve',$2,now(),3,$3)", request, reviewer, h[:])
	execReachFixture(t, f, "INSERT INTO containment_grants(request_id,operation_id,job_id,binding,expires_at) VALUES($1,$2,gen_random_uuid(),'{}',$3)", request, op, p.ApprovalExpiresAt)
	execReachFixture(t, f, "UPDATE containment_requests SET status='approved' WHERE id=$1", request)
	execReachFixture(t, f, "INSERT INTO containment_parents(case_id,operation_id,applied_effect) VALUES($1,$2,'{}')", id, op)
	execReachFixture(t, f, "INSERT INTO containment_recovery_receipts(id,case_id,operation_id,receipt) VALUES($1,$2,$3,'{}')", clearance, id, op)
	execReachFixture(t, f, "INSERT INTO containment_clearances(case_id,operation_id,clearance,session_id,recovery_receipt_id) VALUES($1,$2,'{}',gen_random_uuid(),$3)", id, op, clearance)
	recover := fmt.Sprintf(`{"clearance_id":"%s"}`, clearance)
	send("POST", path+"/recover", recover, cookie, 404)
	execReachFixture(t, f, `INSERT INTO containment_targets SELECT case_id,target_id,jsonb_set(definition,'{direction}','"recover"'),revision,
		receipt_id,class,identity_binding,qualification,observer FROM containment_targets WHERE case_id=$1`, id)
	execReachFixture(t, f, `INSERT INTO containment_delegations SELECT case_id,target_id,jsonb_set(definition,'{direction}','"recover"'),operator_id,
		permission,class,revision,granted_by,expires_at FROM containment_delegations WHERE case_id=$1 AND operator_id=$2`, id, user)
	send("POST", path+"/recover", `{"clearance_id":"invalid"}`, cookie, 400)
	if body = send("POST", path+"/recover", recover, cookie, 201); !strings.Contains(body, op) || !strings.Contains(body, "proposed") {
		t.Fatal("wrong recovery parent", body)
	}
}
