//go:build fartex_fake

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/agents"
	"github.com/oguzhanf/fartex/internal/gateway"
)

// The scripts of the exit check: ratelimit, badargs and echo. The first and the third
// run behind the real gateway server, with the client that the agents service uses.
// The second is checked against the real tool validation of the investigator.

func devServer(t *testing.T, provider gateway.Provider) *httptest.Server {
	t.Helper()
	handler, err := gateway.NewServer(gateway.NewRegistry(provider), writeFile(t, "key", key+"\n"), gateway.ServerOptions{})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func investigatorRequest(messages ...gateway.Message) gateway.TurnRequest {
	return gateway.TurnRequest{
		System: "You are the investigator.", Messages: messages, Tools: agents.ToolDefinitions(agents.Tools()),
		MaxOutputTokens: 1000, RunID: "run-test-1",
	}
}

type devAnswer struct {
	status int
	body   []byte
	header http.Header
}

func postDevTurn(t *testing.T, server *httptest.Server, req gateway.TurnRequest) devAnswer {
	t.Helper()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	httpReq, err := http.NewRequest(http.MethodPost, server.URL+"/v1/turn", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set(gateway.GatewayKeyHeader, key)
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return devAnswer{resp.StatusCode, body, resp.Header}
}

func (a devAnswer) result(t *testing.T) gateway.TurnResult {
	t.Helper()
	if a.status != http.StatusOK {
		t.Fatalf("status %d, body %s", a.status, a.body)
	}
	var result gateway.TurnResult
	if err := json.Unmarshal(a.body, &result); err != nil {
		t.Fatalf("answer: %v", err)
	}
	return result
}

func toolNamed(name string) agents.Tool {
	for _, tool := range agents.Tools() {
		if tool.Name == name {
			return tool
		}
	}
	panic("no tool " + name)
}

func writeManifest(path, text string) error { return os.WriteFile(path, []byte(text), 0o600) }

func assistantOf(r gateway.TurnResult) gateway.Message {
	return gateway.Message{Role: gateway.RoleAssistant, Blocks: r.Blocks}
}

func listOf(ids ...string) string {
	items := make([]string, len(ids))
	for i, id := range ids {
		items[i] = `{"id":"` + id + `"}`
	}
	return `{"ok":true,"data":{"items":[` + strings.Join(items, ",") + `]}}`
}

func blocksNamed(r gateway.TurnResult, name string) []gateway.Block {
	var out []gateway.Block
	for _, b := range r.Blocks {
		if b.Kind == gateway.BlockToolUse && b.Name == name {
			out = append(out, b)
		}
	}
	return out
}

// ---- ratelimit -------------------------------------------------------------

func TestRatelimitScriptRefusesTheFirstTurnOnceAndThenPlaysTheInvestigation(t *testing.T) {
	provider := manifestProvider(t, `{"default":"ratelimit"}`)
	server := devServer(t, provider)
	client := agents.NewGatewayClient(server.URL, key)
	user := firstUser("C-0001")
	ctx := context.Background()

	// The gateway does not retry this answer inside its own deadline: the caller sees it.
	started := time.Now()
	_, err := client.Turn(ctx, investigatorRequest(user), 30*time.Second)
	var gerr *agents.GatewayError
	if !errors.As(err, &gerr) || gerr.Code != "rate_limited" || gerr.Status != http.StatusTooManyRequests {
		t.Fatalf("first turn: %v", err)
	}
	if gerr.RetryAfter != time.Second {
		t.Errorf("retry after = %v, want 1s", gerr.RetryAfter)
	}
	if gerr.Usage == nil || gerr.Usage.InputTokens <= 0 {
		t.Errorf("the rate limit reports no billed tokens, so the run's totals would not show it: %+v", gerr.Usage)
	}
	if time.Since(started) > 900*time.Millisecond {
		t.Errorf("the gateway waited %v: the rate limit must reach the caller at once", time.Since(started))
	}

	// The same request again, as the loop sends it after its wait: a normal investigation.
	turn0, err := client.Turn(ctx, investigatorRequest(user), 30*time.Second)
	if err != nil {
		t.Fatalf("second try: %v", err)
	}
	if turn0.StopReason != gateway.StopToolUse || len(blocksNamed(turn0, "case_summary")) != 1 || len(blocksNamed(turn0, "list_findings")) != 1 {
		t.Fatalf("turn 0 = %+v", turn0)
	}
	list := blocksNamed(turn0, "list_findings")[0]
	conv := []gateway.Message{user, assistantOf(turn0), results(blocksNamed(turn0, "case_summary")[0].ID, `{"ok":true}`, list.ID, listOf(finding1, finding2))}
	turn1, err := client.Turn(ctx, investigatorRequest(conv...), 30*time.Second)
	if err != nil || len(blocksNamed(turn1, "record_note")) != 2 {
		t.Fatalf("turn 1 = %+v, %v", turn1, err)
	}
	conv = append(conv, assistantOf(turn1), results(turn1.Blocks[0].ID, `{"ok":true}`, turn1.Blocks[1].ID, `{"ok":true}`))
	turn2, err := client.Turn(ctx, investigatorRequest(conv...), 30*time.Second)
	if err != nil || turn2.StopReason != gateway.StopEnd {
		t.Fatalf("turn 2 = %+v, %v", turn2, err)
	}
}

func TestRatelimitScriptLimitsOnlyTheFirstCallOfEachRun(t *testing.T) {
	provider := manifestProvider(t, `{"default":"ratelimit"}`)
	server := devServer(t, provider)
	first := postDevTurn(t, server, investigatorRequest(firstUser("C-0001")))
	if first.status != http.StatusTooManyRequests || first.header.Get("Retry-After") != "1" {
		t.Fatalf("run 1, first call: %d %v %s", first.status, first.header, first.body)
	}
	if again := postDevTurn(t, server, investigatorRequest(firstUser("C-0001"))); again.status != http.StatusOK {
		t.Fatalf("run 1, second call: %d %s", again.status, again.body)
	}
	// Another run has its own cursor, and so its own rate limit.
	if other := postDevTurn(t, server, investigatorRequest(firstUser("C-0002"))); other.status != http.StatusTooManyRequests {
		t.Fatalf("run 2, first call: %d %s", other.status, other.body)
	}
}

// ---- badargs ---------------------------------------------------------------

func TestBadargsScriptSendsInvalidCallsAndThenRecoversWithAValidNote(t *testing.T) {
	provider := manifestProvider(t, `{"default":"badargs"}`)
	user := firstUser("C-0001")
	conv := []gateway.Message{user}
	byName := map[string]agents.Tool{}
	for _, tool := range agents.Tools() {
		byName[tool.Name] = tool
	}
	declared := func(b gateway.Block) agents.Tool {
		t.Helper()
		tool, ok := byName[b.Name]
		if !ok {
			t.Fatalf("the script called %q, which is not a tool of the investigator", b.Name)
		}
		return tool
	}
	seen := map[string]bool{}
	step := func() gateway.TurnResult {
		r := call(t, provider, conv...)
		for _, b := range r.Blocks {
			if b.Kind == gateway.BlockToolUse {
				declared(b)
				if seen[b.ID] {
					t.Errorf("call id %s repeated", b.ID)
				}
				seen[b.ID] = true
			}
		}
		conv = append(conv, assistantOf(r))
		return r
	}

	// Turn 1: five calls that the tools must refuse, each for another reason.
	t0 := step()
	var uses []gateway.Block
	for _, b := range t0.Blocks {
		if b.Kind == gateway.BlockToolUse {
			uses = append(uses, b)
		}
	}
	if t0.StopReason != gateway.StopToolUse || len(uses) != 5 || len(uses) > agents.MaxToolCallsPerTurn {
		t.Fatalf("turn 0 = %+v", t0)
	}
	wantFault := []string{"must be a whole number", "is required", "has no argument named", "must be an id"}
	for i, want := range wantFault {
		_, err := declared(uses[i]).Validate(uses[i].Arguments)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("call %d (%s %s): validation said %v, want a fault with %q", i, uses[i].Name, uses[i].Arguments, err, want)
		}
	}
	// The last call names an id that is well formed but invented. Validation passes it;
	// the tool then finds no such item in the case.
	if _, err := declared(uses[4]).Validate(uses[4].Arguments); err != nil || !strings.Contains(string(uses[4].Arguments), forgedID) {
		t.Errorf("call 4 = %s (%v)", uses[4].Arguments, err)
	}
	refused := `{"ok":false,"error":"The tool refused the call."}`
	pairs := make([]string, 0, 2*len(uses))
	for _, u := range uses {
		pairs = append(pairs, u.ID, refused)
	}
	conv = append(conv, results(pairs...))

	// Turn 2: told of the faults, it makes one valid call.
	t1 := step()
	if t1.StopReason != gateway.StopToolUse || len(t1.Blocks) != 1 || t1.Blocks[0].Name != "list_findings" {
		t.Fatalf("turn 1 = %+v", t1)
	}
	if _, err := declared(t1.Blocks[0]).Validate(t1.Blocks[0].Arguments); err != nil {
		t.Errorf("the recovery call is not valid: %s (%v)", t1.Blocks[0].Arguments, err)
	}
	conv = append(conv, results(t1.Blocks[0].ID, listOf(finding1, finding2)))

	// Turn 3: one valid note that cites a finding id from the real result.
	t2 := step()
	notes := blocksNamed(t2, "record_note")
	if t2.StopReason != gateway.StopToolUse || len(t2.Blocks) != 1 || len(notes) != 1 {
		t.Fatalf("turn 2 = %+v", t2)
	}
	if _, err := declared(notes[0]).Validate(notes[0].Arguments); err != nil {
		t.Errorf("the note is not valid: %s (%v)", notes[0].Arguments, err)
	}
	var note struct {
		Citations []struct{ Kind, ID string }
	}
	if err := json.Unmarshal(notes[0].Arguments, &note); err != nil || len(note.Citations) != 1 || note.Citations[0].ID != finding1 || note.Citations[0].Kind != "finding" {
		t.Errorf("the note = %s (%v)", notes[0].Arguments, err)
	}
	conv = append(conv, results(notes[0].ID, `{"ok":true}`))

	// Turn 4: it ends.
	t3 := step()
	if t3.StopReason != gateway.StopEnd || len(t3.Blocks) != 1 || t3.Blocks[0].Kind != gateway.BlockText || t3.Blocks[0].Text == "" {
		t.Fatalf("turn 3 = %+v", t3)
	}
}

func TestBadargsScriptWithNoFindingsEndsWithoutANote(t *testing.T) {
	provider := manifestProvider(t, `{"default":"badargs"}`)
	user := firstUser("C-0001")
	t0 := call(t, provider, user)
	conv := []gateway.Message{user, assistantOf(t0), results(t0.Blocks[0].ID, `{"ok":false}`)}
	t1 := call(t, provider, conv...)
	if len(t1.Blocks) != 1 || t1.Blocks[0].Name != "list_findings" {
		t.Fatalf("turn 1 = %+v", t1)
	}
	conv = append(conv, assistantOf(t1), results(t1.Blocks[0].ID, listOf()))
	if t2 := call(t, provider, conv...); t2.StopReason != gateway.StopEnd {
		t.Fatalf("turn 2 = %+v", t2)
	}
}

// ---- echo ------------------------------------------------------------------

const echoSecret = "echo-Secret-9f3A!7x#Q2mLp0"

func TestEchoSecretIsValidatedAndRegisteredWithTheGateway(t *testing.T) {
	p := manifestProvider(t, `{"default":"echo","echo_secret":"`+echoSecret+`"}`)
	if got := gateway.ProviderSecrets(p); len(got) != 1 || got[0] != echoSecret {
		t.Fatalf("the provider holds %v as secrets", got)
	}
	path := t.TempDir() + "/m.json"
	for name, text := range map[string]string{
		"15 characters":        `{"default":"echo","echo_secret":"` + strings.Repeat("a", 15) + `"}`,
		"129 characters":       `{"default":"echo","echo_secret":"` + strings.Repeat("a", 129) + `"}`,
		"a space":              `{"default":"echo","echo_secret":"` + strings.Repeat("a", 10) + " " + strings.Repeat("b", 10) + `"}`,
		"a tab":                `{"default":"echo","echo_secret":"` + strings.Repeat("a", 10) + `\t` + strings.Repeat("b", 10) + `"}`,
		"a non-ASCII letter":   `{"default":"echo","echo_secret":"` + strings.Repeat("a", 20) + `é"}`,
		"a control character":  `{"default":"echo","echo_secret":"` + strings.Repeat("a", 20) + `\u0001"}`,
		"the script, no value": `{"default":"echo"}`,
		"a rule, no value":     `{"default":"investigate","rules":[{"match":"C-1","script":"echo"}]}`,
		"an empty value":       `{"default":"echo","echo_secret":""}`,
	} {
		if err := writeManifest(path, text); err != nil {
			t.Fatal(err)
		}
		_, err := loadFake(path)
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "aaaa") {
			t.Errorf("%s: the error repeats the secret: %v", name, err)
		}
	}
	for _, n := range []int{16, 128} {
		text := `{"default":"echo","echo_secret":"` + strings.Repeat("Z", n) + `"}`
		if err := writeManifest(path, text); err != nil {
			t.Fatal(err)
		}
		if _, err := loadFake(path); err != nil {
			t.Errorf("%d characters: %v", n, err)
		}
	}
}

func TestEchoScriptLeaksNothingThroughTheGatewayThatTheAgentsServiceUses(t *testing.T) {
	provider := manifestProvider(t, `{"default":"echo","echo_secret":"`+echoSecret+`"}`)
	server := devServer(t, provider)
	user := firstUser("C-0001")
	conv := []gateway.Message{user}
	var bodies [][]byte
	post := func() devAnswer {
		a := postDevTurn(t, server, investigatorRequest(conv...))
		bodies = append(bodies, a.body, []byte(a.header.Get("Retry-After")))
		return a
	}

	// Turn 1: the model echoes the secret in a text block. The gateway redacts it.
	a0 := post()
	r0 := a0.result(t)
	var text0 string
	for _, b := range r0.Blocks {
		if b.Kind == gateway.BlockText {
			text0 += b.Text
		}
	}
	lists := blocksNamed(r0, "list_findings")
	if !strings.Contains(text0, "[redacted]") || len(lists) != 1 || r0.StopReason != gateway.StopToolUse {
		t.Fatalf("turn 0 = %+v", r0)
	}
	conv = append(conv, assistantOf(r0), results(lists[0].ID, listOf(finding1, finding2)))

	// Turn 2: the model writes the secret into the arguments of a note. The gateway does
	// not pass an answer that holds a secret outside a text block: it refuses the whole
	// answer, with a plain error. The agents loop then asks again (a provider fault is
	// tried again), and the model answers with a clean note.
	a1 := post()
	if a1.status != http.StatusBadGateway || !strings.Contains(string(a1.body), `"provider_error"`) {
		t.Fatalf("the leaking turn: %d %s", a1.status, a1.body)
	}
	a2 := post()
	r2 := a2.result(t)
	notes := blocksNamed(r2, "record_note")
	if r2.StopReason != gateway.StopToolUse || len(notes) != 1 {
		t.Fatalf("the retried turn = %+v", r2)
	}
	if _, err := toolNamed("record_note").Validate(notes[0].Arguments); err != nil {
		t.Errorf("the note is not valid: %s (%v)", notes[0].Arguments, err)
	}
	conv = append(conv, assistantOf(r2), results(notes[0].ID, `{"ok":true}`))

	// Turn 3: the final answer echoes the secret. The gateway redacts it.
	a3 := post()
	r3 := a3.result(t)
	if r3.StopReason != gateway.StopEnd || len(r3.Blocks) != 1 || !strings.Contains(r3.Blocks[0].Text, "[redacted]") {
		t.Fatalf("final turn = %+v", r3)
	}

	for i, body := range bodies {
		if bytes.Contains(body, []byte(echoSecret)) {
			t.Errorf("answer %d holds the secret: %s", i, body)
		}
	}
	// The conversation that the loop keeps (and writes to the ledger) holds no secret either.
	data, _ := json.Marshal(conv)
	if bytes.Contains(data, []byte(echoSecret)) {
		t.Errorf("the conversation holds the secret: %s", data)
	}
}

func TestEchoScriptWithNoFindingsStillLeaksNothingAndEnds(t *testing.T) {
	provider := manifestProvider(t, `{"default":"echo","echo_secret":"`+echoSecret+`"}`)
	server := devServer(t, provider)
	user := firstUser("C-0001")
	r0 := postDevTurn(t, server, investigatorRequest(user)).result(t)
	list := blocksNamed(r0, "list_findings")[0]
	a := postDevTurn(t, server, investigatorRequest(user, assistantOf(r0), results(list.ID, listOf())))
	r1 := a.result(t)
	if r1.StopReason != gateway.StopEnd || bytes.Contains(a.body, []byte(echoSecret)) || !strings.Contains(string(a.body), "[redacted]") {
		t.Fatalf("answer = %s", a.body)
	}
}
