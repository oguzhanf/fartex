package main

import (
	"bytes"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestM7UpdateWorkerComposition(t *testing.T) {
	ctx := t.Context()
	if err := (briefResources{}).validate(ctx); err != nil {
		t.Fatal("default configuration should leave briefs disabled", err)
	}
	owner := ledgertest.Open(t)
	asRole := func(role string) *ledger.DB {
		t.Helper()
		cfg := owner.Config().Copy()
		cfg.ConnConfig.RuntimeParams["role"] = role
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return &ledger.DB{Pool: pool}
	}
	lane := asRole(ledger.RoleBriefs)
	queue := asRole(ledger.RoleBriefWorker)
	key := bytes.Repeat([]byte{7}, 32)
	if err := (briefResources{lane, queue, key}).validate(ctx); err != nil {
		t.Fatal("rejected separate fixture roles", err)
	}
	for name, resources := range map[string]briefResources{
		"owner queue":   {lane, owner, key},
		"release queue": {lane, asRole(ledger.RoleBriefs), key},
		"shared pool":   {lane, lane, key},
		"owner release": {owner, queue, key},
		"swapped":       {queue, lane, key},
		"missing queue": {lane, nil, key},
		"missing key":   {lane, queue, nil},
	} {
		if resources.validate(ctx) == nil {
			t.Errorf("admitted %s", name)
		}
	}
}
