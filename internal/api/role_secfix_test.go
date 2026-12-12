package api

import (
	"context"
	"testing"
)

// The whole API suite runs against the pool of the fartex_api role, not the
// owner: a right that the API needs and the role lacks fails a test here.
func TestTheServerRunsAsTheApiRole(t *testing.T) {
	f := newDBFixture(t)
	var user string
	var super bool
	if err := f.apiDB.QueryRow(context.Background(),
		`SELECT current_user, (SELECT rolsuper FROM pg_roles WHERE rolname = current_user)`).Scan(&user, &super); err != nil {
		t.Fatal(err)
	}
	if user != "fartex_api" || super {
		t.Fatalf("the server pool is %q (superuser %v), want fartex_api, not a superuser", user, super)
	}
}
