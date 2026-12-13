//go:build fartextest

package launcher

import (
	"os"
	"strconv"
	"strings"
)

// journalAfterHook stops the process with SIGKILL semantics after the journal
// record whose number is in FARTEX_TEST_KILL_AFTER_RECORD. It exists only in a
// test binary (build tag fartextest). FARTEX_TEST_EXIT_AFTER_RECORD does the
// same with a plain exit code 137, for platforms without SIGKILL.
var journalAfterHook = func(seq int, event string) {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("FARTEX_TEST_KILL_AFTER_RECORD"))); err == nil && n == seq {
		killSelf()
	}
}
