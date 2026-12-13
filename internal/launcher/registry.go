package launcher

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// probeRegistryHost asks a registry for its /v2/ endpoint and returns whether
// it answered and what time its Date header gave. It sends no credential and no
// data about the machine. base is a scheme and host, for example https://ghcr.io.
func probeRegistryHost(ctx context.Context, base string) (bool, time.Time) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, strings.TrimRight(base, "/")+"/v2/", nil)
	if err != nil {
		return false, time.Time{}
	}
	resp, err := registryClient.Do(req)
	if err != nil {
		return false, time.Time{}
	}
	defer resp.Body.Close()
	date, _ := http.ParseTime(resp.Header.Get("Date"))
	// Registries answer a HEAD of /v2/ with 200, 401 or 405 (ghcr.io). Any answer below 500 shows that the host is reachable.
	return resp.StatusCode < 500 || resp.StatusCode == http.StatusTooManyRequests, date
}

// registryBase returns the scheme and host to probe for a registry path such as
// ghcr.io/oguzhanf or 127.0.0.1:5000/fartex. A loopback registry is probed over
// plain HTTP, as engines treat it.
func registryBase(path string) string {
	host, _, _ := strings.Cut(path, "/")
	name, _, err := net.SplitHostPort(host)
	if err != nil {
		name = host
	}
	if name == "localhost" || net.ParseIP(name).IsLoopback() {
		return "http://" + host
	}
	return "https://" + host
}

// proxyHost returns the host of the configured HTTPS proxy, never the user name
// or password, and whether a proxy is set.
func proxyHost(value string) (string, bool) {
	if strings.TrimSpace(value) == "" {
		return "", false
	}
	if !strings.Contains(value, "://") {
		value = "http://" + value
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" {
		return "", true
	}
	return parsed.Host, true
}
