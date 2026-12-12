//go:build !fartextest

package main

import "testing"

// The normal build has no test hooks: the environment cannot make the service
// run in small batches or pause. The hooks exist only in an image that is built
// with --build-arg GOTAGS=fartextest.
func TestTestHooksDoNothingInTheNormalBuild(t *testing.T) {
	t.Setenv("FARTEX_TEST_BATCH_SIZE", "7")
	t.Setenv("FARTEX_TEST_BATCH_PAUSE_MS", "250")
	if size, pause := testBatch(); size != 0 || pause != 0 {
		t.Fatalf("testBatch() = %d, %v; the normal build must ignore the environment", size, pause)
	}
}
