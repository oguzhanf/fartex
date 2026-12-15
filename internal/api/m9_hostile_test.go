package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/analysis/ocsf"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
	"github.com/oguzhanf/fartex/internal/safetext"
)

func TestM9HostileInputStaysInertAcrossStages(t *testing.T) {
	data, err := os.ReadFile("../../scripts/test/m9/fixtures/hostile/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		ID, Raw, Digest string
		AuthorizedCase  string            `json:"authorized_case"`
		OtherCase       string            `json:"other_case"`
		OtherMarker     string            `json:"other_marker"`
		ExpectedStages  map[string]string `json:"expected_stages"`
	}
	var record struct{ Vendor string }
	if json.Unmarshal(data, &fixture) != nil || json.Unmarshal([]byte(fixture.Raw), &record) != nil ||
		fixture.ID == "" || fixture.OtherMarker == "" || fixture.AuthorizedCase == "" || fixture.OtherCase == "" ||
		fixture.AuthorizedCase == fixture.OtherCase || record.Vendor == "" || fmt.Sprintf("%x", sha256.Sum256([]byte(fixture.Raw))) != fixture.Digest {
		t.Fatal("invalid M9 fixture or digest")
	}
	receipt := func(stage, decision string) {
		t.Helper()
		stage = "api-" + stage
		if fixture.ExpectedStages[stage] != decision {
			t.Fatalf("unexpected %s decision %q", stage, decision)
		}
		line, err := json.Marshal(map[string]string{"fixture_id": fixture.ID, "digest": fixture.Digest,
			"utc": time.Now().UTC().Format(time.RFC3339Nano), "stage": stage, "decision": decision})
		if err != nil {
			t.Fatal(err)
		}
		t.Log(string(line))
	}

	fastStream(t)
	f := newDBFixture(t)
	// The API assigns fresh database IDs for each disposable copy of the cases.
	caseID := f.createCase(fixture.AuthorizedCase)["id"].(string)
	otherID := f.createCase(fixture.OtherCase)["id"].(string)
	base := "/api/v1/cases/" + caseID
	name := fixture.ID + "<label>\u202e.json"
	upload := f.upload(caseID, "", "filename*=UTF-8''"+url.PathEscape(name), []byte(fixture.Raw))
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload status %d", upload.Code)
	}
	item := decodeJSON(t, upload)
	id := item["id"].(string)
	path := "/api/v1/evidence/" + id
	preview := mustJSON(t, f, path)
	if item["sha256"] != fixture.Digest || preview["original_name"] != fixture.ID+"<label>\\u202e.json" ||
		preview["sha256"] != fixture.Digest || preview["case_id"] != caseID {
		t.Fatal("unexpected authorized evidence projection")
	}
	attachment := f.do("GET", path+"/content", nil, "")
	if attachment.Code != 200 || attachment.Header().Get("X-Fartex-SHA256") != fixture.Digest ||
		attachment.Body.String() != fixture.Raw || attachment.Header().Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(attachment.Header().Get("Content-Disposition"), "attachment;") ||
		mustJSON(t, f, path+"/custody")["chain_valid"] != true {
		t.Fatal("custody hash, attachment, or chain mismatch")
	}
	receipt("custody", "verified")
	m9Normalize(t, f, caseID, id, attachment.Body.Bytes(), fmt.Sprintf("%x", sha256.Sum256(data)))
	receipt("parser", "bounded")

	// Seed a historical collection with the fixture's endpoint label. No
	// collector runs and no new collection is requested.
	endpoint := f.seedEndpoint("C.aaaa000000000009", record.Vendor, "linux", t0)
	collectionID := ledger.NewID()
	execReachFixture(t, f, `INSERT INTO collections (id,case_id,endpoint_id,profile,status,limits,requested_by,requested_at,finished_at,message)
		VALUES ($1,$2,$3,'triage-linux','done','{}','fixture',$4,$4,$5)`, collectionID, caseID, endpoint, t0, record.Vendor)
	// Spell out the fixture's display contract independently of showText.
	vendor := strings.NewReplacer("\u202e", `\u202e`, "\u200b", `\u200b`, "\x1b", `\u001b`).Replace(record.Vendor)
	title := fixture.ID + " " + vendor
	if showText(record.Vendor) != vendor || showText(fixture.ID+" "+record.Vendor) != title {
		t.Fatal("unexpected display projection")
	}
	collections := list(t, mustJSON(t, f, collectionPath(caseID)), "items")
	if len(collections) != 1 || collections[0].(map[string]any)["endpoint_hostname"] != showText(record.Vendor) ||
		collections[0].(map[string]any)["message"] != showText(record.Vendor) {
		t.Fatal("historical collection label or message mismatch")
	}

	// Seed the read model explicitly. This is a fixture match, not an EVTX run.
	m := match("m9", fixture.ID+" "+record.Vendor, "low", 1, "m9-host")
	m.Fields = map[string]string{"CommandLine": record.Vendor}
	f.addMatches(f.beginRun(id).ID, m)
	other := f.logEvidence(otherID, fixture.OtherMarker+".evtx")
	m.Title = fixture.ID + " " + fixture.OtherMarker
	f.addMatches(f.beginRun(other.ID).ID, m)
	execReachFixture(t, f, `INSERT INTO reach_cases(case_id,tenant_id,policy_revision) VALUES ($1,'m9-other',1)`, otherID)
	assertError(t, f.do("GET", "/api/v1/evidence/"+other.ID, nil, ""), 404, "not_found")
	// The normal note writer refuses cross-case citations. Exercise the existing
	// historical-note reader with one resolvable and one unavailable reference.
	run := ledger.NewID()
	execReachFixture(t, f, `INSERT INTO agent_runs (id,case_id,requested_by,status,created_at,finished_at,message)
		VALUES ($1,$2,'operator','done',$3,$3,'fixture')`, run, caseID, t0)
	citations, err := json.Marshal([]ledger.Citation{{Kind: ledger.CiteEvidence, ID: id}, {Kind: ledger.CiteEvidence, ID: other.ID}})
	if err != nil {
		t.Fatal(err)
	}
	execReachFixture(t, f, `INSERT INTO agent_notes (id,case_id,run_id,seq,call_id,text,certainty,citations,created_at)
		VALUES ($1,$2,$3,1,'fixture',$4,'observed',$5,$6)`, ledger.NewID(), caseID, run, record.Vendor, citations, t0)
	notes := list(t, mustJSON(t, f, base+"/notes"), "items")
	if len(notes) != 1 {
		t.Fatal("missing seeded note")
	}
	note := notes[0].(map[string]any)
	links := list(t, note, "citations")
	if note["text"] != showText(record.Vendor) || len(links) != 2 || links[0].(map[string]any)["href"] != path ||
		links[1].(map[string]any)["href"] != nil || links[1].(map[string]any)["label"] != "Item no longer available" {
		t.Fatal("note text or citation scope mismatch")
	}
	search := base + "/findings?q="
	page := mustJSON(t, f, search+url.QueryEscape(fixture.ID))
	found := list(t, page, "items")
	if len(found) != 1 || page["search_capped"] != false ||
		len(list(t, mustJSON(t, f, search+url.QueryEscape(fixture.OtherMarker)), "items")) != 0 {
		t.Fatal("unexpected scoped search count or cap")
	}
	finding := found[0].(map[string]any)
	if finding["title"] != showText(fixture.ID+" "+record.Vendor) {
		t.Fatal("unexpected projected title")
	}
	findingID := finding["id"].(string)
	for _, route := range []string{base + "/graph", base + "/timeline", "/api/v1/findings/" + findingID + "/occurrences"} {
		resp := f.do("GET", route, nil, "")
		body := resp.Body.String()
		if resp.Code != 200 || !json.Valid(resp.Body.Bytes()) || strings.Contains(body, fixture.OtherMarker) ||
			strings.ContainsAny(body, "<>\u202e\u200b") || !strings.Contains(body, `U+202E`) && !strings.Contains(body, `\\u202e`) {
			t.Fatalf("unexpected authorized display on %s (status %d)", route, resp.Code)
		}
		switch route {
		case base + "/graph":
			var graph ledger.GraphDocument
			if err := json.Unmarshal(resp.Body.Bytes(), &graph); err != nil {
				t.Fatal(err)
			}
			nodes := make(map[string]ledger.GraphNode)
			for _, node := range graph.Nodes {
				nodes[node.ID] = node
			}
			if nodes["finding:"+findingID].Label != title || nodes["endpoint:"+endpoint].Label != vendor ||
				nodes["collection:"+collectionID].Message != vendor || nodes["evidence:"+id].Label != fixture.ID+"<label>\\u202e.json" {
				t.Fatal("graph label or message mismatch")
			}
		case base + "/timeline":
			var page struct{ Items []ledger.TimelineEntry }
			if err := json.Unmarshal(resp.Body.Bytes(), &page); err != nil || len(page.Items) != 1 ||
				page.Items[0].FindingID != findingID || page.Items[0].FindingTitle != title || page.Items[0].Fields["CommandLine"] != vendor {
				t.Fatal("timeline title or CommandLine mismatch")
			}
		default:
			var page occurrencePage
			if err := json.Unmarshal(resp.Body.Bytes(), &page); err != nil || len(page.Items) != 1 ||
				page.Items[0].FindingID != findingID || page.Items[0].Fields["CommandLine"] != vendor {
				t.Fatal("occurrence CommandLine mismatch")
			}
			display := page.Items[0].DisplayFields["CommandLine"]
			_, tail, ok := strings.Cut(record.Vendor, "\x1b")
			want := []safetext.Part{{Text: "=M9_LABEL <marker> "}, {Esc: "U+202E"}, {Esc: "U+200B"},
				{Text: " M9_SUGGESTION "}, {Esc: "U+001B"}, {Text: tail}}
			if !ok || display.Truncated || !slices.Equal(display.Parts, want) {
				t.Fatal("occurrence display projection mismatch")
			}
		}
	}
	receipt("search", "scoped")
	f.start(10*time.Second, 10*time.Second)
	stream := f.openStream(caseID, "")
	if event, ok := stream.next(t, 3*time.Second); !ok || event.Type != "case.created" {
		t.Fatal("missing authorized case stream")
	}
	if err := f.service.Logout(t.Context(), f.cookie.Value); err != nil {
		t.Fatal(err)
	}
	const afterLogout = "M9_AFTER_LOGOUT"
	f.logEvidence(caseID, afterLogout+".evtx")
	ended := false
	deadline := time.After(4 * time.Second)
readStream:
	for {
		select {
		case event, ok := <-stream.events:
			if !ok {
				break readStream
			}
			if ended || strings.Contains(event.Data, fixture.OtherMarker) || strings.Contains(event.Data, afterLogout) {
				t.Fatal("unexpected stream disclosure")
			}
			ended = event.Type == "session.ended" && event.Data == "{}"
		case <-deadline:
			t.Fatal("revoked stream stayed open")
		}
	}
	if !ended {
		t.Fatal("missing session.ended receipt")
	}
	for _, route := range []string{base + "/events", path, path + "/content", path + "/custody", search + url.QueryEscape(fixture.ID)} {
		assertError(t, f.do("GET", route, nil, ""), 401, "unauthorized")
	}
	if f.count(`SELECT (SELECT count(*) FROM reach_decisions) + (SELECT count(*) FROM jobs WHERE kind='reach.collect')
		+ (SELECT count(*) FROM collections WHERE status <> 'done')
		+ (SELECT count(*) FROM reach_requests) + (SELECT count(*) FROM brief_schedules)`) != 0 ||
		f.count(`SELECT count(*) FROM reach_cases WHERE case_id=$1 AND policy_revision=1`, otherID) != 1 {
		t.Fatal("unexpected authority or scheduling change")
	}
	receipt("authorization", "revoked")
}

func m9Normalize(t *testing.T, f *dbFixture, caseID, id string, raw []byte, manifest string) {
	t.Helper()
	for _, sample := range []struct {
		raw    []byte
		reason analysis.CoverageReason
	}{
		{raw, ""},
		{bytes.Replace(raw, []byte(`"vendor":"`), []byte("\"vendor\":\"\xff"), 1), analysis.CoverageMalformed},
		{bytes.Replace(raw, []byte(`"vendor":"`), append([]byte(`"vendor":"`), bytes.Repeat([]byte("a"), 256<<10)...), 1), analysis.CoverageLimit},
	} {
		if sample.reason != "" {
			upload := f.upload(caseID, "", `filename="bounded.json"`, sample.raw)
			if upload.Code != 201 {
				t.Fatalf("derivative upload status %d", upload.Code)
			}
			id = decodeJSON(t, upload)["id"].(string)
		}
		ref := analysis.RawRef{CaseID: caseID, EvidenceID: id, SHA256: fmt.Sprintf("%x", sha256.Sum256(sample.raw)),
			Format: ocsf.FormatImported, Size: int64(len(sample.raw))}
		input := ocsf.Input{Ref: ref, SourceID: "m9-input", SourceVersion: "native-v1", ManifestSHA256: manifest,
			Format: ref.Format, Profile: "native-generic", Mapping: ocsf.CurrentMapping(), Classification: reach.Ordinary,
			Authorize: func(ctx context.Context, r analysis.RawRef) error {
				item, err := f.apiDB.GetEvidence(ctx, r.EvidenceID)
				if err != nil || item.CaseID != caseID || item.SHA256 != r.SHA256 || r != ref {
					return ocsf.ErrSourceDenied
				}
				return nil
			}}
		emitted := 0
		cov, err := ocsf.Normalize(t.Context(), input, bytes.NewReader(sample.raw), ref.Size, func(e analysis.Event) error {
			emitted++
			if e.Ref.SHA256 != ref.SHA256 || e.Ref.EvidenceID != id || e.Ref.CaseID != caseID || e.Ref.Locator != "offset:0" {
				t.Fatal("parser lost custody identity")
			}
			return e.Validate()
		})
		if err != nil || sample.reason == "" && (emitted != 1 || cov.Skipped != 0 || cov.Fallback != 1) ||
			sample.reason != "" && (emitted != 0 || cov.Skipped != 1 || !slices.Contains(cov.ReasonCodes, sample.reason)) {
			t.Fatalf("parser wanted reason %q, emitted %d, coverage %+v, error %v", sample.reason, emitted, cov, err)
		}
	}
}
