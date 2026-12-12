package gateway

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

type fakeRetryClock struct {
	now    time.Time
	delays []time.Duration
}

func (c *fakeRetryClock) options() RetryOptions {
	return RetryOptions{
		Now:    func() time.Time { return c.now },
		Jitter: func(delay time.Duration) time.Duration { return delay + delay/5 },
		Sleep: func(ctx context.Context, delay time.Duration) error {
			c.delays = append(c.delays, delay)
			c.now = c.now.Add(delay)
			return ctx.Err()
		},
	}
}

func TestRetryAttemptsAndBackoff(t *testing.T) {
	tests := []struct {
		name   string
		errs   []error
		delays []time.Duration
		want   error
	}{
		{"success", []error{nil}, nil, nil},
		{"retry then success", []error{ErrUnavailable{}, ErrUnavailable{}, nil}, []time.Duration{300 * time.Millisecond, 600 * time.Millisecond}, nil},
		{"exhausted", []error{ErrUnavailable{}, ErrUnavailable{}, ErrUnavailable{}}, []time.Duration{300 * time.Millisecond, 600 * time.Millisecond}, ErrUnavailable{}},
		{"timeout is not retried", []error{ErrTimeout{}}, nil, ErrTimeout{}},
		{"auth", []error{ErrAuth{}}, nil, ErrAuth{}},
		{"bad request", []error{ErrBadRequest{}}, nil, ErrBadRequest{}},
		{"refused", []error{ErrRefused{}}, nil, ErrRefused{}},
		{"arbitrary error", []error{context.DeadlineExceeded}, nil, context.DeadlineExceeded},
		{"retry after lower bound", []error{ErrRateLimited{RetryAfter: time.Millisecond}, nil}, []time.Duration{300 * time.Millisecond}, nil},
		{"retry after honored", []error{fmt.Errorf("wrap: %w", &ErrRateLimited{RetryAfter: 2 * time.Second}), nil}, []time.Duration{2 * time.Second}, nil},
		{"retry after longer than the backoff cap is honoured in full", []error{ErrRateLimited{RetryAfter: time.Minute}, nil}, []time.Duration{time.Minute}, nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			clock := fakeRetryClock{now: time.Now()}
			ctx, cancel := context.WithDeadline(context.Background(), clock.now.Add(time.Hour))
			defer cancel()
			provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
				calls++
				if calls > len(test.errs) {
					t.Fatalf("unexpected attempt %d", calls)
				}
				return TurnResult{StopReason: StopEnd}, test.errs[calls-1]
			}}
			result, err := RetryProvider(provider, clock.options()).GenerateTurn(ctx, TurnRequest{})
			if !errors.Is(err, test.want) || calls != len(test.errs) {
				t.Fatalf("GenerateTurn() = %v after %d attempts, want %v after %d", err, calls, test.want, len(test.errs))
			}
			if !slices.Equal(clock.delays, test.delays) {
				t.Errorf("delays = %v, want %v", clock.delays, test.delays)
			}
			if err == nil && result.StopReason != StopEnd {
				t.Errorf("successful turn lost its result: %+v", result)
			}
		})
	}
}

func TestRetryCancellation(t *testing.T) {
	for _, cancelBeforeCall := range []bool{false, true} {
		t.Run(fmt.Sprintf("before call %t", cancelBeforeCall), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls, sleeps := 0, 0
			provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
				calls++
				return TurnResult{}, ErrUnavailable{}
			}}
			options := RetryOptions{Sleep: func(ctx context.Context, _ time.Duration) error {
				sleeps++
				go cancel()
				return sleepContext(ctx, time.Hour)
			}}
			want := 1
			if cancelBeforeCall {
				cancel()
				want = 0
			}
			_, err := RetryProvider(provider, options).GenerateTurn(ctx, TurnRequest{})
			if !errors.Is(err, context.Canceled) || calls != want || sleeps != want {
				t.Fatalf("GenerateTurn() = %v, calls = %d, sleeps = %d, want cancellation and counts of %d", err, calls, sleeps, want)
			}
		})
	}
}

func TestRetryUsesClockForRemainingBudget(t *testing.T) {
	deadline := time.Now().Add(time.Minute)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	clock := fakeRetryClock{now: deadline.Add(-100 * time.Millisecond)}
	calls := 0
	provider := &testProvider{generate: func(context.Context, TurnRequest) (TurnResult, error) {
		calls++
		return TurnResult{}, ErrUnavailable{}
	}}
	_, err := RetryProvider(provider, clock.options()).GenerateTurn(ctx, TurnRequest{})
	if !errors.Is(err, context.DeadlineExceeded) || calls != 1 || !slices.Equal(clock.delays, []time.Duration{100 * time.Millisecond}) {
		t.Fatalf("GenerateTurn() = %v, calls = %d, delays = %v", err, calls, clock.delays)
	}
}
