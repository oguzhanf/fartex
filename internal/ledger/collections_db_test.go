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

var testLimits = json.RawMessage(`{"timeout_seconds":900,"max_bytes":1073741824,"cpu_percent":25}`)

func seedEndpoint(t *testing.T, db *ledger.DB, clientID, hostname string) ledger.Endpoint {
	t.Helper()
	err := db.UpsertEndpoints(context.Background(), []ledger.EndpointInput{
		{ClientID: clientID, Hostname: hostname, OS: "linux", LastSeen: time.Now().UTC(), Raw: json.RawMessage(`{"client_id":"` + clientID + `"}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	list, err := db.ListEndpoints(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		if e.ClientID == clientID {
			return e
		}
	}
	t.Fatal("endpoint not listed")
	return ledger.Endpoint{}
}

func newCollection(t *testing.T, db *ledger.DB, caseID, endpointID string) ledger.Collection {
	t.Helper()
	c, created, err := db.CreateCollection(context.Background(), ledger.NewCollection{
		CaseID: caseID, EndpointID: endpointID, Profile: "triage-linux", Limits: testLimits, Actor: "operator"})
	if err != nil || !created {
		t.Fatalf("CreateCollection = %+v created=%v err=%v", c, created, err)
	}
	return c
}

func TestM4GraphHistoryCompletenessEndpointMetadata(t *testing.T) {
	r := ledgertest.OpenRoles(t)
	c, _ := seedCase(t, r.Owner)
	e := seedEndpoint(t, r.Collector, "C.0123456789abcdef", "web-01")
	newCollection(t, r.API, c.ID, e.ID)
	check := func(rev ledger.GraphRevision, hostname string) {
		t.Helper()
		view, err := r.API.GraphAt(t.Context(), c.ID, c.CreatedBy, rev)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range view.Nodes {
			if n.ID == "endpoint:"+e.ID && n.Label == hostname && n.LastSeen == nil {
				return
			}
		}
		t.Fatalf("revision %d missing endpoint %q: %+v", rev, hostname, view.Nodes)
	}
	before := ledger.GraphRevision(count(t, r.Owner, `SELECT count(*) FROM graph_revisions WHERE case_id=$1`, c.ID))
	seedEndpoint(t, r.Collector, e.ClientID, "web-01")
	seedEndpoint(t, r.Collector, e.ClientID, "renamed")
	check(before, "web-01")
	check(before+1, "renamed")
	if n := count(t, r.Owner, `SELECT count(*) FROM graph_revisions WHERE case_id=$1`, c.ID); n != int(before)+1 {
		t.Fatalf("heartbeat and rename committed %d revisions, want one", n-int(before))
	}
}

func TestUpsertEndpointsKeepsIdentityAndStoresHostileTextAsData(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	first := seedEndpoint(t, db, "C.0123456789abcdef", "web-01")
	hostile := "../../etc/passwd<script>\x00\n'; DROP TABLE cases;--\xff"
	if err := db.UpsertEndpoints(ctx, []ledger.EndpointInput{{
		ClientID: "C.0123456789abcdef", Hostname: hostile, OS: "windows", LastSeen: first.LastSeenAt.Add(time.Minute), Raw: json.RawMessage(`{}`)}}); err != nil {
		t.Fatalf("a hostile host name must be stored as data: %v", err)
	}
	got, err := db.GetEndpoint(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != first.ID || !got.FirstSeenAt.Equal(first.FirstSeenAt) || !got.LastSeenAt.After(first.LastSeenAt) || got.OS != "windows" {
		t.Errorf("endpoint after update = %+v, first = %+v", got, first)
	}
	if strings.ContainsRune(got.Hostname, 0) || !strings.Contains(got.Hostname, "../../etc/passwd<script>") || !strings.Contains(got.Hostname, "DROP TABLE cases") {
		t.Errorf("host name = %q: the text must be kept, without NUL or invalid bytes", got.Hostname)
	}
	if n := count(t, db, `SELECT count(*) FROM endpoints`); n != 1 {
		t.Errorf("endpoints = %d, want 1", n)
	}
	if _, err := db.GetEndpoint(ctx, ledger.NewID()); !errors.Is(err, ledger.ErrNotFound) {
		t.Errorf("unknown endpoint: err = %v", err)
	}
}

func TestCreateCollectionWritesEverythingInOneTransaction(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	endpoint := seedEndpoint(t, db, "C.0123456789abcdef", "web-01")
	col := newCollection(t, db, c.ID, endpoint.ID)
	if col.Status != "queued" || col.FlowID != nil || col.EndpointHostname != "web-01" || col.RequestedBy != "operator" {
		t.Fatalf("collection = %+v", col)
	}
	if n := count(t, db, `SELECT count(*) FROM jobs WHERE kind = 'collector.collect' AND status = 'queued' AND payload->>'collection_id' = $1 AND case_id = $2`, col.ID, c.ID); n != 1 {
		t.Errorf("collect jobs = %d, want 1", n)
	}
	if n := count(t, db, `SELECT count(*) FROM audit_log WHERE action = 'collection.requested' AND object_id = $1`, col.ID); n != 1 {
		t.Errorf("audit rows = %d, want 1", n)
	}
	if n := count(t, db, `SELECT count(*) FROM case_events WHERE type = 'collection.updated' AND case_id = $1 AND payload->>'collection_id' = $2 AND payload->>'status' = 'queued'`, c.ID, col.ID); n != 1 {
		t.Errorf("case events = %d, want 1", n)
	}
	// A failure after the rows were written leaves nothing behind: an unknown endpoint.
	if _, _, err := db.CreateCollection(ctx, ledger.NewCollection{CaseID: c.ID, EndpointID: ledger.NewID(), Profile: "p", Limits: testLimits, Actor: "operator"}); !errors.Is(err, ledger.ErrNotFound) {
		t.Errorf("unknown endpoint: err = %v, want ErrNotFound", err)
	}
	if n := count(t, db, `SELECT count(*) FROM jobs WHERE kind = 'collector.collect'`); n != 1 {
		t.Errorf("jobs after a refused request = %d, want 1", n)
	}
}

// Review Focus 7: the same collection requested twice.
func TestSecondRequestReturnsTheActiveCollection(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	endpoint := seedEndpoint(t, db, "C.0123456789abcdef", "web-01")
	first := newCollection(t, db, c.ID, endpoint.ID)
	again, created, err := db.CreateCollection(ctx, ledger.NewCollection{CaseID: c.ID, EndpointID: endpoint.ID, Profile: "triage-linux", Limits: testLimits, Actor: "operator"})
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("second request = %+v created=%v err=%v, want the first one", again, created, err)
	}
	if n := count(t, db, `SELECT count(*) FROM collections`); n != 1 {
		t.Errorf("collections = %d, want 1", n)
	}
	if n := count(t, db, `SELECT count(*) FROM jobs WHERE kind = 'collector.collect'`); n != 1 {
		t.Errorf("jobs = %d, want 1", n)
	}
	// Another case asking for the same endpoint and profile is told who holds it.
	other, err := db.CreateCase(ctx, seedOperator2(t, db), "operator", "Other")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = db.CreateCollection(ctx, ledger.NewCollection{CaseID: other.ID, EndpointID: endpoint.ID, Profile: "triage-linux", Limits: testLimits, Actor: "operator"})
	var elsewhere *ledger.ActiveElsewhereError
	if !errors.As(err, &elsewhere) || strings.Contains(err.Error(), c.Ref) {
		t.Fatalf("other case: err = %v, want ActiveElsewhereError that does not name %s", err, c.Ref)
	}
	// A different profile is a different collection.
	if _, created, err := db.CreateCollection(ctx, ledger.NewCollection{CaseID: c.ID, EndpointID: endpoint.ID, Profile: "other", Limits: testLimits, Actor: "operator"}); err != nil || !created {
		t.Errorf("other profile: created=%v err=%v", created, err)
	}
	// After a cancel the same request makes a new collection.
	if _, changed, err := db.CancelCollection(ctx, first.ID, "operator"); err != nil || !changed {
		t.Fatalf("cancel: changed=%v err=%v", changed, err)
	}
	third, created, err := db.CreateCollection(ctx, ledger.NewCollection{CaseID: c.ID, EndpointID: endpoint.ID, Profile: "triage-linux", Limits: testLimits, Actor: "operator"})
	if err != nil || !created || third.ID == first.ID {
		t.Errorf("after cancel: %+v created=%v err=%v", third, created, err)
	}
}

func TestUpdateCollectionIsCompareAndSet(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	endpoint := seedEndpoint(t, db, "C.0123456789abcdef", "web-01")
	col := newCollection(t, db, c.ID, endpoint.ID)
	flow := "F.ABC123"
	msg := "Waiting for the endpoint"
	got, changed, err := db.UpdateCollection(ctx, col.ID, ledger.CollectionChange{
		From: []string{"queued", "waiting_endpoint"}, Status: "waiting_endpoint", FlowID: &flow, Message: &msg})
	if err != nil || !changed || got.Status != "waiting_endpoint" || got.FlowID == nil || *got.FlowID != flow {
		t.Fatalf("update = %+v changed=%v err=%v", got, changed, err)
	}
	// The same change again writes nothing: no new event.
	events := count(t, db, `SELECT count(*) FROM case_events WHERE type = 'collection.updated'`)
	if _, changed, err := db.UpdateCollection(ctx, col.ID, ledger.CollectionChange{
		From: []string{"waiting_endpoint"}, Status: "waiting_endpoint", FlowID: &flow, Message: &msg}); err != nil || changed {
		t.Fatalf("repeat: changed=%v err=%v, want no change", changed, err)
	}
	if n := count(t, db, `SELECT count(*) FROM case_events WHERE type = 'collection.updated'`); n != events {
		t.Errorf("a repeated update wrote an event (%d, was %d)", n, events)
	}
	running, changed, err := db.UpdateCollection(ctx, col.ID, ledger.CollectionChange{From: []string{"waiting_endpoint"}, Status: "running"})
	if err != nil || !changed || running.StartedAt == nil {
		t.Fatalf("running = %+v changed=%v err=%v: started_at must be set", running, changed, err)
	}
	// The analyst cancels. A worker that still thinks the collection runs cannot overwrite that.
	if _, changed, err := db.CancelCollection(ctx, col.ID, "operator"); err != nil || !changed {
		t.Fatal(changed, err)
	}
	done, changed, err := db.UpdateCollection(ctx, col.ID, ledger.CollectionChange{From: []string{"running", "transferring"}, Status: "done"})
	if err != nil || changed || done.Status != "cancelled" || done.FinishedAt == nil {
		t.Fatalf("after cancel: %+v changed=%v err=%v, want status cancelled and unchanged", done, changed, err)
	}
	// Cancelling a finished collection is not an error and changes nothing.
	again, changed, err := db.CancelCollection(ctx, col.ID, "operator")
	if err != nil || changed || again.Status != "cancelled" {
		t.Errorf("second cancel: %+v changed=%v err=%v", again, changed, err)
	}
	if n := count(t, db, `SELECT count(*) FROM audit_log WHERE object_type = 'collection' AND object_id = $1`, col.ID); n < 4 {
		t.Errorf("audit rows = %d, want one for each change", n)
	}
	if _, _, err := db.UpdateCollection(ctx, ledger.NewID(), ledger.CollectionChange{From: []string{"queued"}, Status: "running"}); !errors.Is(err, ledger.ErrNotFound) {
		t.Errorf("unknown collection: err = %v", err)
	}
	list, err := db.ListCollections(ctx, c.ID)
	if err != nil || len(list) != 1 || list[0].EndpointHostname != "web-01" {
		t.Errorf("list = %+v err = %v", list, err)
	}
}

func collectedMeta(path string) ledger.EvidenceMeta {
	return ledger.EvidenceMeta{
		Kind: "collected_file", OriginalName: path, Actor: "collector",
		Source: json.RawMessage(`{"collector":"velociraptor","endpoint":"web-01","flow_id":"F.ABC123","original_path":` + quote(path) + `,"reported_sha256":"x"}`),
	}
}

func quote(s string) string { data, _ := json.Marshal(s); return string(data) }

// Review Focus 4: duplicate execution after a crash stores nothing twice.
func TestAddCollectedFileStoresOnceAndCountsIt(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	endpoint := seedEndpoint(t, db, "C.0123456789abcdef", "web-01")
	col := newCollection(t, db, c.ID, endpoint.ID)
	if _, _, err := db.UpdateCollection(ctx, col.ID, ledger.CollectionChange{From: []string{"queued"}, Status: "transferring"}); err != nil {
		t.Fatal(err)
	}
	hostile := "/tmp/../../etc/passwd\n<script>"
	item, created, err := db.AddCollectedFile(ctx, col.ID, "fs:/clients/a/"+hostile, collectedMeta(hostile), hashOf("one"), 3)
	if err != nil || !created || item.Kind != "collected_file" || item.OriginalName != hostile {
		t.Fatalf("first add = %+v created=%v err=%v", item, created, err)
	}
	// The collector crashed after the commit and runs the same file again.
	again, created, err := db.AddCollectedFile(ctx, col.ID, "fs:/clients/a/"+hostile, collectedMeta(hostile), hashOf("one"), 3)
	if err != nil || created || again.ID != item.ID {
		t.Fatalf("second add = %+v created=%v err=%v, want the first item and created=false", again, created, err)
	}
	if n := count(t, db, `SELECT count(*) FROM evidence`); n != 1 {
		t.Errorf("evidence rows = %d, want 1", n)
	}
	if n := count(t, db, `SELECT count(*) FROM custody_events`); n != 1 {
		t.Errorf("custody entries = %d, want 1 (received); a rerun must not add a duplicate_add", n)
	}
	// The same bytes under another path are another file of the collection, held once in the case.
	other, created, err := db.AddCollectedFile(ctx, col.ID, "fs:/clients/a/other", collectedMeta("/other"), hashOf("one"), 3)
	if err != nil || created || other.ID != item.ID {
		t.Fatalf("same content: %+v created=%v err=%v", other, created, err)
	}
	if err := db.FailCollectedFile(ctx, col.ID, "fs:/clients/a/bad", "/bad", "The hash did not match."); err != nil {
		t.Fatal(err)
	}
	if err := db.FailCollectedFile(ctx, col.ID, "fs:/clients/a/bad", "/bad", "The hash did not match."); err != nil {
		t.Fatalf("repeating a failure must not error: %v", err)
	}
	total := 5
	if _, _, err := db.UpdateCollection(ctx, col.ID, ledger.CollectionChange{From: []string{"transferring"}, Status: "transferring", FilesTotal: &total}); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetCollection(ctx, col.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Stats.FilesDone != 2 || got.Stats.FilesFailed != 1 || got.Stats.FilesTotal != 5 || got.Stats.BytesDone != 6 {
		t.Errorf("stats = %+v, want 2 done, 1 failed, 5 total, 6 bytes", got.Stats)
	}
	files, err := db.CollectionFiles(ctx, col.ID)
	if err != nil || len(files) != 3 || files["fs:/clients/a/bad"].Status != "failed" || files["fs:/clients/a/bad"].Reason == "" {
		t.Errorf("files = %+v err = %v", files, err)
	}
	// A cancelled collection takes no more files.
	if _, _, err := db.CancelCollection(ctx, col.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.AddCollectedFile(ctx, col.ID, "fs:/late", collectedMeta("/late"), hashOf("late"), 4); !errors.Is(err, ledger.ErrCollectionClosed) {
		t.Errorf("late file: err = %v, want ErrCollectionClosed", err)
	}
}

func TestAddCollectedFileIsOneTransaction(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	c, _ := seedCase(t, db)
	endpoint := seedEndpoint(t, db, "C.0123456789abcdef", "web-01")
	col := newCollection(t, db, c.ID, endpoint.ID)
	// An invalid hash is refused before anything is written.
	if _, _, err := db.AddCollectedFile(ctx, col.ID, "k", collectedMeta("/a"), "not-a-hash", 1); err == nil {
		t.Fatal("an invalid hash must be refused")
	}
	if n := count(t, db, `SELECT count(*) FROM collection_files`); n != 0 {
		t.Errorf("collection_files = %d, want 0", n)
	}
	// A failure inside the transaction (an overlong key is fine; force one with a closed audit table)
	mustExec(t, db, `ALTER TABLE collection_files RENAME TO collection_files_gone`)
	if _, _, err := db.AddCollectedFile(ctx, col.ID, "k", collectedMeta("/a"), hashOf("x"), 1); err == nil {
		t.Fatal("expected a database error")
	}
	mustExec(t, db, `ALTER TABLE collection_files_gone RENAME TO collection_files`)
	for _, table := range []string{"evidence", "custody_events"} {
		if n := count(t, db, `SELECT count(*) FROM `+table); n != 0 {
			t.Errorf("%s rows = %d after a failed add, want 0", table, n)
		}
	}
}

func TestCollectorState(t *testing.T) {
	db := ledgertest.Open(t)
	ctx := context.Background()
	state, err := db.GetCollectorState(ctx)
	if err != nil || state.Reachable || state.Since != nil || state.Heartbeat != nil {
		t.Fatalf("empty state = %+v err = %v", state, err)
	}
	if err := db.SetCollectorState(ctx, true); err != nil {
		t.Fatal(err)
	}
	up, _ := db.GetCollectorState(ctx)
	if !up.Reachable || up.Since == nil || up.Heartbeat == nil {
		t.Fatalf("up = %+v", up)
	}
	time.Sleep(20 * time.Millisecond)
	if err := db.SetCollectorState(ctx, true); err != nil {
		t.Fatal(err)
	}
	same, _ := db.GetCollectorState(ctx)
	if !same.Since.Equal(*up.Since) || !same.Heartbeat.After(*up.Heartbeat) {
		t.Errorf("a repeat must keep since and move the heartbeat: %+v then %+v", up, same)
	}
	if err := db.SetCollectorState(ctx, false); err != nil {
		t.Fatal(err)
	}
	down, _ := db.GetCollectorState(ctx)
	if down.Reachable || !down.Since.After(*up.Since) {
		t.Errorf("down = %+v: since must move when the state changes", down)
	}
}
