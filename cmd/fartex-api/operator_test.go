package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/auth"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestKitOperatorCommandOutput(t *testing.T) {
	db := ledgertest.OpenRoles(t).API
	ctx := t.Context()
	var out bytes.Buffer
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := runOperatorCommand(ctx, &out, db, args); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := run("list"); got != "[]\n" {
		t.Fatalf("initial list = %q", got)
	}
	invite := strings.TrimSuffix(run("add", "fixture-operator", "--approver"), "\n")
	if !auth.ValidToken(invite) {
		t.Fatal("add must emit exactly one raw sign-in token")
	}
	var ops []auth.Operator
	if err := json.Unmarshal([]byte(run("list")), &ops); err != nil || len(ops) != 1 || !ops[0].Approver || ops[0].Investigator {
		t.Fatalf("list did not contain the separate approver: %v", err)
	}
	if next := strings.TrimSuffix(run("link", ops[0].ID), "\n"); !auth.ValidToken(next) || next == invite {
		t.Fatal("link must issue a fresh sign-in token")
	}
	if got := run("disable", ops[0].ID); got != "" {
		t.Fatal("disable returned unexpected output")
	}
	if err := runOperatorCommand(ctx, &out, db, []string{"link", ops[0].ID}); err == nil || out.Len() != 0 {
		t.Fatal("a disabled recipient must not receive an invite")
	}
}
