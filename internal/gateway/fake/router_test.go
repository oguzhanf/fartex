package fake

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/oguzhanf/fartex/internal/gateway"
)

func firstUser(text string) gateway.TurnRequest {
	return gateway.TurnRequest{Messages: []gateway.Message{{Role: gateway.RoleUser, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: text}}}}}
}

func toolUse(id, name string) gateway.Block {
	return gateway.Block{Kind: gateway.BlockToolUse, ID: id, Name: name, Arguments: []byte(`{}`)}
}

const twoTurns = `[
 {"result": {"blocks": [{"kind":"tool_use","id":"a1","name":"list_findings","arguments":{}}], "stop_reason":"tool_use", "usage":{"input_tokens":10,"output_tokens":2}}},
 {"result": {"blocks": [{"kind":"text","text":"done"}], "stop_reason":"end", "usage":{"input_tokens":20,"output_tokens":3}}}
]`

func routerWith(t *testing.T, scripts map[string]string) *Router {
	t.Helper()
	r := NewRouter()
	for name, body := range scripts {
		if err := r.AddScript(name, strings.NewReader(body)); err != nil {
			t.Fatalf("script %s: %v", name, err)
		}
	}
	return r
}

func TestEachRunHasItsOwnCursor(t *testing.T) {
	r := routerWith(t, map[string]string{"normal": twoTurns, "refuse": `[{"error":"refused"}]`})
	r.Assign("run-A", "normal")
	r.Assign("run-B", "normal")
	r.Assign("run-C", "refuse")
	ctx := context.Background()

	// Two runs of the same script, interleaved: each sees the script from its start.
	for i, want := range []gateway.StopReason{gateway.StopToolUse, gateway.StopToolUse, gateway.StopEnd, gateway.StopEnd} {
		key := []string{"run-A", "run-B", "run-A", "run-B"}[i]
		got, err := r.GenerateTurn(ctx, firstUser("Investigate. "+key))
		if err != nil || got.StopReason != want {
			t.Fatalf("call %d (%s) = %q, %v, want %q", i+1, key, got.StopReason, err, want)
		}
	}
	// A run of another script is not affected.
	if _, err := r.GenerateTurn(ctx, firstUser("Investigate. run-C")); !errors.Is(err, gateway.ErrRefused{}) {
		t.Errorf("run C: %v, want a refusal", err)
	}
	if n := len(r.Requests()); n != 5 {
		t.Errorf("recorded requests = %d, want 5", n)
	}
}

func TestARunWithoutAScriptGetsTheDefaultOrAPlainError(t *testing.T) {
	r := routerWith(t, map[string]string{"normal": twoTurns})
	ctx := context.Background()
	_, err := r.GenerateTurn(ctx, firstUser("unknown run"))
	if !errors.Is(err, gateway.ErrBadRequest{}) {
		t.Fatalf("no script and no default: %v, want a bad request", err)
	}
	r.SetDefault("normal")
	if got, err := r.GenerateTurn(ctx, firstUser("unknown run")); err != nil || got.StopReason != gateway.StopToolUse {
		t.Fatalf("default script = %q, %v", got.StopReason, err)
	}
	if _, err := r.GenerateTurn(ctx, gateway.TurnRequest{}); !errors.Is(err, gateway.ErrBadRequest{}) {
		t.Errorf("a request with no user message: %v", err)
	}
}

func TestUniqueCallIDsAreOptIn(t *testing.T) {
	loop := `[{"repeat": true, "result": {"blocks": [{"kind":"tool_use","id":"call-loop","name":"list_findings","arguments":{}}], "stop_reason":"tool_use", "usage":{"input_tokens":1,"output_tokens":1}}}]`
	ids := func(r *Router, text string) []string {
		var out []string
		for i := 0; i < 3; i++ {
			got, err := r.GenerateTurn(context.Background(), firstUser(text))
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, got.Blocks[0].ID)
		}
		return out
	}
	plain := routerWith(t, map[string]string{"loop": loop})
	plain.SetDefault("loop")
	if got := ids(plain, "x"); got[0] != got[1] || got[1] != got[2] {
		t.Errorf("without the option the ids differ: %v", got)
	}
	unique := routerWith(t, map[string]string{"loop": loop})
	unique.SetDefault("loop")
	unique.UniqueCallIDs = true
	got := ids(unique, "x")
	if got[0] == got[1] || got[1] == got[2] || got[0] == got[2] || !strings.HasPrefix(got[0], "call-loop") {
		t.Errorf("with the option the ids repeat: %v", got)
	}
}

func TestEchoUsesTheSecretTheTestSets(t *testing.T) {
	r := routerWith(t, map[string]string{"echo": `[{"echo": "The key is {{secret}} and again {{secret}}."}]`})
	r.SetDefault("echo")
	r.SetSecret("fxag-test-secret-1234")
	got, err := r.GenerateTurn(context.Background(), firstUser("x"))
	if err != nil || got.Blocks[0].Text != "The key is fxag-test-secret-1234 and again fxag-test-secret-1234." {
		t.Fatalf("echo = %+v, %v", got, err)
	}
	if s := r.Secrets(); len(s) != 1 || s[0] != "fxag-test-secret-1234" {
		t.Errorf("Secrets = %v", s)
	}
}

func TestAGoScriptSeesTheCallNumberAndTheRequest(t *testing.T) {
	r := NewRouter()
	r.Assign("run-G", "go")
	var seen []int
	r.AddFunc("go", func(call int, req gateway.TurnRequest) (gateway.TurnResult, error) {
		seen = append(seen, call)
		if call == 2 {
			return gateway.TurnResult{}, gateway.ErrUnavailable{}
		}
		return gateway.TurnResult{Blocks: []gateway.Block{toolUse("g", "case_summary")}, StopReason: gateway.StopToolUse}, nil
	})
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		_, err := r.GenerateTurn(ctx, firstUser("run-G"))
		if (i == 2) != errors.Is(err, gateway.ErrUnavailable{}) {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
	if len(seen) != 3 || seen[0] != 0 || seen[2] != 2 {
		t.Errorf("call numbers = %v", seen)
	}
}

func TestRouterIsSafeForConcurrentRuns(t *testing.T) {
	r := routerWith(t, map[string]string{"normal": twoTurns})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		key := "run-" + string(rune('a'+i))
		r.Assign(key, "normal")
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, want := range []gateway.StopReason{gateway.StopToolUse, gateway.StopEnd} {
				if got, err := r.GenerateTurn(context.Background(), firstUser(key)); err != nil || got.StopReason != want {
					t.Errorf("%s: %q %v, want %q", key, got.StopReason, err, want)
				}
			}
		}()
	}
	wg.Wait()
}

func TestRouterWorksThroughTheGatewayServer(t *testing.T) {
	// The router is a gateway.Provider and a gateway.SecretHolder.
	var _ gateway.Provider = NewRouter()
	var _ gateway.SecretHolder = NewRouter()
}
