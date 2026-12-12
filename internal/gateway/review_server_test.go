package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const toolTurnJSON = `{"messages":[{"role":"user","blocks":[{"kind":"text","text":"Describe."}]}],"max_output_tokens":256,` +
	`"tools":[{"name":"look","description":"d","schema":{"type":"object"}},{"name":"list_it","description":"d","schema":{"type":"object"}}]}`

const historyTurnJSON = `{"messages":[{"role":"user","blocks":[{"kind":"text","text":"Describe."}]},` +
	`{"role":"assistant","blocks":[{"kind":"tool_use","id":"c1","name":"look","arguments":{}}]},` +
	`{"role":"tool","blocks":[{"kind":"tool_result","tool_use_id":"c1","text":"x"}]}],"max_output_tokens":256,` +
	`"tools":[{"name":"look","description":"d","schema":{"type":"object"}}]}`

func toolUse(id, name string) Block {
	return Block{Kind: BlockToolUse, ID: id, Name: name, Arguments: json.RawMessage(`{}`)}
}

func serveResult(t *testing.T, body string, result TurnResult) *httptest.ResponseRecorder {
	t.Helper()
	provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) { return result, nil }}
	return postTurn(makeTestServer(t, NewRegistry(provider), ServerOptions{}), body, nil)
}

// Review item 3: the result as a whole must keep the contract.
func TestResultContract(t *testing.T) {
	text := Block{Kind: BlockText, Text: "ok"}
	usage := Usage{InputTokens: 9, OutputTokens: 4}
	tooMany := make([]Block, maxBlocksPerMessage+1)
	for i := range tooMany {
		tooMany[i] = text
	}
	big := Block{Kind: BlockText, Text: strings.Repeat("x", maxBlockBytes)}
	for name, test := range map[string]struct {
		body   string
		result TurnResult
		ok     bool
	}{
		"text answer":                       {toolTurnJSON, TurnResult{Blocks: []Block{text}, StopReason: StopEnd}, true},
		"two known calls":                   {toolTurnJSON, TurnResult{Blocks: []Block{toolUse("a1", "look"), toolUse("a2", "list_it")}, StopReason: StopToolUse}, true},
		"duplicate ids in the result":       {toolTurnJSON, TurnResult{Blocks: []Block{toolUse("a1", "look"), toolUse("a1", "list_it")}, StopReason: StopToolUse}, false},
		"id used in an earlier turn":        {historyTurnJSON, TurnResult{Blocks: []Block{toolUse("c1", "look")}, StopReason: StopToolUse}, false},
		"new id after history":              {historyTurnJSON, TurnResult{Blocks: []Block{toolUse("c2", "look")}, StopReason: StopToolUse}, true},
		"unknown tool name":                 {toolTurnJSON, TurnResult{Blocks: []Block{toolUse("a1", "export_everything")}, StopReason: StopToolUse}, false},
		"call without tools declared":       {validTurnJSON, TurnResult{Blocks: []Block{toolUse("a1", "look")}, StopReason: StopToolUse}, false},
		"tool_use with end":                 {toolTurnJSON, TurnResult{Blocks: []Block{toolUse("a1", "look")}, StopReason: StopEnd}, false},
		"tool_use with max_tokens":          {toolTurnJSON, TurnResult{Blocks: []Block{toolUse("a1", "look")}, StopReason: StopMaxTokens}, false},
		"tool_use with refused":             {toolTurnJSON, TurnResult{Blocks: []Block{toolUse("a1", "look")}, StopReason: StopRefused}, false},
		"tool_use with filtered":            {toolTurnJSON, TurnResult{Blocks: []Block{toolUse("a1", "look")}, StopReason: StopFiltered}, false},
		"tool_use stop without a call":      {toolTurnJSON, TurnResult{Blocks: []Block{text}, StopReason: StopToolUse}, false},
		"tool_use stop with no blocks":      {toolTurnJSON, TurnResult{StopReason: StopToolUse}, false},
		"too many blocks":                   {toolTurnJSON, TurnResult{Blocks: tooMany, StopReason: StopEnd}, false},
		"the most blocks allowed":           {toolTurnJSON, TurnResult{Blocks: tooMany[:maxBlocksPerMessage], StopReason: StopEnd}, true},
		"total size over the cap":           {toolTurnJSON, TurnResult{Blocks: []Block{big, big, big}, StopReason: StopEnd}, false},
		"total size within the cap":         {toolTurnJSON, TurnResult{Blocks: []Block{big, text}, StopReason: StopEnd}, true},
		"provider id longer than the limit": {toolTurnJSON, TurnResult{Blocks: []Block{toolUse(strings.Repeat("i", maxBlockIDBytes+1), "look")}, StopReason: StopToolUse}, false},
	} {
		t.Run(name, func(t *testing.T) {
			test.result.Usage = usage
			recorder := serveResult(t, test.body, test.result)
			if test.ok {
				if recorder.Code != http.StatusOK {
					t.Fatalf("response = %d %s, want success", recorder.Code, recorder.Body)
				}
				return
			}
			assertGatewayError(t, recorder, http.StatusBadGateway, "provider_error")
			if got := errorUsage(t, recorder); got == nil || *got != usage {
				t.Errorf("error usage = %v, want %+v: the turn was billed", got, usage)
			}
		})
	}
}

func errorUsage(t *testing.T, recorder *httptest.ResponseRecorder) *Usage {
	t.Helper()
	var body struct {
		Error struct {
			Usage *Usage `json:"usage"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Error.Usage
}

func TestFailedTurnUsageIsReported(t *testing.T) {
	usage := Usage{InputTokens: 120, OutputTokens: 33}
	provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
		return TurnResult{}, NotRetryable(ErrUnavailable{Message: "stream cut"}, &usage)
	}}
	recorder := postTurn(makeTestServer(t, NewRegistry(provider), ServerOptions{}), validTurnJSON, nil)
	assertGatewayError(t, recorder, http.StatusServiceUnavailable, "unavailable")
	if got := errorUsage(t, recorder); got == nil || *got != usage {
		t.Errorf("error usage = %v, want %+v", got, usage)
	}
	// No usage from the provider: no field, never a zero guess.
	provider = &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) { return TurnResult{}, ErrAuth{} }}
	recorder = postTurn(makeTestServer(t, NewRegistry(provider), ServerOptions{}), validTurnJSON, nil)
	if strings.Contains(recorder.Body.String(), "usage") {
		t.Errorf("an error without usage carries a usage field: %s", recorder.Body)
	}
}

// Review item 4.
func TestCleanRequestID(t *testing.T) {
	for _, test := range []struct{ in, want string }{
		{"req_01ABC", "req_01ABC"},
		{"req\r\nX-Injected: yes\x00\x1b[31m", "reqX-Injected: yes[31m"},
		{"tab\there\x7f", "tabhere"},
		{"bad\xffutf8", "badutf8"},
		{"c1\u0085next", "c1next"},
		{strings.Repeat("a", 300), strings.Repeat("a", 256)},
		{strings.Repeat("é", 200), strings.Repeat("é", 128)},
		{"", ""},
	} {
		if got := CleanRequestID(test.in); got != test.want {
			t.Errorf("CleanRequestID(%q) = %q, want %q", test.in, got, test.want)
		}
	}
}

func TestProviderRequestIDIsBoundedAndClean(t *testing.T) {
	hostile := strings.Repeat("r", 400) + "\r\nSet-Cookie: x\x00"
	recorder := serveResult(t, validTurnJSON, TurnResult{Blocks: []Block{{Kind: BlockText, Text: "ok"}}, StopReason: StopEnd, ProviderRequestID: hostile})
	var result TurnResult
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || recorder.Code != http.StatusOK {
		t.Fatalf("response = %d %s", recorder.Code, recorder.Body)
	}
	if len(result.ProviderRequestID) > 256 || strings.ContainsAny(result.ProviderRequestID, "\r\n\x00") || !utf8.ValidString(result.ProviderRequestID) {
		t.Errorf("provider request id = %q", result.ProviderRequestID)
	}
}

// Review item 5: the gateway key file.
func writeSecret(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestKeyFileRules(t *testing.T) {
	key32 := strings.Repeat("k", MinGatewayKeyBytes)
	if _, err := ReadKeyFile(writeSecret(t, key32+"\n", 0600)); err != nil {
		t.Errorf("a key of %d bytes was refused: %v", MinGatewayKeyBytes, err)
	}
	if _, err := ReadKeyFile(writeSecret(t, key32[:MinGatewayKeyBytes-1]+"\n", 0600)); err == nil {
		t.Errorf("a key of %d bytes was accepted", MinGatewayKeyBytes-1)
	}
	if MinGatewayKeyBytes != 32 {
		t.Errorf("MinGatewayKeyBytes = %d, want 32", MinGatewayKeyBytes)
	}
	if _, err := ReadKeyFile(writeSecret(t, strings.Repeat("k", MaxSecretFileBytes+1), 0600)); err == nil {
		t.Error("a key file over the size bound was accepted")
	}
	if _, err := ReadKeyFile(writeSecret(t, strings.Repeat("k", MaxSecretFileBytes), 0600)); err != nil {
		t.Errorf("a key file exactly at the bound was refused: %v", err)
	}
	checkFileRules(t, key32, func(path string) error { _, err := ReadKeyFile(path); return err })
}

// checkFileRules holds the rules both secret readers share: no symlinks, no
// group or world access on Unix.
func checkFileRules(t *testing.T, good string, read func(path string) error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("file modes and symlinks are checked on Unix only")
	}
	for _, mode := range []os.FileMode{0600, 0400} {
		if err := read(writeSecret(t, good, mode)); err != nil {
			t.Errorf("mode %o was refused: %v", mode, err)
		}
	}
	for _, mode := range []os.FileMode{0640, 0604, 0644, 0660, 0666, 0620, 0602} {
		if err := read(writeSecret(t, good, mode)); err == nil {
			t.Errorf("mode %o was accepted", mode)
		}
	}
	target := writeSecret(t, good, 0600)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := read(link); err == nil {
		t.Error("a symlink was followed")
	}
	if err := read(t.TempDir()); err == nil {
		t.Error("a directory was accepted")
	}
}

func TestProviderCredentialFileRules(t *testing.T) {
	if MinProviderCredentialBytes != 8 || MinExactCheckBytes != 16 {
		t.Errorf("limits = %d and %d, want 8 and 16", MinProviderCredentialBytes, MinExactCheckBytes)
	}
	if got, err := ReadSecretFile(writeSecret(t, "12345678\n", 0600)); err != nil || got != "12345678" {
		t.Errorf("an 8 byte credential = %q, %v", got, err)
	}
	if _, err := ReadSecretFile(writeSecret(t, "1234567\n", 0600)); err == nil {
		t.Error("a 7 byte credential was accepted")
	}
	checkFileRules(t, "12345678", func(path string) error { _, err := ReadSecretFile(path); return err })
}

// Review item 6.
func TestFailedAuthenticationIsDelayed(t *testing.T) {
	server := makeTestServer(t, NewRegistry(nil), ServerOptions{})
	server.authDelay = 60 * time.Millisecond
	started := time.Now()
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, makeRequest(http.MethodGet, "/v1/status", "", "", "wrong-key"))
	assertGatewayError(t, recorder, http.StatusUnauthorized, "unauthorized")
	if elapsed := time.Since(started); elapsed < 60*time.Millisecond {
		t.Errorf("a failed authentication took %v, want at least the delay", elapsed)
	}
	started = time.Now()
	server.ServeHTTP(httptest.NewRecorder(), makeRequest(http.MethodGet, "/v1/status", "", "", testGatewayKey))
	if elapsed := time.Since(started); elapsed >= 60*time.Millisecond {
		t.Errorf("a good key was delayed %v", elapsed)
	}
}

func TestFailedAuthenticationDelayStopsWithTheRequest(t *testing.T) {
	server := makeTestServer(t, NewRegistry(nil), ServerOptions{})
	server.authDelay = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started := time.Now()
	server.ServeHTTP(httptest.NewRecorder(), makeRequest(http.MethodGet, "/v1/status", "", "", "wrong").WithContext(ctx))
	if time.Since(started) > time.Second {
		t.Error("the delay did not end with the request")
	}
}

func TestDefaultAuthFailureDelay(t *testing.T) {
	keyFile := writeSecret(t, testGatewayKey, 0600)
	server, err := NewServer(nil, keyFile, ServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if server.authDelay < 50*time.Millisecond || server.authDelay > time.Second {
		t.Errorf("default delay = %v, want a small fixed delay", server.authDelay)
	}
}

// Review item 9: provider state is signed.
type stateProbe struct {
	seen []json.RawMessage
}

func stateProvider(name, state string, probe *stateProbe) *testProvider {
	return &testProvider{name: name, generate: func(_ context.Context, req TurnRequest) (TurnResult, error) {
		for _, message := range req.Messages {
			for _, block := range message.Blocks {
				if block.Kind == BlockProviderState {
					probe.seen = append(probe.seen, append(json.RawMessage(nil), block.State...))
				}
			}
		}
		return TurnResult{
			Blocks:     []Block{{Kind: BlockProviderState, State: json.RawMessage(state)}, {Kind: BlockText, Text: "ok"}},
			StopReason: StopEnd,
		}, nil
	}}
}

func runTurn(runID string) string {
	run := ""
	if runID != "" {
		run = `"run_id":"` + runID + `",`
	}
	return `{` + run + `"max_output_tokens":64,"messages":[{"role":"user","blocks":[{"kind":"text","text":"go"}]}]}`
}

func replayTurn(runID string, state json.RawMessage) string {
	run := ""
	if runID != "" {
		run = `"run_id":"` + runID + `",`
	}
	return `{` + run + `"max_output_tokens":64,"messages":[{"role":"user","blocks":[{"kind":"text","text":"go"}]},` +
		`{"role":"assistant","blocks":[{"kind":"provider_state","state":` + string(state) + `},{"kind":"text","text":"ok"}]},` +
		`{"role":"user","blocks":[{"kind":"text","text":"continue"}]}]}`
}

func issuedState(t *testing.T, server *Server, runID string) json.RawMessage {
	t.Helper()
	return issuedStateWithKey(t, server, testGatewayKey, runID)
}

func issuedStateWithKey(t *testing.T, server *Server, key, runID string) json.RawMessage {
	t.Helper()
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, makeRequest(http.MethodPost, "/v1/turn", runTurn(runID), "application/json", key))
	var result struct {
		Blocks []struct {
			Kind  string          `json:"kind"`
			State json.RawMessage `json:"state"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || recorder.Code != http.StatusOK || len(result.Blocks) == 0 || result.Blocks[0].Kind != "provider_state" {
		t.Fatalf("response = %d %s (%v)", recorder.Code, recorder.Body, err)
	}
	return result.Blocks[0].State
}

func TestProviderStateIsSignedAndRoundTrips(t *testing.T) {
	const state = `{ "cursor": "<next>", "n": 9007199254740993, "extra": [ true, null ] }`
	probe := &stateProbe{}
	server := makeTestServer(t, NewRegistry(stateProvider("p", state, probe)), ServerOptions{})
	issued := issuedState(t, server, "run-1")
	if bytes.Contains(issued, []byte("cursor")) || !json.Valid(issued) {
		t.Fatalf("the state went out unsigned or invalid: %s", issued)
	}

	// A caller may re-encode the block: other key order, other spacing.
	var generic map[string]any
	if err := json.Unmarshal(issued, &generic); err != nil {
		t.Fatal(err)
	}
	reencoded, _ := json.MarshalIndent(generic, "", "   ")
	recorder := postTurn(server, replayTurn("run-1", reencoded), nil)
	if recorder.Code != http.StatusOK || len(probe.seen) != 1 || string(probe.seen[0]) != state {
		t.Fatalf("replay = %d %s, provider saw %q, want the original state byte for byte", recorder.Code, recorder.Body, probe.seen)
	}
}

func TestProviderStateIsRejectedWhenAltered(t *testing.T) {
	probe := &stateProbe{}
	registry := NewRegistry(stateProvider("p", `{"cursor":1}`, probe))
	server := makeTestServer(t, registry, ServerOptions{})
	issued := issuedState(t, server, "run-1")
	var envelope map[string]string
	if err := json.Unmarshal(issued, &envelope); err != nil {
		t.Fatalf("the envelope is not a JSON object of strings: %s", issued)
	}
	with := func(key, value string) json.RawMessage {
		copied := map[string]string{}
		for k, v := range envelope {
			copied[k] = v
		}
		copied[key] = value
		out, _ := json.Marshal(copied)
		return out
	}
	flip := func(s string) string {
		b := []byte(s)
		b[len(b)/2] ^= 1
		return string(b)
	}
	other := makeTestServerWithKey(t, NewRegistry(stateProvider("p", `{"cursor":1}`, &stateProbe{})), strings.Repeat("z", 40), ServerOptions{})
	foreign := issuedStateWithKey(t, other, strings.Repeat("z", 40), "run-1")

	for name, test := range map[string]struct {
		run   string
		state json.RawMessage
	}{
		"wrong run id":      {"run-2", issued},
		"no run id":         {"", issued},
		"data altered":      {"run-1", with("data", flip(envelope["data"]))},
		"signature altered": {"run-1", with("sig", flip(envelope["sig"]))},
		"signature removed": {"run-1", with("sig", "")},
		"extra field":       {"run-1", with("extra", "x")},
		"unsigned state":    {"run-1", json.RawMessage(`{"cursor":1}`)},
		"state of a string": {"run-1", json.RawMessage(`"x"`)},
		"another gateway":   {"run-1", foreign},
	} {
		t.Run(name, func(t *testing.T) {
			before := len(probe.seen)
			recorder := postTurn(server, replayTurn(test.run, test.state), nil)
			assertGatewayError(t, recorder, http.StatusBadRequest, "bad_request")
			if len(probe.seen) != before {
				t.Error("rejected state reached the provider")
			}
		})
	}

	// The state belongs to the provider that made it.
	registry.Set(stateProvider("another-provider", `{"cursor":1}`, probe))
	assertGatewayError(t, postTurn(server, replayTurn("run-1", issued), nil), http.StatusBadRequest, "bad_request")
}

func TestProviderStateNeedsARunID(t *testing.T) {
	server := makeTestServer(t, NewRegistry(stateProvider("p", `{"cursor":1}`, &stateProbe{})), ServerOptions{})
	// The model returned state, and the turn has no run to bind it to.
	assertGatewayError(t, postTurn(server, runTurn(""), nil), http.StatusBadRequest, "bad_request")
	// A turn that returns no state needs no run id.
	plain := makeTestServer(t, NewRegistry(successfulTestProvider()), ServerOptions{})
	if recorder := postTurn(plain, runTurn(""), nil); recorder.Code != http.StatusOK {
		t.Errorf("a turn without state and without a run id = %d %s", recorder.Code, recorder.Body)
	}
	assertGatewayError(t, postTurn(plain, runTurn("bad id"), nil), http.StatusBadRequest, "bad_request")
}

func TestProviderStateNearTheLimitRoundTrips(t *testing.T) {
	state := `"` + strings.Repeat("s", maxBlockBytes-100) + `"`
	probe := &stateProbe{}
	server := makeTestServer(t, NewRegistry(stateProvider("p", state, probe)), ServerOptions{})
	issued := issuedState(t, server, "run-1")
	recorder := postTurn(server, replayTurn("run-1", issued), nil)
	if recorder.Code != http.StatusOK || len(probe.seen) != 1 || string(probe.seen[0]) != state {
		t.Fatalf("replay of a large state = %d (%.200s)", recorder.Code, recorder.Body)
	}
}

func TestStateWithTheGatewayKeyIsStillRefused(t *testing.T) {
	// The secret check looks inside the state before it is signed.
	server := makeTestServer(t, NewRegistry(stateProvider("p", `{"k":"`+testGatewayKey+`"}`, &stateProbe{})), ServerOptions{})
	assertGatewayError(t, postTurn(server, runTurn("run-1"), nil), http.StatusBadGateway, "provider_error")
}
