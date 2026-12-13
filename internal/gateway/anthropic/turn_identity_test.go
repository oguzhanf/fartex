package anthropic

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

// A turn that goes through the gateway server names the model of this adapter, so a
// caller can see a change of model between two turns.
func TestATurnThroughTheGatewayNamesTheModelOfTheAnthropicAdapter(t *testing.T) {
	upstream := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, textStream("msg_1", "Done.")...) })
	provider := newProvider(t, upstream.URL)
	identity, ok := gateway.IdentityOf(provider)
	if !ok || identity.Family != Family || identity.Model == "" {
		t.Fatalf("identity = %+v %v", identity, ok)
	}
	keyFile := filepath.Join(t.TempDir(), "gateway.key")
	if err := os.WriteFile(keyFile, []byte("gateway-fixture-secret-0123456789-xy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	server, err := gateway.NewServer(gateway.NewRegistry(provider), keyFile, gateway.ServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/turn",
		strings.NewReader(`{"messages":[{"role":"user","blocks":[{"kind":"text","text":"Hello."}]}],"max_output_tokens":256}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(gateway.GatewayKeyHeader, "gateway-fixture-secret-0123456789-xy")
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("turn = %d %s", recorder.Code, recorder.Body)
	}
	var result gateway.TurnResult
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.ModelFamily != identity.Family || result.ModelID != identity.Model {
		t.Errorf("the turn names %q %q, want %q %q: %s", result.ModelFamily, result.ModelID, identity.Family, identity.Model, recorder.Body)
	}
	if strings.Contains(recorder.Body.String(), identity.Fingerprint) || strings.Contains(recorder.Body.String(), upstream.URL) {
		t.Errorf("the turn result leaks the fingerprint or the address: %s", recorder.Body)
	}
}
