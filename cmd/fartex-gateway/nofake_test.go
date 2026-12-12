//go:build !fartex_fake

package main

import "testing"

// Without the fartex_fake tag nothing registers a fake loader, so a script in
// the environment of a production gateway is refused. TestScriptIsRefused... in
// review_test.go covers the refusal itself.
func TestProductionBuildHasNoFakeLoader(t *testing.T) {
	if loadFake != nil {
		t.Fatal("loadFake is set in a build without the fartex_fake tag")
	}
}
