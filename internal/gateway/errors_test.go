package gateway

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestTypedErrors(t *testing.T) {
	tests := []struct {
		value   error
		pointer error
		as      func(error) bool
	}{
		{ErrAuth{}, &ErrAuth{}, canAs[ErrAuth]},
		{ErrRateLimited{}, &ErrRateLimited{}, canAs[ErrRateLimited]},
		{ErrUnavailable{}, &ErrUnavailable{}, canAs[ErrUnavailable]},
		{ErrTimeout{}, &ErrTimeout{}, canAs[ErrTimeout]},
		{ErrBadRequest{}, &ErrBadRequest{}, canAs[ErrBadRequest]},
		{ErrRefused{}, &ErrRefused{}, canAs[ErrRefused]},
	}
	for _, test := range tests {
		t.Run(fmt.Sprintf("%T", test.value), func(t *testing.T) {
			value := fmt.Errorf("wrapped: %w", test.value)
			pointer := fmt.Errorf("wrapped: %w", test.pointer)
			if !errors.Is(value, test.pointer) || !errors.Is(pointer, test.value) || !test.as(value) {
				t.Fatal("wrapped value and pointer did not match their error type")
			}
			if errors.Is(value, errors.New(test.value.Error())) {
				t.Fatal("matched an unrelated error")
			}
		})
	}
	var rateLimit *ErrRateLimited
	err := fmt.Errorf("wrapped: %w", &ErrRateLimited{RetryAfter: 5 * time.Second})
	if !errors.As(err, &rateLimit) || rateLimit.RetryAfter != 5*time.Second {
		t.Fatalf("errors.As() rate limit = %#v", rateLimit)
	}
}

func canAs[T error](err error) bool {
	var target T
	return errors.As(err, &target)
}
