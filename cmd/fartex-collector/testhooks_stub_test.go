//go:build !fartextest

package main

import "testing"

// The normal build has no test hooks: the environment cannot shorten the
// deadline of a collection. The hook exists only in an image that is built with
// --build-arg GOTAGS=fartextest.
func TestTestHookDoesNothingInTheNormalBuild(t *testing.T) {
	for _, value := range []string{"1", "45", "3600"} {
		t.Setenv("FARTEX_TEST_DEADLINE_SECONDS", value)
		if got := testDeadline(); got != 0 {
			t.Fatalf("FARTEX_TEST_DEADLINE_SECONDS=%q gives %v; the normal build must ignore it", value, got)
		}
	}
}
