package ledger_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func setFlow(t *testing.T, db *ledger.DB, id, flow string) {
	t.Helper()
	msg := "Waiting for the endpoint"
	if _, changed, err := db.UpdateCollection(context.Background(), id, ledger.CollectionChange{
		From: []string{ledger.StatusQueued}, Status: ledger.StatusWaitingEndpoint, FlowID: &flow, Message: &msg}); err != nil || !changed {
		t.Fatalf("set flow: changed=%v err=%v", changed, err)
	}
}

type cancelPayload struct {
	CollectionID string `json:"collection_id"`
	ClientID     string `json:"client_id"`
	FlowID       string `json:"flow_id"`
}

func cancelJobs(t *testing.T, db *ledger.DB) []cancelPayload {
	t.Helper()
	rows, err := db.Query(context.Background(), `SELECT payload FROM jobs WHERE kind = $1 ORDER BY created_at`, ledger.JobCancelPending)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []cancelPayload
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var p cancelPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// Security review item 7: an analyst's cancel always leaves a flow-cancel job
// when a flow id exists, in the same transaction.
func TestCancelCollectionQueuesAFlowCancelJobWhenThereIsAFlow(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	endpoint := seedEndpoint(t, db, "C.0123456789abcdef", "web-01")
	withFlow := newCollection(t, db, c.ID, endpoint.ID)
	setFlow(t, db, withFlow.ID, "F.AAAAAAAAAAAAA")
	if _, changed, err := db.CancelCollection(ctx, withFlow.ID, "operator"); err != nil || !changed {
		t.Fatalf("cancel: changed=%v err=%v", changed, err)
	}
	jobs := cancelJobs(t, db)
	if len(jobs) != 1 || jobs[0].FlowID != "F.AAAAAAAAAAAAA" || jobs[0].ClientID != "C.0123456789abcdef" || jobs[0].CollectionID != withFlow.ID {
		t.Fatalf("cancel jobs = %+v, want one for the flow of the cancelled collection", jobs)
	}
	// Cancelling again changes nothing and queues nothing more.
	if _, changed, _ := db.CancelCollection(ctx, withFlow.ID, "operator"); changed {
		t.Error("a second cancel changed the collection")
	}
	if n := len(cancelJobs(t, db)); n != 1 {
		t.Errorf("cancel jobs after a second cancel = %d, want 1", n)
	}
	// A collection without a flow needs no cancel job.
	other := newCollection(t, db, c.ID, endpoint.ID)
	if _, changed, err := db.CancelCollection(ctx, other.ID, "operator"); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if n := len(cancelJobs(t, db)); n != 1 {
		t.Errorf("cancel jobs = %d: a collection without a flow id must not queue one", n)
	}
}

func TestEndingWithCancelFlowQueuesAJobInTheSameTransaction(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	endpoint := seedEndpoint(t, db, "C.0123456789abcdef", "web-01")
	col := newCollection(t, db, c.ID, endpoint.ID)
	setFlow(t, db, col.ID, "F.BBBBBBBBBBBBB")
	msg := "The endpoint did not connect within 15 minutes, so the collection was stopped."
	if _, changed, err := db.UpdateCollection(ctx, col.ID, ledger.CollectionChange{
		From: ledger.ActiveStatuses, Status: ledger.StatusExpired, Message: &msg, CancelFlow: true}); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if jobs := cancelJobs(t, db); len(jobs) != 1 || jobs[0].FlowID != "F.BBBBBBBBBBBBB" {
		t.Fatalf("cancel jobs = %+v", jobs)
	}
	// Without the flag no job is queued (the flow ended on its own).
	col2 := newCollection(t, db, c.ID, endpoint.ID)
	setFlow(t, db, col2.ID, "F.CCCCCCCCCCCCC")
	done := "Collected 0 items"
	if _, changed, err := db.UpdateCollection(ctx, col2.ID, ledger.CollectionChange{From: ledger.ActiveStatuses, Status: ledger.StatusFailed, Message: &done}); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if n := len(cancelJobs(t, db)); n != 1 {
		t.Errorf("cancel jobs = %d, want 1", n)
	}
}

func TestAttachFlowToAClosedCollectionKeepsTheFlowAndQueuesACancel(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	endpoint := seedEndpoint(t, db, "C.0123456789abcdef", "web-01")
	col := newCollection(t, db, c.ID, endpoint.ID)
	if _, changed, err := db.CancelCollection(ctx, col.ID, "operator"); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if err := db.AttachFlowToClosedCollection(ctx, col.ID, "F.DDDDDDDDDDDDD"); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetCollection(ctx, col.ID)
	if got.FlowID == nil || *got.FlowID != "F.DDDDDDDDDDDDD" || got.Status != ledger.StatusCancelled {
		t.Fatalf("collection = %+v", got)
	}
	if jobs := cancelJobs(t, db); len(jobs) != 1 || jobs[0].FlowID != "F.DDDDDDDDDDDDD" {
		t.Fatalf("cancel jobs = %+v", jobs)
	}
	// It does not replace a flow id that is already there, and does nothing for an active collection.
	if err := db.AttachFlowToClosedCollection(ctx, col.ID, "F.EEEEEEEEEEEEE"); err != nil {
		t.Fatal(err)
	}
	got, _ = db.GetCollection(ctx, col.ID)
	if *got.FlowID != "F.DDDDDDDDDDDDD" {
		t.Errorf("the flow id was replaced: %s", *got.FlowID)
	}
}

// Security review item 6: the intent to start a flow is recorded before the flow is started.
func TestStartIntentIsRecordedOnceAndOnlyForAnOpenCollectionWithoutAFlow(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	endpoint := seedEndpoint(t, db, "C.0123456789abcdef", "web-01")
	col := newCollection(t, db, c.ID, endpoint.ID)
	first, already, err := db.MarkStartIntent(ctx, col.ID)
	if err != nil || first.IsZero() || already {
		t.Fatal(first, already, err)
	}
	time.Sleep(5 * time.Millisecond)
	again, already, err := db.MarkStartIntent(ctx, col.ID)
	if err != nil || !again.Equal(first) || !already {
		t.Fatalf("the intent moved or was not reported as known: %v then %v (%v %v)", first, again, already, err)
	}
	if _, changed, err := db.CancelCollection(ctx, col.ID, "operator"); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if _, _, err := db.MarkStartIntent(ctx, col.ID); !errors.Is(err, ledger.ErrCollectionClosed) {
		t.Errorf("a closed collection: err = %v, want ErrCollectionClosed", err)
	}
}

// Security review item 7: a job that is out of attempts ends its collection as
// failed, in the same transaction, with an event and an audit row.
func TestFailCollectJobEndsTheCollectionInOneTransaction(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	endpoint := seedEndpoint(t, db, "C.0123456789abcdef", "web-01")
	col := newCollection(t, db, c.ID, endpoint.ID)
	setFlow(t, db, col.ID, "F.FFFFFFFFFFFFF")
	job, err := db.ClaimJob(ctx, []string{ledger.JobCollect}, "w1")
	if err != nil || job == nil {
		t.Fatal(job, err)
	}
	events := count(t, db, `SELECT count(*) FROM case_events WHERE case_id = $1`, c.ID)
	audits := count(t, db, `SELECT count(*) FROM audit_log WHERE action = 'collection.failed'`)
	if err := db.FailCollectJob(ctx, job.ID, "w1", "too many attempts"); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetCollection(ctx, col.ID)
	if got.Status != ledger.StatusFailed || !strings.Contains(got.Message, "Start a new collection") || got.FinishedAt == nil {
		t.Fatalf("collection = %s %q", got.Status, got.Message)
	}
	if n := count(t, db, `SELECT count(*) FROM jobs WHERE id = $1 AND status = 'failed'`, job.ID); n != 1 {
		t.Errorf("the job is not failed")
	}
	if n := count(t, db, `SELECT count(*) FROM case_events WHERE case_id = $1`, c.ID); n != events+2 {
		t.Errorf("case events %d -> %d, want collection update and graph invalidation", events, n)
	}
	if n := count(t, db, `SELECT count(*) FROM audit_log WHERE action = 'collection.failed'`); n != audits+1 {
		t.Errorf("audit rows %d -> %d, want one more", audits, n)
	}
	if jobs := cancelJobs(t, db); len(jobs) != 1 || jobs[0].FlowID != "F.FFFFFFFFFFFFF" {
		t.Errorf("the flow must be cancelled too: %+v", jobs)
	}
}

// A job that kills its worker again and again is failed by the next claim, and
// its collection ends with it.
func TestAPoisonJobFailsItsCollectionWhenItIsClaimed(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	oldAttempts, oldVisibility := ledger.MaxJobAttempts, ledger.JobVisibilityTimeout
	ledger.MaxJobAttempts, ledger.JobVisibilityTimeout = 2, 50*time.Millisecond
	defer func() { ledger.MaxJobAttempts, ledger.JobVisibilityTimeout = oldAttempts, oldVisibility }()

	c, _ := seedCase(t, db)
	endpoint := seedEndpoint(t, db, "C.0123456789abcdef", "web-01")
	col := newCollection(t, db, c.ID, endpoint.ID)
	for i := 0; i < 2; i++ { // the worker dies after each claim, so the lease runs out
		job, err := db.ClaimJob(ctx, []string{ledger.JobCollect}, "dying")
		if err != nil || job == nil {
			t.Fatalf("claim %d: %v %v", i, job, err)
		}
		time.Sleep(80 * time.Millisecond)
	}
	if job, err := db.ClaimJob(ctx, []string{ledger.JobCollect}, "next"); err != nil || job != nil {
		t.Fatalf("a poison job was claimed again: %v %v", job, err)
	}
	got, _ := db.GetCollection(ctx, col.ID)
	if got.Status != ledger.StatusFailed || !strings.Contains(got.Message, "Start a new collection") {
		t.Fatalf("collection = %s %q, want failed with a plain message", got.Status, got.Message)
	}
	if n := count(t, db, `SELECT count(*) FROM audit_log WHERE action = 'collection.failed' AND object_id = $1`, col.ID); n != 1 {
		t.Errorf("audit rows for the failure = %d, want 1", n)
	}
	if n := count(t, db, `SELECT count(*) FROM case_events WHERE case_id = $1 AND type = 'collection.updated'`, c.ID); n < 2 {
		t.Errorf("collection events = %d, want the failure among them", n)
	}
}

// Security review item 12: the message must not name another case.
func TestActiveElsewhereErrorDoesNotNameTheOtherCase(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	endpoint := seedEndpoint(t, db, "C.0123456789abcdef", "web-01")
	newCollection(t, db, c.ID, endpoint.ID)
	other, err := db.CreateCase(ctx, seedOperator2(t, db), "operator", "Other")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = db.CreateCollection(ctx, ledger.NewCollection{CaseID: other.ID, EndpointID: endpoint.ID, Profile: "triage-linux", Limits: testLimits, Actor: "operator"})
	var elsewhere *ledger.ActiveElsewhereError
	if !errors.As(err, &elsewhere) {
		t.Fatalf("err = %v, want ActiveElsewhereError", err)
	}
	if strings.Contains(err.Error(), c.Ref) {
		t.Errorf("the error names the other case %s: %v", c.Ref, err)
	}
}
