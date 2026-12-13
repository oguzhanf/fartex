package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const modelStatusFixture = `{"version":1,"family":"openai_compatible","model":"demo/model","base_host":"models.example:8443","local":false,"set_at":"2026-12-12T08:00:00Z","qualification":null}`

func putModelStatus(t *testing.T, dir, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "status.json"), []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestModelStatusRouteUsesTheSameLabelAsPublicStatus(t *testing.T) {
	f := newAuthFixture(t)
	cookie := f.signIn(t)
	dir := t.TempDir()
	f.server.SetBackend(Backend{Auth: f.service, ModelStatusDir: dir})
	read := func(wantLabel string) modelView {
		t.Helper()
		response := f.do(http.MethodGet, "/api/v1/model", "", cookie, false)
		if response.Code != http.StatusOK {
			t.Fatalf("model status = %d %s", response.Code, response.Body)
		}
		var view modelView
		if err := json.Unmarshal(response.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		if view.Label != wantLabel || decodeJSON(t, get(f.server, "/api/v1/status"))["model"] != wantLabel {
			t.Fatalf("model label = %q, want %q on both routes", view.Label, wantLabel)
		}
		if len(decodeJSON(t, response)) != 11 || view.SubscriptionNotice != "Only API credentials work. A consumer or team chat subscription cannot be used." {
			t.Fatalf("model response = %s", response.Body)
		}
		return view
	}

	absent := read("not configured")
	if absent.Configured || absent.Family != nil || absent.Model != nil || absent.Host != nil || absent.StaysOnNetwork ||
		absent.ConnectHint == nil || *absent.ConnectHint != modelConnectHint ||
		absent.DataNotice != "No model is connected, so no case data leaves this deployment." ||
		absent.Qualification.State != "not_checked" || absent.Qualification.CheckedAt != nil ||
		absent.Qualification.Limits == nil || absent.Qualification.Reasons == nil {
		t.Fatalf("no model = %+v", absent)
	}
	putModelStatus(t, dir, modelStatusFixture)
	connected := read("demo/model")
	if !connected.Configured || connected.Family == nil || *connected.Family != "openai_compatible" ||
		connected.Model == nil || *connected.Model != "demo/model" || connected.Host == nil || *connected.Host != "models.example:8443" ||
		connected.StaysOnNetwork || connected.ConnectHint != nil ||
		connected.DataNotice != "Case data is sent to models.example:8443." {
		t.Fatalf("connected model = %+v", connected)
	}

	local := strings.Replace(modelStatusFixture, `"local":false`, `"local":true`, 1)
	local = strings.Replace(local, "models.example:8443", "[::1]:11434", 1)
	local = strings.Replace(local, `"qualification":null`, `"qualification":{"status":"qualified_with_limits","limits":["می\u200cروم"],"reasons":["Text\u202ehere 👩\u200d💻"],"inconclusive":false,"checked_at":"2026-12-12T08:01:00Z"}`, 1)
	putModelStatus(t, dir, local)
	checked := read("demo/model (qualified with limits)")
	if !checked.StaysOnNetwork || checked.DataNotice != "Case data stays on this network ([::1]:11434)." ||
		checked.Qualification.State != "qualified_with_limits" || checked.Qualification.Label != "qualified with limits" ||
		checked.Qualification.CheckedAt == nil || *checked.Qualification.CheckedAt != "2026-12-12T08:01:00Z" ||
		len(checked.Qualification.Limits) != 1 || len(checked.Qualification.Reasons) != 1 ||
		checked.Qualification.Limits[0] != "می\u200cروم" || checked.Qualification.Reasons[0] != "Text\\u202ehere 👩\u200d💻" {
		t.Fatalf("qualified model = %+v", checked)
	}
	putModelStatus(t, dir, strings.ReplaceAll(strings.ReplaceAll(local, "qualified_with_limits", "not_qualified"), `"inconclusive":false`, `"inconclusive":true`))
	if inconclusive := read("demo/model (not qualified)").Qualification; inconclusive.State != "inconclusive" || inconclusive.Label != "inconclusive" {
		t.Fatalf("inconclusive = %+v", inconclusive)
	}
	if err := os.Remove(filepath.Join(dir, "status.json")); err != nil {
		t.Fatal(err)
	}
	read("not configured")
}

func TestModelStatusFileRejectsInvalidFieldsAndSize(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"malformed":         "{",
		"trailing JSON":     modelStatusFixture + "{}",
		"unknown field":     `{"credential":"never return this",` + modelStatusFixture[1:],
		"bad version":       strings.Replace(modelStatusFixture, `"version":1`, `"version":2`, 1),
		"duplicate key":     `{"local":true,` + modelStatusFixture[1:],
		"wrong key case":    strings.Replace(modelStatusFixture, `"base_host"`, `"Base_Host"`, 1),
		"bad family":        strings.Replace(modelStatusFixture, "openai_compatible", "other", 1),
		"blank model":       strings.Replace(modelStatusFixture, "demo/model", " ", 1),
		"URL":               strings.Replace(modelStatusFixture, "models.example:8443", "https://user:secret@models.example/path", 1),
		"invalid host":      strings.Replace(modelStatusFixture, "models.example:8443", "a..example", 1),
		"bad port":          strings.Replace(modelStatusFixture, "models.example:8443", "models.example:65536", 1),
		"missing local":     strings.Replace(modelStatusFixture, `"local":false,`, "", 1),
		"null local":        strings.Replace(modelStatusFixture, `"local":false`, `"local":null`, 1),
		"bad time":          strings.Replace(modelStatusFixture, "2026-12-12T08:00:00Z", "2026-12-32T08:00:00Z", 1),
		"missing check":     strings.Replace(modelStatusFixture, `,"qualification":null`, "", 1),
		"bad checked time":  strings.Replace(modelStatusFixture, `"qualification":null`, `"qualification":{"status":"qualified","limits":[],"reasons":[],"inconclusive":false,"checked_at":"yesterday"}`, 1),
		"unknown result":    strings.Replace(modelStatusFixture, `"qualification":null`, `"qualification":{"status":"ok","limits":[],"reasons":[],"inconclusive":false,"checked_at":"2026-12-12T08:01:00Z"}`, 1),
		"null limit":        strings.Replace(modelStatusFixture, `"qualification":null`, `"qualification":{"status":"qualified","limits":[null],"reasons":[],"inconclusive":false,"checked_at":"2026-12-12T08:01:00Z"}`, 1),
		"unknown check key": strings.Replace(modelStatusFixture, `"qualification":null`, `"qualification":{"status":"qualified","limits":[],"reasons":[],"inconclusive":false,"checked_at":"2026-12-12T08:01:00Z","secret":"never return this"}`, 1),
		"invalid UTF-8":     strings.Replace(modelStatusFixture, "demo/model", "\xff", 1),
		"too large":         modelStatusFixture + strings.Repeat(" ", maxModelStatusBytes-len(modelStatusFixture)+1),
	} {
		t.Run(name, func(t *testing.T) {
			putModelStatus(t, dir, content)
			if view := readModelStatus(dir); view.Configured || view.Label != "not configured" || view.Model != nil {
				t.Fatalf("invalid file returned %+v", view)
			}
		})
	}
	putModelStatus(t, dir, modelStatusFixture+strings.Repeat(" ", maxModelStatusBytes-len(modelStatusFixture)))
	if !readModelStatus(dir).Configured {
		t.Fatal("a valid file at exactly the cap was refused")
	}
	putModelStatus(t, dir, strings.Replace(modelStatusFixture, "demo/model", `demo\u202e/model`, 1))
	if view := readModelStatus(dir); !view.Configured || view.Label != `demo\u202e/model` {
		t.Fatalf("model display text = %+v", view)
	}
}

func TestModelStatusRefusesSymlinks(t *testing.T) {
	dir := t.TempDir()
	putModelStatus(t, dir, modelStatusFixture)
	target := filepath.Join(dir, "real.json")
	link := filepath.Join(dir, "status.json")
	if err := os.Rename(link, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.json", link); err != nil {
		t.Skipf("cannot create test symlink: %v", err)
	}
	if readModelStatus(dir).Configured {
		t.Fatal("the model status file was a symlink inside the root")
	}
	other := t.TempDir()
	putModelStatus(t, other, modelStatusFixture)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "status.json"), link); err != nil {
		t.Fatal(err)
	}
	if readModelStatus(dir).Configured {
		t.Fatal("the model status file was a symlink outside the root")
	}
	rootLink := filepath.Join(dir, "directory")
	if err := os.Symlink(other, rootLink); err != nil {
		t.Fatal(err)
	}
	if readModelStatus(rootLink).Configured {
		t.Fatal("the model status directory was a symlink")
	}
}

// With no ledger behind the server, nothing is known about the gateway. The route
// still answers, with every other field as before.
func TestModelRouteSaysGatewayUnknownWhenThereIsNoLedger(t *testing.T) {
	f := newAuthFixture(t)
	cookie := f.signIn(t)
	f.server.SetBackend(Backend{Auth: f.service, ModelStatusDir: t.TempDir()})
	response := f.do(http.MethodGet, "/api/v1/model", "", cookie, false)
	if response.Code != http.StatusOK {
		t.Fatalf("model status = %d %s", response.Code, response.Body)
	}
	body := decodeJSON(t, response)
	gateway, ok := body["gateway"].(map[string]any)
	if !ok || len(gateway) != 2 || gateway["state"] != "unknown" || gateway["checked_at"] != nil {
		t.Fatalf("gateway = %v, want {state: unknown, checked_at: null}", body["gateway"])
	}
	if body["configured"] != false || body["label"] != "not configured" {
		t.Errorf("the other fields changed: %v", body)
	}
}
