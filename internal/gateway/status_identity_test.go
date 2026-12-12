package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// identified is a provider that knows its model, as the adapters do.
type identified struct {
	testProvider
	identity ProviderIdentity
	secrets  []string
}

func (p *identified) Identity() (ProviderIdentity, bool) { return p.identity, true }
func (p *identified) Secrets() []string                  { return p.secrets }

func statusBody(t *testing.T, server *Server) (int, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, makeRequest(http.MethodGet, "/v1/status", "", "", testGatewayKey))
	return recorder.Code, strings.TrimSpace(recorder.Body.String())
}

func TestStatusReportsFamilyAndModelOfTheProviderAndNothingElse(t *testing.T) {
	secret := "sk-test-credential-0123456789-abcdef"
	identity := NewProviderIdentity("family_x", "https://models.example/v1/private/path?token=abc", "model-y", "k=v")
	provider := &identified{testProvider: *successfulTestProvider(), identity: identity, secrets: []string{secret}}
	server := makeTestServer(t, NewRegistry(provider), ServerOptions{})
	code, body := statusBody(t, server)
	if code != http.StatusOK {
		t.Fatalf("status = %d %s", code, body)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got["configured"] != true || got["family"] != "family_x" || got["model"] != "model-y" || len(got) != 3 {
		t.Errorf("status = %s, want configured, family and model only", body)
	}
	for _, leak := range []string{secret, "models.example", "private", "token", identity.Fingerprint, "base_url", "fingerprint"} {
		if strings.Contains(body, leak) {
			t.Errorf("the status body leaks %q: %s", leak, body)
		}
	}
}

func TestStatusReportsTheModelOfAWrappedProviderAndOfTheCurrentOne(t *testing.T) {
	registry := NewRegistry(&identified{testProvider: *successfulTestProvider(), identity: NewProviderIdentity("a", "", "one")})
	server := makeTestServer(t, registry, ServerOptions{})
	if _, body := statusBody(t, server); body != `{"configured":true,"family":"a","model":"one"}` {
		t.Errorf("first status = %s", body)
	}
	// A provider swapped in at run time is reported at the next request.
	registry.Set(RetryProvider(&identified{testProvider: *successfulTestProvider(), identity: NewProviderIdentity("b", "", "two")}, RetryOptions{}))
	if _, body := statusBody(t, server); body != `{"configured":true,"family":"b","model":"two"}` {
		t.Errorf("second status = %s", body)
	}
	registry.Set(nil)
	if _, body := statusBody(t, server); body != `{"configured":false}` {
		t.Errorf("no provider = %s", body)
	}
}

func TestStatusOfAProviderWithoutAnIdentityHasNoFamilyOrModel(t *testing.T) {
	server := makeTestServer(t, NewRegistry(successfulTestProvider()), ServerOptions{})
	if _, body := statusBody(t, server); body != `{"configured":true}` {
		t.Errorf("status = %s", body)
	}
}
