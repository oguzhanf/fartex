package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadSecretFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	got, err := ReadSecretFile(write("good", "  sk-test-value-1234 \r\n"))
	if err != nil || got != "sk-test-value-1234" {
		t.Errorf("ReadSecretFile() = %q, %v", got, err)
	}
	for name, path := range map[string]string{
		"empty path": "",
		"missing":    filepath.Join(dir, "missing"),
		"empty":      write("empty", " \n"),
		"two lines":  write("two", "one\ntwo\n"),
		"nul":        write("nul", "ab\x00cd"),
		"too large":  write("big", strings.Repeat("a", MaxSecretFileBytes+1)),
		"directory":  dir,
	} {
		_, err := ReadSecretFile(path)
		if err == nil {
			t.Errorf("%s: ReadSecretFile() accepted the file", name)
			continue
		}
		if path != "" && strings.Contains(err.Error(), path) {
			t.Errorf("%s: the error names the path: %v", name, err)
		}
	}
	// The error text must not repeat the content of a rejected file.
	_, err = ReadSecretFile(write("leak", "super-secret-1\nsuper-secret-2"))
	if err == nil || strings.Contains(err.Error(), "super-secret") {
		t.Errorf("error for a bad file = %v", err)
	}
}

func TestValidateBaseURL(t *testing.T) {
	for _, test := range []struct {
		raw      string
		insecure bool
		want     string
		ok       bool
	}{
		{"https://api.example.com", false, "https://api.example.com", true},
		{"https://api.example.com/v1/", false, "https://api.example.com/v1", true},
		{"http://127.0.0.1:8080/v1", false, "http://127.0.0.1:8080/v1", true},
		{"http://localhost:8080", false, "http://localhost:8080", true},
		{"http://[::1]:8080", false, "http://[::1]:8080", true},
		{"http://llm.internal:8000/v1", false, "", false},
		{"http://llm.internal:8000/v1", true, "http://llm.internal:8000/v1", true},
		{"http://10.0.0.5:8000", false, "", false},
		{"ftp://example.com", false, "", false},
		{"https://user:pass@example.com", false, "", false},
		{"https://example.com/v1?key=abc", false, "", false},
		{"https://example.com/#frag", false, "", false},
		{"https://", false, "", false},
		{"example.com/v1", false, "", false},
		{"", false, "", false},
	} {
		got, err := ValidateBaseURL(test.raw, test.insecure)
		if (err == nil) != test.ok || (err == nil && got.String() != test.want) {
			t.Errorf("ValidateBaseURL(%q, %v) = %v, %v; want %q ok=%v", test.raw, test.insecure, got, err, test.want, test.ok)
		}
		if err != nil && strings.Contains(err.Error(), "pass") {
			t.Errorf("ValidateBaseURL(%q) leaked the userinfo: %v", test.raw, err)
		}
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		value string
		want  time.Duration
	}{
		{"", 0},
		{"0", 0},
		{"7", 7 * time.Second},
		{" 12 ", 12 * time.Second},
		{"1.5", 0},
		{"-3", 0},
		{"abc", 0},
		{"Sun, 13 Dec 2026 10:00:30 GMT", 30 * time.Second},
		{"Sun, 13 Dec 2026 09:00:00 GMT", 0},
		{"99999999999999999999", 0},
		{"86400000", 24 * time.Hour},
	} {
		if got := ParseRetryAfter(test.value, now); got != test.want {
			t.Errorf("ParseRetryAfter(%q) = %v, want %v", test.value, got, test.want)
		}
	}
}

func TestErrorForStatus(t *testing.T) {
	for _, test := range []struct {
		status int
		want   error
	}{
		{401, ErrAuth{}}, {403, ErrAuth{}}, {402, ErrAuth{}},
		{429, ErrRateLimited{}},
		{400, ErrBadRequest{}}, {404, ErrBadRequest{}}, {413, ErrBadRequest{}}, {422, ErrBadRequest{}},
		{408, ErrTimeout{}}, {504, ErrTimeout{}},
		{500, ErrUnavailable{}}, {502, ErrUnavailable{}}, {503, ErrUnavailable{}}, {529, ErrUnavailable{}},
		{302, ErrBadResponse{}}, {200, ErrBadResponse{}}, {600, ErrBadResponse{}},
	} {
		err := ErrorForStatus(test.status, 0, "detail", nil)
		if !errors.Is(err, test.want) {
			t.Errorf("ErrorForStatus(%d) = %T %v, want %T", test.status, err, err, test.want)
		}
	}
	var limited ErrRateLimited
	if err := ErrorForStatus(429, 42*time.Second, "slow down", nil); !errors.As(err, &limited) || limited.RetryAfter != 42*time.Second {
		t.Errorf("rate limit error = %v", err)
	}
}

func TestErrorForStatusDetailIsRedactedAndBounded(t *testing.T) {
	const secret = "my-exact-provider-secret"
	detail := "bad key " + secret + " (Bearer abc.def) sk-proj-abc123 " + strings.Repeat("x", 2000) + "\x1b[31m\nnext"
	err := ErrorForStatus(401, 0, detail, []string{secret})
	text := err.Error()
	for _, forbidden := range []string{secret, "abc.def", "sk-proj-abc123", "\x1b", "\n"} {
		if strings.Contains(text, forbidden) {
			t.Errorf("error text contains %q: %q", forbidden, text)
		}
	}
	if len(text) > 400 {
		t.Errorf("error text is %d bytes, want it bounded", len(text))
	}
	if !strings.Contains(text, "401") {
		t.Errorf("error text omits the status: %q", text)
	}
}

func TestErrorForTransport(t *testing.T) {
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	for name, test := range map[string]struct {
		ctx  context.Context
		err  error
		want error
	}{
		"deadline":       {expired, errors.New("anything with http://host/path?key=SECRET"), ErrTimeout{}},
		"cancel":         {cancelled, errors.New("x"), context.Canceled},
		"net timeout":    {context.Background(), timeoutError{}, ErrTimeout{}},
		"too large":      {context.Background(), ErrResponseTooLarge, ErrBadResponse{}},
		"unexpected eof": {context.Background(), io.ErrUnexpectedEOF, ErrUnavailable{}},
		"refused":        {context.Background(), errors.New("dial tcp 10.1.1.1:443: connect: connection refused"), ErrUnavailable{}},
	} {
		got := ErrorForTransport(test.ctx, test.err)
		if !errors.Is(got, test.want) {
			t.Errorf("%s: ErrorForTransport() = %T %v, want %T", name, got, got, test.want)
		}
		if strings.Contains(got.Error(), "SECRET") || strings.Contains(got.Error(), "10.1.1.1") {
			t.Errorf("%s: the error repeats text from the transport error: %v", name, got)
		}
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestHTTPClientCapsResponseSize(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("a", 5000))
	}))
	defer server.Close()
	client := NewHTTPClient(HTTPClientOptions{MaxResponseBytes: 1000})
	response, err := client.Get(server.URL)
	if err == nil {
		_, err = io.ReadAll(response.Body)
		response.Body.Close()
	}
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Errorf("reading an oversized body gave %v, want ErrResponseTooLarge", err)
	}

	// A body inside the limit reads in full.
	client = NewHTTPClient(HTTPClientOptions{MaxResponseBytes: 5000})
	response, err = client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || len(body) != 5000 {
		t.Errorf("body of %d bytes read with %v", len(body), err)
	}
}

func TestHTTPClientDoesNotFollowRedirects(t *testing.T) {
	var targetHits int
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { targetHits++ }))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirector.Close()
	request, _ := http.NewRequest(http.MethodGet, redirector.URL, nil)
	request.Header.Set("X-Api-Key", "must-not-follow")
	response, err := NewHTTPClient(HTTPClientOptions{MaxResponseBytes: 1 << 20}).Do(request)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusFound || targetHits != 0 {
		t.Errorf("status = %d, redirect target hits = %d: a redirect must not be followed", response.StatusCode, targetHits)
	}
}

func TestHTTPClientIgnoresProxyEnvironment(t *testing.T) {
	// Go skips proxies for loopback hosts, so check the transport itself.
	client := NewHTTPClient(HTTPClientOptions{MaxResponseBytes: 1})
	capped, ok := client.Transport.(*cappedTransport)
	if !ok {
		t.Fatalf("transport is %T", client.Transport)
	}
	if base, ok := capped.base.(*http.Transport); !ok || base.Proxy != nil {
		t.Errorf("base transport %T must not use a proxy from the environment", capped.base)
	}
}
