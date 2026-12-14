package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/safetext"
)

func TestM3HostileAPIFrames(t *testing.T) {
	t.Run("SSE names and data", func(t *testing.T) {
		server := &Server{}
		for _, kind := range []string{"evidence.added\nevent: other", "arbitrary.valid", "reach.unknown"} {
			got, _, err := server.visibleCaseEvent(t.Context(), ledger.CaseEvent{Type: kind, Payload: json.RawMessage(`{}`)}, "", false)
			if err != nil || got != "" {
				t.Errorf("unexpected event name %q passed through as %q: %v", kind, got, err)
			}
		}
		payload := json.RawMessage(`{"id":"123","key\u202e":["<img>","https://example.invalid/","\u0085\u001b\n"],"key\\u202e":"literal"}`)
		kind, data, err := server.visibleCaseEvent(t.Context(), ledger.CaseEvent{Type: "evidence.added", Payload: payload}, "", false)
		if err != nil || kind != "evidence.added" || !json.Valid(data) || !utf8.Valid(data) || bytes.ContainsAny(data, "<>\r\n\u202e\u0085") {
			t.Fatalf("unexpected frame %q %q: %v", kind, data, err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(data, &decoded); err != nil || len(decoded) != 3 || decoded["id"] != "123" ||
			!strings.Contains(string(data), `https://example.invalid/`) || !strings.Contains(string(data), `\\u0085\\u001b\\u000a`) {
			t.Fatalf("nested legacy data changed or escaped keys collided: %s, %v", data, err)
		}
	})
	t.Run("expanded and nested payload caps", func(t *testing.T) {
		for _, payload := range []string{
			`{"field":"` + strings.Repeat("<", 30_000) + `","large":"` + strings.Repeat("\u2066", 20_000) + `"}`,
			`["` + strings.Repeat(strings.Repeat("<", 4096)+`","`, 2) + strings.Repeat("<", 4096) + `"]`,
			strings.Repeat("[", 200) + `"tail"` + strings.Repeat("]", 200),
		} {
			data, err := caseEventData(ledger.CaseEvent{Type: "evidence.added", Payload: json.RawMessage(payload)})
			if err != nil || len(data) > 64<<10 || !bytes.Contains(data, []byte(`"truncated":true`)) {
				t.Errorf("frame has %d bytes and a missing truncation flag or error %v", len(data), err)
			}
		}
	})
	t.Run("typed occurrence fields and legacy identity", func(t *testing.T) {
		raw := ledger.Occurrence{ID: 23, FindingID: sampleID, EvidenceID: sampleID, RecordIDText: "9007199254740993", Fields: map[string]any{
			"CommandLine": "[U+202E]\u202e" + strings.Repeat("\x1b", 5000),
			"key\u202e":   "unapproved field",
		}}
		data, err := json.Marshal(occurrencePageOf(sampleID, []ledger.Occurrence{raw}, false))
		if err != nil {
			t.Fatal(err)
		}
		var page struct {
			Items []struct {
				ledger.Occurrence
				DisplayFields map[string]safetext.Text `json:"display_fields"`
			}
		}
		if err := json.Unmarshal(data, &page); err != nil || len(page.Items) != 1 {
			t.Fatalf("read occurrence: %v", err)
		}
		view := page.Items[0]
		text := view.DisplayFields["CommandLine"]
		if view.ID != raw.ID || view.EvidenceID != raw.EvidenceID || view.FindingID != raw.FindingID || view.RecordIDText != raw.RecordIDText || len(view.Fields) != 1 {
			t.Fatalf("legacy occurrence shape or identity changed: %d, %s, %d fields", view.ID, view.RecordIDText, len(view.Fields))
		}
		if len(text.Parts) < 2 || text.Parts[0].Text != "[U+202E]" || text.Parts[1].Esc != "U+202E" || !text.Truncated || len(text.String()) > 4096 {
			t.Error("missing distinct and bounded typed occurrence display field")
		}
	})
	t.Run("case, evidence and custody routes", func(t *testing.T) {
		f := newDBFixture(t)
		const title = "<img>\u202e"
		created := f.createCase(title)
		id := created["id"].(string)
		casePath := "/api/v1/cases/" + id
		if created["title"] != `<img>\u202e` {
			t.Errorf("creation exposed raw case title: %q", created["title"])
		}
		if status, body := f.getJSON(casePath); status != 200 || body["id"] != id || body["title"] != `<img>\u202e` {
			t.Errorf("case status or projected title: %d, %q", status, body["title"])
		}
		original := []byte("<html>\r\n\xff\x1b\x00")
		filename := "mark\u202e.html"
		upload := f.upload(id, "", "filename*=UTF-8''"+url.PathEscape(filename), original)
		if upload.Code != http.StatusCreated {
			t.Fatalf("upload status %d: %s", upload.Code, upload.Body)
		}
		item := decodeJSON(t, upload)
		evidenceID := item["id"].(string)
		path := "/api/v1/evidence/" + evidenceID
		if status, body := f.getJSON(path); status != 200 || body["id"] != evidenceID || body["original_name"] != `mark\u202e.html` {
			t.Errorf("evidence status or projected filename: %d, %q", status, body["original_name"])
		}
		if _, err := f.db.AppendCustody(t.Context(), evidenceID, "fixture", "read", map[string]any{"key\u202e": "value\u0085"}); err != nil {
			t.Fatal(err)
		}
		custody := f.do("GET", path+"/custody", nil, "")
		if custody.Code != 200 || bytes.ContainsAny(custody.Body.Bytes(), "\u202e\u0085") || !bytes.Contains(custody.Body.Bytes(), []byte(`"chain_valid":true`)) {
			t.Errorf("custody status %d, expected valid chain and inert text", custody.Code)
		}
		attachment := f.do("GET", path+"/content", nil, "")
		if attachment.Code != 200 || !bytes.Equal(attachment.Body.Bytes(), original) || attachment.Header().Get("X-Fartex-SHA256") != item["sha256"] ||
			attachment.Header().Get("X-Content-Type-Options") != "nosniff" || attachment.Header().Get("Content-Type") != "application/octet-stream" ||
			!strings.HasPrefix(attachment.Header().Get("Content-Disposition"), `attachment; filename="C-`) || strings.Contains(attachment.Header().Get("Content-Disposition"), "mark") {
			t.Errorf("download status %d, expected verified attachment with generated name and exact bytes", attachment.Code)
		}
		assertError(t, doRequest(f.server, "GET", path+"/content", "", nil, true), http.StatusUnauthorized, "unauthorized")
		assertError(t, f.do("GET", "/api/v1/evidence/invalid%0D%0AHeader/content", nil, ""), 404, "not_found")
	})
}
