package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// Review item 10: the fake provider is not part of the production binary.
func TestScriptIsRefusedWhenTheBuildHasNoFake(t *testing.T) {
	previous := loadFake
	loadFake = nil
	t.Cleanup(func() { loadFake = previous })
	script := writeFile(t, "script.json", `[{"echo":"x"}]`)
	provider, err := loadProvider(config{scriptFile: script})
	if err == nil || provider != nil {
		t.Fatalf("loadProvider() = %v, %v, want a refusal", provider, err)
	}
	if strings.Contains(err.Error(), script) {
		t.Errorf("the error names the path: %v", err)
	}
	// The same refusal stops the gateway at start.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), listener, config{keyFile: writeFile(t, "key", key), scriptFile: script}); err == nil {
		t.Error("run() accepted a fake script in a build without the fake")
	}
}

// Review item 6.
func TestDefaultAddressIsLoopbackOnly(t *testing.T) {
	cfg, err := configFromEnv(func(string) string { return "" })
	if err != nil || cfg.addr != "127.0.0.1:7790" {
		t.Fatalf("default address = %q, %v, want 127.0.0.1:7790", cfg.addr, err)
	}
	cfg, err = configFromEnv(func(name string) string {
		if name == "FARTEX_GATEWAY_ADDR" {
			return "0.0.0.0:7790"
		}
		return ""
	})
	if err != nil || cfg.addr != "0.0.0.0:7790" {
		t.Errorf("an explicit address = %q, %v, want it kept as given", cfg.addr, err)
	}
}

// syncBuffer lets the test read the log while the gateway writes it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureLog(t *testing.T) *syncBuffer {
	t.Helper()
	buffer := &syncBuffer{}
	log.SetOutput(buffer)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return buffer
}

// Review item 5: a short provider credential is allowed, and the gateway says
// at start that it cannot check requests for it.
func TestShortProviderCredentialIsAnnouncedAtStart(t *testing.T) {
	server := modelServer(t, func(string) string { return "ok" })
	for name, test := range map[string]struct {
		credential string
		announced  bool
	}{
		"8 bytes":  {"12345678", true},
		"15 bytes": {"123456789012345", true},
		"16 bytes": {"1234567890123456", false},
	} {
		t.Run(name, func(t *testing.T) {
			logged := captureLog(t)
			keyFile := writeFile(t, "provider.key", test.credential+"\n")
			data, _ := json.Marshal(map[string]any{
				"family": "openai_compatible", "base_url": server.URL + "/v1", "model": "m", "credential_file": keyFile,
			})
			addr := startWith(t, config{providerFile: providerFile(t, string(data))})
			status, body := postTurn(t, addr, fmt.Sprintf(`{"messages":[{"role":"user","blocks":[{"kind":"text","text":"hello"}]}],"max_output_tokens":8}`), nil)
			if status != http.StatusOK {
				t.Fatalf("turn = %d %s", status, body)
			}
			announced := strings.Contains(logged.String(), "shorter than 16 bytes")
			if announced != test.announced {
				t.Errorf("announced = %v, want %v; log: %q", announced, test.announced, logged.String())
			}
			if strings.Contains(logged.String(), test.credential) {
				t.Error("the log holds the credential")
			}
		})
	}
}

func TestShortProviderCredentialDoesNotBlockOrdinaryText(t *testing.T) {
	var seen atomic.Int32
	server := modelServer(t, func(string) string { seen.Add(1); return "ok" })
	keyFile := writeFile(t, "provider.key", "password\n") // 8 bytes, also an ordinary word
	data, _ := json.Marshal(map[string]any{"family": "openai_compatible", "base_url": server.URL + "/v1", "model": "m", "credential_file": keyFile})
	addr := startWith(t, config{providerFile: providerFile(t, string(data))})
	status, body := postTurn(t, addr, `{"messages":[{"role":"user","blocks":[{"kind":"text","text":"The password field was empty."}]}],"max_output_tokens":8}`, nil)
	if status != http.StatusOK || seen.Load() != 1 {
		t.Errorf("evidence with an ordinary word = %d %s (provider saw %d)", status, body, seen.Load())
	}
}

// Review item 2: the qualification check makes the turns it states, no more.
func TestQualifyDoesNotRetry(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			requests.Add(1)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	var out bytes.Buffer
	code := runQualify(context.Background(), config{providerFile: openAIConfig(t, server.URL)}, []string{"qualify"}, &out)
	if code != 3 || requests.Load() != 1 {
		t.Errorf("exit %d after %d model requests, want exit 3 after exactly 1: a retry would be a turn the spend statement does not count", code, requests.Load())
	}
}

func TestQualifyReportNamesTheModel(t *testing.T) {
	server := modelServer(t, func(string) string { return "I will not call tools." })
	var out bytes.Buffer
	runQualify(context.Background(), config{providerFile: openAIConfig(t, server.URL)}, []string{"qualify"}, &out)
	var report struct {
		Model       string `json:"model"`
		BaseURL     string `json:"base_url"`
		Fingerprint string `json:"fingerprint"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.Model != "local-model" || report.BaseURL != server.URL+"/v1" || len(report.Fingerprint) != 64 {
		t.Errorf("report = %+v (%v)", report, err)
	}
	if strings.Contains(out.String(), providerKey) {
		t.Error("the report holds the credential")
	}
}

// Review item 5 at the provider file: a credential file the gateway would not
// accept stops the start.
func TestLoadProviderRefusesAnUnsafeCredentialFile(t *testing.T) {
	server := modelServer(t, func(string) string { return "ok" })
	good := writeFile(t, "provider.key", providerKey+"\n")
	make := func(credential string) config {
		data, _ := json.Marshal(map[string]any{"family": "openai_compatible", "base_url": server.URL + "/v1", "model": "m", "credential_file": credential})
		return config{providerFile: providerFile(t, string(data))}
	}
	if _, err := loadProvider(make(good)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(good, 0o644); err == nil && runtime.GOOS != "windows" {
		if _, err := loadProvider(make(good)); err == nil {
			t.Error("a group and world readable credential file was accepted")
		}
	}
	short := writeFile(t, "short.key", "1234567\n")
	if _, err := loadProvider(make(short)); err == nil {
		t.Error("a 7 byte credential was accepted")
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(writeFile(t, "target.key", providerKey), link); err == nil {
		if _, err := loadProvider(make(link)); err == nil {
			t.Error("a symlinked credential file was accepted")
		}
	}
}
