//go:build !fartextest

package main

import "time"

// testDeadline has no effect in a normal build: the environment cannot shorten
// the deadline of a collection. See testhooks_fartextest.go.
func testDeadline() time.Duration { return 0 }
