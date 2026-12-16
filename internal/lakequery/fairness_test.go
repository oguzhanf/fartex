package lakequery

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
)

const operatorSlots = 56

func TestM3OperatorCapacityAudit(t *testing.T) {
	f := newQueryFixture(t)
	c := f.newCase(t, "synthetic capacity reader")
	src := f.addSource(t, c, "capacity", true)
	f.admit(t, src, "revision1")
	snap := f.snapshot(t, c, analysis.Query{})
	client := f.client(testEngine(func(context.Context, EngineRequest, []SegmentInput) ([]analysis.Event, error) {
		t.Error("refused scan reached engine")
		return nil, nil
	}))
	holder := client.Broker.enqueueScan(c.actorID)
	defer client.Broker.releaseScan(holder)
	page, err := client.Search(t.Context(), snap, analysis.Query{})
	assertClosedPage(t, page, err, ErrCapacity)
	if err := f.roles.API.RecordQueryRefusal(t.Context(), snap, "unexpected", "query_capacity"); err == nil {
		t.Fatal("capacity accepted caller-selected object")
	}
	f.revoke(t, src)
	if err := f.roles.API.RecordQueryRefusal(t.Context(), snap, "", "query_capacity"); err == nil {
		t.Fatal("capacity audit accepted revoked scope")
	}
	var count int
	err = f.roles.Owner.QueryRow(t.Context(), `SELECT count(*) FROM audit_log
		WHERE actor=$1 AND action='lake.query_refused' AND object_type='case' AND object_id=$2
		AND detail='{"reason":"query_capacity"}'::jsonb`, c.actorID, c.caseID).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("capacity audit count = %d, error = %v", count, err)
	}
}

func TestM3OperatorCursors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &Broker{Authority: testAuthority{}, CursorKey: testCursorKey(),
			Engine: testEngine(func(context.Context, EngineRequest, []SegmentInput) ([]analysis.Event, error) {
				return nil, nil
			})}
		client := &Client{Broker: b}
		var refusals []string
		b.RecordRefusal = func(_ context.Context, s analysis.Snapshot, id string, reason analysis.CoverageReason) error {
			if id != "" || reason != "query_capacity" {
				t.Fatal("unexpected capacity audit detail")
			}
			refusals = append(refusals, s.ActorID)
			return nil
		}
		a := analysis.Snapshot{ID: "view", CaseID: "case", ActorID: "actor1", ScopeRevision: "scope"}
		other := a
		other.ActorID = "actor2"
		q := analysis.Query{}
		first := searchQuery(t, client, a, q)
		for i := 1; i < operatorSlots; i++ {
			searchQuery(t, client, a, q)
		}
		a.CaseID = "different"
		page, err := client.Search(t.Context(), a, q)
		assertClosedPage(t, page, err, ErrCapacity)
		a.CaseID = "case"
		time.Sleep(cursorTTL / 2)
		second := searchQuery(t, client, other, q)
		for i := 1; i < maxCursors-operatorSlots; i++ {
			searchQuery(t, client, other, q)
		}
		third := a
		third.ActorID = "actor3"
		page, err = client.Search(t.Context(), third, q)
		assertClosedPage(t, page, err, ErrCapacity)
		if len(refusals) != 2 || refusals[0] != a.ActorID || refusals[1] != third.ActorID {
			t.Fatal("missing actor-scoped cursor refusal audit")
		}
		searchQuery(t, client, a, analysis.Query{SnapshotToken: first.SnapshotToken})
		time.Sleep(cursorTTL / 2)
		page, err = client.Search(t.Context(), a, analysis.Query{SnapshotToken: first.SnapshotToken})
		assertClosedPage(t, page, err, ErrStaleCursor)
		searchQuery(t, client, a, q)
		searchQuery(t, client, other, analysis.Query{SnapshotToken: second.SnapshotToken})
		if len(b.cursors) != 1+maxCursors-operatorSlots {
			t.Fatal("idle slots not reclaimed or live slots evicted")
		}
	})
}

func TestM3OperatorCursorPair(t *testing.T) {
	root := openQueryRoot(t)
	lease := analysis.Lease{CaseID: "case1", EvidenceID: "evidence1", JobID: "job1", Worker: "worker1",
		Kind: analysis.KindNormalize, Revision: "revision1", Generation: 1}
	seg, events := sealQueryRows(t, root, lease, queryOriginal, "generation1",
		[]queryRow{{source: "one"}, {source: "one"}})
	client := &Client{Broker: &Broker{Authority: testAuthority{}, CursorKey: testCursorKey(), Root: root,
		Engine: testEngine(func(context.Context, EngineRequest, []SegmentInput) ([]analysis.Event, error) {
			return orderedQueryIDs(events...), nil
		})}}
	s := localSnapshot(seg)
	q := analysis.Query{IncludeUnknown: true, Limit: 1}
	first := searchQuery(t, client, s, q)
	for i := 2; i < operatorSlots-1; i++ {
		searchQuery(t, client, s, analysis.Query{})
	}
	before := len(client.Broker.cursors)
	page, err := client.Search(t.Context(), s, q)
	assertClosedPage(t, page, err, ErrCapacity)
	q.SnapshotToken = first.SnapshotToken
	if replay := searchQuery(t, client, s, q); replay.NextCursor != first.NextCursor || len(client.Broker.cursors) != before {
		t.Fatal("failed pair admission or replay consumed a cursor")
	}
}

type operatorAuthority struct{ revoked atomic.Bool }

func (a *operatorAuthority) RecheckQuerySnapshot(ctx context.Context, snap analysis.Snapshot) error {
	if snap.ActorID == "actor2" && a.revoked.Load() {
		return ErrForbidden
	}
	return ctx.Err()
}

func TestM3OperatorScans(t *testing.T) {
	root := openQueryRoot(t)
	seg, _ := sealLocalQueryRows(t, root)
	synctest.Test(t, func(t *testing.T) {
		started := make(chan string, 4)
		release := make(chan struct{})
		defer close(release)
		auth := &operatorAuthority{}
		client := &Client{Broker: &Broker{Authority: auth, Root: root, CursorKey: testCursorKey(),
			Engine: testEngine(func(_ context.Context, req EngineRequest, _ []SegmentInput) ([]analysis.Event, error) {
				started <- req.Query.Contains
				<-release // Engine cleanup outlives its caller.
				return nil, nil
			})}}
		run := func(ctx context.Context, actor string) <-chan error {
			result := make(chan error, 1)
			go func() {
				s := localSnapshot(seg)
				s.ActorID, s.ID = actor, actor
				_, err := client.Search(ctx, s, analysis.Query{IncludeUnknown: true, Contains: actor})
				result <- err
			}()
			synctest.Wait()
			return result
		}
		expect := func(result <-chan error, want error) {
			t.Helper()
			synctest.Wait()
			select {
			case err := <-result:
				if err != want {
					t.Fatalf("scan error = %v, want %v", err, want)
				}
			default:
				t.Fatal("scan failed to return")
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first := run(ctx, "actor1")
		if len(started) != 1 || <-started != "actor1" {
			t.Fatal("first scan did not start")
		}
		expect(run(t.Context(), "actor1"), ErrCapacity)
		wait, stop := context.WithCancel(t.Context())
		queued := run(wait, "actor2")
		stop()
		expect(queued, ErrUnavailable)
		short, end := context.WithTimeout(t.Context(), time.Millisecond)
		defer end()
		expired := run(short, "actor2")
		time.Sleep(time.Millisecond)
		expect(expired, ErrUnavailable)
		revoked := run(t.Context(), "actor2")
		auth.revoked.Store(true)
		time.Sleep(authorityPoll + time.Millisecond)
		expect(revoked, ErrForbidden)
		auth.revoked.Store(false)
		second := run(t.Context(), "actor2")
		cancel()
		expect(first, ErrUnavailable)
		for range 8 {
			expect(run(t.Context(), "actor1"), ErrCapacity)
		}
		if len(started) != 0 || len(second) != 0 {
			t.Fatal("second scan overlapped or was refused while waiting")
		}
		release <- struct{}{}
		synctest.Wait()
		if len(started) != 1 || <-started != "actor2" {
			t.Fatal("waiting actor did not get next scan")
		}
		again := run(t.Context(), "actor1")
		release <- struct{}{}
		expect(second, nil)
		if len(started) != 1 || <-started != "actor1" {
			t.Fatal("scan slot leaked")
		}
		release <- struct{}{}
		expect(again, nil)
	})
}

func TestM3OperatorQueueBound(t *testing.T) {
	b := new(Broker)
	var tickets []*scanTicket
	for i := range maxCursors {
		ticket := b.enqueueScan(strconv.Itoa(i))
		if ticket == nil {
			t.Fatal("distinct actor refused before queue cap")
		}
		tickets = append(tickets, ticket)
	}
	if b.enqueueScan("extra") != nil {
		t.Fatal("unbounded queue")
	}
	for _, ticket := range tickets {
		select {
		case <-ticket.ready:
			b.releaseScan(ticket)
		default:
			t.Fatal("lost FIFO handoff")
		}
	}
	if len(b.scans) != 0 {
		t.Fatal("idle actor retained")
	}
}
