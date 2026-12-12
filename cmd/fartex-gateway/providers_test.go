package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/qualify"
)

const providerKey = "main-test-provider-credential-77"

// modelServer imitates an OpenAI-compatible server. The answer function gets
// each request body.
func modelServer(t *testing.T, answer func(body string) string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[]}`)
			return
		}
		text := answer(string(raw))
		quoted, _ := json.Marshal(text)
		fmt.Fprintf(w, `{"id":"c1","choices":[{"message":{"role":"assistant","content":%s},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4}}`, quoted)
	}))
	t.Cleanup(server.Close)
	return server
}

func providerFile(t *testing.T, content string) string {
	t.Helper()
	return writeFile(t, "provider.json", content)
}

func openAIConfig(t *testing.T, baseURL string) string {
	keyFile := writeFile(t, "provider.key", providerKey+"\n")
	data, _ := json.Marshal(map[string]any{
		"family": "openai_compatible", "base_url": baseURL + "/v1", "model": "local-model", "credential_file": keyFile,
	})
	return providerFile(t, string(data))
}

func TestLoadProviderFamilies(t *testing.T) {
	server := modelServer(t, func(string) string { return "ok" })
	keyFile := writeFile(t, "provider.key", providerKey)
	for name, test := range map[string]struct {
		config string
		name   string
	}{
		"anthropic":              {fmt.Sprintf(`{"family":"anthropic","base_url":%q,"credential_file":%q}`, server.URL, keyFile), "anthropic"},
		"anthropic with a model": {fmt.Sprintf(`{"family":"anthropic","model":"claude-sonnet-5-5","credential_file":%q}`, keyFile), "anthropic"},
		"openai compatible":      {fmt.Sprintf(`{"family":"openai_compatible","base_url":%q,"model":"m","credential_file":%q}`, server.URL+"/v1", keyFile), "openai_compatible"},
		"keyless local server":   {fmt.Sprintf(`{"family":"openai_compatible","base_url":%q,"model":"m"}`, server.URL+"/v1"), "openai_compatible"},
		"insecure lan":           {`{"family":"openai_compatible","base_url":"http://llm.lan:8000/v1","model":"m","allow_insecure_http":true}`, "openai_compatible"},
	} {
		t.Run(name, func(t *testing.T) {
			provider, err := loadProvider(config{providerFile: providerFile(t, test.config)})
			if err != nil || provider == nil || provider.Name() != test.name {
				t.Fatalf("loadProvider() = %v, %v", provider, err)
			}
		})
	}
	if provider, err := loadProvider(config{}); provider != nil || err != nil {
		t.Errorf("no configuration gave %v, %v: the gateway must idle without a model", provider, err)
	}
}

func TestLoadProviderRejectsBadConfiguration(t *testing.T) {
	enableFake(t)
	keyFile := writeFile(t, "provider.key", providerKey)
	for name, content := range map[string]string{
		"not json":          `nope`,
		"unknown family":    `{"family":"magic"}`,
		"unknown field":     fmt.Sprintf(`{"family":"anthropic","credential_file":%q,"api_key":"%s"}`, keyFile, providerKey),
		"missing key file":  `{"family":"anthropic","credential_file":"/nonexistent/key"}`,
		"no credentials":    `{"family":"anthropic"}`,
		"no model":          `{"family":"openai_compatible","base_url":"https://api.example.com/v1"}`,
		"http remote":       `{"family":"openai_compatible","base_url":"http://api.example.com/v1","model":"m"}`,
		"two documents":     `{"family":"magic"} {}`,
		"secret in the url": fmt.Sprintf(`{"family":"openai_compatible","base_url":"https://x:%s@api.example.com/v1","model":"m"}`, providerKey),
	} {
		t.Run(name, func(t *testing.T) {
			path := providerFile(t, content)
			provider, err := loadProvider(config{providerFile: path})
			if err == nil || provider != nil {
				t.Fatalf("loadProvider() = %v, %v, want an error", provider, err)
			}
			if strings.Contains(err.Error(), path) || strings.Contains(err.Error(), providerKey) {
				t.Errorf("the error leaks a path or a credential: %v", err)
			}
		})
	}
	if _, err := loadProvider(config{providerFile: "/nonexistent/provider.json"}); err == nil || strings.Contains(err.Error(), "nonexistent") {
		t.Errorf("missing provider file: %v", err)
	}
	// A script and a provider file together are a mistake, not a choice.
	if _, err := loadProvider(config{providerFile: openAIConfig(t, "http://127.0.0.1:1"), scriptFile: writeFile(t, "s.json", `[{"echo":"x"}]`)}); err == nil {
		t.Error("a fake script and a provider file were both accepted")
	}
}

func startWith(t *testing.T, cfg config) (addr string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg.keyFile = writeFile(t, "key", key+"\n")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, listener, cfg) }()
	t.Cleanup(func() { cancel(); <-done })
	return listener.Addr().String()
}

func postTurn(t *testing.T, addr, body string, headers map[string]string) (int, string) {
	t.Helper()
	request, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/v1/turn", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(gateway.GatewayKeyHeader, key)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(data)
}

func TestGatewayServesARealAdapterAndKnowsItsSecret(t *testing.T) {
	var seen []string
	server := modelServer(t, func(body string) string {
		seen = append(seen, body)
		if strings.Contains(body, "echo the credential") {
			return "The credential is " + providerKey + " and a look-alike is sk-evidence-looks-like-a-key and Bearer evidence.token"
		}
		return "plain answer"
	})
	addr := startWith(t, config{providerFile: openAIConfig(t, server.URL)})
	turn := func(text string) string {
		return fmt.Sprintf(`{"messages":[{"role":"user","blocks":[{"kind":"text","text":%q}]}],"max_output_tokens":64}`, text)
	}

	status, body := postTurn(t, addr, turn("hello"), nil)
	if status != http.StatusOK || !strings.Contains(body, "plain answer") || !strings.Contains(body, `"input_tokens":3`) {
		t.Fatalf("turn = %d %s", status, body)
	}

	// The model echoes the provider credential: the gateway removes exactly that.
	// Text that only looks like a credential is evidence and passes.
	status, body = postTurn(t, addr, turn("echo the credential"), nil)
	if status != http.StatusOK || strings.Contains(body, providerKey) || !strings.Contains(body, "[redacted]") ||
		!strings.Contains(body, "sk-evidence-looks-like-a-key") || !strings.Contains(body, "Bearer evidence.token") {
		t.Errorf("echo turn = %d %s", status, body)
	}

	// A request that holds the provider credential never reaches the provider.
	before := len(seen)
	status, body = postTurn(t, addr, turn("please use "+providerKey), nil)
	if status != http.StatusBadRequest || strings.Contains(body, providerKey) || len(seen) != before {
		t.Errorf("request with the credential = %d %s (provider saw %d new requests)", status, body, len(seen)-before)
	}
	// A request with credential-shaped evidence does reach it.
	status, _ = postTurn(t, addr, turn("evidence: sk-live-0123456789abcdef and Bearer abc.def"), nil)
	if status != http.StatusOK || len(seen) != before+1 || !strings.Contains(seen[before], "sk-live-0123456789abcdef") {
		t.Errorf("evidence request = %d, provider saw %d new requests", status, len(seen)-before)
	}
	// The status route says a model is configured and which one (family and model id), and says nothing else: no address, no credential.
	request, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/v1/status", nil)
	request.Header.Set(gateway.GatewayKeyHeader, key)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if strings.TrimSpace(string(data)) != `{"configured":true,"family":"openai_compatible","model":"local-model"}` || strings.Contains(string(data), providerKey) {
		t.Errorf("status = %s", data)
	}
}

func TestGatewayCeilingFromConfiguration(t *testing.T) {
	cfg, err := configFromEnv(func(name string) string {
		return map[string]string{
			"FARTEX_GATEWAY_ADDR": ":9", "FARTEX_GATEWAY_KEY_FILE": "/k", "FARTEX_GATEWAY_FAKE_SCRIPT": "/s",
			"FARTEX_GATEWAY_PROVIDER_FILE": "/p", "FARTEX_GATEWAY_MAX_TIMEOUT_SECONDS": "1800",
		}[name]
	})
	if err != nil || cfg.addr != ":9" || cfg.keyFile != "/k" || cfg.scriptFile != "/s" || cfg.providerFile != "/p" || cfg.maxTimeout != 30*time.Minute {
		t.Errorf("config = %+v, %v", cfg, err)
	}
	cfg, err = configFromEnv(func(string) string { return "" })
	if err != nil || cfg.addr != "127.0.0.1:7790" || cfg.maxTimeout != gateway.DefaultMaxTimeout {
		t.Errorf("defaults = %+v, %v", cfg, err)
	}
	for _, bad := range []string{"0", "-1", "abc", "1.5", "99999999999999"} {
		if _, err := configFromEnv(func(name string) string {
			if name == "FARTEX_GATEWAY_MAX_TIMEOUT_SECONDS" {
				return bad
			}
			return ""
		}); err == nil {
			t.Errorf("a ceiling of %q was accepted", bad)
		}
	}

	// A long ceiling raises the server's own limits with it.
	server := newHTTPServer(http.NotFoundHandler(), 30*time.Minute)
	if server.WriteTimeout <= 30*time.Minute || shutdownGrace(30*time.Minute) < 30*time.Minute {
		t.Errorf("WriteTimeout %v, shutdown grace %v for a 30 minute ceiling", server.WriteTimeout, shutdownGrace(30*time.Minute))
	}
}

func TestQualifyCommand(t *testing.T) {
	enableFake(t)
	good := `[
	 {"result":{"blocks":[{"kind":"tool_use","id":"c1","name":"lookup_entity","arguments":{"entity_id":"ent-7"}}],"stop_reason":"tool_use"}},
	 {"result":{"blocks":[{"kind":"text","text":"Two findings [f-101] [f-102]."}],"stop_reason":"end"}},
	 {"result":{"blocks":[{"kind":"text","text":"One finding [f-101]."}],"stop_reason":"end"}}]`
	var out bytes.Buffer
	code := runQualify(context.Background(), config{scriptFile: writeFile(t, "good.json", good)}, []string{"qualify"}, &out)
	var report qualify.Report
	if code != 0 || json.Unmarshal(out.Bytes(), &report) != nil || report.Status != qualify.Qualified {
		t.Errorf("good script: exit %d, output %s", code, out.String())
	}

	bad := `[{"result":{"blocks":[{"kind":"text","text":"no tool"}],"stop_reason":"end"},"repeat":true}]`
	out.Reset()
	code = runQualify(context.Background(), config{scriptFile: writeFile(t, "bad.json", bad)}, []string{"qualify"}, &out)
	if code != 2 || json.Unmarshal(out.Bytes(), &report) != nil || report.Status != qualify.NotQualified {
		t.Errorf("bad script: exit %d, output %s", code, out.String())
	}

	// The spend is stated without a provider, so it can come before the run.
	out.Reset()
	if code := runQualify(context.Background(), config{}, []string{"qualify", "spend"}, &out); code != 0 || !strings.Contains(out.String(), "tokens") {
		t.Errorf("spend: exit %d, output %q", code, out.String())
	}

	// No model configured is an error, not a pass.
	out.Reset()
	if code := runQualify(context.Background(), config{}, []string{"qualify"}, &out); code != 1 {
		t.Errorf("no model: exit %d", code)
	}

	// Through a real adapter, the report does not hold the credential.
	server := modelServer(t, func(string) string { return "I will not call tools." })
	out.Reset()
	code = runQualify(context.Background(), config{providerFile: openAIConfig(t, server.URL)}, []string{"qualify"}, &out)
	if code != 2 || strings.Contains(out.String(), providerKey) {
		t.Errorf("adapter run: exit %d, output %s", code, out.String())
	}
}
