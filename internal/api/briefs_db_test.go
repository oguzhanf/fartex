package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oguzhanf/fartex/internal/briefs"
	"github.com/oguzhanf/fartex/internal/ledger"
)

type briefHTTPFixture struct {
	*dbFixture
	id, base, actor, signer string
	proposer, approver      *http.Cookie
	claim                   briefs.Claim
}

func newBriefHTTP(t *testing.T) *briefHTTPFixture {
	t.Helper()
	db := newDBFixture(t)
	cfg := db.db.Config().Copy()
	cfg.ConnConfig.RuntimeParams["role"] = ledger.RoleBriefs
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db.server.backend.BriefLane = &ledger.DB{Pool: pool}
	key := bytes.Repeat([]byte{7}, 32)
	db.server.backend.BriefKey = key
	c := db.createCase("Fixture")["id"].(string)
	actor, signer := m3RouteActor(t, db), ledger.NewID()
	cookie := secondReachSession(t, db, signer)
	execReachFixture(t, db, `INSERT INTO brief_audiences(case_id,id,proposer,approver,recipients,topics,key_digest)
 VALUES ($1,'team',$2,$3,ARRAY[$3::uuid],'{impact}',$4)`, c, actor, signer, fmt.Sprintf("%x", sha256.Sum256(key)))
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	execReachFixture(t, db, `INSERT INTO brief_sources(case_id,kind,source_id,revision,digest,locator,topic_key,recorded_at,body)
 VALUES($1,'observation','alpha',1,repeat('a',64),'private_locator','impact',$2,$3)`, c, at, "Synthetic impact<script>\u202ehttps://example.invalid")
	set, err := db.apiDB.ProjectBriefCandidates(t.Context(), actor, briefs.SourceWindow{CaseID: c, Cutoff: at})
	if err != nil || len(set.Claims) != 1 {
		t.Fatal("project", err)
	}
	if _, err = db.apiDB.StageBriefCandidates(t.Context(), actor, set); err != nil {
		t.Fatal(err)
	}
	return &briefHTTPFixture{db, c, "/api/v1/cases/" + c + "/briefs", actor, signer, db.cookie, cookie, set.Claims[0]}
}

func (f *briefHTTPFixture) call(method, suffix string, body any, status int) *httptest.ResponseRecorder {
	f.t.Helper()
	var data []byte
	if s, ok := body.(string); ok {
		data = []byte(s)
	} else if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
	}
	r := f.do(method, f.base+suffix, data, "application/json")
	if r.Code != status {
		f.t.Fatalf("%s %s got %d want %d: %s", method, suffix, r.Code, status, r.Body)
	}
	for _, secret := range []string{"private_locator", "Synthetic impact<script>", "\u202e", "https://", "key_id", "incarnation", "source_url"} {
		if strings.Contains(r.Body.String(), secret) {
			f.t.Fatalf("unsafe %s: %s", suffix, r.Body)
		}
	}
	if status >= 400 {
		for _, secret := range []string{f.id, f.claim.ID, "Synthetic impact", "secret_sentinel"} {
			if strings.Contains(r.Body.String(), secret) {
				f.t.Fatal("error reflected private data", r.Body)
			}
		}
	}
	return r
}

func (f *briefHTTPFixture) review() map[string]any {
	ref := f.claim.Support[0]
	ref.Locator = ""
	return map[string]any{"expected_work_revision": "1", "claim_id": f.claim.ID, "expected_claim_revision": "1", "action": "accept", "reason_code": "checked", "checked_support": []briefs.EvidenceRef{ref}}
}
func (f *briefHTTPFixture) promote() map[string]any {
	f.t.Helper()
	if decodeJSON(f.t, f.call("POST", "/reviews", f.review(), 200))["work_revision"] != "2" {
		f.t.Fatal("missing review revision")
	}
	key := decodeJSON(f.t, f.call("POST", "/records", `{"expected_work_revision":"2","expected_record_revision":"0"}`, 200))["key"]
	return map[string]any{"record": key, "kind": "executive_briefing", "audience_id": "team", "formats": []string{"txt"}}
}
func (f *briefHTTPFixture) stage(request map[string]any) map[string]any {
	f.t.Helper()
	preview := decodeJSON(f.t, f.call("POST", "/previews", request, 200))
	if preview["version"] != "1" || preview["can_approve"] != false || preview["binding_digest"] == "" {
		f.t.Fatal("preview", preview)
	}
	f.cookie = f.approver
	list := decodeJSON(f.t, f.call("GET", "", nil, 200))
	p := list["previews"].([]any)[0].(map[string]any)
	if p["id"] != preview["id"] || p["can_approve"] != true || p["binding_digest"] != preview["binding_digest"] {
		f.t.Fatal("missing exact approval preview", p)
	}
	return map[string]any{"preview_id": p["id"], "expected_version": p["version"], "expected_binding_digest": p["binding_digest"]}
}

func TestM7HTTPCaseAndRecipientScope(t *testing.T) {
	f := newBriefHTTP(t)
	f.call("GET", "", nil, 200)
	other := f.createCase("Other")["id"].(string)
	base := f.base
	f.base = "/api/v1/cases/" + other + "/briefs"
	f.call("GET", "", nil, 404)
	f.call("POST", "/reviews", f.review(), 404)
	f.base = base
	f.cookie = f.approver
	f.call("POST", "/reviews", f.review(), 404)
	f.cookie = f.proposer
	approval := f.stage(f.promote())
	issued := decodeJSON(t, f.call("POST", "/releases", approval, 200))
	rid := issued["id"].(string)
	file := "/releases/" + rid + "/files/txt"
	f.cookie = f.proposer
	f.call("GET", file, nil, 404)
	f.cookie = f.approver
	r := f.call("GET", file, nil, 200)
	digest := fmt.Sprintf("%x", sha256.Sum256(r.Body.Bytes()))
	ref := issued["artifacts"].([]any)[0].(map[string]any)
	if ref["size"] != float64(r.Body.Len()) || ref["byte_digest"] != digest || !strings.Contains(r.Body.String(), "Synthetic impact") {
		t.Fatal("wrong artifact", ref)
	}
	for k, v := range map[string]string{"Content-Type": "text/plain; charset=utf-8", "Content-Disposition": `attachment; filename="brief-1.txt"`, "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff", "X-Brief-Version": "1", "X-Content-Digest": ref["content_digest"].(string), "X-Byte-Digest": digest} {
		if r.Header().Get(k) != v {
			t.Errorf("wrong %s: %v", k, r.Header())
		}
	}
	if f.count(`SELECT count(*) FROM audit_log WHERE action='brief.download' AND actor=$1 AND detail->>'byte_digest'=$2`, f.signer, digest) != 1 {
		t.Fatal("missing download audit")
	}
	receipt := map[string]any{"recipient_id": f.signer, "channel": "portal", "status": "unknown", "idempotency_key": "one", "at": time.Now().UTC().Truncate(time.Microsecond)}
	f.call("POST", "/releases/"+rid+"/receipts", receipt, 204)
	event := ledger.CaseEvent{CaseID: f.id, Type: "brief.issued", Payload: []byte(`{"id":"secret_sentinel"}`)}
	name, data, err := f.server.visibleCaseEvent(t.Context(), event, f.signer, false)
	if err != nil || name != "brief.invalidated" || string(data) != "{}" {
		t.Fatal("unsafe invalidation", name, string(data), err)
	}
	event.CaseID = other
	if name, data, err = f.server.visibleCaseEvent(t.Context(), event, f.signer, false); name != "" || len(data) > 0 || err != nil {
		t.Fatal("foreign SSE", name, string(data), err)
	}
	execReachFixture(t, f.dbFixture, "UPDATE brief_audiences SET expires_at=now()")
	f.call("GET", file, nil, 404)
	f.call("GET", "", nil, 404)
}
