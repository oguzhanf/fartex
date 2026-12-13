package launcher

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const defaultReleaseBase = "https://github.com/oguzhanf/fartex/releases"

var updateClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// validReleaseBase accepts HTTPS, and plain HTTP only for a loopback address.
func validReleaseBase(base string) bool {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || hasControl(u.Host) {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	host := u.Hostname()
	return u.Scheme == "http" && (host == "localhost" || net.ParseIP(host).IsLoopback())
}

// reportUpdate asks the release host for the newest version. It runs only when
// the person asks (doctor --check-update, update --check), so no network call
// happens without a request.
func (l *Launcher) reportUpdate(ctx context.Context) {
	base := strings.TrimRight(l.getenv("FARTEX_RELEASE_BASE"), "/")
	if base == "" {
		base = defaultReleaseBase
	}
	if !validReleaseBase(base) {
		fmt.Fprintln(l.out, "The release address in FARTEX_RELEASE_BASE is not allowed. It must be HTTPS.")
		return
	}
	fmt.Fprintf(l.out, "Checking %s for a newer version (this is the only network call of this command).\n", hostOf(base))
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, base+"/latest", nil)
	if err != nil {
		fmt.Fprintln(l.out, "The release address is not valid.")
		return
	}
	resp, err := updateClient.Do(req)
	if err != nil {
		fmt.Fprintln(l.out, "The release host could not be reached, so Fartex cannot say whether a newer version exists.")
		return
	}
	resp.Body.Close()
	location := resp.Header.Get("Location")
	i := strings.LastIndex(location, "/tag/")
	if resp.StatusCode < 300 || resp.StatusCode > 399 || i < 0 {
		fmt.Fprintln(l.out, "No release is published yet, or the release host did not answer as expected.")
		return
	}
	latest := strings.TrimPrefix(location[i+len("/tag/"):], "v")
	if len(latest) > 128 || !releaseVersionPattern.MatchString(latest) {
		fmt.Fprintln(l.out, "The release host returned an invalid version.")
		return
	}
	switch c := compareVersions(latest, l.info.Version); {
	case l.info.Version == "dev":
		fmt.Fprintf(l.out, "The newest release is %s. This is a development build.\n", latest)
	case c > 0:
		fmt.Fprintf(l.out, "A newer version is available: %s (this is %s). To update, run the bootstrap again to get the new launcher, then run fartex update.\n", latest, l.info.Version)
	default:
		fmt.Fprintf(l.out, "Fartex %s is the newest version.\n", l.info.Version)
	}
}

var releaseVersionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

func hostOf(base string) string {
	if u, err := url.Parse(base); err == nil {
		return cleanLine(u.Host, 255)
	}
	return "the release host"
}
