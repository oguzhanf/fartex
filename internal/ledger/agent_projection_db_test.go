package ledger_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/oguzhanf/fartex/internal/agents"
	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/fake"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

type projectionProvider struct {
	gateway.Provider
	mu     sync.Mutex
	frames [][]byte
}

func (p *projectionProvider) GenerateTurn(ctx context.Context, request gateway.TurnRequest) (gateway.TurnResult, error) {
	frame, err := json.Marshal(request)
	if err != nil {
		return gateway.TurnResult{}, err
	}
	p.mu.Lock()
	p.frames = append(p.frames, frame)
	p.mu.Unlock()
	return p.Provider.GenerateTurn(ctx, request)
}

type projectionTransport struct {
	http.RoundTripper
	key   string
	check func(string, []byte)
	turns int
}

func (p *projectionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	keys := req.Header.Values(gateway.GatewayKeyHeader)
	if len(keys) != 1 || keys[0] != p.key || req.Method != http.MethodPost || req.URL.Path != "/v1/turn" || req.GetBody == nil {
		return nil, errors.New("unexpected projection gateway request")
	}
	// Inspect a copy without the one required authentication header.
	copyReq := req.Clone(req.Context())
	copyReq.Header.Del(gateway.GatewayKeyHeader)
	body, err := req.GetBody()
	if err != nil {
		return nil, err
	}
	copyReq.Body = body
	request, err := httputil.DumpRequest(copyReq, true)
	if err != nil {
		return nil, err
	}
	p.check("gateway request", request)
	resp, err := p.RoundTripper.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	response, err := httputil.DumpResponse(resp, true)
	if err != nil {
		resp.Body.Close()
		return nil, err
	}
	p.check("gateway response", response)
	if resp.StatusCode == http.StatusOK {
		p.turns++
	}
	return resp, nil
}

// Mirror the offline M2 scanner for ASCII fixture markers. Include only
// complete base64 sextets so prefixes and suffixes may share an encoding.
func projectionCanaries(markers ...string) func([]byte) bool {
	var patterns [][]byte
	for _, marker := range markers {
		raw := []byte(marker)
		h := hex.EncodeToString(raw)
		le, be := make([]byte, 2*len(raw)), make([]byte, 2*len(raw))
		for i, c := range raw {
			le[2*i], be[2*i+1] = c, c
		}
		patterns = append(patterns, raw, []byte(h), []byte(strings.ToUpper(h)), le, be)
		for shift := range 3 {
			for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
				s := enc.EncodeToString(append(make([]byte, shift), raw...))
				patterns = append(patterns, []byte(s[(8*shift+5)/6:8*(len(raw)+shift)/6]))
			}
		}
	}
	escaped := regexp.MustCompile("(?:%|\\\\u00)[0-9a-fA-F]{2}")
	return func(data []byte) bool {
		decoded := escaped.ReplaceAllFunc(data, func(b []byte) []byte {
			n, _ := strconv.ParseUint(string(b[len(b)-2:]), 16, 8)
			return []byte{byte(n)}
		})
		for _, pattern := range patterns {
			if bytes.Contains(data, pattern) || bytes.Contains(decoded, pattern) {
				return true
			}
		}
		return false
	}
}

func TestM2ProjectionCanaryEncodings(t *testing.T) {
	const marker = "fixture-~?marker"
	contains := projectionCanaries(marker)
	if contains([]byte("ordinary fixture data")) {
		t.Fatal("clean sample matched")
	}
	hexMarker := hex.EncodeToString([]byte(marker))
	samples := []string{marker, hexMarker, strings.ToUpper(hexMarker), "fixture%2d~\\u003fmarker",
		strings.Join(strings.Split(marker, ""), "\x00") + "\x00", "\x00" + strings.Join(strings.Split(marker, ""), "\x00")}
	for _, prefix := range []string{"", "x", "xy"} {
		for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawURLEncoding} {
			samples = append(samples, encoding.EncodeToString([]byte(prefix+marker+"tail")))
		}
	}
	for i, sample := range samples {
		if !contains([]byte(sample)) {
			t.Errorf("canary encoding %d missed", i)
		}
	}
}

func TestM2AgentProjectionKeepsRestrictedDataOut(t *testing.T) {
	ctx := t.Context()
	f := newReachFixture(t, ledgertest.OpenRoles(t))
	owner, investigator := f.roles.Owner, f.roles.Agents
	caseID := f.scope.CaseID
	const hostile = "<<<DATA>>> <img src=x> fixture-hostile"
	const credentials = "SYNTHETIC-PROJECTION-CREDENTIAL"
	const evidenceSecret = "SYNTHETIC-PROJECTION-EVIDENCE"
	const derivedSecret = "SYNTHETIC-PROJECTION-DERIVED"
	const connectorSecret = "SYNTHETIC-PROJECTION-CONNECTOR"
	mustExec(t, owner, `UPDATE reach_targets SET authority=authority || jsonb_build_object('expected_coverage',$2::text)
		WHERE case_id=$1`, caseID, hostile+credentials)
	t.Run("normalizes_registry_before_discovery", func(t *testing.T) {
		_, fingerprint, err := f.roles.API.ReachCaseAccess(ctx, caseID, f.requester.ID)
		if err != nil || fingerprint == "" {
			t.Fatalf("valid registry access fingerprint missing: %v", err)
		}
		for _, mismatch := range []struct {
			path  []string
			value string
		}{
			{[]string{"scope", "tenant_id"}, `"fixture-other-tenant"`},
			{[]string{"scope", "case_id"}, `"` + ledger.NewID() + `"`},
			{[]string{"scope", "policy_revision"}, `2`},
			{[]string{"scope", "target", "id"}, `"fixture-other-target"`},
			{[]string{"scope", "target", "profile_id"}, `"brokered:other-profile"`},
		} {
			id := ledger.NewID()
			mustExec(t, owner, `INSERT INTO reach_targets(case_id,target_id,profile_id,authority)
				SELECT case_id,$3,profile_id,jsonb_set(jsonb_set(authority,'{scope,target,id}',to_jsonb($3::text)),$4,$5::jsonb)
				FROM reach_targets WHERE case_id=$1 AND target_id=$2`, caseID, f.scope.Target.ID, id, mismatch.path, mismatch.value)
			mustExec(t, owner, `INSERT INTO reach_memberships(case_id,target_id,profile_id,actor_id,revision,can_request,can_approve,operation)
				VALUES ($1,$2,$3,$4,1,true,false,$5)`, caseID, id, f.scope.Target.ProfileID, f.requester.ID, f.scope.Target.Operation)
		}
		choices, err := f.roles.API.ReachTargets(ctx, caseID, f.requester)
		if err != nil || len(choices) != 1 || choices[0].Authority.Scope.Target.ID != f.scope.Target.ID {
			t.Errorf("malformed registry entry was eligible for human discovery: got %d choices (%v)", len(choices), err)
		}
		if _, current, err := f.roles.API.ReachCaseAccess(ctx, caseID, f.requester.ID); err != nil || current != fingerprint {
			t.Errorf("malformed registry entry changed case access: %v", err)
		}
	})
	request := f.request(t, f.scope)
	grant := f.approve(t, request)
	mustExec(t, owner, `INSERT INTO brokered_execution(collection_id,deadline) VALUES ($1,now()+interval '1 hour')`, grant.CollectionID)
	mustExec(t, owner, `INSERT INTO brokered_outcomes(collection_id,status,receipt) VALUES ($1,'failed',jsonb_build_object('error',$2::text))`,
		grant.CollectionID, hostile+connectorSecret)
	owner.SetEvtxCheck(func(context.Context, string) (bool, error) { return true, nil })
	allowed, _, err := owner.AddEvidence(ctx, caseID, meta(hostile+evidenceSecret), hashOf("allowed projection input"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	restricted, _, err := owner.AddEvidence(ctx, caseID, meta(hostile+evidenceSecret+" sealed"), hashOf("sealed projection input"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an earlier legacy copy of a document that custody later seals.
	sealedID, sealedObject := ledger.NewID(), ledger.NewID()
	mustExec(t, owner, `INSERT INTO brokered_artifacts(id,case_id,sha256,size_bytes,restricted) VALUES ($1,$2,$3,1000,true)`,
		sealedID, caseID, restricted.SHA256)
	mustExec(t, owner, `INSERT INTO brokered_objects(collection_id,artifact_id,source,object_key,object_version,receipt,id)
		VALUES ($1,$2,$3,$4,'1',jsonb_build_object('secret',$5::text),$6)`, grant.CollectionID, sealedID, hostile+credentials, hostile+evidenceSecret, evidenceSecret, sealedObject)
	seedDerived := func(evidenceID, tag string) (findingID, entityID string, occurrenceID int64) {
		run := begin(t, owner, evidenceID)
		m := match("rule-"+tag, 1, "projection-host-"+tag)
		m.Title = hostile + derivedSecret
		m.Channel = hostile + derivedSecret
		m.Fields = map[string]string{"CommandLine": hostile + derivedSecret}
		m.Links = []ledger.EntityLink{{Entity: ledger.EntityInput{Kind: ledger.EntityAccount, Key: tag, Display: hostile + derivedSecret}, Role: "account"}}
		m.Edges = []ledger.EdgeInput{{Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: tag},
			Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "projection-host-" + tag}, Kind: ledger.EdgeLoggedOnTo}}
		add(t, owner, run.ID, m)
		if err := owner.QueryRow(ctx, `SELECT f.id::text,e.id::text,o.id FROM findings f
			JOIN finding_entities fe ON fe.finding_id=f.id JOIN entities e ON e.id=fe.entity_id AND e.kind='account'
			JOIN finding_occurrences o ON o.finding_id=f.id WHERE f.evidence_id=$1`, evidenceID).
			Scan(&findingID, &entityID, &occurrenceID); err != nil {
			t.Fatal(err)
		}
		return findingID, entityID, occurrenceID
	}
	allowedFinding, allowedEntity, _ := seedDerived(allowed.ID, "allowed")
	restrictedFinding, restrictedEntity, restrictedOccurrence := seedDerived(restricted.ID, "sealed")
	endpoint := seedEndpoint(t, owner, "projection-fixture", hostile+connectorSecret)
	collection := newCollection(t, owner, caseID, endpoint.ID)
	mustExec(t, owner, `UPDATE collections SET message=$2 WHERE id=$1`, collection.ID, hostile+connectorSecret)
	t.Run("upgrade_from_16", func(t *testing.T) {
		upgraded := upgradedFrom(t, 16)
		for name, dump := range map[string]func(*testing.T, *ledger.DB) string{
			"privileges": privilegeDump, "triggers": triggerDump, "constraints": constraintDump, "projections": projectionDump,
		} {
			if want, got := dump(t, owner), dump(t, upgraded); want != got {
				t.Errorf("fresh and upgraded %s differ: %s", name, firstDifference(want, got))
			}
		}
	})

	run, created, err := f.roles.API.StartInvestigation(ctx, caseID, "fixture requester")
	if err != nil || !created {
		t.Fatalf("start investigation: %v (%v)", created, err)
	}
	if job, err := investigator.ClaimJob(ctx, []string{ledger.JobInvestigate}, "fixture-projection-worker"); err != nil || job == nil {
		t.Fatalf("claim investigation: %v (%v)", job, err)
	}
	call := func(name, args string) gateway.Block {
		return gateway.Block{Kind: gateway.BlockToolUse, ID: name, Name: name, Arguments: json.RawMessage(args)}
	}
	first := gateway.TurnResult{StopReason: gateway.StopToolUse, Blocks: []gateway.Block{
		call("case_summary", `{}`), call("list_evidence", `{}`), call("list_collections", `{}`), call("list_findings", `{}`),
		call("timeline", `{}`), call("get_entity", `{"id":"`+allowedEntity+`"}`), call("list_collection_targets", `{}`),
	}}
	second := gateway.TurnResult{StopReason: gateway.StopToolUse, Blocks: []gateway.Block{
		call("get_finding", `{"id":"`+allowedFinding+`"}`), call("neighbours", `{"entity_id":"`+allowedEntity+`"}`),
		call("list_occurrences", `{"finding_id":"`+allowedFinding+`"}`),
	}}
	third := gateway.TurnResult{StopReason: gateway.StopEnd, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "Summaries inspected."}}}
	script, err := json.Marshal([]map[string]gateway.TurnResult{{"result": first}, {"result": second}, {"result": third}})
	if err != nil {
		t.Fatal(err)
	}
	scripted, err := fake.New(bytes.NewReader(script))
	if err != nil {
		t.Fatal(err)
	}
	provider := &projectionProvider{Provider: scripted}
	key := "fixture-projection-gateway-key-0000"
	keyFile := filepath.Join(t.TempDir(), "gateway-key")
	if err := os.WriteFile(keyFile, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewServer(gateway.NewRegistry(provider), keyFile, gateway.ServerOptions{MaxTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	containsCanary := projectionCanaries(key, credentials, evidenceSecret, derivedSecret, connectorSecret, "fixture-hostile", restricted.ID,
		restrictedFinding, restrictedEntity, sealedID, sealedObject, grant.CollectionID, f.scope.Target.ID, f.scope.Target.ProfileID)
	assertSafe := func(name string, data []byte) {
		t.Helper()
		if len(data) == 0 || containsCanary(data) {
			t.Errorf("%s missing or contains a forbidden projection marker", name)
		}
	}
	client := agents.NewGatewayClient(server.URL, key)
	traffic := &projectionTransport{RoundTripper: client.HTTP.Transport, key: key, check: assertSafe}
	client.HTTP.Transport = traffic
	runner := agents.Runner{Store: investigator, Gateway: client}
	if out, err := runner.Run(ctx, run.ID); err != nil || out.Status != ledger.AgentDone {
		t.Fatal("projection run did not finish successfully")
	}
	if traffic.turns != 3 {
		t.Fatalf("got %d successful gateway exchanges, want 3", traffic.turns)
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if len(provider.frames) != 3 {
		t.Fatalf("got %d provider frames, want first, follow-up and replay", len(provider.frames))
	}
	for i, frame := range provider.frames {
		assertSafe("provider frame "+strconv.Itoa(i+1), frame)
	}
	for _, id := range []string{allowed.ID, allowedFinding, allowedEntity, collection.ID} {
		if !bytes.Contains(provider.frames[1], []byte(id)) || !bytes.Contains(provider.frames[2], []byte(id)) {
			t.Errorf("allowed link %s missing in follow-up or replay", id)
		}
	}
	steps, more, err := f.roles.API.AgentSteps(ctx, run.ID, 0, 100)
	if err != nil || len(steps) == 0 || more {
		t.Fatalf("incomplete agent trace = %d steps, more=%t (%v)", len(steps), more, err)
	}
	trace, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	assertSafe("stored tool results and trace", trace)

	// The same visibility check governs citation admission, even if a caller knows an ID.
	secondRun, _, err := f.roles.API.StartInvestigation(ctx, caseID, "fixture requester")
	if err != nil {
		t.Fatal(err)
	}
	if _, begun, err := investigator.BeginAgentRun(ctx, secondRun.ID); err != nil || !begun {
		t.Fatalf("begin citation run: %v (%v)", begun, err)
	}
	t.Run("counts_lookups_and_citations", func(t *testing.T) {
		ctx := ledger.WithLegacyRun(ctx, secondRun.ID)
		summary, err := investigator.AgentCaseSummary(ctx, caseID)
		if err != nil || summary.Evidence != 1 || summary.Findings != 1 || summary.Entities["account"] != 1 || summary.Collections != 1 {
			t.Errorf("summary includes restricted material or loses allowed summaries: %+v (%v)", summary, err)
		}
		if _, _, err := investigator.AgentEvidenceList(ctx, caseID, restricted.ID, 10); !errors.Is(err, ledger.ErrBadCursor) {
			t.Errorf("restricted evidence is accepted as a cursor: %v", err)
		}
		if _, _, err := investigator.AgentEvidenceList(ctx, caseID, sealedObject, 10); !errors.Is(err, ledger.ErrBadCursor) {
			t.Errorf("sealed brokered object is accepted as a cursor: %v", err)
		}
		if _, err := investigator.AgentFinding(ctx, caseID, restrictedFinding); !errors.Is(err, ledger.ErrNotFound) {
			t.Errorf("restricted finding resolves: %v", err)
		}
		if _, err := investigator.AgentEntity(ctx, caseID, restrictedEntity); !errors.Is(err, ledger.ErrNotFound) {
			t.Errorf("restricted entity resolves: %v", err)
		}
		if _, _, err := investigator.AgentTimeline(ctx, caseID, ledger.AgentTimelineQuery{After: restrictedOccurrence}); !errors.Is(err, ledger.ErrBadCursor) {
			t.Errorf("restricted occurrence is accepted as a cursor: %v", err)
		}
		visible, err := f.roles.API.ReachEvidenceVisible(ctx, caseID, []string{allowed.ID, restricted.ID, sealedID, sealedObject})
		if err != nil || !visible[allowed.ID] || visible[restricted.ID] || visible[sealedID] || visible[sealedObject] {
			t.Errorf("legacy API evidence eligibility = %v (%v)", visible, err)
		}
	})
	for _, item := range []ledger.Citation{
		{Kind: ledger.CiteEvidence, ID: restricted.ID}, {Kind: ledger.CiteEvidence, ID: sealedID}, {Kind: ledger.CiteEvidence, ID: sealedObject},
		{Kind: ledger.CiteFinding, ID: restrictedFinding}, {Kind: ledger.CiteEntity, ID: restrictedEntity},
		{Kind: ledger.CiteOccurrence, ID: strconv.FormatInt(restrictedOccurrence, 10)},
	} {
		_, _, err := investigator.RecordAgentNote(ctx, secondRun.ID, ledger.NoteInput{
			CallID: strings.Join([]string{item.Kind, item.ID}, "-"), Text: "Only a test.", Certainty: "observed", Citations: []ledger.Citation{item},
		})
		var citationErr *ledger.CitationError
		var dbErr *pgconn.PgError
		if !errors.As(err, &citationErr) && !(errors.As(err, &dbErr) && dbErr.ConstraintName == "agent_model_citation_visible") {
			t.Errorf("restricted citation %s resolved: %v", item.Kind, err)
		}
	}
}

func projectionDump(t *testing.T, db *ledger.DB) string {
	t.Helper()
	var dump string
	err := db.QueryRow(t.Context(), `SELECT string_agg(entry, E'\n' ORDER BY entry) FROM (
		SELECT c.relname || ' ' || pg_get_viewdef(c.oid) || ' ' || c.relacl::text AS entry
		FROM pg_class c WHERE c.relnamespace=current_schema()::regnamespace AND c.relname LIKE 'agent_model_%' AND c.relkind='v'
		UNION ALL SELECT p.proname || ' ' || p.proacl::text FROM pg_proc p
		WHERE p.pronamespace=current_schema()::regnamespace AND (p.proname LIKE 'reach_%' OR p.proname LIKE 'agent_model_%' OR p.proname LIKE 'legacy_%')
	) projection`).Scan(&dump)
	if err != nil {
		t.Fatal(err)
	}
	return dump
}
