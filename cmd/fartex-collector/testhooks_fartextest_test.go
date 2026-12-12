//go:build fartextest

package main

import (
	"testing"
	"time"
)

func TestTestDeadlineIsOffUnlessAWholeNumberIsSet(t *testing.T) {
	cases := map[string]time.Duration{
		"": 0, "abc": 0, "0": 0, "-5": 0, "3601": 0, "1.5": 0,
		"1": time.Second, "45": 45 * time.Second, "3600": time.Hour,
	}
	for value, want := range cases {
		t.Setenv("FARTEX_TEST_DEADLINE_SECONDS", value)
		if got := testDeadline(); got != want {
			t.Errorf("FARTEX_TEST_DEADLINE_SECONDS=%q gives %v, want %v", value, got, want)
		}
	}
}
