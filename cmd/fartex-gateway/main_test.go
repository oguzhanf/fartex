package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

const key = "main-test-gateway-key-0123456789ab"

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func startGateway(t *testing.T, script string) (addr string, stop func() error) {
	t.Helper()
	if script != "" {
		enableFake(t)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	keyFile := writeFile(t, "key", key+"\n")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, listener, config{keyFile: keyFile, scriptFile: script}) }()
	t.Cleanup(cancel)
	return listener.Addr().String(), func() error { cancel(); return <-done }
}

func TestHealthcheck(t *testing.T) {
	addr, stop := startGateway(t, "")
	keyFile := writeFile(t, "key", key+"\n")
	if !healthy(addr, keyFile) {
		t.Error("a running gateway reported unhealthy (no model configured must still be healthy)")
	}
	if healthy(addr, writeFile(t, "key", "a-wrong-gateway-key-0123456789abcdef")) {
		t.Error("healthy with the wrong key")
	}
	if healthy(addr, filepath.Join(t.TempDir(), "missing")) || healthy(addr, writeFile(t, "key", "")) {
		t.Error("healthy with a missing or empty key file")
	}
	if healthy("not-an-address", keyFile) {
		t.Error("healthy with a malformed address")
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if healthy(addr, keyFile) {
		t.Error("a stopped gateway reported healthy")
	}
}

func TestHealthcheckUsesLoopbackForWildcardAddress(t *testing.T) {
	addr, stop := startGateway(t, "")
	defer stop()
	_, port, _ := net.SplitHostPort(addr)
	keyFile := writeFile(t, "key", key)
	for _, wildcard := range []string{":" + port, "0.0.0.0:" + port} {
		if !healthy(wildcard, keyFile) {
			t.Errorf("healthy(%q) = false", wildcard)
		}
	}
}

func TestGracefulShutdownFinishesRequestInProgress(t *testing.T) {
	// The script sleeps, so the turn is still running when shutdown begins.
	script := writeFile(t, "script.json", `[{"sleep_ms": 400}]`)
	addr, stop := startGateway(t, script)
	type outcome struct {
		status int
		body   string
		err    error
	}
	got := make(chan outcome, 1)
	go func() {
		request, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/v1/turn",
			strings.NewReader(`{"messages":[{"role":"user","blocks":[{"kind":"text","text":"hi"}]}],"max_output_tokens":8}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(gateway.GatewayKeyHeader, key)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			got <- outcome{err: err}
			return
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		got <- outcome{status: response.StatusCode, body: string(body)}
	}()
	time.Sleep(150 * time.Millisecond)
	if err := stop(); err != nil {
		t.Fatalf("run() = %v", err)
	}
	result := <-got
	if result.err != nil || (result.status != http.StatusServiceUnavailable && result.status != http.StatusGatewayTimeout) || !strings.Contains(result.body, `"error"`) {
		t.Errorf("request in progress = %+v, want a complete JSON error answer (the sleep step times out, the retry finds the script used up)", result)
	}
	if _, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
		t.Error("the listener still accepts connections after shutdown")
	}
}

func TestRunRejectsBadConfiguration(t *testing.T) {
	enableFake(t)
	for name, test := range map[string]struct{ keyFile, script string }{
		"missing key":  {filepath.Join(t.TempDir(), "none"), ""},
		"missing file": {writeFile(t, "key", key), filepath.Join(t.TempDir(), "none.json")},
		"bad script":   {writeFile(t, "key", key), writeFile(t, "s.json", `{}`)},
	} {
		t.Run(name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			err = run(context.Background(), listener, config{keyFile: test.keyFile, scriptFile: test.script})
			if err == nil || strings.Contains(err.Error(), test.keyFile) || strings.Contains(err.Error(), test.script) && test.script != "" {
				t.Errorf("run() = %v, want a generic error without paths", err)
			}
		})
	}
}

func TestHTTPServerTimeouts(t *testing.T) {
	server := newHTTPServer(http.NotFoundHandler(), gateway.DefaultMaxTimeout)
	for name, got := range map[string][2]time.Duration{
		"ReadHeaderTimeout": {server.ReadHeaderTimeout, 5 * time.Second},
		"ReadTimeout":       {server.ReadTimeout, 10 * time.Second},
		"WriteTimeout":      {server.WriteTimeout, gateway.DefaultMaxTimeout + 5*time.Second},
		"IdleTimeout":       {server.IdleTimeout, 30 * time.Second},
	} {
		if got[0] != got[1] {
			t.Errorf("%s = %v, want %v", name, got[0], got[1])
		}
	}
	if server.MaxHeaderBytes != 16<<10 {
		t.Errorf("MaxHeaderBytes = %d, want %d", server.MaxHeaderBytes, 16<<10)
	}
	if server.ErrorLog == nil {
		t.Error("ErrorLog is unset: the standard server would log request details")
	}
	// The write deadline follows the ceiling, so a long turn can finish.
	long := newHTTPServer(http.NotFoundHandler(), 30*time.Minute)
	if long.WriteTimeout != 30*time.Minute+5*time.Second {
		t.Errorf("WriteTimeout for a 30 minute ceiling = %v", long.WriteTimeout)
	}
	if got := shutdownGrace(gateway.DefaultMaxTimeout); got != gateway.DefaultMaxTimeout+5*time.Second {
		t.Errorf("shutdownGrace = %v, want the ceiling plus 5s", got)
	}
}
