package api

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
)

// runeText builds text with characters that the harness would otherwise rewrite.
func runeText(parts ...any) string {
	var b strings.Builder
	for _, p := range parts {
		switch v := p.(type) {
		case rune:
			b.WriteRune(v)
		case string:
			b.WriteString(v)
		}
	}
	return b.String()
}

func escaped(r rune) string { return fmt.Sprintf(`\u%04x`, r) }

func TestRecordIdsAndClaimedTimesReachTheReaderExactly(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Records")["id"].(string)
	ev := f.logEvidence(caseID, "Security.evtx")
	run := f.beginRun(ev.ID)
	big, odd := match("rule-a", "Big", "high", 1, "host1"), match("rule-a", "Big", "high", 2, "host1")
	big.RecordID, odd.RecordID = 18446744073709551615, 9007199254740993
	claimed := match("rule-a", "Big", "high", 3, "host1")
	claimed.HappenedAt, claimed.TimeAsClaimed = time.Time{}, "2099-01-01T00:00:00Z"
	f.addMatches(run.ID, big, odd, claimed)

	id := list(t, mustJSON(t, f, "/api/v1/cases/"+caseID+"/findings"), "items")[0].(map[string]any)["id"].(string)
	for _, path := range []string{"/api/v1/findings/" + id + "/occurrences", "/api/v1/cases/" + caseID + "/timeline"} {
		response := f.do("GET", path, nil, "")
		body := response.Body.String()
		for _, want := range []string{`"record_id":18446744073709551615`, `"record_id_text":"18446744073709551615"`,
			`"record_id":9007199254740993`, `"record_id_text":"9007199254740993"`, `"time_as_claimed":"2099-01-01T00:00:00Z"`, `"time_as_claimed":null`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s has no %s in %s", path, want, body)
			}
		}
	}
	// The detail of the finding carries the same.
	body := f.do("GET", "/api/v1/findings/"+id, nil, "").Body.String()
	if !strings.Contains(body, `"record_id_text":"18446744073709551615"`) {
		t.Errorf("detail = %s", body)
	}
}

func TestHostileTextIsWrittenOutAtTheBoundary(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Hostile")["id"].(string)
	ev := f.logEvidence(caseID, "Security.evtx")
	run := f.beginRun(ev.ID)
	rlo := runeText('‮', "gnp.exe")
	m := match("rule-a", runeText("Title ", '‮', "evil"), "high", 1, runeText("host", '‮', "x"))
	m.Authors = []string{runeText("Au", '‮', "thor")}
	m.Channel = "Security"
	m.Fields = map[string]string{
		"CommandLine": runeText("cmd ", rlo, " ", '\u0085', "next", "\n", "line", "\x00", "nul"),
		"Image":       runeText("a", '​', "b"),
	}
	f.addMatches(run.ID, m)

	findings := list(t, mustJSON(t, f, "/api/v1/cases/"+caseID+"/findings"), "items")
	one := findings[0].(map[string]any)
	if got := one["title"].(string); got != "Title "+escaped(0x202e)+"evil" {
		t.Errorf("title = %q", got)
	}
	id := one["id"].(string)
	for _, path := range []string{"/api/v1/findings/" + id, "/api/v1/findings/" + id + "/occurrences", "/api/v1/cases/" + caseID + "/timeline", "/api/v1/cases/" + caseID + "/graph", "/api/v1/cases/" + caseID + "/findings"} {
		body := f.do("GET", path, nil, "").Body.String()
		for _, raw := range []rune{0x202e, 0x0085, 0x200b, 0} {
			if strings.ContainsRune(body, raw) {
				t.Errorf("%s holds the raw character U+%04X", path, raw)
			}
		}
		if strings.Contains(body, "\\n") && path != "" && strings.Contains(path, "occurrences") {
			// A newline in a value is written out, so the JSON holds no "\n" escape of it.
			t.Errorf("%s holds a newline escape: %s", path, body)
		}
	}
	body := f.do("GET", "/api/v1/findings/"+id+"/occurrences", nil, "").Body.String()
	for _, want := range []string{escaped(0x202e), escaped(0x85), escaped(0x0a), escaped(0x200b), "\ufffdnul"} {
		// In JSON text a backslash is doubled.
		if !strings.Contains(body, strings.ReplaceAll(want, `\`, `\\`)) {
			t.Errorf("occurrences miss %s: %s", want, body)
		}
	}
	// The graph names the finding and its host with the characters written out.
	graph := f.do("GET", "/api/v1/cases/"+caseID+"/graph", nil, "").Body.String()
	if !strings.Contains(graph, strings.ReplaceAll(escaped(0x202e), `\`, `\\`)) {
		t.Errorf("the graph does not write the direction control out: %s", graph)
	}
	// The detail gives the authors written out too.
	detail := f.do("GET", "/api/v1/findings/"+id, nil, "").Body.String()
	if !strings.Contains(detail, `"rule_authors":["Au`+strings.ReplaceAll(escaped(0x202e), `\`, `\\`)+`thor"]`) {
		t.Errorf("rule_authors = %s", detail)
	}
}

func TestFindingsSearchNeedsTwoCharacters(t *testing.T) {
	f := newDBFixture(t)
	caseID, _ := seedFindings(t, f)
	base := "/api/v1/cases/" + caseID + "/findings"
	for _, q := range []string{"a", "%", "é"} {
		response := f.do("GET", base+"?q="+url.QueryEscape(q), nil, "")
		assertError(t, response, 400, "bad_request")
		if !strings.Contains(response.Body.String(), "at least 2 characters") {
			t.Errorf("q=%q: message = %s", q, response.Body)
		}
	}
	if status, body := f.getJSON(base + "?q=ab"); status != 200 || body["search_capped"] != false {
		t.Errorf("two characters = %d %v", status, body)
	}
	if status, _ := f.getJSON(base + "?q=" + strings.Repeat("a", 100)); status != 200 {
		t.Errorf("100 bytes = %d", status)
	}
	assertError(t, f.do("GET", base+"?q="+strings.Repeat("a", 101), nil, ""), 400, "bad_request")
}

func TestFindingsSearchLooksOnlyAtTheNewestFindings(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Many")["id"].(string)
	// 5,010 findings, made by the database: number 5,010 is the oldest.
	if _, err := f.db.Exec(context.Background(), `INSERT INTO findings (id, case_id, title, severity, certainty, summary, uncertainty_s, source, created_by, created_at)
		SELECT gen_random_uuid(), $1, 'Bulk finding ' || n, 'low', 'observed', 's', 0, '{}', 'test', now() - n * interval '1 second'
		FROM generate_series(1, 5010) n`, caseID); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/cases/" + caseID + "/findings"
	status, newest := f.getJSON(base + "?q=" + url.QueryEscape("Bulk finding 1"))
	if status != 200 || newest["search_capped"] != true || len(list(t, newest, "items")) == 0 {
		t.Errorf("a search with the cap = %d capped=%v items=%d", status, newest["search_capped"], len(list(t, newest, "items")))
	}
	// The oldest findings are not searched.
	_, oldest := f.getJSON(base + "?q=" + url.QueryEscape("Bulk finding 5010"))
	if len(list(t, oldest, "items")) != 0 || oldest["search_capped"] != true {
		t.Errorf("the oldest finding was found or the cap was not said: %v", oldest)
	}
	// Without a text there is no cap and no search.
	_, plain := f.getJSON(base)
	if plain["search_capped"] != false {
		t.Errorf("search_capped without a search = %v", plain["search_capped"])
	}
}

func TestCursorsBelongToTheirOwnCaseAndFinding(t *testing.T) {
	f := newDBFixture(t)
	oldFindings, oldTimeline, oldOcc := findingsPageSize, timelinePageSize, occurrencesPerPage
	findingsPageSize, timelinePageSize, occurrencesPerPage = 1, 1, 1
	t.Cleanup(func() { findingsPageSize, timelinePageSize, occurrencesPerPage = oldFindings, oldTimeline, oldOcc })

	caseA, _ := seedFindings(t, f)
	caseB, _ := seedFindings(t, f)
	aFindings := "/api/v1/cases/" + caseA + "/findings"
	bFindings := "/api/v1/cases/" + caseB + "/findings"
	_, a := f.getJSON(aFindings)
	cursorA, _ := a["next_cursor"].(string)
	if cursorA == "" {
		t.Fatal("no cursor for case A")
	}
	assertError(t, f.do("GET", bFindings+"?cursor="+url.QueryEscape(cursorA), nil, ""), 400, "bad_request")
	_, a = f.getJSON("/api/v1/cases/" + caseA + "/timeline")
	timelineA, _ := a["next_cursor"].(string)
	if timelineA == "" {
		t.Fatal("no timeline cursor")
	}
	assertError(t, f.do("GET", "/api/v1/cases/"+caseB+"/timeline?cursor="+url.QueryEscape(timelineA), nil, ""), 400, "bad_request")
	// A cursor of one list is not valid for another, and a tampered one is refused.
	assertError(t, f.do("GET", bFindings+"?cursor="+url.QueryEscape(timelineA), nil, ""), 400, "bad_request")
	assertError(t, f.do("GET", "/api/v1/cases/"+caseA+"/timeline?cursor="+url.QueryEscape(cursorA), nil, ""), 400, "bad_request")
	forged := base64.RawURLEncoding.EncodeToString([]byte(caseA + "|9999999999999999999999|x"))
	assertError(t, f.do("GET", aFindings+"?cursor="+forged, nil, ""), 400, "bad_request")
	forged = base64.RawURLEncoding.EncodeToString([]byte(caseA + "||-5"))
	assertError(t, f.do("GET", "/api/v1/cases/"+caseA+"/timeline?cursor="+forged, nil, ""), 400, "bad_request")

	// The occurrences of one finding: a cursor of another finding is refused.
	var firstID, secondID string
	for _, item := range list(t, mustJSON(t, f, "/api/v1/cases/"+caseA+"/findings?severity=high"), "items") {
		firstID = item.(map[string]any)["id"].(string)
	}
	for _, item := range list(t, mustJSON(t, f, "/api/v1/cases/"+caseB+"/findings?severity=high"), "items") {
		secondID = item.(map[string]any)["id"].(string)
	}
	_, occ := f.getJSON("/api/v1/findings/" + firstID + "/occurrences")
	occCursor, _ := occ["next_cursor"].(string)
	if occCursor == "" {
		t.Fatal("no occurrence cursor")
	}
	assertError(t, f.do("GET", "/api/v1/findings/"+secondID+"/occurrences?cursor="+url.QueryEscape(occCursor), nil, ""), 400, "bad_request")

	// Nothing of case A shows in case B.
	findingsOfB := f.do("GET", bFindings, nil, "").Body.String()
	graphOfB := f.do("GET", "/api/v1/cases/"+caseB+"/graph", nil, "").Body.String()
	for _, leak := range []string{firstID, caseA} {
		if strings.Contains(findingsOfB, leak) || strings.Contains(graphOfB, leak) {
			t.Errorf("case B shows %s", leak)
		}
	}
}

func TestIdOnlyRoutesNeedTheirCaseAndAnUnknownIdIsNotFound(t *testing.T) {
	f := newDBFixture(t)
	caseID, ev := seedFindings(t, f)
	none := "00000000-0000-4000-8000-000000000000"
	for _, path := range []string{"/api/v1/findings/" + none, "/api/v1/findings/" + none + "/occurrences", "/api/v1/evidence/" + none,
		"/api/v1/evidence/" + none + "/custody", "/api/v1/evidence/" + none + "/content"} {
		assertError(t, f.do("GET", path, nil, ""), 404, "not_found")
	}
	assertError(t, f.do("POST", "/api/v1/evidence/"+none+"/analyse", nil, ""), 404, "not_found")
	assertError(t, f.do("POST", "/api/v1/collections/"+none+"/cancel", nil, ""), 404, "not_found")
	for _, path := range []string{"/api/v1/evidence/" + ev.ID, "/api/v1/evidence/" + ev.ID + "/custody"} {
		if status, _ := f.getJSON(path); status != 200 {
			t.Errorf("%s = %d", path, status)
		}
	}
	_ = caseID
}

func TestTheHostMismatchOfAFindingIsShown(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Mismatch")["id"].(string)
	ev := f.logEvidence(caseID, "Security.evtx")
	run := f.beginRun(ev.ID)
	other := match("rule-b", "Other host", "high", 2, "elsewhere")
	other.HostMismatch = true
	f.addMatches(run.ID, match("rule-a", "Same host", "high", 1, "host1"), other)
	byTitle := map[string]map[string]any{}
	for _, item := range list(t, mustJSON(t, f, "/api/v1/cases/"+caseID+"/findings"), "items") {
		one := item.(map[string]any)
		byTitle[one["title"].(string)] = one
	}
	if byTitle["Same host"]["host_mismatch"] != false || byTitle["Other host"]["host_mismatch"] != true {
		t.Errorf("list = %v", byTitle)
	}
	_, detail := f.getJSON("/api/v1/findings/" + byTitle["Other host"]["id"].(string))
	if detail["host_mismatch"] != true {
		t.Errorf("detail host_mismatch = %v", detail["host_mismatch"])
	}
	graph := f.do("GET", "/api/v1/cases/"+caseID+"/graph", nil, "").Body.String()
	if strings.Count(graph, `"host_mismatch":true`) != 1 {
		t.Errorf("the graph must flag exactly one finding: %s", graph)
	}
}

func TestRuleAuthorsComeBackWhole(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Authors")["id"].(string)
	ev := f.logEvidence(caseID, "Security.evtx")
	run := f.beginRun(ev.ID)
	m := match("rule-a", "Authors", "high", 1, "host1")
	m.Authors = nil
	for i := 0; i < 20; i++ {
		m.Authors = append(m.Authors, fmt.Sprintf("%02d%s", i, strings.Repeat("x", 400)))
	}
	f.addMatches(run.ID, m)
	id := list(t, mustJSON(t, f, "/api/v1/cases/"+caseID+"/findings"), "items")[0].(map[string]any)["id"].(string)
	_, detail := f.getJSON("/api/v1/findings/" + id)
	authors := list(t, detail, "rule_authors")
	if len(authors) != 20 {
		t.Fatalf("authors = %d, want all 20 that the ledger stores", len(authors))
	}
	for _, a := range authors {
		if len(a.(string)) != 402 {
			t.Errorf("an author was cut to %d bytes", len(a.(string)))
		}
	}
}

func TestARerunUnderANewRulesetListsBothGenerations(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Reruns")["id"].(string)
	ev := f.logEvidence(caseID, "Security.evtx")
	run1 := f.beginRun(ev.ID)
	f.addMatches(run1.ID, match("rule-a", "Old finding", "high", 1, "host1"))
	if err := f.db.FinishDetection(context.Background(), run1.ID, ledger.RunDone, "", nil); err != nil {
		t.Fatal(err)
	}
	run2, _, err := f.db.BeginDetection(context.Background(), ev.ID, testEngine, testEngineV, "sigma-newer")
	if err != nil {
		t.Fatal(err)
	}
	f.addMatches(run2.ID, match("rule-a", "New finding", "high", 1, "host1"))
	items := list(t, mustJSON(t, f, "/api/v1/cases/"+caseID+"/findings"), "items")
	versions := map[string]string{}
	for _, item := range items {
		one := item.(map[string]any)
		versions[one["title"].(string)] = one["ruleset_version"].(string)
	}
	if len(items) != 2 || versions["Old finding"] != testRules || versions["New finding"] != "sigma-newer" {
		t.Errorf("findings = %v", versions)
	}
}
