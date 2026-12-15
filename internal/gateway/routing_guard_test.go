package gateway

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestM5RouteBodyShape(t *testing.T) {
	req, err := ProjectedTurn("run", ContextPage{Revision: 1, Role: AgentRoleLead, Read: "case_summary", Coverage: "complete"})
	if err != nil {
		t.Fatal(err)
	}
	req.OutputSchema = json.RawMessage(routeSchema)
	req.Tools = nil
	route := Route{ID: "fixture", Model: "fixture"}
	body := func() []byte {
		data, err := json.Marshal(map[string]any{
			"model": route.Model, "stream": false, "store": false, "max_tokens": req.MaxOutputTokens,
			"messages": []map[string]string{
				{"role": "system", "content": req.System},
				{"role": "user", "content": req.Messages[0].Blocks[0].Text},
			},
			"response_format": map[string]any{"type": "json_schema", "json_schema": map[string]any{
				"name": "result", "strict": true, "schema": req.OutputSchema,
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	raw := body()
	if !approvedBody(raw, req, route, nil) {
		t.Fatal("positive control failed")
	}
	for _, injected := range []string{`"extra":true,`, `"store":false,`, `"provider_state":"opaque",`} {
		if approvedBody(append([]byte("{"+injected), raw[1:]...), req, route, nil) {
			t.Fatal("accepted unexpected or duplicate field")
		}
	}
	// Even a matching serializer cannot send a known or patterned value.
	req.System = "fixture-secret"
	escaped := strings.Replace(string(body()), "fixture-secret", `fixture\u002dsecret`, 1)
	if approvedBody([]byte(escaped), req, route, []string{"fixture-secret"}) {
		t.Fatal("accepted escaped credential")
	}
	req.System = "Bearer synthetic_marker"
	if approvedBody(body(), req, route, nil) {
		t.Fatal("accepted credential pattern")
	}
}
