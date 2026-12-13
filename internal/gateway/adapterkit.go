package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// This file holds what every provider adapter needs and no adapter should write
// twice: reading a credential file, checking a base URL, a hardened HTTP client,
// and one mapping from HTTP status codes to the typed errors.

const (
	// MaxSecretFileBytes bounds a credential file.
	MaxSecretFileBytes = 4096

	// MinProviderCredentialBytes is the shortest provider credential accepted. It
	// is short enough for a local server with a simple key.
	MinProviderCredentialBytes = 8

	// MinExactCheckBytes is the shortest secret that requests and answers are
	// refused for. A shorter credential could appear in ordinary text, so the
	// exact check would block normal evidence. Errors and logs still redact it.
	MinExactCheckBytes = 16

	// maxRequestIDBytes bounds a provider request id.
	maxRequestIDBytes = 256

	maxErrorDetailRunes = 160
	maxRetryAfterWait   = 24 * time.Hour
)

// ErrResponseTooLarge is returned while reading a provider response that is
// larger than the adapter allows.
var ErrResponseTooLarge = errors.New("the provider response exceeds the size limit")

// ReadSecretFile reads one provider credential from a file whose path comes
// from configuration. It never returns the path or the content in an error. The
// file must be a regular file (not a link), on Unix not readable by group or
// others, no larger than MaxSecretFileBytes, and hold MinProviderCredentialBytes
// or more.
func ReadSecretFile(path string) (string, error) {
	return readSecretFile(path, "provider credential", MinProviderCredentialBytes)
}

// readSecretFile is the one reader for secret files. The subject names the
// secret in error messages. It checks the file before it reads it, and checks
// that the file it opened is the file it checked.
func readSecretFile(path, subject string, minBytes int) (string, error) {
	if path == "" {
		return "", fmt.Errorf("A %s file is required.", subject)
	}
	unreadable := fmt.Errorf("The %s file could not be read.", subject)
	info, err := os.Lstat(path)
	if err != nil {
		return "", unreadable
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("The %s file must be a regular file, not a link or a directory.", subject)
	}
	// Windows has no group or world bits to read, so the mode check is for Unix.
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("The %s file must not be readable by group or others. Use mode 0600.", subject)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", unreadable
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return "", unreadable
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxSecretFileBytes+1))
	if err != nil {
		return "", unreadable
	}
	if len(data) > MaxSecretFileBytes {
		return "", fmt.Errorf("The %s file is too large.", subject)
	}
	secret := strings.TrimSpace(string(data))
	if secret == "" || strings.ContainsAny(secret, "\r\n\x00") {
		return "", fmt.Errorf("The %s file must contain one nonempty line.", subject)
	}
	if len(secret) < minBytes {
		return "", fmt.Errorf("The %s must hold at least %d bytes.", subject, minBytes)
	}
	return secret, nil
}

// CleanRequestID makes a provider request id safe to pass on and to log: no
// control characters, no invalid text, at most 256 bytes.
func CleanRequestID(id string) string {
	var out strings.Builder
	for _, r := range id {
		if r == utf8.RuneError || r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			continue
		}
		if out.Len()+utf8.RuneLen(r) > maxRequestIDBytes {
			break
		}
		out.WriteRune(r)
	}
	return out.String()
}

// ValidateBaseURL checks a provider base URL and returns it without a trailing
// slash. It must be https, or http to a loopback address; http to any other
// host needs allowInsecureHTTP, because the credential would cross the network
// in clear text. A URL with user info, a query, or a fragment is refused.
func ValidateBaseURL(raw string, allowInsecureHTTP bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return nil, errors.New("The provider base URL is not a valid URL with a host.")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return nil, errors.New("The provider base URL must not hold user info, a query, or a fragment.")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !allowInsecureHTTP && !isLoopbackHost(u.Hostname()) {
			return nil, errors.New("The provider base URL must use https, unless it points at this machine or insecure http is allowed.")
		}
	default:
		return nil, errors.New("The provider base URL must use http or https.")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// HTTPClientOptions configure NewHTTPClient.
type HTTPClientOptions struct {
	// MaxResponseBytes caps the response body. Zero means 8 MiB.
	MaxResponseBytes int64
	// ResponseHeaderTimeout bounds the wait for response headers. Zero means no
	// limit besides the request context.
	ResponseHeaderTimeout time.Duration
}

// NewHTTPClient returns a client for provider calls. It ignores proxy settings
// in the environment, never follows a redirect (a redirect could carry the
// credential header to another host), and caps the size of every response.
// It sets no overall timeout: the request context carries the deadline.
func NewHTTPClient(options HTTPClientOptions) *http.Client {
	if options.MaxResponseBytes <= 0 {
		options.MaxResponseBytes = 8 << 20
	}
	base := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: options.ResponseHeaderTimeout,
		MaxIdleConns:          4,
		IdleConnTimeout:       60 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{
		Transport: &cappedTransport{base: base, max: options.MaxResponseBytes},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type cappedTransport struct {
	base http.RoundTripper
	max  int64
}

func (t *cappedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if response.ContentLength > t.max {
		response.Body.Close()
		return nil, ErrResponseTooLarge
	}
	response.Body = &cappedBody{body: response.Body, remaining: t.max}
	return response, nil
}

type cappedBody struct {
	body      io.ReadCloser
	remaining int64
}

func (b *cappedBody) Read(p []byte) (int, error) {
	if b.remaining < 0 {
		return 0, ErrResponseTooLarge
	}
	// Read one byte past the limit to tell "exactly at" from "over".
	if int64(len(p)) > b.remaining+1 {
		p = p[:b.remaining+1]
	}
	n, err := b.body.Read(p)
	b.remaining -= int64(n)
	if b.remaining < 0 {
		return n + int(b.remaining), ErrResponseTooLarge
	}
	return n, err
}

func (b *cappedBody) Close() error { return b.body.Close() }

// ParseRetryAfter reads a Retry-After header: whole seconds or an HTTP date.
// It returns zero for a missing, malformed, or past value, and never more than
// 24 hours.
func ParseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseUint(value, 10, 63); err == nil {
		return min(time.Duration(min(seconds, uint64(maxRetryAfterWait/time.Second)))*time.Second, maxRetryAfterWait)
	}
	if date, err := http.ParseTime(value); err == nil {
		return min(max(0, date.Sub(now)), maxRetryAfterWait)
	}
	return 0
}

// ErrorForStatus maps a failed HTTP status to a typed error. The detail is the
// provider's own message: it is stripped of control characters, cut short, and
// redacted with the pattern rules and the exact secrets before it is used.
func ErrorForStatus(status int, retryAfter time.Duration, detail string, secrets []string) error {
	message := fmt.Sprintf("The provider answered with HTTP status %d.", status)
	if detail = CleanDetail(detail, secrets); detail != "" {
		message = fmt.Sprintf("The provider answered with HTTP status %d: %s", status, detail)
	}
	switch {
	case status == http.StatusUnauthorized, status == http.StatusForbidden, status == http.StatusPaymentRequired:
		return ErrAuth{Message: message}
	case status == http.StatusTooManyRequests:
		return ErrRateLimited{Message: message, RetryAfter: max(0, retryAfter)}
	case status == http.StatusRequestTimeout, status == http.StatusGatewayTimeout:
		return ErrTimeout{Message: message}
	case status >= 500 && status <= 599:
		return ErrUnavailable{Message: message}
	case status >= 400 && status <= 499:
		return ErrBadRequest{Message: message}
	}
	return ErrBadResponse{Message: message}
}

// CleanDetail makes a provider message safe to place in an error: patterns and
// exact secrets are redacted first, then controls and Unicode format characters
// become spaces and the length is bounded. The zero-width non-joiner and joiner
// stay because they shape letters and join emoji in diagnostic prose.
func CleanDetail(detail string, secrets []string) string {
	detail = Redact(detail, secrets...)
	var out strings.Builder
	runes := 0
	for _, r := range detail {
		if r == utf8.RuneError || unicode.IsControl(r) ||
			(unicode.Is(unicode.Cf, r) && r != '\u200c' && r != '\u200d') {
			r = ' '
		}
		if runes == maxErrorDetailRunes {
			out.WriteString("...")
			break
		}
		out.WriteRune(r)
		runes++
	}
	return strings.Join(strings.Fields(out.String()), " ")
}

// ErrorForTransport maps a failure to reach the provider or to read its answer
// to a typed error. It never repeats the text of err, which may hold a URL.
func ErrorForTransport(ctx context.Context, err error) error {
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return context.Canceled
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return ErrTimeout{Message: "The provider did not answer before the deadline."}
	case errors.Is(err, ErrResponseTooLarge):
		return ErrBadResponse{Message: "The provider response was larger than the gateway allows."}
	}
	var network net.Error
	if errors.As(err, &network) && network.Timeout() {
		return ErrTimeout{Message: "The provider did not answer in time."}
	}
	return ErrUnavailable{Message: "The provider could not be reached or the connection broke."}
}
