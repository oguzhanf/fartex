//go:build !fartextest

package main

import "time"

// testBatch has no effect in a normal build: the environment cannot change how
// the service batches its work. See testhooks_fartextest.go.
func testBatch() (size int, pause time.Duration) { return 0, 0 }
