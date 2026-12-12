package ledger_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestSetRolePasswordsSendsOnlyAVerifier(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	ctx := context.Background()
	secret := strings.Repeat("ab", 32)
	if err := ledger.SetRolePasswords(ctx, roles.Owner.Pool, map[string]string{ledger.RoleDetect: secret}); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := roles.Owner.QueryRow(ctx, `SELECT rolpassword FROM pg_authid WHERE rolname = $1`, ledger.RoleDetect).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored, "SCRAM-SHA-256$4096:") || strings.Contains(stored, secret) {
		t.Fatalf("stored verifier = %.40s...", stored)
	}
	// The role can sign in with the password, and not with another one.
	conn := roles.RoleConfig(ledger.RoleDetect)
	conn.ConnConfig.Password = secret
	good, err := pgx.ConnectConfig(ctx, conn.ConnConfig)
	if err != nil {
		t.Fatalf("sign-in with the new password: %v", err)
	}
	good.Close(ctx)
	conn.ConnConfig.Password = strings.Repeat("cd", 32)
	if bad, err := pgx.ConnectConfig(ctx, conn.ConnConfig); err == nil {
		bad.Close(ctx)
		t.Fatal("sign-in with a wrong password worked")
	}
	// Put the shared test password back for the other tests of this run.
	if err := ledgertest.ResetRolePasswords(ctx, roles.Owner.Pool); err != nil {
		t.Fatal(err)
	}
}

func TestSetRolePasswordsRejectsUnknownRolesAndEmptyPasswords(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	ctx := context.Background()
	for _, tc := range []map[string]string{
		{"fartex": "x"},
		{"postgres": "x"},
		{`fartex_api"; DROP TABLE cases; --`: "x"},
		{ledger.RoleAPI: ""},
		{ledger.RoleAPI: "has\nnewline"},
	} {
		if err := ledger.SetRolePasswords(ctx, roles.Owner.Pool, tc); err == nil {
			t.Errorf("SetRolePasswords(%v) was accepted", tc)
		}
	}
}
