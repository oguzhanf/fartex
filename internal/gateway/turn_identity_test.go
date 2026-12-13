package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// turnModel posts a turn and returns the model fields of the answer and the whole body.
func turnModel(t *testing.T, server *Server) (family, model, body string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, makeRequest(http.MethodPost, "/v1/turn", validTurnJSON, "application/json", testGatewayKey))
	if recorder.Code != http.StatusOK {
		t.Fatalf("turn = %d %s", recorder.Code, recorder.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	family, _ = got["model_family"].(string)
	model, _ = got["model_id"].(string)
	return family, model, strings.TrimSpace(recorder.Body.String())
}

// Every turn result says which model answered it, taken from the provider that served that
// turn. A provider that is swapped in between two turns shows in the second answer.
func TestEveryTurnResultNamesTheModelThatAnsweredIt(t *testing.T) {
	registry := NewRegistry(&identified{testProvider: *successfulTestProvider(), identity: NewProviderIdentity("a", "https://one.example/v1", "one")})
	server := makeTestServer(t, registry, ServerOptions{})
	if f, m, body := turnModel(t, server); f != "a" || m != "one" {
		t.Fatalf("first turn names %q %q: %s", f, m, body)
	}
	registry.Set(RetryProvider(&identified{testProvider: *successfulTestProvider(), identity: NewProviderIdentity("b", "https://two.example/v1", "two")}, RetryOptions{}))
	f, m, body := turnModel(t, server)
	if f != "b" || m != "two" {
		t.Fatalf("second turn names %q %q: %s", f, m, body)
	}
	// Same rule as the status route: no address, no fingerprint.
	for _, leak := range []string{"two.example", "fingerprint", "base_url", NewProviderIdentity("b", "https://two.example/v1", "two").Fingerprint} {
		if strings.Contains(body, leak) {
			t.Errorf("the turn result leaks %q: %s", leak, body)
		}
	}
}

// The server writes the fields. A provider cannot name another model than its own.
func TestTheServerReplacesAModelNameThatTheProviderPutInTheResult(t *testing.T) {
	provider := &identified{identity: NewProviderIdentity("real", "", "real-model")}
	provider.generate = func(_ context.Context, _ TurnRequest) (TurnResult, error) {
		return TurnResult{StopReason: StopEnd, ModelFamily: "forged", ModelID: "forged-model"}, nil
	}
	server := makeTestServer(t, NewRegistry(provider), ServerOptions{})
	if f, m, body := turnModel(t, server); f != "real" || m != "real-model" {
		t.Errorf("the turn names %q %q: %s", f, m, body)
	}
}

func TestATurnOfAProviderWithoutAnIdentityNamesNoModel(t *testing.T) {
	forging := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
		return TurnResult{StopReason: StopEnd, ModelFamily: "forged", ModelID: "forged-model"}, nil
	}}
	server := makeTestServer(t, NewRegistry(forging), ServerOptions{})
	if f, m, body := turnModel(t, server); f != "" || m != "" || strings.Contains(body, "model_") {
		t.Errorf("a provider with no identity names %q %q: %s", f, m, body)
	}
}

// A model name that is not plain text is left out, as the status route leaves it out.
func TestATurnLeavesOutAModelNameThatIsNotPlainText(t *testing.T) {
	provider := &identified{testProvider: *successfulTestProvider(), identity: NewProviderIdentity("fam", "", "bad model\nname")}
	server := makeTestServer(t, NewRegistry(provider), ServerOptions{})
	if f, m, body := turnModel(t, server); f != "" || m != "" {
		t.Errorf("the turn names %q %q: %s", f, m, body)
	}
}

func TestTheGatewaySendsTheModelFingerprintOnAuthenticatedReplies(t *testing.T) {
	const fingerprintHeader = "X-Fartex-Model-Fingerprint"
	identity := NewProviderIdentity("same-family", "https://first.example/v1", "same-model")
	provider := &identified{identity: identity}
	registry := NewRegistry(provider)
	provider.generate = func(_ context.Context, _ TurnRequest) (TurnResult, error) {
		// A replacement that arrives while this turn is in flight must not rename it.
		registry.Set(&identified{testProvider: *successfulTestProvider(), identity: NewProviderIdentity("same-family", "https://second.example/v1", "same-model")})
		return TurnResult{}, ErrBadRequest{}
	}
	server := makeTestServer(t, registry, ServerOptions{})
	for _, request := range []*http.Request{
		makeRequest(http.MethodGet, "/v1/status", "", "", testGatewayKey),
		makeRequest(http.MethodPost, "/v1/turn", validTurnJSON, "application/json", testGatewayKey),
	} {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Header().Get(fingerprintHeader) != identity.Fingerprint {
			t.Errorf("%s did not identify the provider selected for the request", request.URL.Path)
		}
		if strings.Contains(response.Body.String(), identity.Fingerprint) || strings.Contains(response.Body.String(), "first.example") {
			t.Errorf("%s put internal identity metadata in the JSON body", request.URL.Path)
		}
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, makeRequest(http.MethodGet, "/v1/status", "", "", ""))
	if response.Code != http.StatusUnauthorized || response.Header().Get(fingerprintHeader) != "" {
		t.Error("unauthenticated requests must not receive model identity metadata")
	}
}
