package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

func TestReachRestoreCancellation(t *testing.T) {
	row := ledger.ReachRequestView{State: "cancelled", CanApprove: true, CanRequest: true}
	row.Reason = "Fixture request"
	view := showReachRequest(row, "operator")
	if view.State != "cancelled" || view.CancellationReason != "Cancelled after restore — request again" ||
		view.Reason != row.Reason || view.CanApprove || view.CanDeny || view.CanRevoke {
		t.Fatalf("unexpected restored request: %+v", view)
	}
	row.State = "pending"
	if showReachRequest(row, "operator").CancellationReason != "" {
		t.Fatal("pending request carries a cancellation reason")
	}
}

func TestM2ReachAPIEnforcesAuthority(t *testing.T) {
	fastStream(t)
	t.Setenv("FARTEX_REACH_APPROVAL_KEY_FILE", "")
	f := newDBFixture(t)
	f.start(10*time.Second, 10*time.Second)
	operator, err := f.service.Authenticate(t.Context(), f.cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	requester := operator.Operator.ID
	approver := ledger.NewID()
	approverCookie := secondReachSession(t, f, approver)
	caseA := f.createCase("Collection authority")["id"].(string)
	caseB := f.createCase("Different case")["id"].(string)
	caseC := f.createCase("Different tenant")["id"].(string)
	casePath := "/api/v1/cases/" + caseA
	requests := casePath + "/reach-requests"
	targets := casePath + "/collection-targets"
	label := "Logs " + string(rune(0x202e)) + "<img src=x>"
	reason := "Inspect " + string(rune(0x202e)) + "<script>"
	var at time.Time
	if err := f.db.QueryRow(t.Context(), `SELECT clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	at = at.UTC().Truncate(time.Second)
	targetID := ledger.NewID()
	profileID := "brokered:fixture-logs"
	ceiling := reach.Scope{
		TenantID: "tenant-fixture", CaseID: caseA, PolicyRevision: 1,
		Target: reach.Target{ID: targetID, Revision: 1, ProfileID: profileID, ProfileRevision: 1,
			Operation: "read", Purpose: "investigate", Destination: "collection.invalid", Peer: "fixture-peer",
			Source: label, Boundary: "fixture-stream", CredentialBinding: "synthetic-binding-private", CredentialRevision: 1},
		WindowStart: at.Add(-time.Hour), WindowEnd: at, ExpiresAt: at.Add(time.Hour),
		Limits: reach.Limits{Requests: 3, Pages: 3, Objects: 3, Bytes: 4096, Deadline: time.Second, Concurrent: 1},
	}
	seedReachTarget(t, f, ceiling, requester, approver)
	other := ceiling
	other.CaseID = caseB
	other.Target.ID = ledger.NewID()
	seedReachTarget(t, f, other, requester, approver)
	other.CaseID, other.TenantID = caseC, "other-fixture-tenant"
	seedReachTarget(t, f, other, approver, approver)
	body, err := json.Marshal(map[string]any{
		"target_id": targetID, "profile_id": profileID, "window_start": at.Add(-30 * time.Minute), "window_end": at, "reason": reason,
	})
	if err != nil {
		t.Fatal(err)
	}
	post := func(path, data string, cookie *http.Cookie) *httptest.ResponseRecorder {
		return doRequest(f.server, "POST", path, data, cookie, true)
	}
	t.Run("missing_session_or_header", func(t *testing.T) {
		assertError(t, post(requests, string(body), nil), 401, "unauthorized")
		assertError(t, doRequest(f.server, "POST", requests, string(body), f.cookie, false), 403, "request_header")
	})
	t.Run("spoofed_actor", func(t *testing.T) {
		for _, field := range []string{"actor", "requester_id", "run_id", "tenant_id", "case_id"} {
			forged := string(body[:len(body)-1]) + fmt.Sprintf(`,%q:%q}`, field, approver)
			assertError(t, post(requests, forged, f.cookie), 400, "bad_request")
		}
	})
	var requestID string
	t.Run("session_actor", func(t *testing.T) {
		response := post(requests, string(body), f.cookie)
		if response.Code != http.StatusCreated {
			t.Fatalf("create = %d %s", response.Code, response.Body)
		}
		created := decodeJSON(t, response)
		requestID, _ = created["id"].(string)
		if !ledger.ValidID(requestID) || created["requester_id"] != requester || created["run_id"] != nil || created["state"] != "pending" || created["revision"] != float64(1) {
			t.Fatalf("proposal = %v", created)
		}
		if got := f.count(`SELECT count(*) FROM reach_requests WHERE id=$1 AND requester_id=$2`, requestID, requester); got != 1 {
			t.Fatalf("session actor wrote %d proposals", got)
		}
	})
	if requestID == "" {
		return
	}
	decision := requests + "/" + requestID
	t.Run("hostile_text", func(t *testing.T) {
		listed := mustJSON(t, f, targets)
		choices := list(t, listed, "items")
		if len(choices) != 1 || choices[0].(map[string]any)["source"] != `Logs \u202e<img src=x>` {
			t.Fatalf("source text was not escaped: %v", listed)
		}
		listed = mustJSON(t, f, requests)
		items := list(t, listed, "items")
		if len(items) != 1 || items[0].(map[string]any)["reason"] != `Inspect \u202e<script>` {
			t.Fatalf("reason was not escaped: %v", listed)
		}
		for _, path := range []string{targets, requests} {
			response := f.do("GET", path, nil, "")
			if strings.Contains(response.Body.String(), "synthetic-binding-private") || strings.ContainsRune(response.Body.String(), 0x202e) {
				t.Fatalf("unsafe collection response: %s", response.Body)
			}
		}
	})
	t.Run("cross_case_and_tenant", func(t *testing.T) {
		wrongCase := "/api/v1/cases/" + caseB + "/reach-requests"
		assertError(t, post(wrongCase, string(body), f.cookie), 403, "reach_denied")
		assertError(t, post(wrongCase+"/"+requestID+"/deny", "", approverCookie), 404, "not_found")
		if got := f.count(`SELECT count(*) FROM reach_decisions WHERE request_id=$1`, requestID); got != 0 {
			t.Fatalf("wrong-case decision changed the pending request: %d decision rows", got)
		}
		wrongTenant := "/api/v1/cases/" + caseC
		assertError(t, f.do("GET", wrongTenant+"/collection-targets", nil, ""), 404, "not_found")
		assertError(t, post(wrongTenant+"/reach-requests", strings.Replace(string(body), targetID, other.Target.ID, 1), f.cookie), 404, "not_found")
	})
	t.Run("missing_key", func(t *testing.T) {
		assertError(t, post(decision+"/approve", `{"revision":1}`, approverCookie), 503, "reach_approval_unavailable")
		if got := f.count(`SELECT count(*) FROM jobs WHERE kind='reach.collect'`); got != 0 {
			t.Fatalf("pending proposal queued %d jobs", got)
		}
	})
	keyFile := filepath.Join(t.TempDir(), "synthetic-approval-key")
	if err := os.WriteFile(keyFile, []byte(strings.Repeat("key-", 8)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FARTEX_REACH_APPROVAL_KEY_FILE", keyFile)
	// Give this immutable backend its own listener for the signing phase.
	f.server = NewServer(f.apiDB, portalDir(t), at)
	f.server.SetBackend(Backend{Auth: f.service, Ledger: f.apiDB, Evidence: f.store})
	f.start(10*time.Second, 10*time.Second)
	t.Run("stale_preview", func(t *testing.T) {
		assertError(t, post(decision+"/approve", `{"revision":2}`, approverCookie), 409, "stale_preview")
		execReachFixture(t, f, `UPDATE reach_targets SET authority=jsonb_set(authority,'{scope,target,credential_revision}','2') WHERE case_id=$1`, caseA)
		assertError(t, post(decision+"/approve", `{"revision":1}`, approverCookie), 409, "stale_preview")
		execReachFixture(t, f, `UPDATE reach_targets SET authority=jsonb_set(authority,'{scope,target,credential_revision}','1') WHERE case_id=$1`, caseA)
		if got := f.count(`SELECT count(*) FROM jobs WHERE kind='reach.collect'`); got != 0 {
			t.Fatalf("stale preview queued %d jobs", got)
		}
	})
	t.Run("self_approval", func(t *testing.T) {
		execReachFixture(t, f, `UPDATE reach_memberships SET can_approve=true WHERE case_id=$1 AND actor_id=$2`, caseA, requester)
		assertError(t, post(decision+"/approve", `{"revision":1}`, f.cookie), 403, "reach_denied")
	})
	t.Run("stream_restore_cancellation", func(t *testing.T) {
		event := ledger.CaseEvent{CaseID: caseA, Type: "reach.cancelled_after_restore",
			Payload: json.RawMessage(fmt.Sprintf(`{"request_id":%q}`, requestID))}
		kind, payload, err := f.server.visibleCaseEvent(t.Context(), event, requester, true)
		if err != nil || kind != "reach.updated" || !strings.Contains(string(payload), `"state":"cancelled"`) {
			t.Fatalf("cancellation event = %q %s, %v", kind, payload, err)
		}
	})
	t.Run("stream_revocation_and_old_cursor", func(t *testing.T) {
		stream := f.openStream(caseA, "0")
		defer stream.cancel()
		if event, ok := stream.next(t, 3*time.Second); !ok || event.Type != "case.created" {
			t.Fatalf("initial event = %+v", event)
		}
		pending, ok := stream.next(t, 3*time.Second)
		if !ok || pending.Type != "reach.updated" || !strings.Contains(pending.Data, requestID) || !strings.Contains(pending.Data, `"state":"pending"`) {
			t.Fatalf("pending event = %+v", pending)
		}
		execReachFixture(t, f, `UPDATE reach_memberships SET can_request=false,can_approve=false WHERE case_id=$1 AND actor_id=$2`, caseA, requester)
		execReachFixture(t, f, `INSERT INTO case_events (case_id,at,type,payload) VALUES ($1,clock_timestamp(),'reach.approved',jsonb_build_object('request_id',$2::uuid))`,
			caseA, requestID)
		if event, ok := stream.next(t, 3*time.Second); !ok || event.Type != "reach.access_changed" || event.Data != "{}" {
			t.Fatalf("withdrawn stream gave %+v, want clear signal", event)
		}
		if event, ok := stream.next(t, 3*time.Second); ok {
			t.Fatalf("withdrawn stream gave %+v", event)
		}
		request := newRequestWithCookie(f, "GET", casePath+"/events")
		request.Header.Set("Last-Event-ID", strconv.FormatInt(pending.ID, 10))
		assertError(t, serve(f, request), 404, "not_found")
		assertError(t, f.do("GET", requests, nil, ""), 404, "not_found")
		// Allow legitimate approval again with the unchanged delegated revision.
		execReachFixture(t, f, `UPDATE reach_memberships SET can_request=true WHERE case_id=$1 AND actor_id=$2`, caseA, requester)
	})
	t.Run("approve_revoke_and_deny", func(t *testing.T) {
		approved := post(decision+"/approve", `{"revision":1}`, approverCookie)
		if approved.Code != 200 || f.count(`SELECT count(*) FROM jobs WHERE kind='reach.collect'`) != 1 {
			t.Fatalf("approval = %d %s", approved.Code, approved.Body)
		}
		approvedView := decodeJSON(t, approved)
		collectionID, _ := approvedView["collection_id"].(string)
		if approvedView["state"] != "approved" || approvedView["job_status"] != "queued" || !ledger.ValidID(collectionID) {
			t.Fatalf("approval view = %v", approvedView)
		}
		t.Run("safe_progress_and_evidence", func(t *testing.T) {
			sealedContent := []byte("synthetic restricted custody bytes")
			legacy := f.upload(caseA, "", `filename="legacy-copy.log"`, sealedContent)
			if legacy.Code != 201 {
				t.Fatalf("seed legacy copy = %d %s", legacy.Code, legacy.Body)
			}
			legacyID := decodeJSON(t, legacy)["id"].(string)
			retainedID, sealedID := seedReachProgress(t, f, caseA, collectionID, at, sealedContent)
			listed := f.do("GET", requests, nil, "")
			if listed.Code != 200 {
				t.Fatalf("list progress = %d %s", listed.Code, listed.Body)
			}
			for _, hidden := range []string{sealedID, legacyID, "private-cursor", "private-object-key", "private-source-output", sha(sealedContent)} {
				if strings.Contains(listed.Body.String(), hidden) {
					t.Fatalf("progress exposed %q", hidden)
				}
			}
			row := list(t, decodeJSON(t, listed), "items")[0].(map[string]any)
			receipts := list(t, row, "evidence")
			if len(receipts) != 1 || receipts[0].(map[string]any)["id"] != retainedID || row["outcome"] != "partial" || row["job_status"] != "done" {
				t.Fatalf("safe progress = %v", row)
			}
			coverage, ok := row["coverage"].(map[string]any)
			if !ok || coverage["state"] != "partial" || len(list(t, coverage, "gaps")) != 1 {
				t.Fatalf("safe coverage = %v", row["coverage"])
			}
			t.Run("other_case_operator_cannot_see_receipts", func(t *testing.T) {
				actor := ledger.NewID()
				session := secondReachSession(t, f, actor)
				execReachFixture(t, f, `INSERT INTO reach_memberships (case_id,target_id,profile_id,actor_id,revision,can_request,can_approve,operation)
					SELECT case_id,target_id,profile_id,$1,revision,true,false,operation FROM reach_memberships WHERE case_id=$2 AND actor_id=$3`,
					actor, caseB, requester)
				own := doRequest(f.server, "GET", "/api/v1/cases/"+caseB+"/reach-requests", "", session, true)
				if own.Code != 200 || len(list(t, decodeJSON(t, own), "items")) != 0 {
					t.Fatal("expected an empty guided list for the other case")
				}
				for _, path := range []string{requests, casePath + "/evidence", "/api/v1/evidence/" + retainedID} {
					got := doRequest(f.server, "GET", path, "", session, true)
					assertError(t, got, 404, "not_found")
					if strings.Contains(got.Body.String(), retainedID) || strings.Contains(got.Body.String(), collectionID) {
						t.Fatal("another case's operator saw guided custody data")
					}
				}
			})
			for _, id := range []string{sealedID, legacyID} {
				for _, suffix := range []string{"", "/content", "/custody"} {
					assertError(t, f.do("GET", "/api/v1/evidence/"+id+suffix, nil, ""), 404, "not_found")
				}
			}
			if got := f.do("GET", casePath+"/evidence", nil, "").Body.String(); strings.Contains(got, legacyID) {
				t.Fatalf("legacy evidence lists sealed bytes: %s", got)
			}
			stream := f.openStream(caseA, "0")
			defer stream.cancel()
			for {
				event, ok := stream.next(t, 3*time.Second)
				if !ok {
					t.Fatal("final progress was not sent")
				}
				if strings.Contains(event.Data, legacyID) {
					t.Fatalf("replay exposes a legacy copy of sealed bytes: %+v", event)
				}
				if event.Type == "reach.updated" && strings.Contains(event.Data, `"state":"partial"`) {
					want := fmt.Sprintf(`{"request_id":%q,"collection_id":%q,"state":"partial"}`, requestID, collectionID)
					if event.Data != want {
						t.Fatalf("terminal event = %s, want %s", event.Data, want)
					}
					break
				}
			}
		})
		revoked := post(decision+"/revoke", "", f.cookie)
		if revoked.Code != 200 || decodeJSON(t, revoked)["state"] != "revoked" {
			t.Fatalf("revocation = %d %s", revoked.Code, revoked.Body)
		}
		created := post(requests, string(body), f.cookie)
		if created.Code != 201 {
			t.Fatalf("second proposal = %d %s", created.Code, created.Body)
		}
		secondID := decodeJSON(t, created)["id"].(string)
		denied := post(requests+"/"+secondID+"/deny", "", approverCookie)
		if denied.Code != 200 || decodeJSON(t, denied)["state"] != "denied" {
			t.Fatalf("denial = %d %s", denied.Code, denied.Body)
		}
	})
}

func seedReachProgress(t *testing.T, f *dbFixture, caseID, collectionID string, at time.Time, sealedContent []byte) (string, string) {
	t.Helper()
	ordinary, sealed := ledger.NewID(), ledger.NewID()
	retainedID, sealedID := ledger.NewID(), ledger.NewID()
	execReachFixture(t, f, `INSERT INTO brokered_execution(collection_id,deadline) VALUES ($1,$2)`, collectionID, at.Add(time.Minute))
	execReachFixture(t, f, `INSERT INTO brokered_artifacts (id,case_id,sha256,size_bytes,restricted)
		VALUES ($1,$2,$3,7,false),($4,$2,$5,$6,true)`, ordinary, caseID, sha([]byte("fixture")), sealed, sha(sealedContent), len(sealedContent))
	execReachFixture(t, f, `INSERT INTO brokered_objects (id,collection_id,artifact_id,source,object_key,object_version,receipt)
		VALUES ($1,$2,$3,'private-source-output','private-object-key','v1','{}'),($4,$2,$5,'private-source-output','private-object-key','v2','{}')`,
		retainedID, collectionID, ordinary, sealedID, sealed)
	coverage := reach.Coverage{State: reach.CoveragePartial, WindowStart: at.Add(-30 * time.Minute), WindowEnd: at,
		Gaps: []string{reach.GapRetention}, ExpectedClasses: []string{"private-source-output"}}
	terminal, err := json.Marshal(reach.Outcome{State: reach.OutcomePartial, Coverage: coverage})
	if err != nil {
		t.Fatal(err)
	}
	execReachFixture(t, f, `INSERT INTO brokered_checkpoints (collection_id,checkpoint,receipt,object_count) VALUES ($1,$2,'{}',2)`,
		collectionID, reach.Checkpoint{Cursor: "private-cursor", Coverage: coverage})
	execReachFixture(t, f, `INSERT INTO brokered_outcomes (collection_id,status,receipt) VALUES ($1,'partial',jsonb_build_object('payload',$2::text))`,
		collectionID, base64.StdEncoding.EncodeToString(terminal))
	execReachFixture(t, f, `UPDATE jobs SET status='done' WHERE id=(SELECT job_id FROM reach_decisions WHERE collection_id=$1)`, collectionID)
	execReachFixture(t, f, `INSERT INTO case_events (case_id,at,type,payload) VALUES ($1,clock_timestamp(),'reach.finished',jsonb_build_object('collection_id',$2::uuid,'status','partial'))`,
		caseID, collectionID)
	return retainedID, sealedID
}

func secondReachSession(t *testing.T, f *dbFixture, actor string) *http.Cookie {
	t.Helper()
	token, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	execReachFixture(t, f, `INSERT INTO operators (id,name) VALUES ($1,$2)`, actor, "fixture "+actor)
	execReachFixture(t, f, `INSERT INTO sessions (id,operator_id,token_hash,created_at,expires_at) VALUES ($1,$2,$3,now(),now()+interval '1 hour')`, ledger.NewID(), actor, auth.HashToken(token))
	return &http.Cookie{Name: auth.CookieName, Value: token}
}

func seedReachTarget(t *testing.T, f *dbFixture, scope reach.Scope, requester, approver string) {
	t.Helper()
	execReachFixture(t, f, `INSERT INTO reach_cases (case_id,tenant_id,policy_revision) VALUES ($1,$2,$3)`, scope.CaseID, scope.TenantID, scope.PolicyRevision)
	execReachFixture(t, f, `INSERT INTO reach_targets (case_id,target_id,profile_id,authority) VALUES ($1,$2,$3,$4)`, scope.CaseID, scope.Target.ID,
		scope.Target.ProfileID, reach.Authority{Scope: scope, Owner: "fixture owner", Record: "fixture authority", IdentityVerified: true,
			Retention: 24 * time.Hour, ExpectedCoverage: "fixture records"})
	execReachFixture(t, f, `INSERT INTO reach_memberships (case_id,target_id,profile_id,actor_id,revision,can_request,can_approve,operation)
		VALUES ($1,$2,$3,$4,1,true,false,$5)`, scope.CaseID, scope.Target.ID, scope.Target.ProfileID, requester, scope.Target.Operation)
	execReachFixture(t, f, `INSERT INTO reach_memberships (case_id,target_id,profile_id,actor_id,revision,can_request,can_approve,operation)
		VALUES ($1,$2,$3,$4,1,false,true,$5)
		ON CONFLICT (case_id,target_id,profile_id,actor_id) DO UPDATE SET can_approve=true`,
		scope.CaseID, scope.Target.ID, scope.Target.ProfileID, approver, scope.Target.Operation)
}

func execReachFixture(t *testing.T, f *dbFixture, query string, args ...any) {
	t.Helper()
	if _, err := f.db.Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}
