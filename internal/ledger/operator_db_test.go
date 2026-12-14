package ledger_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestKitLoginLinkBoundOnIssue(t *testing.T) {
	ctx := context.Background()
	roles := ledgertest.OpenRoles(t)
	service := &auth.Service{Store: roles.API}
	link, err := service.NewLoginLink(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	err = roles.Owner.QueryRow(ctx, `SELECT o.id::text FROM login_links l JOIN operators o ON o.id=l.operator_id
		WHERE l.token_hash=$1 AND o.name=$2`, auth.HashToken(link), auth.OperatorName).Scan(&id)
	if err != nil {
		t.Fatalf("the new link must already be bound to the bootstrap operator: %v", err)
	}
	_, session, err := service.Login(ctx, link)
	if err != nil || session.Operator.ID != id {
		t.Fatalf("signed-in operator = %q, want %q, error = %v", session.Operator.ID, id, err)
	}
}

func TestKitOperatorDisable(t *testing.T) {
	ctx := t.Context()
	roles := ledgertest.OpenRoles(t)
	service := &auth.Service{Store: roles.API}
	admin := &auth.OperatorService{Store: roles.API}
	op, invite, err := admin.AddOperator(ctx, "fixture-approver", false, true, false)
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := service.Login(ctx, invite)
	if err != nil || session.Operator.ID != op.ID || session.Operator.Investigator || !session.Operator.Approver || session.Operator.Admin {
		t.Fatalf("separate approver session = %+v, %v", session.Operator, err)
	}
	if _, _, err := service.Login(ctx, invite); !errors.Is(err, auth.ErrLinkInvalid) {
		t.Fatalf("invite reuse = %v", err)
	}
	unused, err := admin.NewOperatorLink(ctx, op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.DisableOperator(ctx, op.ID); err != nil {
		t.Fatal(err)
	}
	if err := admin.DisableOperator(ctx, op.ID); err != nil {
		t.Fatalf("disable retry = %v", err)
	}
	if _, err := service.Authenticate(ctx, token); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("disabled operator authenticated: %v", err)
	}
	if _, _, err := service.Login(ctx, unused); !errors.Is(err, auth.ErrLinkInvalid) {
		t.Fatalf("outstanding invite survived disable: %v", err)
	}
	if _, err := admin.NewOperatorLink(ctx, op.ID); !errors.Is(err, auth.ErrOperatorUnavailable) {
		t.Fatalf("new invite for disabled operator = %v", err)
	}
	ops, err := admin.ListOperators(ctx)
	if err != nil || len(ops) != 1 || ops[0].ID != op.ID || ops[0].DisabledAt == nil {
		t.Fatalf("operator list = %+v, %v", ops, err)
	}
	if _, _, err := admin.AddOperator(ctx, op.Name, false, true, false); !errors.Is(err, auth.ErrOperatorExists) {
		t.Fatalf("second identity with reserved name = %v", err)
	}
	if n := count(t, roles.Owner, `SELECT count(*) FROM audit_log WHERE action='operator.disabled'`); n != 1 {
		t.Fatalf("disable audit count = %d", n)
	}
	refused(t, roles.API, "api direct operator creation", `INSERT INTO operators(id,name) VALUES (gen_random_uuid(),'fixture-direct')`)
}

func TestKitLegacyInviteUpgrade(t *testing.T) {
	ctx := t.Context()
	db := ledgertest.OpenUnmigrated(t)
	if _, err := ledger.MigrateTo(ctx, db.Pool, 18); err != nil {
		t.Fatal(err)
	}
	link, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	// Before 0019 the first link could exist before its recipient did.
	mustExec(t, db, `INSERT INTO login_links(token_hash,expires_at) VALUES ($1,$2)`, auth.HashToken(link), time.Now().Add(time.Hour))
	if _, err := ledger.Migrate(ctx, db.Pool); err != nil {
		t.Fatal(err)
	}
	service := &auth.Service{Store: ledgertest.RolesFor(t, db).API}
	_, session, err := service.Login(ctx, link)
	if err != nil || session.Operator.Name != auth.OperatorName || !session.Operator.Admin || !session.Operator.Investigator || !session.Operator.Approver {
		t.Fatalf("upgraded bootstrap link lost its Kit identity or rights: %+v, %v", session.Operator, err)
	}
}
