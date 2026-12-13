//go:build !fartextest

package launcher

import "testing"

func TestReleaseBuildHasNoJournalKillHook(t *testing.T) {
	t.Setenv("FARTEX_TEST_KILL_AFTER_RECORD", "1")
	if journalAfterHook != nil || New(nil, nil).journalHook() != nil {
		t.Fatal("a build without fartextest contains the journal kill hook")
	}
}
