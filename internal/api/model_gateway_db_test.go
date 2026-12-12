package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
)

func gatewayOf(t *testing.T, f *dbFixture) map[string]any {
	t.Helper()
	response := f.do(http.MethodGet, "/api/v1/model", nil, "")
	if response.Code != http.StatusOK {
		t.Fatalf("model status = %d %s", response.Code, response.Body)
	}
	body := decodeJSON(t, response)
	if len(body) != 11 {
		t.Fatalf("model fields = %d, want 11 (10 as before and gateway): %v", len(body), body)
	}
	gateway, ok := body["gateway"].(map[string]any)
	if !ok || len(gateway) != 2 {
		t.Fatalf("gateway = %v", body["gateway"])
	}
	return gateway
}

func TestModelRouteReportsTheGatewayHeartbeatFromTheLedger(t *testing.T) {
	f := newDBFixture(t)
	f.server.backend.ModelStatusDir = t.TempDir()

	// No heartbeat: unknown, never reachable.
	if g := gatewayOf(t, f); g["state"] != "unknown" || g["checked_at"] != nil {
		t.Fatalf("no heartbeat = %v", g)
	}
	beat := func(state string, ageSeconds int) {
		t.Helper()
		if _, err := f.db.Exec(t.Context(), `INSERT INTO service_health (service, state, checked_at, detail) VALUES ('gateway', $1, now() - $2 * interval '1 second', '')
			ON CONFLICT (service) DO UPDATE SET state = EXCLUDED.state, checked_at = EXCLUDED.checked_at`, state, ageSeconds); err != nil {
			t.Fatal(err)
		}
	}
	beat("reachable", 1)
	g := gatewayOf(t, f)
	checked, err := time.Parse(time.RFC3339, g["checked_at"].(string))
	if g["state"] != "reachable" || err != nil || time.Since(checked) > time.Minute {
		t.Fatalf("fresh reachable = %v (%v)", g, err)
	}
	beat("unreachable", 2)
	if g := gatewayOf(t, f); g["state"] != "unreachable" || g["checked_at"] == nil {
		t.Fatalf("fresh unreachable = %v", g)
	}
	// A heartbeat older than three intervals is not believed, whatever it says.
	maxAge := int(ledger.GatewayHealthMaxAge / time.Second)
	for _, state := range []string{"reachable", "unreachable"} {
		beat(state, maxAge+5)
		if g := gatewayOf(t, f); g["state"] != "unknown" {
			t.Errorf("a stale %s heartbeat = %v, want unknown", state, g)
		}
	}
	beat("reachable", maxAge-5)
	if g := gatewayOf(t, f); g["state"] != "reachable" {
		t.Errorf("a heartbeat just inside three intervals = %v", g)
	}
	// The no-model answer keeps its 200 and its fields; the gateway is reported either way.
	response := f.do(http.MethodGet, "/api/v1/model", nil, "")
	if body := decodeJSON(t, response); body["configured"] != false || body["label"] != "not configured" {
		t.Errorf("no model = %v", body)
	}

	// If the ledger read fails, the state is unknown and the route still answers 200.
	if _, err := f.db.Exec(t.Context(), `ALTER TABLE service_health RENAME TO service_health_gone`); err != nil {
		t.Fatal(err)
	}
	if g := gatewayOf(t, f); g["state"] != "unknown" || g["checked_at"] != nil {
		t.Errorf("a failed read = %v", g)
	}
}
