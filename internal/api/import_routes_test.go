package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oguzhanf/fartex/internal/collector/brokered/importexport"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
	"github.com/oguzhanf/fartex/internal/reach"
)

const testImportProfile = "brokered:import-native-export"
const testImportOperation = "import-approved-staged-native-export"

func TestM2ImportRoutes(t *testing.T) {
	f := newDBFixture(t)
	staging := filepath.Join(t.TempDir(), "staging")
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	spool, err := OpenImportStaging(staging)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spool.Close() })
	key := strings.Repeat("fixture-key-", 4)
	keyFile := filepath.Join(t.TempDir(), "approval-key")
	if err := os.WriteFile(keyFile, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FARTEX_REACH_APPROVAL_KEY_FILE", keyFile)
	f.server.SetBackend(Backend{Auth: f.service, Ledger: f.apiDB, Evidence: f.store, ImportStaging: spool})
	when := time.Now().UTC().Truncate(time.Second)
	a := f.createCase("Export case A")["id"].(string)
	b := f.createCase("Export case B")["id"].(string)
	aPath, bPath := "/api/v1/cases/"+a, "/api/v1/cases/"+b
	source := "fixture-export"
	session, err := f.service.Authenticate(t.Context(), f.cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	actor := session.Operator.ID
	approver := ledger.NewID()
	otherCookie := secondReachSession(t, f, approver)
	template := reach.Scope{
		TenantID: "fixture-tenant", CaseID: a, PolicyRevision: 1,
		Target: reach.Target{ID: source, Revision: 1, ProfileID: testImportProfile, ProfileRevision: 1,
			Operation: testImportOperation, Purpose: "investigate", Source: source, Boundary: "fixture-stream",
			Destination: "local-staged-export", Peer: "private-staging-root",
			CredentialBinding: "local-read-capability", CredentialRevision: 1},
		WindowStart: when.Add(-time.Hour), WindowEnd: when, ExpiresAt: when.Add(time.Hour),
		Limits: reach.Limits{Requests: 1, Pages: 1, Objects: 1, Bytes: 8 << 20, Deadline: time.Minute, Concurrent: 1},
	}
	seedReachTarget(t, f, template, actor, approver)
	template.CaseID = b
	seedReachTarget(t, f, template, actor, approver)
	execReachFixture(t, f, `UPDATE reach_targets SET authority=jsonb_set(authority,'{owner}','"fixture-owner"')`)

	payload := []byte(`{"event":"login","result":"success"}`)
	meta := map[string]any{
		"source": source, "format": "json", "classes": []string{"login"}, "size_bytes": len(payload),
		"sha256": sha(payload), "source_receipt": "source-ref-fixture",
		"window_start": when.Add(-time.Minute), "window_end": when, "exported_at": when,
	}
	upload := func(p string, data []byte, name string, overrides map[string]any, cookie *http.Cookie, header bool) *httptest.ResponseRecorder {
		t.Helper()
		fields := make(map[string]any)
		for key, value := range meta {
			fields[key] = value
		}
		for key, value := range overrides {
			fields[key] = value
		}
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		field, err := m.CreateFormField("metadata")
		if err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(field).Encode(fields); err != nil {
			t.Fatal(err)
		}
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", `form-data; name="file"; filename="`+name+`"`)
		part, err := m.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := m.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", p+"/staged-imports", &body)
		req.Host = "127.0.0.1"
		req.Header.Set("Content-Type", m.FormDataContentType())
		if header {
			req.Header.Set(requestHeader, "1")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp := httptest.NewRecorder()
		f.server.ServeHTTP(resp, req)
		return resp
	}
	t.Run("session", func(t *testing.T) {
		assertError(t, upload(aPath, payload, "fixture.json", nil, nil, true), 401, "unauthorized")
		assertError(t, upload(aPath, payload, "fixture.json", nil, f.cookie, false), 403, "request_header")
	})
	execReachFixture(t, f, `INSERT INTO reach_import_sources(case_id,source_id,classes) VALUES ($1,$3,ARRAY['login']),($2,$3,ARRAY['login'])`, a, b, source)
	t.Run("wrong_case_or_operator", func(t *testing.T) {
		c := f.createCase("Unregistered export case")["id"].(string)
		assertError(t, upload("/api/v1/cases/"+c, payload, "fixture.json", nil, f.cookie, true), 404, "not_found")
		assertError(t, upload(aPath, payload, "fixture.json", nil, otherCookie, true), 404, "not_found")
		assertError(t, upload(aPath, payload, "fixture.json", map[string]any{"source": "wrong-source"}, f.cookie, true), 404, "not_found")
		assertError(t, upload(aPath, payload, "fixture.json", map[string]any{"classes": []string{"other"}}, f.cookie, true), 404, "not_found")
	})
	t.Run("cap_hash_format_size", func(t *testing.T) {
		assertError(t, upload(aPath, bytes.Repeat([]byte("x"), (8<<20)+1), "fixture.json", nil, f.cookie, true), 413, "too_large")
		assertError(t, upload(aPath, payload, "fixture.json", map[string]any{"size_bytes": (8 << 20) + 1}, f.cookie, true), 413, "too_large")
		for _, overrides := range []map[string]any{
			{"sha256": strings.Repeat("a", 64)}, {"format": "zip"}, {"size_bytes": 1},
			{"format": "raw"}, {"source_receipt": "../../private"}, {"path": "https://example.invalid/export"},
		} {
			assertError(t, upload(aPath, payload, "fixture.json", overrides, f.cookie, true), 400, "bad_request")
		}
		files, err := os.ReadDir(staging)
		if err != nil || len(files) != 1 || files[0].Name() != importPendingDir {
			t.Fatalf("rejected uploads left spool files: %v, %v", files, err)
		}
		partial, err := os.ReadDir(filepath.Join(staging, importPendingDir))
		if err != nil || len(partial) != 0 {
			t.Fatalf("rejected uploads left partial files: %v, %v", partial, err)
		}
	})
	var staged string
	t.Run("path_like_name_is_inert", func(t *testing.T) {
		response := upload(aPath, payload, "../../fixture-leak-probe.exe", nil, f.cookie, true)
		if response.Code != http.StatusCreated {
			t.Fatalf("stage = %d %s", response.Code, response.Body)
		}
		view := decodeJSON(t, response)
		staged, _ = view["staged_id"].(string)
		if len(staged) != 64 || len(view) != 2 || view["expires_at"] == nil {
			t.Fatalf("stage view = %v", view)
		}
		for _, hidden := range []string{"fixture-leak-probe", staging, "source-ref-fixture", sha(payload)} {
			if strings.Contains(response.Body.String(), hidden) {
				t.Fatalf("stage response exposed %q", hidden)
			}
		}
		files, err := os.ReadDir(staging)
		if err != nil || len(files) != 2 || files[0].Name() != importPendingDir || files[1].Name() != staged {
			t.Fatalf("spool = %v, %v", files, err)
		}
		if f.count(`SELECT count(*) FROM reach_staged_imports WHERE stage_id=$1 AND receipt->>'suspected_filename'='true'`, staged) != 1 {
			t.Fatal("path-like filename did not receive a safe suspicion flag")
		}
	})
	if staged == "" {
		return
	}
	propose := func(p, data string, cookie *http.Cookie) *httptest.ResponseRecorder {
		return doRequest(f.server, "POST", p+"/reach-requests", data, cookie, true)
	}
	stageBody, _ := json.Marshal(map[string]string{"staged_id": staged})
	t.Run("another_case_and_direct_source", func(t *testing.T) {
		assertError(t, propose(bPath, string(stageBody), f.cookie), 404, "not_found")
		assertError(t, propose(aPath, string(stageBody), otherCookie), 404, "not_found")
		assertError(t, propose(aPath, `{"staged_id":"../../untrusted"}`, f.cookie), 404, "not_found")
		assertError(t, propose(aPath, `{"staged_id":"`+staged+`","target_id":""}`, f.cookie), 400, "bad_request")
		assertError(t, propose(aPath, `{"staged_id":"`+staged+`","staged_id":"`+staged+`"}`, f.cookie), 400, "bad_request")
		for _, id := range []string{source, staged} {
			b, _ := json.Marshal(map[string]any{"target_id": id, "profile_id": testImportProfile,
				"window_start": meta["window_start"], "window_end": meta["window_end"]})
			assertError(t, propose(aPath, string(b), f.cookie), 403, "reach_denied")
		}
		if got := f.count(`SELECT count(*) FROM reach_requests WHERE case_id IN ($1,$2)`, a, b); got != 0 {
			t.Fatalf("refused staging proposals still produced %d requests", got)
		}
	})
	var requestID string
	t.Run("staged_id_only", func(t *testing.T) {
		response := propose(aPath, string(stageBody), f.cookie)
		if response.Code != http.StatusCreated {
			t.Fatalf("propose = %d %s", response.Code, response.Body)
		}
		view := decodeJSON(t, response)
		requestID, _ = view["id"].(string)
		if view["state"] != "pending" {
			t.Fatalf("missing pending request: %v", view)
		}
		for _, hidden := range []string{"fixture-leak-probe", staging, "source-ref-fixture", sha(payload)} {
			if strings.Contains(response.Body.String(), hidden) {
				t.Fatalf("proposal exposed %q", hidden)
			}
		}
		assertError(t, propose(aPath, string(stageBody), f.cookie), 403, "reach_denied")
	})
	if requestID == "" {
		return
	}
	t.Run("agent_refused", func(t *testing.T) {
		roles := ledgertest.RolesFor(t, f.db)
		run, created, err := f.apiDB.StartInvestigation(t.Context(), a, session.Operator.Name)
		if err != nil || !created {
			t.Fatalf("start investigation = %v, %v", created, err)
		}
		worker := "fixture-agent"
		job, err := roles.Agents.ClaimJob(t.Context(), []string{ledger.JobInvestigate}, worker)
		if err != nil || job == nil {
			t.Fatalf("claim investigation = %v, %v", job, err)
		}
		if _, ok, err := roles.Agents.BeginAgentRun(t.Context(), run.ID); err != nil || !ok {
			t.Fatalf("begin investigation = %v, %v", ok, err)
		}
		lease, err := roles.Agents.AgentReachLease(t.Context(), run.ID)
		if err != nil {
			t.Fatal(err)
		}
		choices, err := roles.Agents.AgentReachChoices(t.Context(), lease)
		if err != nil || len(choices) != 0 {
			t.Fatalf("agent import choices = %v, %v", choices, err)
		}
		scope, err := f.apiDB.ResolveImport(t.Context(), a, actor, staged)
		if err != nil {
			t.Fatal(err)
		}
		agentReach := ledger.NewReach(roles.Agents, reach.GoPolicy{Revision: 1}, nil)
		if _, err := agentReach.RequestReach(t.Context(), scope, lease, ""); !errors.Is(err, reach.ErrDenied) {
			t.Fatalf("agent import request = %v", err)
		}
		if _, err := roles.Agents.Exec(t.Context(), `SELECT reach_resolve_import($1,$2,$3)`, a, actor, staged); err == nil {
			t.Fatal("agent queried the staging resolver")
		}
	})
	t.Run("approval_and_lease_bound_receipt", func(t *testing.T) {
		path := aPath + "/reach-requests/" + requestID
		assertError(t, doRequest(f.server, "POST", path+"/approve", `{"revision":1}`, f.cookie, true), 403, "reach_denied")
		approved := doRequest(f.server, "POST", path+"/approve", `{"revision":1}`, otherCookie, true)
		if approved.Code != 200 {
			t.Fatalf("approve staged import = %d %s", approved.Code, approved.Body)
		}
		conn := importConnectorDB(t, f)
		brokerLedger := ledger.NewBrokered(conn, reach.GoPolicy{Revision: 1}, []byte(key), evidence.CustodyVerificationKey{})
		attempt, err := brokerLedger.ClaimBrokered(t.Context(), "fixture-import-worker")
		if err != nil || attempt == nil {
			t.Fatalf("claim staged import = %v, %v", attempt, err)
		}
		loaded, receipt, err := brokerLedger.LoadImport(t.Context(), attempt.Execution)
		if err != nil || receipt.StageID != staged || receipt.StageSHA256 != sha(payload) ||
			loaded.Scope != attempt.Scope || loaded.Deadline.IsZero() || !loaded.Deadline.Equal(attempt.Deadline) {
			t.Fatalf("protected receipt binding failed: %v", err)
		}
		wrong := attempt.Execution
		wrong.LeaseGeneration++
		if _, _, err := brokerLedger.LoadImport(t.Context(), wrong); !errors.Is(err, reach.ErrDenied) {
			t.Fatalf("wrong lease loaded a receipt: %v", err)
		}
		broker, err := importexport.NewBroker(staging, brokerLedger.LoadImport)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = broker.Close() })
		connection, err := broker.Open(t.Context(), attempt.Execution)
		if err != nil {
			t.Fatalf("open approved local capability: %v", err)
		}
		defer connection.Close()
		_, before, err := f.apiDB.ReachCaseAccess(t.Context(), a, actor)
		if err != nil {
			t.Fatal(err)
		}
		execReachFixture(t, f, `UPDATE reach_import_sources SET classes=ARRAY['other'] WHERE case_id=$1`, a)
		_, after, err := f.apiDB.ReachCaseAccess(t.Context(), a, actor)
		if err != nil || before == after {
			t.Fatalf("class withdrawal did not change case access fingerprint: %v", err)
		}
		if _, _, err := brokerLedger.LoadImport(t.Context(), attempt.Execution); !errors.Is(err, reach.ErrDenied) {
			t.Fatalf("class withdrawal left receipt accessible: %v", err)
		}
		execReachFixture(t, f, `UPDATE reach_import_sources SET classes=ARRAY['login'] WHERE case_id=$1`, a)
		revoked := doRequest(f.server, "POST", path+"/revoke", "", f.cookie, true)
		if revoked.Code != 200 {
			t.Fatalf("revoke staged import = %d %s", revoked.Code, revoked.Body)
		}
		if _, _, err := brokerLedger.LoadImport(t.Context(), attempt.Execution); !errors.Is(err, reach.ErrDenied) {
			t.Fatalf("revoked lease loaded a receipt: %v", err)
		}
	})
	t.Run("expired_id", func(t *testing.T) {
		execReachFixture(t, f, `UPDATE reach_staged_imports SET expires_at=clock_timestamp()-interval '1 minute' WHERE stage_id=$1`, staged)
		assertError(t, propose(aPath, string(stageBody), f.cookie), 404, "not_found")
		if _, err := os.Stat(staging + "/" + staged); !os.IsNotExist(err) {
			t.Fatalf("expired spool file remains: %v", err)
		}
	})
}

func importConnectorDB(t *testing.T, f *dbFixture) *ledger.DB {
	t.Helper()
	role := ledger.RoleConnectors
	if err := ledger.SetRolePasswords(t.Context(), f.db.Pool, map[string]string{role: ledgertest.TestRolePassword(role)}); err != nil {
		t.Fatal(err)
	}
	roles := ledgertest.Roles{Owner: f.db}
	pool, err := pgxpool.NewWithConfig(t.Context(), roles.RoleConfig(role))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &ledger.DB{Pool: pool}
}

func TestM2BrokeredDownloadRoute(t *testing.T) {
	f := newDBFixture(t)
	brokeredDir := filepath.Join(t.TempDir(), "published")
	writer, err := evidence.OpenAcquisitionStore(brokeredDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	downloadStore, err := evidence.OpenReadOnly(brokeredDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = downloadStore.Close() })
	f.server.SetBackend(Backend{Auth: f.service, Ledger: f.apiDB, Evidence: f.store, BrokeredEvidence: downloadStore})
	at := time.Now().UTC().Truncate(time.Second)
	caseID := f.createCase("Brokered evidence")["id"].(string)
	other := f.createCase("Unrelated evidence")["id"].(string)
	operator, err := f.service.Authenticate(t.Context(), f.cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	actor, approver := operator.Operator.ID, ledger.NewID()
	otherCookie := secondReachSession(t, f, approver)
	target := reach.Target{ID: "fixture-logs", Revision: 1, ProfileID: "brokered:fixture-logs", ProfileRevision: 1,
		Operation: "read", Purpose: "investigate", Source: "fixture-log", Boundary: "fixture-stream",
		Destination: "fixture.invalid", Peer: "fixture-peer", CredentialBinding: "fixture-binding", CredentialRevision: 1}
	scope := reach.Scope{TenantID: "fixture-tenant", CaseID: caseID, PolicyRevision: 1, Target: target,
		WindowStart: at.Add(-time.Hour), WindowEnd: at, ExpiresAt: at.Add(time.Hour),
		Limits: reach.Limits{Requests: 1, Pages: 1, Objects: 1, Bytes: 4096, Deadline: time.Minute, Concurrent: 1}}
	seedReachTarget(t, f, scope, actor, approver)
	scope.CaseID = other
	seedReachTarget(t, f, scope, actor, approver)
	scope.CaseID = caseID
	svc := ledger.NewReach(f.apiDB, reach.GoPolicy{Revision: 1}, []byte(strings.Repeat("k", 32)))
	request, err := svc.RequestReach(t.Context(), scope, reach.Actor{ID: actor}, "")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := svc.ApproveReach(t.Context(), caseID, request.ID, request.Revision, reach.Actor{ID: approver})
	if err != nil {
		t.Fatal(err)
	}
	ordinary, restricted := seedReachProgress(t, f, caseID, grant.CollectionID, at, []byte("synthetic restricted payload"))
	if _, _, err := writer.Put(t.Context(), strings.NewReader("fixture"), 1024); err != nil {
		t.Fatal(err)
	}
	path := func(c, id string) string {
		return "/api/v1/cases/" + c + "/brokered-evidence/" + id + "/content"
	}
	get := func(c, id string, cookie *http.Cookie) *httptest.ResponseRecorder {
		return doRequest(f.server, "GET", path(c, id), "", cookie, false)
	}
	t.Run("session_and_separate_permission", func(t *testing.T) {
		assertError(t, get(caseID, ordinary, nil), 401, "unauthorized")
		assertError(t, get(caseID, ordinary, f.cookie), 404, "not_found")
	})
	execReachFixture(t, f, `INSERT INTO brokered_download_permissions(case_id,target_id,profile_id,actor_id)
		VALUES ($1,$2,$3,$4)`, caseID, target.ID, target.ProfileID, actor)
	t.Run("case_operator_and_restricted", func(t *testing.T) {
		assertError(t, get(other, ordinary, f.cookie), 404, "not_found")
		assertError(t, get(caseID, ordinary, otherCookie), 404, "not_found")
		assertError(t, get(caseID, restricted, f.cookie), 404, "not_found")
		agents := ledgertest.RolesFor(t, f.db).Agents
		if _, err := agents.Exec(t.Context(), `SELECT brokered_read_download($1,$2,$3,false)`, caseID, actor, ordinary); err == nil {
			t.Fatal("agent role accessed the audited download function")
		}
	})
	auditCount := func() int {
		return f.count(`SELECT count(*) FROM audit_log WHERE action='brokered.download' AND object_id=$1 AND actor=$2`, ordinary, actor)
	}
	t.Run("permission_withdrawn_before_audit", func(t *testing.T) {
		downloadStore.SetAfterVerifyHook(func(string) {
			execReachFixture(t, f, `DELETE FROM brokered_download_permissions WHERE case_id=$1 AND actor_id=$2`, caseID, actor)
		})
		defer downloadStore.SetAfterVerifyHook(nil)
		assertError(t, get(caseID, ordinary, f.cookie), 404, "not_found")
		execReachFixture(t, f, `INSERT INTO brokered_download_permissions(case_id,target_id,profile_id,actor_id)
			VALUES ($1,$2,$3,$4)`, caseID, target.ID, target.ProfileID, actor)
		if auditCount() != 0 {
			t.Fatal("withdrawn download received an admission audit")
		}
	})
	t.Run("audit_failure_prevents_download", func(t *testing.T) {
		execReachFixture(t, f, `CREATE FUNCTION fixture_fail_download_audit() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN IF NEW.action='brokered.download' THEN RAISE EXCEPTION 'fixture audit unavailable'; END IF; RETURN NEW; END $$`)
		execReachFixture(t, f, `CREATE TRIGGER fixture_fail_download_audit BEFORE INSERT ON audit_log
			FOR EACH ROW EXECUTE FUNCTION fixture_fail_download_audit()`)
		assertError(t, get(caseID, ordinary, f.cookie), 503, "unavailable")
		execReachFixture(t, f, `DROP TRIGGER fixture_fail_download_audit ON audit_log`)
		if auditCount() != 0 {
			t.Fatal("failed audit transaction committed a receipt")
		}
	})
	t.Run("audited_attachment", func(t *testing.T) {
		assertError(t, doRequest(f.server, "HEAD", path(caseID, ordinary), "", f.cookie, false), 405, "method_not_allowed")
		if auditCount() != 0 {
			t.Fatal("HEAD admitted a download")
		}
		response := get(caseID, ordinary, f.cookie)
		if response.Code != 200 || response.Body.String() != "fixture" ||
			response.Header().Get("Content-Type") != "application/octet-stream" ||
			response.Header().Get("X-Content-Type-Options") != "nosniff" ||
			response.Header().Get("Cache-Control") != "no-store" ||
			response.Header().Get("Content-Disposition") != `attachment; filename="evidence-`+ordinary+`.bin"` {
			t.Fatalf("content = %d %q %v", response.Code, response.Body, response.Header())
		}
		if auditCount() != 1 {
			t.Fatal("authorized download did not produce an operator audit receipt")
		}
	})
	t.Run("damaged_original", func(t *testing.T) {
		stored := filepath.Join(brokeredDir, evidence.StoredPath(sha([]byte("fixture"))))
		if err := os.Chmod(stored, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, damaged := range []string{"damaged", "short"} {
			if err := os.WriteFile(stored, []byte(damaged), 0o600); err != nil {
				t.Fatal(err)
			}
			assertError(t, get(caseID, ordinary, f.cookie), 409, "integrity")
		}
		if auditCount() != 1 {
			t.Fatal("damaged original was admitted")
		}
	})
}
