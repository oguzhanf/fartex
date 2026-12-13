package fake

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/gateway"
)

const identityTestKey = "gateway-fixture-secret-0123456789-xy"

func serveTurn(t *testing.T, provider gateway.Provider) gateway.TurnResult {
	t.Helper()
	keyFile := filepath.Join(t.TempDir(), "gateway.key")
	if err := os.WriteFile(keyFile, []byte(identityTestKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	server, err := gateway.NewServer(gateway.NewRegistry(provider), keyFile, gateway.ServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/turn",
		strings.NewReader(`{"messages":[{"role":"user","blocks":[{"kind":"text","text":"Hello."}]}],"max_output_tokens":256}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(gateway.GatewayKeyHeader, identityTestKey)
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("turn = %d %s", recorder.Code, recorder.Body)
	}
	var result gateway.TurnResult
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

// The fakes name their model in every turn result once they have an identity, and
// name none before that.
func TestATurnOfAFakeNamesItsModelOnlyWhenItHasAnIdentity(t *testing.T) {
	provider, err := New(strings.NewReader(`[{"result":{"blocks":[{"kind":"text","text":"x"}],"stop_reason":"end"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	if got := serveTurn(t, provider); got.ModelFamily != "" || got.ModelID != "" {
		t.Errorf("a fake with no identity names %q %q", got.ModelFamily, got.ModelID)
	}
	router := NewRouter()
	router.AddFunc("plain", func(int, gateway.TurnRequest) (gateway.TurnResult, error) {
		return gateway.TurnResult{StopReason: gateway.StopEnd}, nil
	})
	router.SetDefault("plain")
	if got := serveTurn(t, router); got.ModelFamily != "" || got.ModelID != "" {
		t.Errorf("a router with no identity names %q %q", got.ModelFamily, got.ModelID)
	}

	provider2, err := New(strings.NewReader(`[{"result":{"blocks":[{"kind":"text","text":"x"}],"stop_reason":"end"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	provider2.SetIdentity("family_x", "fake-model-1")
	if got := serveTurn(t, provider2); got.ModelFamily != "family_x" || got.ModelID != "fake-model-1" {
		t.Errorf("a fake with an identity names %q %q", got.ModelFamily, got.ModelID)
	}
	router.SetIdentity("family_y", "fake-model-2")
	if got := serveTurn(t, router); got.ModelFamily != "family_y" || got.ModelID != "fake-model-2" {
		t.Errorf("a router with an identity names %q %q", got.ModelFamily, got.ModelID)
	}
}
