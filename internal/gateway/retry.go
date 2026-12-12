package gateway

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"
)

const (
	retryAttempts  = 3
	initialBackoff = 250 * time.Millisecond
	maxRetryDelay  = 30 * time.Second
)

type RetryOptions struct {
	Now   func() time.Time
	Sleep func(context.Context, time.Duration) error
	// Jitter returns the adjusted delay for the supplied backoff.
	Jitter func(time.Duration) time.Duration
}

type retryProvider struct {
	Provider
	options RetryOptions
}

func RetryProvider(provider Provider, options RetryOptions) Provider {
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.Sleep == nil {
		options.Sleep = sleepContext
	}
	if options.Jitter == nil {
		options.Jitter = func(delay time.Duration) time.Duration {
			return delay + time.Duration(rand.Int64N(int64(delay/2)+1))
		}
	}
	return &retryProvider{Provider: provider, options: options}
}

func (p *retryProvider) GenerateTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	var result TurnResult
	err := p.call(ctx, func() error {
		var err error
		result, err = p.Provider.GenerateTurn(ctx, req)
		return err
	})
	if err != nil {
		return TurnResult{}, err
	}
	return result, nil
}

// Secrets and Identity pass through, so a wrapped provider is still redacted and
// still fingerprinted.
func (p *retryProvider) Secrets() []string { return ProviderSecrets(p.Provider) }

func (p *retryProvider) Identity() (ProviderIdentity, bool) { return IdentityOf(p.Provider) }

func (p *retryProvider) Probe(ctx context.Context) error {
	return p.call(ctx, func() error { return p.Provider.Probe(ctx) })
}

func (p *retryProvider) call(ctx context.Context, invoke func() error) error {
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := invoke()
		if contextErr := ctx.Err(); contextErr != nil {
			// Tokens billed before the end of the context are still reported.
			if _, billed := UsageOf(err); billed {
				return err
			}
			return contextErr
		}
		if attempt == retryAttempts || !retryable(err) {
			return err
		}

		// The cap belongs to the backoff. The provider's own wait is compared with
		// the time left in full: a wait that does not fit is not shortened.
		backoff := min(maxRetryDelay, p.options.Jitter(initialBackoff<<(attempt-1)))
		delay := max(backoff, retryAfter(err))
		if deadline, ok := ctx.Deadline(); ok {
			remaining := deadline.Sub(p.options.Now())
			if remaining <= delay {
				// A rate limit that cannot be retried inside the deadline is
				// the answer, not a timeout. Do not wait out a retry that
				// cannot happen; tell the caller how long to wait instead.
				if limited, ok := asRateLimited(err); ok {
					limited.RetryAfter = max(limited.RetryAfter, delay)
					return limited
				}
				if err := p.options.Sleep(ctx, max(0, remaining)); err != nil {
					return err
				}
				return context.DeadlineExceeded
			}
		} else if limited, ok := asRateLimited(err); ok && limited.RetryAfter > maxRetryDelay {
			// No deadline to measure against: a long wait is returned, not slept.
			return limited
		}
		if err := p.options.Sleep(ctx, delay); err != nil {
			return err
		}
	}
}

func retryable(err error) bool {
	// A failure marked NotRetryable may have been billed. A timeout is treated the
	// same way: the request went out, so the provider may be working and billing.
	// A retry would pay again.
	if isNotRetryable(err) {
		return false
	}
	return errors.Is(err, ErrRateLimited{}) || errors.Is(err, ErrUnavailable{})
}

func retryAfter(err error) time.Duration {
	if limited, ok := asRateLimited(err); ok {
		return max(0, limited.RetryAfter)
	}
	return 0
}

// asRateLimited finds a rate limit error, by value or by pointer, in the chain.
func asRateLimited(err error) (ErrRateLimited, bool) {
	var pointer *ErrRateLimited
	if errors.As(err, &pointer) && pointer != nil {
		return *pointer, true
	}
	var value ErrRateLimited
	if errors.As(err, &value) {
		return value, true
	}
	return ErrRateLimited{}, false
}

func sleepContext(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}
