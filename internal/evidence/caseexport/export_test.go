package caseexport

import "testing"

// Share synthetic identities only with the external launcher integration test.
func NewLauncherFixture(t *testing.T) (ExportRequest, RestoreRequest) {
	t.Helper()
	f := newFixture(t)
	return f.ex, f.re
}
