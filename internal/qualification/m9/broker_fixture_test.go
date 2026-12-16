package m9

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

// The only transport in this sidecar is a cancellable, read-only fixture.
// Its lifecycle belongs to the product broker. No source socket is opened.
type fixtureRead struct {
	ctx    context.Context
	closed chan struct{}
	once   sync.Once
}

func (r *fixtureRead) Close() error {
	r.once.Do(func() { close(r.closed) })
	return nil
}

func TestM9BrokerFixture(t *testing.T) {
	phase := os.Getenv("M9_BROKER_PHASE")
	if phase == "" {
		t.Skip("private M9 operator only")
	}
	check := func(ok bool, msg string) {
		t.Helper()
		if !ok {
			t.Fatal(msg)
		}
	}
	_, err := os.Stat("/.dockerenv")
	check(err == nil, "requires private fixture sidecar")
	ctx := t.Context()
	db, err := ledger.OpenWithPasswordFile(ctx, "postgresql://fartex_connectors@ledger:5432/fartex?sslmode=disable", "/run/secrets/db_connectors")
	check(err == nil, "connector database")
	defer db.Close()
	key, err := os.ReadFile("/run/secrets/reach_approval_key")
	check(err == nil, "approval domain")
	defer clear(key)
	l := ledger.NewBrokered(db, reach.GoPolicy{Revision: 1}, bytes.TrimSpace(key), evidence.CustodyVerificationKey{})
	inc, err := l.StoreIncarnation(ctx)
	check(err == nil && inc != "", "ledger incarnation")
	authority := l.ForBrokerIncarnation(inc)
	encoded, err := os.ReadFile("/run/secrets/broker_key")
	check(err == nil, "broker domain")
	defer clear(encoded)
	raw, err := hex.DecodeString(string(bytes.TrimSpace(encoded)))
	defer clear(raw)
	check(err == nil && len(raw) == 32, "broker key format")
	name := t.TempDir() + "/key"
	check(os.WriteFile(name, raw, 0600) == nil, "private key file")
	dials := 0
	dial := func(ctx context.Context, s reach.Scope, use func(func(broker.Secret) error) error) (broker.Connection, error) {
		dials++
		if s.Target.CredentialBinding != "fixture-binding" || s.Target.Operation != "read" || s.Target.Destination != "collection.invalid" {
			return nil, reach.ErrDenied
		}
		return &fixtureRead{ctx: ctx, closed: make(chan struct{})}, use(func(broker.Secret) error { return nil })
	}
	b, err := broker.NewForIncarnation("/data/broker", name, inc, authority, map[string]broker.Dialer{"brokered:fixture-logs": dial})
	check(err == nil, "open incarnation store")
	claim := func() *reach.Attempt {
		a, err := l.ClaimBrokered(ctx, "m9-fixture")
		check(err == nil && a != nil, "claim approved collection")
		check(l.BeginBrokeredSession(ctx, a.CaseID, a.Execution, time.Now().Add(time.Minute)) == nil, "record intent")
		return a
	}
	deny := func(a *reach.Attempt) {
		_, _, err := authority.VerifyBrokerOpen(ctx, a.Execution)
		check(err == nil, "otherwise live authority required")
		c, err := b.Open(ctx, a.Execution)
		check(c == nil && errors.Is(err, reach.ErrNoSession) && errors.Is(err, reach.ErrDenied), "stale work must be refused before dial")
	}
	replace := func() int64 {
		raw := make([]byte, 32)
		rand.Read(raw)
		next := broker.NewSecret(raw)
		clear(raw)
		defer next.Destroy()
		revision, err := b.Store("fixture-binding", next, time.Now().Add(5*time.Minute))
		check(err == nil && revision > 0, "store replacement")
		return revision
	}
	switch phase {
	case "restore":
		old := os.Getenv("M9_PREVIOUS_INCARNATION")
		check(old != "" && inc != old, "fresh incarnation required")
		caseID := os.Getenv("M9_RESTORED_CASE")
		e := reach.Execution{CollectionID: os.Getenv("M9_RESTORED_COLLECTION"), JobID: os.Getenv("M9_RESTORED_JOB"),
			Worker: "m9-fixture", LeaseGeneration: 1}
		check(ledger.ValidID(caseID) && ledger.ValidID(e.CollectionID) && ledger.ValidID(e.JobID), "restored queue identity")
		previous, err := strconv.ParseInt(os.Getenv("M9_PREVIOUS_REVISION"), 10, 64)
		check(err == nil && previous > 0, "previous fixture revision")
		refuse := func() {
			a, err := l.ClaimBrokered(ctx, e.Worker)
			check(err == nil && a == nil, "restored job claim")
			err = l.BeginBrokeredSession(ctx, caseID, e, time.Now().Add(time.Minute))
			check(errors.Is(err, reach.ErrDenied), "restored dispatch intent")
			for _, id := range []string{old, inc} {
				_, _, err := l.ForBrokerIncarnation(id).VerifyBrokerOpen(ctx, e)
				check(errors.Is(err, reach.ErrDenied), "restored authority accepted")
			}
			c, err := b.Open(ctx, e)
			check(c == nil && errors.Is(err, reach.ErrNoSession) && errors.Is(err, reach.ErrDenied) && dials == 0,
				"restored approval reached transport")
		}
		refuse()
		revision := replace()
		check(revision != previous, "binding revision reused after restore")
		refuse()
		t.Logf("fixture revision %d", revision)
		return
	case "expire", "fresh":
	default:
		t.Fatal("unknown phase")
	}
	a := claim()
	conn, err := b.Open(ctx, a.Execution)
	check(err == nil && conn != nil && dials == 1, "scoped read open")
	r := conn.(*fixtureRead)
	check(broker.CheckSession(r.ctx) == nil, "scoped read admission")
	if phase == "fresh" {
		check(r.Close() == nil, "close fresh capability")
		return
	}
	// Hold a read in progress until the broker closes the capability.
	deadline, ok := r.ctx.Deadline()
	check(ok && time.Until(deadline) > 0 && time.Until(deadline) < 30*time.Second, "binding must expire first")
	select {
	case <-r.closed:
		check(!time.Now().Before(deadline), "premature closure")
	case <-time.After(31 * time.Second):
		t.Fatal("expired read still open")
	}
	check(errors.Is(broker.CheckSession(r.ctx), reach.ErrDenied), "expired capability")
	queued := claim()
	check(queued.Execution.JobID != a.Execution.JobID && queued.Scope.Target.CredentialRevision == a.Scope.Target.CredentialRevision, "distinct queued work")
	deny(queued)
	revision := replace()
	check(revision > a.Scope.Target.CredentialRevision, "rotate binding")
	deny(a)
	deny(queued)
	check(errors.Is(broker.CheckSession(r.ctx), reach.ErrDenied) && dials == 1, "stale handle or fallback dial")
	t.Logf("fixture revision %d", revision)
}
