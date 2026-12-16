package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/analysis/parquet"
	"github.com/oguzhanf/fartex/internal/lakequery"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

type m3RouteReader struct {
	search func(context.Context, analysis.Snapshot, analysis.Query) (analysis.QueryPage, error)
	get    func(context.Context, analysis.Snapshot, string) (analysis.Event, error)
}

func (r m3RouteReader) Search(ctx context.Context, snap analysis.Snapshot, q analysis.Query) (analysis.QueryPage, error) {
	return r.search(ctx, snap, q)
}

func (r m3RouteReader) GetEvent(ctx context.Context, snap analysis.Snapshot, id string) (analysis.Event, error) {
	return r.get(ctx, snap, id)
}

type m3RouteEngine func(context.Context, lakequery.EngineRequest, []lakequery.SegmentInput) ([]analysis.Event, error)

func (e m3RouteEngine) Search(ctx context.Context, q lakequery.EngineRequest, segments []lakequery.SegmentInput) ([]analysis.Event, error) {
	return e(ctx, q, segments)
}

func m3RouteOK(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", response.Code, response.Body)
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("analysis response was cacheable: %v", response.Header())
	}
	return decodeJSON(t, response)
}

func m3RouteGet(f *dbFixture, path string) *httptest.ResponseRecorder {
	return f.do(http.MethodGet, path, nil, "")
}

func m3RouteObject(t *testing.T, item any) map[string]any {
	t.Helper()
	obj, ok := item.(map[string]any)
	if !ok {
		t.Fatalf("want JSON object, got %v", item)
	}
	return obj
}

func m3RouteActor(t *testing.T, f *dbFixture) string {
	t.Helper()
	_, session := f.getJSON("/api/v1/session")
	return m3RouteObject(t, session["operator"])["id"].(string)
}

const m3HostileMessage = " =1+2\t\x1b[0m\r\n"

func m3RouteSource(t *testing.T, f *dbFixture, caseID, actorID, label string, grant bool) ledger.EvidenceItem {
	t.Helper()
	response := f.upload(caseID, "", `filename="analysis.txt"`, []byte("synthetic original analysis source "+label))
	if response.Code != http.StatusCreated {
		t.Fatalf("fixture upload = %d %s", response.Code, response.Body)
	}
	id := decodeJSON(t, response)["id"].(string)
	item, err := f.db.GetEvidence(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	ledgertest.GrantUpload(t, f.db, caseID, id)
	if grant {
		m3RouteGrant(t, f, caseID, id, actorID, true)
	}
	return item
}

func m3RouteGrant(t *testing.T, f *dbFixture, caseID, evidenceID, actorID string, grant bool) {
	t.Helper()
	if grant {
		execReachFixture(t, f, "INSERT INTO analysis_readers(case_id,evidence_id,actor_id) VALUES ($1,$2,$3)", caseID, evidenceID, actorID)
		return
	}
	execReachFixture(t, f, "DELETE FROM analysis_readers WHERE case_id=$1 AND evidence_id=$2 AND actor_id=$3", caseID, evidenceID, actorID)
}

func m3RouteAdmit(t *testing.T, f *dbFixture, source ledger.EvidenceItem, revision string) analysis.Admission {
	t.Helper()
	admission, err := f.apiDB.AdmitAnalysis(t.Context(), analysis.WorkSpec{
		CaseID: source.CaseID, EvidenceID: source.ID, Kind: analysis.KindNormalize, Revision: revision, EstimatedBytes: source.SizeBytes,
	})
	if err != nil {
		t.Fatal(err)
	}
	return admission
}

func m3RouteClaim(t *testing.T, f *dbFixture) analysis.Lease {
	t.Helper()
	lease, err := f.db.ClaimAnalysis(t.Context(), analysis.KindNormalize, "api-fixture", analysis.Pressure{FreeBytes: 8 << 30, Healthy: true})
	if err != nil || lease == nil {
		t.Fatalf("claim normalization = %+v %v", lease, err)
	}
	return *lease
}

func m3RoutePublish(t *testing.T, f *dbFixture, source ledger.EvidenceItem, partial bool) (*os.Root, []analysis.Event) {
	t.Helper()
	if admission := m3RouteAdmit(t, f, source, "m3-api-v1"); admission.State != "admitted" {
		t.Fatalf("normalization = %+v", admission)
	}
	lease := m3RouteClaim(t, f)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	ctx := ledger.WithLakeRoot(t.Context(), root)
	const generationID = "api-events-v1"
	spec := parquet.BuildSpec{
		Lease: lease, GenerationID: generationID, ScopeRevision: lease.Revision, SourceSHA256: source.SHA256,
		SourceSize: source.SizeBytes, SourceFormat: "audit", ParserVersion: "parser1",
		SchemaVersion: "1.10", MappingVersion: "mapping1", MaxRows: 3, MaxBytes: 128 << 10,
		StoragePressure: func(context.Context) analysis.Pressure {
			return analysis.Pressure{FreeBytes: 8 << 30, Healthy: true}
		},
		RecordDeferral: func(context.Context, analysis.Lease) error { return errors.New("fixture storage deferral") },
	}
	writer, err := parquet.OpenWriter(ctx, root, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Abort()
	var events []analysis.Event
	clockError := 2 * time.Second
	for i, claim := range []string{"2021-06-11T01:00:00+04:00", "2021-06-11T01:00:05+04:00", "2021-06-11T01:00:10-00:00"} {
		ref := analysis.RawRef{CaseID: source.CaseID, EvidenceID: source.ID, SHA256: source.SHA256, Size: source.SizeBytes,
			Format: spec.SourceFormat, Locator: "offset:" + strconv.Itoa(i)}
		events = append(events, analysis.Event{
			Ref: ref, ID: analysis.EventID(ref), SourceID: source.ID, ClassUID: 6003,
			ParserVersion: spec.ParserVersion, SchemaVersion: spec.SchemaVersion, MappingVersion: spec.MappingVersion,
			Time: analysis.ResolveTime(analysis.TimeInput{Claimed: claim, Basis: "source", Zone: "+04:00",
				ObservedAt: t0, IngestedAt: t0, Precision: time.Second, ErrorBound: &clockError}),
			Fields: map[string]string{"message": m3HostileMessage + strconv.Itoa(i)},
		})
	}
	if err := writer.Append(ctx, events); err != nil {
		t.Fatal(err)
	}
	segment, err := writer.Seal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	coverage := analysis.Coverage{
		Parsed:         uint64(len(events)),
		VerifiedRanges: []analysis.CoverageRange{{FromUTC: *events[0].Time.EarliestUTC, ToUTC: *events[1].Time.LatestUTC}},
	}
	if partial {
		coverage.Unknown = true
		coverage.ReasonCodes = []analysis.CoverageReason{analysis.CoverageSourceGap}
	}
	if err := f.db.PublishSegment(ctx, lease, segment, coverage); err != nil {
		t.Fatal(err)
	}
	if err := f.db.ActivateLakeGeneration(ctx, lease, generationID, coverage); err != nil {
		t.Fatal(err)
	}
	return root, events
}

func m3RouteBroker(f *dbFixture, root *os.Root, events []analysis.Event) *lakequery.Client {
	return &lakequery.Client{Broker: &lakequery.Broker{
		Authority: f.apiDB, Root: root, CursorKey: []byte(strings.Repeat("k", 32)),
		Engine: m3RouteEngine(func(_ context.Context, req lakequery.EngineRequest, _ []lakequery.SegmentInput) ([]analysis.Event, error) {
			var out []analysis.Event
			beforeCursor := req.After.ID != ""
			for _, row := range events {
				if beforeCursor {
					if row.ID == req.After.ID {
						beforeCursor = false
					}
					continue
				}
				q := req.Query
				if q.EqualField == "event_id" && q.EqualValue != row.ID || !q.IncludeUnknown && row.Time.BestUTC == nil ||
					!strings.Contains(row.Fields["message"], q.Contains) {
					continue
				}
				if row.Time.BestUTC != nil && (q.From != nil && row.Time.LatestUTC.Before(*q.From) ||
					q.To != nil && row.Time.EarliestUTC.After(*q.To)) {
					continue
				}
				out = append(out, row)
			}
			if req.TotalMatches != nil {
				*req.TotalMatches = uint64(len(out))
			}
			return out[:min(len(out), req.Query.Limit+1)], nil
		}),
	}}
}

func TestM3OperatorCapacityResponse(t *testing.T) {
	response := httptest.NewRecorder()
	writeEventReadError(response, lakequery.ErrCapacity, "case")
	assertError(t, response, http.StatusTooManyRequests, "query_capacity")
	if response.Header().Get("Retry-After") == "" {
		t.Fatal("capacity refusal lacks retry guidance")
	}
}

func TestM3AnalysisRouteScope(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Scoped analysis")["id"].(string)
	base := "/api/v1/cases/" + caseID
	actorID := m3RouteActor(t, f)
	outsiderID := ledger.NewID()
	outsider := secondReachSession(t, f, outsiderID)
	for _, path := range []string{"/event-records", "/event-records/" + m3TestEventID, "/event-records.csv", "/analysis-progress", "/analysis-detections"} {
		t.Run(path, func(t *testing.T) {
			response := doRequest(f.server, http.MethodGet, base+path, "", nil, true)
			if response.Code != http.StatusUnauthorized {
				t.Fatalf("anonymous status = %d, want 401", response.Code)
			}
			response = doRequest(f.server, http.MethodGet, base+path, "", outsider, true)
			assertError(t, response, http.StatusNotFound, "not_found")
			foreign := doRequest(f.server, http.MethodGet, "/api/v1/cases/"+ledger.NewID()+path, "", f.cookie, true)
			if foreign.Code != response.Code || foreign.Body.String() != response.Body.String() {
				t.Fatalf("a foreign case can be distinguished from an absent case: %s / %s", response.Body, foreign.Body)
			}
		})
	}

	source := m3RouteSource(t, f, caseID, actorID, "visible", true)
	root, events := m3RoutePublish(t, f, source, false)
	client := m3RouteBroker(f, root, events)
	f.server.backend.EventReader = client
	search := base + "/event-records"
	detail := search + "/" + events[0].ID
	csvPath := base + "/event-records.csv"
	t.Run("pinned_export_and_search_totals", func(t *testing.T) {
		pending := m3RouteSource(t, f, caseID, actorID, "later publication", true)
		defer m3RouteGrant(t, f, caseID, pending.ID, actorID, false)
		// A reader grant enters analysis_progress's scope only on admission.
		// Admit now so publication below changes the manifest alone.
		if a := m3RouteAdmit(t, f, pending, "m3-api-v1"); a.State != "admitted" {
			t.Fatalf("pending normalization = %+v", a)
		}
		before, err := f.apiDB.QuerySnapshot(t.Context(), caseID, actorID, analysis.Query{})
		if err != nil {
			t.Fatal(err)
		}
		first := m3RouteOK(t, m3RouteGet(f, search+"?limit=1"))
		token, _ := first["snapshot_token"].(string)
		if token == "" || first["total_matches"] != float64(2) || first["truncated"] != true {
			t.Fatalf("missing first page metadata: %v", first)
		}
		last := m3RouteOK(t, m3RouteGet(f, search+"?limit=1&cursor="+url.QueryEscape(first["next_cursor"].(string))))
		if last["total_matches"] != float64(2) || last["truncated"] != false || last["snapshot_token"] != token {
			t.Fatalf("unstable totals or pin: %v", last)
		}
		m3RoutePublish(t, f, pending, false)
		latest, err := f.apiDB.QuerySnapshot(t.Context(), caseID, actorID, analysis.Query{})
		if err != nil || before.ID != first["snapshot_id"] || latest.ID == before.ID || latest.ScopeRevision != before.ScopeRevision ||
			len(latest.Generations) != len(before.Generations)+1 {
			t.Fatalf("expected an appended manifest under unchanged authority: %v", err)
		}
		path := csvPath + "?snapshot_token=" + url.QueryEscape(token)
		for range 2 {
			response := m3RouteGet(f, path)
			if response.Code != http.StatusOK {
				t.Fatalf("pinned CSV failed: %d %s", response.Code, response.Body)
			}
			rows, err := csv.NewReader(response.Body).ReadAll()
			if err != nil || len(rows) != 3 || rows[0][0] != "event_id" ||
				rows[1][0] != "Text: "+events[0].ID || rows[2][0] != "Text: "+events[1].ID {
				t.Fatalf("pinned CSV did not restart at first match: %d %v %v", response.Code, rows, err)
			}
		}
		for _, bad := range []string{path + "&contains=changed", path + "tampered"} {
			assertError(t, m3RouteGet(f, bad), http.StatusConflict, "stale_cursor")
		}
		for _, bad := range []string{csvPath + "?snapshot_token=", path + "&snapshot_token=a", path + "&cursor=x", search + "?snapshot_token=x"} {
			assertError(t, m3RouteGet(f, bad), http.StatusBadRequest, "invalid_query")
		}
		m3RouteGrant(t, f, caseID, source.ID, actorID, false)
		defer m3RouteGrant(t, f, caseID, source.ID, actorID, true)
		denied := m3RouteGet(f, path)
		assertError(t, denied, http.StatusConflict, "stale_cursor")
		if denied.Header().Get("Content-Disposition") != "" || strings.Contains(denied.Body.String(), source.ID) {
			t.Fatal("revoked export returned evidence")
		}
	})
	t.Run("hidden_source_does_not_change_shape_or_counts", func(t *testing.T) {
		before := m3RouteGet(f, search)
		beforeProgress := m3RouteGet(f, base+"/analysis-progress")
		m3RouteOK(t, before)
		m3RouteOK(t, beforeProgress)
		hidden := m3RouteSource(t, f, caseID, actorID, "hidden", false)
		if admission := m3RouteAdmit(t, f, hidden, "m3-api-v1"); admission.State != "admitted" {
			t.Fatalf("hidden work not admitted: %+v", admission)
		}
		check := func() {
			for path, prior := range map[string]*httptest.ResponseRecorder{search: before, base + "/analysis-progress": beforeProgress} {
				after := m3RouteGet(f, path)
				a, b := m3RouteOK(t, after), m3RouteOK(t, prior)
				// Fresh searches generate a random export token for the same snapshot.
				delete(a, "snapshot_token")
				delete(b, "snapshot_token")
				if !reflect.DeepEqual(a, b) {
					t.Fatalf("hidden source changed %s response: %s / %s", path, prior.Body, after.Body)
				}
			}
		}
		check()
		m3RoutePublish(t, f, hidden, true)
		check()
	})
	t.Run("poisoned_ids_and_foreign_event", func(t *testing.T) {
		for _, path := range []string{search + "/%3Cpoison%3E", search + "/" + strings.ToUpper(events[0].ID), search + "/" + m3TestEventID,
			"/api/v1/cases/poisoned-case/event-records"} {
			response := m3RouteGet(f, path)
			if response.Code != http.StatusBadRequest && response.Code != http.StatusNotFound {
				t.Fatalf("poisoned path status = %d %s", response.Code, response.Body)
			}
			if strings.Contains(response.Body.String(), "poison") || strings.Contains(response.Body.String(), source.ID) {
				t.Fatalf("error reflects route data: %s", response.Body)
			}
		}
	})
	t.Run("opaque_cursor_binding", func(t *testing.T) {
		path := search + "?limit=1"
		first := m3RouteOK(t, m3RouteGet(f, path))
		cursor, _ := first["next_cursor"].(string)
		if cursor == "" || first["snapshot_id"] == "" || len(list(t, first, "items")) != 1 {
			t.Fatalf("missing cursor or snapshot from first page: %v", first)
		}
		nextPath := path + "&cursor=" + url.QueryEscape(cursor)
		next := m3RouteOK(t, m3RouteGet(f, nextPath))
		if next["snapshot_id"] != first["snapshot_id"] || len(list(t, next, "items")) != 1 ||
			m3RouteObject(t, list(t, next, "items")[0])["id"] != events[1].ID {
			t.Fatalf("cursor shifted snapshot or skipped next event: %v", next)
		}
		assertError(t, m3RouteGet(f, path+"&cursor=forged-"+url.QueryEscape(cursor)), http.StatusConflict, "stale_cursor")
		assertError(t, m3RouteGet(f, nextPath+"&contains=another-filter"), http.StatusConflict, "stale_cursor")
		m3RouteGrant(t, f, caseID, source.ID, outsiderID, true)
		execReachFixture(t, f, "UPDATE cases SET created_by=$2 WHERE id=$1", caseID, outsiderID)
		m3RouteOK(t, doRequest(f.server, http.MethodGet, path, "", outsider, true))
		assertError(t, doRequest(f.server, http.MethodGet, nextPath, "", outsider, true), http.StatusConflict, "stale_cursor")
		execReachFixture(t, f, "UPDATE cases SET created_by=$2 WHERE id=$1", caseID, actorID)
		m3RouteGrant(t, f, caseID, source.ID, outsiderID, false)
		m3RouteGrant(t, f, caseID, source.ID, actorID, false)
		assertError(t, m3RouteGet(f, nextPath), http.StatusConflict, "stale_cursor")
		m3RouteGrant(t, f, caseID, source.ID, actorID, true)
	})
	t.Run("authorized_detail_pivots_to_original", func(t *testing.T) {
		record := m3RouteOK(t, m3RouteGet(f, detail))
		ref := m3RouteObject(t, record["ref"])
		if record["id"] != events[0].ID || ref["case_id"] != caseID || ref["evidence_id"] != source.ID ||
			ref["sha256"] != source.SHA256 || ref["locator"] != "offset:0" {
			t.Fatalf("detail lost exact custody reference: %v", record)
		}
		item := m3RouteOK(t, m3RouteGet(f, "/api/v1/evidence/"+source.ID))
		if item["sha256"] != ref["sha256"] || item["case_id"] != ref["case_id"] {
			t.Fatalf("evidence pivot does not resolve original: %v", item)
		}
		fields := m3RouteObject(t, record["fields"])
		message := m3RouteObject(t, fields["message"])
		var escapes []string
		for _, part := range list(t, message, "parts") {
			if esc, ok := m3RouteObject(t, part)["esc"].(string); ok {
				escapes = append(escapes, esc)
			}
		}
		if fmt.Sprint(escapes) != "[U+0009 U+001B U+000D U+000A]" {
			t.Fatalf("event detail leaked or lost hostile controls: %v", message)
		}
		m3RouteGrant(t, f, caseID, source.ID, actorID, false)
		assertError(t, m3RouteGet(f, detail), http.StatusNotFound, "not_found")
		m3RouteGrant(t, f, caseID, source.ID, actorID, true)
	})
	t.Run("foreign_reader_row_is_rejected", func(t *testing.T) {
		foreign := events[0]
		foreign.Ref.CaseID = ledger.NewID()
		foreign.ID = analysis.EventID(foreign.Ref)
		f.server.backend.EventReader = m3RouteReader{
			search: func(_ context.Context, snap analysis.Snapshot, _ analysis.Query) (analysis.QueryPage, error) {
				return analysis.QueryPage{Events: []analysis.Event{foreign}, SnapshotID: snap.ID}, nil
			},
			get: func(context.Context, analysis.Snapshot, string) (analysis.Event, error) {
				return foreign, nil
			},
		}
		t.Cleanup(func() { f.server.backend.EventReader = client })
		assertError(t, m3RouteGet(f, search), http.StatusNotFound, "not_found")
		assertError(t, m3RouteGet(f, search+"/"+foreign.ID), http.StatusNotFound, "not_found")
		assertError(t, m3RouteGet(f, csvPath), http.StatusNotFound, "not_found")
	})
	t.Run("revoked_before_serialization_or_export", func(t *testing.T) {
		for _, path := range []string{search, detail, csvPath} {
			t.Run(path, func(t *testing.T) {
				revoke := func() { m3RouteGrant(t, f, caseID, source.ID, actorID, false) }
				f.server.backend.EventReader = m3RouteReader{
					search: func(ctx context.Context, snap analysis.Snapshot, q analysis.Query) (analysis.QueryPage, error) {
						page, err := client.Search(ctx, snap, q)
						if err == nil && len(page.Events) != 0 {
							revoke()
						}
						return page, err
					},
					get: func(ctx context.Context, snap analysis.Snapshot, id string) (analysis.Event, error) {
						record, err := client.GetEvent(ctx, snap, id)
						if err == nil {
							revoke()
						}
						return record, err
					},
				}
				t.Cleanup(func() { f.server.backend.EventReader = client })
				response := m3RouteGet(f, path)
				assertError(t, response, http.StatusNotFound, "not_found")
				if response.Header().Get("Content-Disposition") != "" || strings.Contains(response.Body.String(), source.ID) {
					t.Fatalf("revoked read emitted evidence or attachment headers: %v %s", response.Header(), response.Body)
				}
				m3RouteGrant(t, f, caseID, source.ID, actorID, true)
			})
		}
	})
	t.Run("csv_attachment_and_formula_neutralization", func(t *testing.T) {
		response := m3RouteGet(f, csvPath)
		if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("CSV response = %d %v %s", response.Code, response.Header(), response.Body)
		}
		disposition, params, err := mime.ParseMediaType(response.Header().Get("Content-Disposition"))
		contentType, _, typeErr := mime.ParseMediaType(response.Header().Get("Content-Type"))
		if err != nil || typeErr != nil || disposition != "attachment" || !strings.HasSuffix(params["filename"], ".csv") ||
			contentType != "text/csv" || strings.ContainsAny(params["filename"], "\r\n/\\") {
			t.Fatalf("CSV attachment headers = %v", response.Header())
		}
		records, err := csv.NewReader(response.Body).ReadAll()
		if err != nil || len(records) != 3 {
			t.Fatalf("CSV records = %v, %v", records, err)
		}
		for i, row := range records[1:] {
			hit := false
			for _, cell := range row {
				if strings.ContainsAny(cell, "\t\x1b\r\n") {
					t.Fatalf("raw hostile control survives in CSV row %d: %q", i, cell)
				}
				if strings.Contains(cell, "=1+2") {
					hit = strings.HasPrefix(cell, "Text: ") && strings.Contains(cell, "[U+001B]")
				}
			}
			if !hit {
				t.Fatalf("formula-like message was not projected as inert text: %q", row)
			}
		}
	})
	t.Run("csv_late_page_partial_coverage", func(t *testing.T) {
		f.server.backend.EventReader = m3RouteReader{search: func(_ context.Context, snap analysis.Snapshot, q analysis.Query) (analysis.QueryPage, error) {
			page := analysis.QueryPage{Events: []analysis.Event{events[0]}, Coverage: analysis.Coverage{Parsed: 2}, SnapshotID: snap.ID}
			if q.Cursor == "" {
				page.NextCursor = "second-page"
			} else {
				page.Events[0] = events[1]
				page.Coverage.Unknown = true
				page.Coverage.ReasonCodes = []analysis.CoverageReason{analysis.CoverageSegmentRefused}
			}
			return page, nil
		}}
		t.Cleanup(func() { f.server.backend.EventReader = client })
		response := m3RouteGet(f, csvPath)
		if response.Code != http.StatusOK || response.Header().Get("X-Fartex-Coverage") != "partial" ||
			response.Header().Get("X-Fartex-Coverage-Unknown") != "true" {
			t.Fatalf("later export page lost partial coverage: %d %v %s", response.Code, response.Header(), response.Body)
		}
	})
	t.Run("csv_row_and_byte_caps", func(t *testing.T) {
		for _, large := range []bool{false, true} {
			t.Run(fmt.Sprintf("large_fields_%t", large), func(t *testing.T) {
				sample := events[0]
				if large {
					sample.Fields = map[string]string{"message": strings.Repeat("é", 4096)}
				}
				f.server.backend.EventReader = m3RouteReader{search: func(_ context.Context, snap analysis.Snapshot, q analysis.Query) (analysis.QueryPage, error) {
					if q.Limit < 1 || q.Limit > analysis.MaxQueryRows {
						t.Fatalf("unbounded CSV page size: %d", q.Limit)
					}
					cursor, _ := strconv.Atoi(q.Cursor)
					total := 10_001
					if large {
						total = 6_000
					}
					count := min(q.Limit, total-cursor)
					rows := make([]analysis.Event, count)
					for i := range rows {
						rows[i] = sample
					}
					var next string
					if cursor+count < total {
						next = strconv.Itoa(cursor + count)
					}
					return analysis.QueryPage{Events: rows, NextCursor: next, SnapshotID: snap.ID}, nil
				}}
				t.Cleanup(func() { f.server.backend.EventReader = client })
				response := m3RouteGet(f, csvPath)
				assertError(t, response, http.StatusUnprocessableEntity, "filter_too_wide")
				if response.Header().Get("Content-Disposition") != "" || response.Body.Len() > 1024 {
					t.Fatalf("overwide export sent a partial attachment: %v %d", response.Header(), response.Body.Len())
				}
			})
		}
	})
}

const m3TestEventID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestM3PinnedCoverage(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Pinned coverage")["id"].(string)
	source := m3RouteSource(t, f, caseID, m3RouteActor(t, f), "first publication", true)
	if a := m3RouteAdmit(t, f, source, "m3-api-v1"); a.State != "admitted" {
		t.Fatalf("admit normalization = %+v", a)
	}
	client := m3RouteBroker(f, nil, nil)
	f.server.backend.EventReader = client
	base := "/api/v1/cases/" + caseID + "/event-records"
	const bounds = "?from=2021-06-10T21%3A00%3A00Z&to=2021-06-10T21%3A00%3A05Z"
	search := func(state string, unknown bool) map[string]any {
		t.Helper()
		page := m3RouteOK(t, m3RouteGet(f, base+bounds+"&limit=1"))
		coverage := m3RouteObject(t, page["coverage"])
		if token, _ := page["snapshot_token"].(string); token == "" || coverage["state"] != state || coverage["unknown"] != unknown {
			t.Fatalf("expected pinned %s coverage: %v", state, page)
		}
		return page
	}
	checkCSV := func(page map[string]any, count int) {
		t.Helper()
		response := m3RouteGet(f, base+".csv"+bounds+"&snapshot_token="+url.QueryEscape(page["snapshot_token"].(string)))
		if response.Code != http.StatusOK {
			t.Fatalf("export failed: %d %s", response.Code, response.Body)
		}
		rows, err := csv.NewReader(response.Body).ReadAll()
		if err != nil || len(rows) != count+1 {
			t.Fatalf("expected %d pinned matches: %v %v", count, rows, err)
		}
		want := m3RouteObject(t, page["coverage"])
		if response.Header().Get("X-Fartex-Coverage") != want["state"] ||
			response.Header().Get("X-Fartex-Coverage-Unknown") != fmt.Sprint(want["unknown"]) {
			t.Errorf("CSV coverage changed since search: want %v, got %v", want, response.Header())
		}
	}
	pending := search("pending", true)
	root, events := m3RoutePublish(t, f, source, false)
	client.Broker.Root = root
	client.Broker.Engine = m3RouteBroker(f, root, events).Broker.Engine
	complete := search("complete", false)
	checkCSV(pending, 0)

	// Queuing additional work on an admitted source changes progress while
	// the search's authorization and normalized generation remain valid.
	a, err := f.apiDB.AdmitAnalysis(t.Context(), analysis.WorkSpec{CaseID: caseID, EvidenceID: source.ID,
		Kind: analysis.KindScan, Revision: "extra-scan", EstimatedBytes: source.SizeBytes})
	if err != nil || a.State != "admitted" {
		t.Fatalf("admit scan = %+v %v", a, err)
	}
	search("partial", true)
	checkCSV(complete, 2)
	next := m3RouteOK(t, m3RouteGet(f, base+bounds+"&limit=1&cursor="+url.QueryEscape(complete["next_cursor"].(string))))
	if !reflect.DeepEqual(next["coverage"], complete["coverage"]) {
		t.Fatalf("cursor coverage changed: %v / %v", complete["coverage"], next["coverage"])
	}
}

func TestM3CoverageListCaps(t *testing.T) {
	for _, extra := range []int{0, 1} {
		c := analysis.Coverage{VerifiedRanges: make([]analysis.CoverageRange, 1024+extra)}
		for i := range 32 + extra {
			c.ReasonCodes = append(c.ReasonCodes, analysis.CoverageReason(fmt.Sprintf("reason_%d", i)))
		}
		raw, err := json.Marshal(eventCoverage(c, analysis.Snapshot{}, analysis.Progress{}))
		if err != nil {
			t.Fatal(err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatal(err)
		}
		if len(list(t, obj, "verified_ranges")) != 1024 || len(list(t, obj, "reason_codes")) != 32 ||
			obj["verified_ranges_total"] != float64(1024+extra) || obj["reason_codes_total"] != float64(32+extra) ||
			obj["truncated"] != (extra > 0) {
			t.Fatalf("incorrect coverage caps or totals at extra=%d", extra)
		}
	}
}

func TestM3AnalysisDetections(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Scoped detection receipts")["id"].(string)
	path := "/api/v1/cases/" + caseID + "/analysis-detections"
	actor := m3RouteActor(t, f)
	visible := m3RouteSource(t, f, caseID, actor, "visible", true)
	hidden := m3RouteSource(t, f, caseID, actor, "hidden", false)
	const revision = "route-scan"
	execReachFixture(t, f, `INSERT INTO lake_detection_rules(scan_revision,engine,engine_version,rule_id,rule_version,rule_digest,
		canonical_detector_id,authors,pack_digest,compiler_version,field_map_version)
		VALUES ($1,'yara-x','1.25.0','fixture-file-0','1',$2,'',ARRAY['File Author'],'','',''),
		       ($1,'yara-x','1.25.0','fixture-file-1','1',$2,'',ARRAY['File Author'],'','','')`, revision, m3TestEventID)
	ctx := t.Context()
	for _, item := range []ledger.EvidenceItem{visible, hidden} {
		a, err := f.apiDB.AdmitAnalysis(ctx, analysis.WorkSpec{CaseID: caseID, EvidenceID: item.ID, Kind: analysis.KindScan,
			Revision: revision, EstimatedBytes: item.SizeBytes})
		if err != nil || a.State != "admitted" {
			t.Fatalf("admit scan = %+v %v", a, err)
		}
		lease, err := f.db.ClaimAnalysis(ctx, analysis.KindScan, "api-scanner", analysis.Pressure{FreeBytes: 8 << 30, Healthy: true})
		if err != nil || lease == nil || lease.EvidenceID != item.ID {
			t.Fatalf("claim scan = %+v %v", lease, err)
		}
		ref := analysis.RawRef{CaseID: caseID, EvidenceID: item.ID, SHA256: item.SHA256, Size: item.SizeBytes, Format: "file", Locator: "offset:0"}
		match := analysis.FindingMatch{RuleVersion: "1", RuleDigest: m3TestEventID,
			Engine: analysis.EngineYARA, EngineVersion: "1.25.0", Authors: []string{"File Author"}, Ref: ref, EventID: analysis.EventID(ref)}
		for i := range 2 {
			match.RuleID = "fixture-file-" + strconv.Itoa(i)
			match.FileOffsets = []analysis.FileMatchOffset{{Offset: int64(i), Length: 1}}
			if err := f.db.AddLakeMatches(ctx, *lease, []analysis.FindingMatch{match}); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.db.FinishAnalysis(ctx, *lease, analysis.Outcome{State: "covered"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []string{"limit=0", "limit=101", "limit=1&limit=2", "cursor=-1", "cursor=bad", "evidence_id=bad", "sql=bad"} {
		assertError(t, m3RouteGet(f, path+"?"+query), http.StatusBadRequest, "invalid_query")
	}
	page := m3RouteOK(t, m3RouteGet(f, path+"?limit=1"))
	cursor, _ := page["next_cursor"].(string)
	if cursor == "" || page["truncated"] != true || len(list(t, page, "items")) != 1 {
		t.Fatalf("missing detection page: %v", page)
	}
	last := m3RouteOK(t, m3RouteGet(f, path+"?limit=1&cursor="+url.QueryEscape(cursor)))
	if last["next_cursor"] != nil || last["truncated"] != false || len(list(t, last, "items")) != 1 {
		t.Fatalf("unexpected detection lookahead: %v", last)
	}
	for i, body := range []map[string]any{page, last} {
		item := m3RouteObject(t, list(t, body, "items")[0])
		receipt := m3RouteObject(t, list(t, item, "receipts")[0])
		if receipt["rule_digest"] != m3TestEventID || receipt["engine"] != analysis.EngineYARA ||
			m3RouteObject(t, receipt["ref"])["evidence_id"] != visible.ID || strings.Contains(fmt.Sprint(body), hidden.ID) ||
			m3RouteObject(t, list(t, receipt, "file_offsets")[0])["offset"] != float64(i) ||
			!strings.Contains(fmt.Sprint(receipt["authors"]), "File Author") || item["receipts_truncated"] != false {
			t.Fatalf("incorrect scoped detection: %v", body)
		}
	}
	assertError(t, m3RouteGet(f, path+"?evidence_id="+hidden.ID), http.StatusNotFound, "not_found")
	m3RouteGrant(t, f, caseID, visible.ID, actor, false)
	assertError(t, m3RouteGet(f, path+"?evidence_id="+visible.ID), http.StatusNotFound, "not_found")
	if got := m3RouteOK(t, m3RouteGet(f, path)); len(list(t, got, "items")) != 0 || got["next_cursor"] != nil {
		t.Fatalf("revocation exposed detections: %v", got)
	}
}

func TestM3ProgressAndTimelineAPI(t *testing.T) {
	f := newDBFixture(t)
	caseID, _ := seedFindings(t, f)
	base := "/api/v1/cases/" + caseID
	actorID := m3RouteActor(t, f)
	progress := base + "/analysis-progress"
	search := base + "/event-records"
	t.Run("admitted_deferred_storage_blocked_retry_and_failure", func(t *testing.T) {
		execReachFixture(t, f, "UPDATE analysis_queue_limits SET case_jobs=1")
		first := m3RouteSource(t, f, caseID, actorID, "queued one", true)
		second := m3RouteSource(t, f, caseID, actorID, "queued two", true)
		if a := m3RouteAdmit(t, f, first, "queue-test"); a.State != "admitted" {
			t.Fatalf("first work should be admitted: %+v", a)
		}
		queued := m3RouteOK(t, m3RouteGet(f, progress))
		m3RouteProgress(t, queued, "pending", 1, 0, 0, 0, 0)
		if at, ok := queued["oldest_pending_at"].(string); !ok || !strings.HasSuffix(at, "Z") || queued["last_covered_at"] != nil {
			t.Fatalf("admission watermark = %v", queued)
		}
		if a := m3RouteAdmit(t, f, second, "queue-test"); a.State != "deferred" {
			t.Fatalf("second work should be deferred: %+v", a)
		}
		deferred := m3RouteOK(t, m3RouteGet(f, progress))
		m3RouteProgress(t, deferred, "pending", 1, 1, 0, 0, 0)
		if deferred["reason"] != "queue_capacity" {
			t.Fatalf("deferral reason = %v", deferred)
		}
		lease := m3RouteClaim(t, f)
		m3RouteProgress(t, m3RouteOK(t, m3RouteGet(f, progress)), "pending", 0, 1, 1, 0, 0)
		outcome := analysis.Outcome{State: "retry", Reason: "storage_pressure"}
		if err := f.db.FinishAnalysis(t.Context(), lease, outcome); err != nil {
			t.Fatal(err)
		}
		blocked := m3RouteOK(t, m3RouteGet(f, progress))
		m3RouteProgress(t, blocked, "pending", 1, 1, 0, 0, 0)
		if blocked["reason"] != "storage_pressure" {
			t.Fatalf("storage-blocked progress lost its reason: %v", blocked)
		}
		if next, err := f.db.ClaimAnalysis(t.Context(), analysis.KindNormalize, "disk-blocked", analysis.Pressure{Healthy: true}); err != nil || next != nil {
			t.Fatalf("disk-blocked worker claim = %+v %v", next, err)
		}
		execReachFixture(t, f, "UPDATE jobs SET run_after=now()-interval '10 seconds' WHERE id=$1", lease.JobID)
		retry := m3RouteClaim(t, f)
		if retry.JobID != lease.JobID || retry.Generation <= lease.Generation {
			t.Fatalf("retry did not advance lease generation: %+v / %+v", lease, retry)
		}
		m3RouteProgress(t, m3RouteOK(t, m3RouteGet(f, progress)), "pending", 0, 1, 1, 0, 0)
		if err := f.db.FinishAnalysis(t.Context(), retry, analysis.Outcome{State: "failed", Reason: "processing_failed"}); err != nil {
			t.Fatal(err)
		}
		failed := m3RouteOK(t, m3RouteGet(f, progress))
		if failed["failed"] != float64(1) || failed["covered"] != float64(0) || failed["reason"] != "processing_failed" ||
			failed["state"] == "complete" {
			t.Fatalf("failed work presented as complete: %v", failed)
		}
		secondLease := m3RouteClaim(t, f)
		if secondLease.EvidenceID != second.ID {
			t.Fatalf("deferred work was not redispatched: %+v", secondLease)
		}
		if err := f.db.FinishAnalysis(t.Context(), secondLease, analysis.Outcome{State: "covered"}); err != nil {
			t.Fatal(err)
		}
		partial := m3RouteOK(t, m3RouteGet(f, progress))
		m3RouteProgress(t, partial, "partial", 0, 0, 0, 1, 1)
		if at, ok := partial["last_covered_at"].(string); !ok || !strings.HasSuffix(at, "Z") {
			t.Fatalf("covered watermark = %v", partial)
		}
		m3RouteGrant(t, f, caseID, first.ID, actorID, false)
		m3RouteGrant(t, f, caseID, second.ID, actorID, false)
	})
	source := m3RouteSource(t, f, caseID, actorID, "chronology", true)
	root, events := m3RoutePublish(t, f, source, true)
	client := m3RouteBroker(f, root, events)
	f.server.backend.EventReader = client
	t.Run("unknown_utc_offset_and_partial_coverage", func(t *testing.T) {
		completeCase := f.createCase("Completed analysis")["id"].(string)
		completeSource := m3RouteSource(t, f, completeCase, actorID, "completed", true)
		completeRoot, completeEvents := m3RoutePublish(t, f, completeSource, false)
		f.server.backend.EventReader = m3RouteBroker(f, completeRoot, completeEvents)
		completeBase := "/api/v1/cases/" + completeCase
		complete := m3RouteOK(t, m3RouteGet(f, completeBase+"/analysis-progress"))
		m3RouteProgress(t, complete, "complete", 0, 0, 0, 0, 1)
		const bounded = "from=2021-06-10T21%3A00%3A00Z&to=2021-06-10T21%3A00%3A05Z"
		empty := m3RouteOK(t, m3RouteGet(f, completeBase+"/event-records?contains=absent&"+bounded))
		coverage := m3RouteObject(t, empty["coverage"])
		if len(list(t, empty, "items")) != 0 || coverage["state"] != "complete" || coverage["unknown"] != false {
			t.Fatalf("complete empty search = %v", empty)
		}
		f.server.backend.EventReader = client
		partial := m3RouteOK(t, m3RouteGet(f, search+"?contains=absent&"+bounded))
		coverage = m3RouteObject(t, partial["coverage"])
		if len(list(t, partial, "items")) != 0 || coverage["state"] != "partial" || coverage["unknown"] != true {
			t.Fatalf("partial empty search hid coverage gap: %v", partial)
		}
		m3RouteProgress(t, m3RouteOK(t, m3RouteGet(f, progress)), "partial", 0, 0, 0, 0, 1)
		assertError(t, m3RouteGet(f, search+"/"+m3TestEventID), http.StatusConflict, "coverage_unknown")
		page := m3RouteOK(t, m3RouteGet(f, search+"?include_unknown=true"))
		items := list(t, page, "items")
		if len(items) != 3 || m3RouteObject(t, items[0])["id"] != events[0].ID || m3RouteObject(t, items[2])["id"] != events[2].ID {
			t.Fatalf("timeline search must put known items first and include unresolved time: %v", page)
		}
		known := m3RouteObject(t, m3RouteObject(t, items[0])["time"])
		if known["best_utc"] != "2021-06-10T21:00:00Z" || known["earliest_utc"] != "2021-06-10T20:59:57Z" ||
			known["latest_utc"] != "2021-06-10T21:00:03Z" || !strings.Contains(fmt.Sprint(known["claimed"]), "2021-06-11T01:00:00+04:00") {
			t.Fatalf("timeline lost clock uncertainty or original offset: %v", known)
		}
		unknown := m3RouteObject(t, m3RouteObject(t, items[2])["time"])
		if unknown["unknown"] != true || unknown["best_utc"] != nil || unknown["earliest_utc"] != nil || unknown["latest_utc"] != nil {
			t.Fatalf("unknown clock acquired invented UTC bounds: %v", unknown)
		}
		narrow := m3RouteOK(t, m3RouteGet(f, search+"?from=2021-06-11T01%3A00%3A07%2B04%3A00&to=2021-06-11T01%3A00%3A07%2B04%3A00"))
		narrowItems := list(t, narrow, "items")
		if len(narrowItems) != 1 || m3RouteObject(t, narrowItems[0])["id"] != events[1].ID {
			t.Fatalf("offset query lost inclusive interval overlap: %v", narrow)
		}
	})
	t.Run("limits_deadline_and_worker_outage", func(t *testing.T) {
		var calls int
		f.server.backend.EventReader = m3RouteReader{
			search: func(ctx context.Context, snap analysis.Snapshot, q analysis.Query) (analysis.QueryPage, error) {
				calls++
				if limit := map[int]int{1: 100, 2: 200}[calls]; q.Limit != limit {
					t.Errorf("reader limit = %d, want %d", q.Limit, limit)
				}
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 15*time.Second {
					t.Error("event reader received no bounded deadline")
				}
				return client.Search(ctx, snap, q)
			},
		}
		t.Cleanup(func() { f.server.backend.EventReader = client })
		m3RouteOK(t, m3RouteGet(f, search))
		m3RouteOK(t, m3RouteGet(f, search+"?limit=200"))
		for _, filter := range []string{"limit=201", "limit=-1", "limit=1&limit=2", "equal_field=unknown&equal_value=abc",
			"include_unknown=maybe", "from=yesterday", "equal_value=orphan"} {
			assertError(t, m3RouteGet(f, search+"?"+filter), http.StatusBadRequest, "invalid_query")
		}
		if calls != 2 {
			t.Fatalf("invalid queries reached reader: %d calls", calls)
		}
		previousProgress := m3RouteGet(f, progress)
		previousTimeline := m3RouteGet(f, base+"/timeline")
		f.server.backend.EventReader = m3RouteReader{search: func(context.Context, analysis.Snapshot, analysis.Query) (analysis.QueryPage, error) {
			return analysis.QueryPage{}, errors.New("secret worker diagnostic")
		}}
		response := m3RouteGet(f, search)
		assertError(t, response, http.StatusServiceUnavailable, "query_unavailable")
		if retry, err := strconv.Atoi(response.Header().Get("Retry-After")); err != nil || retry <= 0 ||
			strings.Contains(response.Body.String(), "secret worker diagnostic") || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("invalid retry or diagnostic leak: %v %s", response.Header(), response.Body)
		}
		for path, prior := range map[string]*httptest.ResponseRecorder{progress: previousProgress, base + "/timeline": previousTimeline} {
			got := m3RouteGet(f, path)
			if got.Code != http.StatusOK || got.Code != prior.Code || got.Body.String() != prior.Body.String() {
				t.Fatalf("worker outage changed readable %s state: %s / %s", path, prior.Body, got.Body)
			}
		}
		legacy := decodeJSON(t, previousTimeline)
		if len(list(t, legacy, "items")) != 4 || legacy["next_cursor"] != nil {
			t.Fatalf("finding timeline changed: %v", legacy)
		}
		findings := mustJSON(t, f, base+"/findings")
		id := m3RouteObject(t, list(t, findings, "items")[0])["id"].(string)
		occurrences := mustJSON(t, f, "/api/v1/findings/"+id+"/occurrences")
		if len(list(t, occurrences, "items")) != 1 {
			t.Fatalf("finding occurrence route changed: %v", occurrences)
		}
	})
	t.Run("scoped_sse_retains_framing", func(t *testing.T) {
		f.start(10*time.Second, 10*time.Second)
		stream := f.openStream(caseID, "")
		t.Cleanup(stream.cancel)
		if stream.response.StatusCode != http.StatusOK || stream.response.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("legacy SSE handshake changed: %d %v", stream.response.StatusCode, stream.response.Header)
		}
		first, ok := stream.next(t, 4*time.Second)
		if !ok || first.Type != "case.created" || first.ID <= 0 || !json.Valid([]byte(first.Data)) {
			t.Fatalf("legacy SSE framing changed: %+v", first)
		}
		m3RouteWaitInvalidation(t, stream)
		m3RouteGrant(t, f, caseID, source.ID, actorID, false)
		m3RouteWaitInvalidation(t, stream)
		stream.cancel()
		replay := f.openStream(caseID, strconv.FormatInt(first.ID, 10))
		t.Cleanup(replay.cancel)
		m3RouteWaitInvalidation(t, replay)
	})
}

func m3RouteWaitInvalidation(t *testing.T, stream *sseStream) {
	t.Helper()
	checkTimeout := time.After(4 * time.Second)
	for {
		select {
		case frame, ok := <-stream.events:
			if !ok {
				t.Fatal("case SSE closed before analysis invalidation")
			}
			if frame.Type == "analysis.updated" {
				if frame.Data != "{}" || frame.ID != 0 {
					t.Fatalf("SSE analysis event leaked payload or changed replay ID: %+v", frame)
				}
				return
			}
		case <-checkTimeout:
			t.Fatal("case SSE did not publish analysis invalidation")
		}
	}
}

func m3RouteProgress(t *testing.T, progress map[string]any, state string, pending, deferred, active, failed, covered int) {
	t.Helper()
	counts := map[string]int{"pending": pending, "deferred": deferred, "active": active, "failed": failed, "covered": covered}
	if progress["state"] != state {
		t.Fatalf("progress state = %v, want %s: %v", progress["state"], state, progress)
	}
	for key, want := range counts {
		if progress[key] != float64(want) {
			t.Errorf("progress %s = %v, want %d", key, progress[key], want)
		}
	}
}
