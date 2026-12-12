package gateway

import (
	"context"
	"errors"
	"testing"
	"time"
)

func deadlineCtx(t *testing.T, clock *fakeRetryClock, remaining time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithDeadline(context.Background(), clock.now.Add(remaining))
	t.Cleanup(cancel)
	return ctx
}

// Review item 1: the provider's raw wait is compared with the time left. The
// 30 second cap belongs to the backoff only.
func TestRetryAfterBetweenCapAndDeadlineIsHonouredInFull(t *testing.T) {
	clock := fakeRetryClock{now: time.Now()}
	calls := 0
	provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
		calls++
		if calls == 1 {
			return TurnResult{}, ErrRateLimited{RetryAfter: 120 * time.Second}
		}
		return TurnResult{StopReason: StopEnd}, nil
	}}
	_, err := RetryProvider(provider, clock.options()).GenerateTurn(deadlineCtx(t, &clock, 10*time.Minute), TurnRequest{})
	if err != nil || calls != 2 || len(clock.delays) != 1 || clock.delays[0] != 120*time.Second {
		t.Fatalf("err = %v, calls = %d, delays = %v, want one wait of 120s then success", err, calls, clock.delays)
	}
}

func TestRetryAfterLongerThanTheRemainingTimeReturnsAtOnce(t *testing.T) {
	clock := fakeRetryClock{now: time.Now()}
	calls := 0
	provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
		calls++
		return TurnResult{}, ErrRateLimited{RetryAfter: 120 * time.Second}
	}}
	// 60 seconds remain: a clamp to 30s would wait and retry. The raw 120s does not fit.
	_, err := RetryProvider(provider, clock.options()).GenerateTurn(deadlineCtx(t, &clock, 60*time.Second), TurnRequest{})
	limited, ok := asRateLimited(err)
	if !ok || limited.RetryAfter != 120*time.Second || calls != 1 || len(clock.delays) != 0 {
		t.Fatalf("err = %v (%+v), calls = %d, delays = %v, want the rate limit at once with 120s", err, limited, calls, clock.delays)
	}
}

func TestRetryAfterWithoutADeadlineIsBoundedByTheCap(t *testing.T) {
	clock := fakeRetryClock{now: time.Now()}
	calls := 0
	provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
		calls++
		return TurnResult{}, ErrRateLimited{RetryAfter: time.Hour}
	}}
	_, err := RetryProvider(provider, clock.options()).GenerateTurn(context.Background(), TurnRequest{})
	if _, ok := asRateLimited(err); !ok || calls != 1 || len(clock.delays) != 0 {
		t.Fatalf("err = %v, calls = %d, delays = %v: with no deadline a long wait is returned, not slept", err, calls, clock.delays)
	}
}

// Review item 2: a failure after output may have been billed is never retried.
func TestNotRetryableIsNeverRetried(t *testing.T) {
	usage := Usage{InputTokens: 11, OutputTokens: 7}
	for name, err := range map[string]error{
		"unavailable": NotRetryable(ErrUnavailable{Message: "stream cut"}, &usage),
		"rate limit":  NotRetryable(ErrRateLimited{RetryAfter: time.Second}, &usage),
		"timeout":     NotRetryable(ErrTimeout{}, &usage),
	} {
		t.Run(name, func(t *testing.T) {
			clock := fakeRetryClock{now: time.Now()}
			calls := 0
			provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) { calls++; return TurnResult{}, err }}
			_, got := RetryProvider(provider, clock.options()).GenerateTurn(deadlineCtx(t, &clock, time.Hour), TurnRequest{})
			if calls != 1 || len(clock.delays) != 0 {
				t.Fatalf("calls = %d, delays = %v, want one call", calls, clock.delays)
			}
			if u, ok := UsageOf(got); !ok || u != usage {
				t.Errorf("UsageOf(%v) = %+v, %v, want %+v", got, u, ok, usage)
			}
			if !errors.Is(got, ErrUnavailable{}) && !errors.Is(got, ErrRateLimited{}) && !errors.Is(got, ErrTimeout{}) {
				t.Errorf("the wrapped error lost its type: %v", got)
			}
		})
	}
}

func TestUsageSurvivesTheEndOfTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	usage := Usage{InputTokens: 5, OutputTokens: 1}
	provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
		cancel()
		return TurnResult{}, NotRetryable(ErrTimeout{}, &usage)
	}}
	_, err := RetryProvider(provider, RetryOptions{}).GenerateTurn(ctx, TurnRequest{})
	if u, ok := UsageOf(err); !ok || u != usage {
		t.Fatalf("UsageOf(%v) = %+v, %v, want %+v: tokens billed before a cancel must still be reported", err, u, ok, usage)
	}
}

func TestUsageOfWithoutUsage(t *testing.T) {
	if _, ok := UsageOf(NotRetryable(ErrUnavailable{}, nil)); ok {
		t.Error("an error with no usage reported usage")
	}
	if _, ok := UsageOf(errors.New("plain")); ok {
		t.Error("a plain error reported usage")
	}
	if NotRetryable(nil, nil) != nil {
		t.Error("NotRetryable(nil) is not nil")
	}
}

// retryProvider hides nothing: Secrets and Identity pass through, so a wrapped
// provider is still redacted and still fingerprinted.
func TestRetryProviderPassesSecretsThrough(t *testing.T) {
	inner := &secretProvider{secrets: []string{"inner-secret-value"}}
	wrapped := RetryProvider(inner, RetryOptions{})
	if got := ProviderSecrets(wrapped); len(got) != 1 || got[0] != "inner-secret-value" {
		t.Errorf("ProviderSecrets(wrapped) = %v", got)
	}
}
