//go:build fartextest

package main

import (
	"os"
	"strconv"
	"time"
)

// testBatch reads FARTEX_TEST_BATCH_SIZE and FARTEX_TEST_BATCH_PAUSE_MS. They
// exist only so that a test can stop the service between two batches of a run:
// the real samples are small. This file is built only with the fartextest build
// tag (an image built with --build-arg GOTAGS=fartextest, see
// deploy/compose/dev-detect.yaml). The normal image has testhooks_stub.go, which
// ignores the environment. Values that are not whole numbers in range are ignored.
func testBatch() (size int, pause time.Duration) {
	if n, err := strconv.Atoi(os.Getenv("FARTEX_TEST_BATCH_SIZE")); err == nil && n >= 1 && n <= 500 {
		size = n
	}
	if n, err := strconv.Atoi(os.Getenv("FARTEX_TEST_BATCH_PAUSE_MS")); err == nil && n >= 1 && n <= 60000 {
		pause = time.Duration(n) * time.Millisecond
	}
	return size, pause
}
