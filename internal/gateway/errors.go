package gateway

import (
	"errors"
	"time"
)

type ErrAuth struct{ Message string }

func (e ErrAuth) Error() string { return errorMessage(e.Message, "Provider authentication failed.") }

func (ErrAuth) Is(target error) bool {
	switch target.(type) {
	case ErrAuth, *ErrAuth:
		return true
	}
	return false
}

type ErrRateLimited struct {
	Message    string
	RetryAfter time.Duration
}

func (e ErrRateLimited) Error() string {
	return errorMessage(e.Message, "The provider is rate limited.")
}

func (ErrRateLimited) Is(target error) bool {
	switch target.(type) {
	case ErrRateLimited, *ErrRateLimited:
		return true
	}
	return false
}

type ErrUnavailable struct{ Message string }

func (e ErrUnavailable) Error() string {
	return errorMessage(e.Message, "The provider is unavailable.")
}

func (ErrUnavailable) Is(target error) bool {
	switch target.(type) {
	case ErrUnavailable, *ErrUnavailable:
		return true
	}
	return false
}

type ErrTimeout struct{ Message string }

func (e ErrTimeout) Error() string { return errorMessage(e.Message, "The provider timed out.") }

func (ErrTimeout) Is(target error) bool {
	switch target.(type) {
	case ErrTimeout, *ErrTimeout:
		return true
	}
	return false
}

type ErrBadRequest struct{ Message string }

func (e ErrBadRequest) Error() string {
	return errorMessage(e.Message, "The provider rejected the request.")
}

func (ErrBadRequest) Is(target error) bool {
	switch target.(type) {
	case ErrBadRequest, *ErrBadRequest:
		return true
	}
	return false
}

type ErrRefused struct{ Message string }

func (e ErrRefused) Error() string {
	return errorMessage(e.Message, "The provider refused the request.")
}

func (ErrRefused) Is(target error) bool {
	switch target.(type) {
	case ErrRefused, *ErrRefused:
		return true
	}
	return false
}

func errorMessage(message, fallback string) string {
	if message != "" {
		return message
	}
	return fallback
}

// ErrBadResponse means the provider answered, but the answer cannot be used:
// it was malformed, cut off, empty, or too large. It is not retried, because a
// provider may bill for an answer it sent.
type ErrBadResponse struct{ Message string }

func (e ErrBadResponse) Error() string {
	return errorMessage(e.Message, "The provider returned a response the gateway could not use.")
}

func (ErrBadResponse) Is(target error) bool {
	switch target.(type) {
	case ErrBadResponse, *ErrBadResponse:
		return true
	}
	return false
}

type spentError struct {
	err   error
	usage Usage
	known bool
}

func (e *spentError) Error() string { return e.err.Error() }
func (e *spentError) Unwrap() error { return e.err }

// NotRetryable marks a failure that happened after the provider may have billed
// output: a stream that broke after it began, a timeout after the request went
// out, a response that arrived but cannot be used. The gateway never retries it,
// because a retry would pay again. The error keeps its type, so errors.Is and the
// status mapping work as before. Pass the usage the provider reported, or nil
// when it reported none.
func NotRetryable(err error, usage *Usage) error {
	if err == nil {
		return nil
	}
	wrapped := &spentError{err: err}
	if usage != nil {
		wrapped.usage, wrapped.known = *usage, true
	}
	return wrapped
}

// UsageOf returns the token usage the provider reported for a failed turn, if
// the error carries it.
func UsageOf(err error) (Usage, bool) {
	var spent *spentError
	if errors.As(err, &spent) && spent.known {
		return spent.usage, true
	}
	return Usage{}, false
}

// isNotRetryable reports whether the error carries the NotRetryable mark.
func isNotRetryable(err error) bool {
	var spent *spentError
	return errors.As(err, &spent)
}
