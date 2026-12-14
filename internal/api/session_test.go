package api

import (
	"bytes"
	"log"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
)

const wantLinkInvalidMessage = "This sign-in link is invalid, expired, or already used. Ask the kit owner to run fartex operator link <operator-id> for your operator. The original kit operator can also use fartex login-link."

func TestLoginSetsExactCookie(t *testing.T) {
	f := newAuthFixture(t)
	link, _ := f.service.NewLoginLink(t.Context())
	response := f.do("POST", "/api/v1/session/login", `{"token":"`+link+`"}`, nil, true)
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("login = %d %q, want 204 with no body", response.Code, response.Body)
	}
	values := response.Header().Values("Set-Cookie")
	if len(values) != 1 {
		t.Fatalf("Set-Cookie headers = %q, want one", values)
	}
	cookies := response.Result().Cookies()
	cookie := cookies[0]
	if cookie.Name != "fartex_session" || !auth.ValidToken(cookie.Value) {
		t.Fatalf("cookie = %q", values[0])
	}
	want := "fartex_session=" + cookie.Value + "; Path=/; Max-Age=43200; HttpOnly; SameSite=Strict"
	if values[0] != want {
		t.Fatalf("Set-Cookie = %q\nwant        %q", values[0], want)
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" || cookie.MaxAge != 43200 {
		t.Errorf("cookie attributes wrong: %+v", cookie)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func TestLoginLinkUsedTwiceOrBadIsRefusedWithMessage(t *testing.T) {
	f := newAuthFixture(t)
	link, _ := f.service.NewLoginLink(t.Context())
	body := `{"token":"` + link + `"}`
	if response := f.do("POST", "/api/v1/session/login", body, nil, true); response.Code != http.StatusNoContent {
		t.Fatalf("first login = %d", response.Code)
	}
	for name, payload := range map[string]string{
		"used twice": body,
		"unknown":    `{"token":"` + strings.Repeat("A", 43) + `"}`,
		"empty":      `{"token":""}`,
		"missing":    `{}`,
	} {
		response := f.do("POST", "/api/v1/session/login", payload, nil, true)
		if response.Code != http.StatusUnauthorized {
			t.Errorf("%s: login = %d, want 401", name, response.Code)
			continue
		}
		got := decodeJSON(t, response)
		if got["error"] != "link_invalid" || got["message"] != wantLinkInvalidMessage || len(got) != 2 {
			t.Errorf("%s: body = %v", name, got)
		}
		if len(response.Result().Cookies()) != 0 {
			t.Errorf("%s: a refused login must not set a cookie", name)
		}
	}
}

func TestLoginExpiredLinkIsRefused(t *testing.T) {
	f := newAuthFixture(t)
	link, _ := f.service.NewLoginLink(t.Context())
	f.clock.now = f.clock.now.Add(auth.LinkTTL)
	response := f.do("POST", "/api/v1/session/login", `{"token":"`+link+`"}`, nil, true)
	if response.Code != http.StatusUnauthorized || decodeJSON(t, response)["message"] != wantLinkInvalidMessage {
		t.Fatalf("expired link = %d %s", response.Code, response.Body)
	}
}

func TestLoginRejectsBadRequests(t *testing.T) {
	f := newAuthFixture(t)
	for name, body := range map[string]string{
		"not json":   `token=abc`,
		"wrong type": `{"token":5}`,
		"too large":  `{"token":"` + strings.Repeat("A", 100000) + `"}`,
	} {
		response := f.do("POST", "/api/v1/session/login", body, nil, true)
		if response.Code != http.StatusBadRequest || decodeJSON(t, response)["error"] != "bad_request" {
			t.Errorf("%s: login = %d %s, want 400 bad_request", name, response.Code, response.Body)
		}
	}
}

func TestGetSessionAndLogout(t *testing.T) {
	f := newAuthFixture(t)
	cookie := f.signIn(t)

	response := f.do("GET", "/api/v1/session", "", cookie, false)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /session = %d", response.Code)
	}
	body := decodeJSON(t, response)
	operator, _ := body["operator"].(map[string]any)
	if operator["name"] != "operator" || operator["id"] == "" || operator["id"] == nil {
		t.Errorf("operator = %v", operator)
	}
	want := f.clock.now.Add(auth.SessionTTL).UTC().Format(time.RFC3339)
	if body["expires_at"] != want {
		t.Errorf("expires_at = %v, want %s", body["expires_at"], want)
	}

	response = f.do("POST", "/api/v1/session/logout", "", cookie, true)
	if response.Code != http.StatusNoContent {
		t.Fatalf("logout = %d", response.Code)
	}
	cleared := response.Result().Cookies()
	if len(cleared) != 1 || cleared[0].Name != auth.CookieName || cleared[0].Value != "" || cleared[0].MaxAge >= 0 ||
		!cleared[0].HttpOnly || cleared[0].SameSite != http.SameSiteStrictMode || cleared[0].Path != "/" {
		t.Errorf("logout must clear the cookie with the same attributes: %v", response.Header().Values("Set-Cookie"))
	}
}

func TestLoginDoesNotLogTokens(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)

	f := newAuthFixture(t)
	link, _ := f.service.NewLoginLink(t.Context())
	good := f.do("POST", "/api/v1/session/login", `{"token":"`+link+`"}`, nil, true)
	bad := f.do("POST", "/api/v1/session/login", `{"token":"`+link+`"}`, nil, true) // used twice
	f.do("GET", "/api/v1/session", "", good.Result().Cookies()[0], false)
	f.do("POST", "/api/v1/session/logout", "", good.Result().Cookies()[0], true)
	if bad.Code != http.StatusUnauthorized {
		t.Fatal("second login must fail")
	}
	secrets := []string{link, good.Result().Cookies()[0].Value, string(auth.HashToken(link))}
	for _, secret := range secrets {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("a token or hash appeared in the logs: %s", logs.String())
		}
	}
}
