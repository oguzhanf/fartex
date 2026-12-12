//go:build fartextest

package main

import (
	"testing"
	"time"
)

func TestTestSettingsAreIgnoredWhenNotValid(t *testing.T) {
	for _, tc := range []struct {
		batch, pause string
		size         int
		wait         time.Duration
	}{
		{"", "", 0, 0}, {"abc", "-5", 0, 0}, {"0", "0", 0, 0}, {"100000", "999999999", 0, 0}, {"7", "250", 7, 250 * time.Millisecond},
	} {
		t.Setenv("FARTEX_TEST_BATCH_SIZE", tc.batch)
		t.Setenv("FARTEX_TEST_BATCH_PAUSE_MS", tc.pause)
		size, wait := testBatch()
		if size != tc.size || wait != tc.wait {
			t.Errorf("(%q, %q) = %d, %v; want %d, %v", tc.batch, tc.pause, size, wait, tc.size, tc.wait)
		}
	}
}
