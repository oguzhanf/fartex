//go:build fartextest

package main

import (
	"os"
	"strconv"
	"time"
)

// testDeadline reads FARTEX_TEST_DEADLINE_SECONDS. It exists only so that a test
// of the overall deadline does not wait for 50 minutes: it sets the wait
// allowance, the grace and the timeout cap to that many seconds each. This file
// is built only with the fartextest build tag (an image built with
// --build-arg GOTAGS=fartextest, see deploy/compose/dev-endpoint.yaml). The
// normal image has testhooks_stub.go, which ignores the environment. A value that
// is not a whole number from 1 to 3600 is ignored.
func testDeadline() time.Duration {
	n, err := strconv.Atoi(os.Getenv("FARTEX_TEST_DEADLINE_SECONDS"))
	if err != nil || n < 1 || n > 3600 {
		return 0
	}
	return time.Duration(n) * time.Second
}
