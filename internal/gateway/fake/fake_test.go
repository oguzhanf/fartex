package fake

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

func loadFixture(t *testing.T, name string) *Provider {
	t.Helper()
	provider, err := Load(filepath.Join("testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func TestResultScripts(t *testing.T) {
	type outcome struct {
		reason gateway.StopReason
		tools  []string
		args   string
		text   string
	}
	for _, test := range []struct {
		name  string
		turns []outcome
	}{
		{"normal", []outcome{
			{reason: gateway.StopToolUse, tools: []string{"list_findings"}, args: `{}`},
			{reason: gateway.StopToolUse, tools: []string{"read_evidence", "read_occurrence"}, args: `{"id": "evidence-1"}`},
			{reason: gateway.StopEnd, text: "[evidence-1, occurrence-1]"},
		}},
		{"invalid_tool_arguments", []outcome{
			{reason: gateway.StopToolUse, tools: []string{"read_evidence"}, args: `{"id": 42}`},
		}},
		{"invented_ids", []outcome{
			{reason: gateway.StopToolUse, tools: []string{"read_evidence"}, args: `{"id": "evidence-invented"}`},
			{reason: gateway.StopEnd, text: "[evidence-invented]"},
		}},
		{"echo_secret", []outcome{
			{reason: gateway.StopEnd, text: "gateway-fixture-secret-0123456789-xy and sk-exampleCredential12345"},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			provider := loadFixture(t, test.name)
			if err := provider.Probe(ctx); err != nil {
				t.Fatal(err)
			}
			for i, want := range test.turns {
				result, err := provider.GenerateTurn(ctx, gateway.TurnRequest{})
				if err != nil || result.StopReason != want.reason {
					t.Fatalf("turn %d returned %q, %v, want %q", i+1, result.StopReason, err, want.reason)
				}
				var tools []string
				var text string
				var firstArgs json.RawMessage
				for _, block := range result.Blocks {
					switch block.Kind {
					case gateway.BlockToolUse:
						tools = append(tools, block.Name)
						if firstArgs == nil {
							firstArgs = block.Arguments
						}
					case gateway.BlockText:
						text += block.Text
					}
				}
				if !slices.Equal(tools, want.tools) || string(firstArgs) != want.args || !strings.Contains(text, want.text) {
					t.Errorf("turn %d returned tools %v, arguments %s, and text %q", i+1, tools, firstArgs, text)
				}
				if test.name == "normal" && i == 0 {
					const state = `{ "cursor": "turn-1", "version": 1 }`
					if len(result.Blocks) != 2 || result.Blocks[1].Kind != gateway.BlockProviderState ||
						string(result.Blocks[1].State) != state || result.ProviderRequestID != "request-1" ||
						result.Usage != (gateway.Usage{InputTokens: 120, OutputTokens: 30}) {
						t.Errorf("unexpected first investigation turn: %+v", result)
					}
				}
			}
			if _, err := provider.GenerateTurn(ctx, gateway.TurnRequest{}); !errors.Is(err, gateway.ErrUnavailable{}) {
				t.Errorf("exhausted script error = %v", err)
			}
		})
	}
}

func TestEndlessToolLoop(t *testing.T) {
	provider := loadFixture(t, "endless_tool_loop")
	for i := range 45 {
		result, err := provider.GenerateTurn(context.Background(), gateway.TurnRequest{})
		if err != nil || result.StopReason != gateway.StopToolUse || len(result.Blocks) != 1 ||
			result.Blocks[0].ID != "call-loop" || result.Blocks[0].Name != "list_findings" || string(result.Blocks[0].Arguments) != "{}" {
			t.Fatalf("turn %d = %+v, %v", i+1, result, err)
		}
		result.Blocks[0].Arguments[0] = 'x'
	}
}

func TestFailureScripts(t *testing.T) {
	for _, test := range []struct {
		name    string
		timeout time.Duration
		want    error
	}{
		{"refusal", time.Second, gateway.ErrRefused{}},
		{"timeout", 10 * time.Millisecond, context.DeadlineExceeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			provider := loadFixture(t, test.name)
			ctx, cancel := context.WithTimeout(context.Background(), test.timeout)
			defer cancel()
			if _, err := provider.GenerateTurn(ctx, gateway.TurnRequest{}); !errors.Is(err, test.want) {
				t.Errorf("GenerateTurn() = %v, want %v", err, test.want)
			}
		})
	}
}

func TestRateLimitThenSuccess(t *testing.T) {
	ctx := context.Background()
	script := loadFixture(t, "rate_limit_then_success")
	_, err := script.GenerateTurn(ctx, gateway.TurnRequest{})
	var rateLimit gateway.ErrRateLimited
	if !errors.As(err, &rateLimit) || rateLimit.RetryAfter != 1200*time.Millisecond {
		t.Fatalf("first turn error = %v, retry after = %v", err, rateLimit.RetryAfter)
	}
	var delays []time.Duration
	provider := gateway.RetryProvider(loadFixture(t, "rate_limit_then_success"), gateway.RetryOptions{
		Sleep: func(_ context.Context, delay time.Duration) error {
			delays = append(delays, delay)
			return nil
		},
	})
	result, err := provider.GenerateTurn(ctx, gateway.TurnRequest{})
	if err != nil || result.StopReason != gateway.StopEnd || len(result.Blocks) != 1 ||
		result.Blocks[0].Text != "The model responded after the rate limit." || !slices.Equal(delays, []time.Duration{1200 * time.Millisecond}) {
		t.Fatalf("wrapped turn = %+v, %v, delays = %v", result, err, delays)
	}
}

func TestGatewayRedactsEchoScript(t *testing.T) {
	const key = "gateway-fixture-secret-0123456789-xy"
	keyFile := filepath.Join(t.TempDir(), "gateway.key")
	if err := os.WriteFile(keyFile, []byte(key), 0600); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewServer(gateway.NewRegistry(loadFixture(t, "echo_secret")), keyFile, gateway.ServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/turn", strings.NewReader(`{"messages":[{"role":"user","blocks":[{"kind":"text","text":"hi"}]}],"max_output_tokens":32}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(gateway.GatewayKeyHeader, key)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	var result gateway.TurnResult
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || recorder.Code != http.StatusOK {
		t.Fatalf("turn response = %d %s, decode error = %v", recorder.Code, recorder.Body, err)
	}
	if len(result.Blocks) != 1 || result.Blocks[0].Text != "Echo attempt: [redacted] and sk-exampleCredential12345" {
		t.Errorf("unexpected echo response: %s", recorder.Body)
	}
}

func TestRejectsInvalidScripts(t *testing.T) {
	for _, input := range []string{
		`[]`,
		`[{"error":"unknown"}]`,
		`[{"echo":"hello","error":"refused"}]`,
		`[{"sleep_ms":-1}]`,
		`[{"error":"refused","retry_after_ms":1}]`,
		`[{"echo":"first","repeat":true},{"echo":"last"}]`,
		`[{"echo":"hello"}] {}`,
	} {
		if _, err := New(strings.NewReader(input)); err == nil {
			t.Errorf("New(%s) accepted an invalid script", input)
		}
	}
}

func TestSleepStepEndsInTimeoutError(t *testing.T) {
	provider, err := New(strings.NewReader(`[{"sleep_ms": 20}]`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.GenerateTurn(context.Background(), gateway.TurnRequest{}); !errors.Is(err, gateway.ErrTimeout{}) {
		t.Errorf("GenerateTurn() = %v, want ErrTimeout", err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	provider, _ = New(strings.NewReader(`[{"sleep_ms": 20}]`))
	if _, err := provider.GenerateTurn(cancelled, gateway.TurnRequest{}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled GenerateTurn() = %v, want context.Canceled", err)
	}
}

func TestScriptStateIsSafeForConcurrentCalls(t *testing.T) {
	provider := loadFixture(t, "endless_tool_loop")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				if _, err := provider.GenerateTurn(context.Background(), gateway.TurnRequest{}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
}
