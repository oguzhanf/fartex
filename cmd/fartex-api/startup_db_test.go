package main

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oguzhanf/fartex/internal/ledger"
)

func TestM0DatabaseStartupPolicy(t *testing.T) {
	if databaseStartupTimeout != time.Minute || databaseRetryInterval != 2*time.Second {
		t.Fatal("API startup must retry every two seconds for up to one minute")
	}
	if migrateWaitTimeout != time.Minute || migrateRetryEvery != 2*time.Second {
		t.Fatal("ledger-init must retry every two seconds for up to one minute")
	}
}

func TestM0WaitForDatabase(t *testing.T) {
	url := os.Getenv("FARTEX_TEST_DB_URL")
	if url == "" {
		t.Skip("FARTEX_TEST_DB_URL is not set")
	}
	unavailable := errors.New("fixture database not ready")
	// A fresh lazy pool keeps a previous successful connection from bypassing
	// the hook. The successful retry still has to ping the real test server.
	open := func(t *testing.T, before func() error) *ledger.DB {
		t.Helper()
		cfg, err := pgxpool.ParseConfig(url)
		if err != nil {
			t.Fatal("invalid test database settings")
		}
		cfg.MaxConns, cfg.MinConns, cfg.MinIdleConns = 1, 0, 0
		cfg.BeforeConnect = func(context.Context, *pgx.ConnConfig) error { return before() }
		pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
		if err != nil {
			t.Fatal("could not create test database pool")
		}
		t.Cleanup(pool.Close)
		return &ledger.DB{Pool: pool}
	}

	t.Run("retry then connect", func(t *testing.T) {
		var attempts atomic.Int32
		db := open(t, func() error {
			if attempts.Add(1) == 1 {
				return unavailable
			}
			return nil
		})
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		start := time.Now()
		err := waitForDatabase(ctx, db, databaseStartupTimeout, databaseRetryInterval)
		if err != nil || attempts.Load() < 2 || db.Stat().AcquireCount() == 0 {
			t.Fatal("startup did not recover through a real database ping")
		}
		if time.Since(start) < databaseRetryInterval {
			t.Fatal("startup retried before the configured interval")
		}
	})

	t.Run("timeout before next retry", func(t *testing.T) {
		var attempts atomic.Int32
		db := open(t, func() error {
			attempts.Add(1)
			return unavailable
		})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		const timeout = 250 * time.Millisecond
		start := time.Now()
		err := waitForDatabase(ctx, db, timeout, migrateRetryEvery)
		if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil || attempts.Load() != 1 || time.Since(start) < timeout {
			t.Fatal("startup did not enforce its own deadline after one immediate attempt")
		}
	})

	t.Run("cancel on first attempt", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		db := open(t, func() error {
			cancel()
			return unavailable
		})
		start := time.Now()
		err := waitForDatabase(ctx, db, 5*time.Second, migrateRetryEvery)
		if !errors.Is(err, context.Canceled) || time.Since(start) >= migrateRetryEvery {
			t.Fatal("parent cancellation must interrupt the retry wait")
		}
	})
}
