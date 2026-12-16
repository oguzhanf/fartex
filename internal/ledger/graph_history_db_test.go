package ledger_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestM4GraphHistoryCompleteness(t *testing.T) {
	ctx := context.Background()
	db := ledgertest.OpenUnmigrated(t)
	if _, err := ledger.MigrateTo(ctx, db.Pool, 24); err != nil {
		t.Fatal(err)
	}
	fixtureAppendFunctions(t, db)
	c, actor := seedCase(t, db)
	endpoint := seedEndpoint(t, db, "C.0123456789abcdef", "web-01")
	col := newCollection(t, db, c.ID, endpoint.ID)
	if _, err := ledger.MigrateTo(ctx, db.Pool, 25); err != nil {
		t.Fatal(err)
	}
	read := func(at ledger.GraphRevision) ledger.GraphSnapshot {
		t.Helper()
		s, err := db.GraphAt(ctx, c.ID, actor.ID, at)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range s.Nodes {
			if n.Progress != nil || n.Connected != nil || (n.Kind == ledger.NodeEndpoint && n.LastSeen != nil) {
				t.Fatalf("live state leaked into revision %d: %+v", s.Revision, n)
			}
		}
		return s
	}
	old := read(1)
	if old.Revision != 1 || !old.Reconstructed || old.CaseStatus != "open" || len(old.Nodes) != 2 ||
		len(old.Edges) != 1 || old.Edges[0].Kind != ledger.EdgeCollectedFrom ||
		len(old.Coverage) != 1 || old.Coverage[0].SourceID != "collection:"+col.ID || old.Coverage[0].State != "queued" {
		t.Fatalf("incomplete checkpoint: %+v", old)
	}
	if _, changed, err := db.UpdateCollection(ctx, col.ID, ledger.CollectionChange{From: []string{"queued"}, Status: "transferring"}); err != nil || !changed {
		t.Fatalf("collection change: %v %v", changed, err)
	}
	db.SetEvtxCheck(func(context.Context, string) (bool, error) { return true, nil })
	store := func(key string) (ledger.EvidenceItem, bool, error) {
		return db.AddCollectedFile(ctx, col.ID, key, collectedMeta(key), hashOf(key), 12)
	}
	log, created, err := store("Security.evtx")
	if err != nil || !created {
		t.Fatalf("first file: %v %v", created, err)
	}
	run := begin(t, db, log.ID)
	before := read(0).Revision
	m := match("history", 17, "web-01")
	start, done := make(chan struct{}), make(chan error, 2)
	go func() {
		<-start
		_, _, err := store("second.evtx")
		done <- err
	}()
	go func() {
		<-start
		_, err := db.AddDetectionMatches(ctx, run.ID, []ledger.DetectionMatch{m}, 50000)
		done <- err
	}()
	close(start)
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if got := read(0).Revision; got != before+2 {
		t.Fatalf("concurrent commits moved revision from %d to %d", before, got)
	}
	if _, created, err := store("second.evtx"); err != nil || created {
		t.Fatalf("retry: %v %v", created, err)
	}
	add(t, db, run.ID, m)
	if err := db.SetCaseStatus(ctx, c.ID, actor.ID, "contained"); err != nil {
		t.Fatal(err)
	}
	head := read(0)
	if head.Revision != before+3 || head.CaseStatus != "contained" {
		t.Fatalf("retry or status revision: %+v", head)
	}
	kinds := map[string]int{}
	for _, n := range head.Nodes {
		kinds[n.Kind]++
		if n.Kind == ledger.NodeCollection && n.Status != "transferring" {
			t.Fatalf("stale collection: %+v", n)
		}
		if n.Kind == ledger.NodeFinding && (n.Count == nil || *n.Count != 1) {
			t.Fatalf("unexpected finding count: %+v", n)
		}
	}
	for _, e := range head.Edges {
		kinds[e.Kind]++
	}
	for kind, want := range map[string]int{"endpoint": 1, "collection": 1, "evidence": 2, "finding": 1, "entity": 1,
		"collected_from": 1, "produced": 2, "supports": 1, "involves": 1} {
		if kinds[kind] != want {
			t.Errorf("%s count = %d, want %d", kind, kinds[kind], want)
		}
	}
	var updated bool
	for _, cov := range head.Coverage {
		if cov.SourceID == "collection:"+col.ID && cov.State == "transferring" {
			updated = true
		}
	}
	if !updated {
		t.Fatalf("missing updated coverage: %+v", head.Coverage)
	}
	// Fail at commit, after the revision and the invalidation have been written.
	mustExec(t, db, `CREATE FUNCTION reject_revision() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'forced rollback'; END $$`)
	mustExec(t, db, `CREATE CONSTRAINT TRIGGER force_rollback AFTER INSERT ON graph_revisions
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_revision()`)
	if _, _, err := store("rolled-back.evtx"); err == nil {
		t.Fatal("expected a commit failure")
	}
	seedEndpoint(t, db, endpoint.ClientID, "web-01")
	if !reflect.DeepEqual(old, read(1)) || !reflect.DeepEqual(head, read(0)) || !reflect.DeepEqual(head, read(head.Revision)) {
		t.Fatal("rollback, heartbeat or a later revision changed retained history")
	}
	if got := count(t, db, `SELECT count(*) FROM case_events WHERE case_id=$1 AND type='graph.changed' AND payload='{}'::jsonb`, c.ID); got != int(head.Revision) {
		t.Fatalf("payload-free invalidations = %d, want %d", got, head.Revision)
	}
	if _, err := db.GraphAt(ctx, c.ID, actor.ID, head.Revision+1); err == nil {
		t.Fatal("read an uncommitted revision")
	}
	mustExec(t, db, `DROP TRIGGER force_rollback ON graph_revisions`)
	mustExec(t, db, `SELECT graph_capture($1,$2,clock_timestamp(),
		jsonb_build_object('RemoveNodeIDs',jsonb_build_array($3::text)))`, c.ID, actor.ID, "endpoint:"+endpoint.ID)
	after := read(0)
	if after.Revision != head.Revision+1 || len(after.Nodes) != len(head.Nodes)-1 || len(after.Edges) != len(head.Edges)-1 ||
		!reflect.DeepEqual(head, read(head.Revision)) {
		t.Fatal("node tombstone did not remove exactly its node and dangling provenance at the new revision")
	}
	t.Run("retry older ruleset", func(t *testing.T) {
		finish := func(id, status string) {
			t.Helper()
			if err := db.FinishDetection(ctx, id, status, "", nil); err != nil {
				t.Fatal(err)
			}
		}
		finish(run.ID, ledger.RunFailed)
		newer, _, err := db.BeginDetection(ctx, log.ID, testEngine, testEngineV, "newer-rules")
		if err != nil {
			t.Fatal(err)
		}
		finish(newer.ID, ledger.RunDone)
		done := read(0).Revision
		if resumed := begin(t, db, log.ID); resumed.ID != run.ID {
			t.Fatalf("expected retry of %s, got %s", run.ID, resumed.ID)
		}
		finish(run.ID, ledger.RunPartial)
		if got := read(0).Revision; got != done+2 {
			t.Fatalf("older run transitions moved head from %d to %d", done, got)
		}
		for offset, state := range []string{ledger.RunFailed, ledger.RunRunning, ledger.RunPartial} {
			s := read(done + ledger.GraphRevision(offset))
			status := ""
			for _, n := range s.Nodes {
				if n.ID == "evidence:"+log.ID {
					status = n.Status
				}
			}
			states := make(map[string]string)
			for _, cov := range s.Coverage {
				if len(cov.Evidence) == 1 && cov.Evidence[0].EvidenceID == log.ID {
					states[cov.SourceID] = cov.State
				}
			}
			if states["detection:"+run.ID] != state || states["detection:"+newer.ID] != ledger.RunDone ||
				(state == ledger.RunRunning && status != ledger.RunRunning) || (offset == 0 && status != ledger.RunDone) {
				t.Fatalf("revision %d evidence=%q run states=%v", s.Revision, status, states)
			}
		}
	})
	mustExec(t, db, `INSERT INTO analysis_sources(case_id,evidence_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, c.ID, log.ID)
	mustExec(t, db, `UPDATE analysis_sources SET enabled=false WHERE evidence_id=$1`, log.ID)
	for _, cov := range read(0).Coverage {
		for _, ref := range cov.Evidence {
			if ref.EvidenceID == log.ID {
				t.Fatalf("retained coverage leaked revoked evidence: %+v", cov)
			}
		}
	}
	for _, n := range read(head.Revision).Nodes {
		if n.ID == "evidence:"+log.ID || n.Kind == ledger.NodeFinding || n.Kind == ledger.NodeEntity {
			t.Fatalf("revoked evidence still visible in history: %+v", n)
		}
	}
	t.Run("assertion tombstone and writer scope", func(t *testing.T) {
		r := ledgertest.OpenRoles(t)
		c, a := assertionFixture(t, r.Owner)
		at := recordAssertion(t, r.API, c, a)
		remove := `SELECT graph_capture($1,$2,clock_timestamp(),
			jsonb_build_object('RemoveAssertionIDs',jsonb_build_array($3::text)))`
		for _, writer := range []*ledger.DB{r.Collector, r.Detect, r.API} {
			if _, err := writer.Exec(ctx, remove, c.ID, "detect", a.ID); err == nil {
				t.Fatal("runtime role wrote a raw tombstone")
			}
		}
		mustExec(t, r.Owner, remove, c.ID, c.CreatedBy, a.ID)
		before, err := r.API.GraphAt(ctx, c.ID, c.CreatedBy, at)
		if err != nil || len(before.Assertions) != 1 || len(before.Edges) != 1 || before.Assertions[0].ID != a.ID {
			t.Fatalf("assertion before deletion: %+v %v", before, err)
		}
		after, err := r.API.GraphAt(ctx, c.ID, c.CreatedBy, 0)
		if err != nil || after.Revision != at+1 || len(after.Assertions) != 0 || len(after.Edges) != 0 {
			t.Fatalf("assertion after deletion: %+v %v", after, err)
		}
		if _, err := r.API.GraphAt(ctx, c.ID, ledger.NewID(), at); err == nil {
			t.Fatal("foreign actor read an old revision")
		}
	})
	t.Run("overlay order and scope", func(t *testing.T) {
		id := "entity:" + ledger.NewID()
		put := func(id, kind, label string) ledger.GraphRevision {
			t.Helper()
			var revision ledger.GraphRevision
			err := db.QueryRow(ctx, `SELECT graph_capture($1,$2,clock_timestamp(),
				jsonb_build_object('Nodes',jsonb_build_array(jsonb_build_object(
					'id',$3::text,'kind',$4::text,'label',$5::text))))`, c.ID, actor.ID, id, kind, label).Scan(&revision)
			if err != nil {
				t.Fatal(err)
			}
			return revision
		}
		check := func(at ledger.GraphRevision, id, want string) {
			t.Helper()
			var got string
			for _, n := range read(at).Nodes {
				if n.ID == id {
					got += n.Label
				}
			}
			if got != want {
				t.Fatalf("revision %d node %s = %q, want %q", at, id, got, want)
			}
		}
		added := put(id, "entity", "first")
		updated := put(id, "entity", "second")
		mustExec(t, db, `SELECT graph_capture($1,$2,clock_timestamp(),
			jsonb_build_object('RemoveNodeIDs',jsonb_build_array($3::text)))`, c.ID, actor.ID, id)
		check(added, id, "first")
		check(updated, id, "second")
		check(0, id, "")
		// A label change cannot bring revoked evidence back into view.
		hidden := "evidence:" + log.ID
		check(put(hidden, "evidence", "hidden"), hidden, "")
		source := "collection:" + col.ID
		custom := put(source, "collection", "overlay")
		if _, changed, err := db.UpdateCollection(ctx, col.ID, ledger.CollectionChange{
			From: []string{"transferring"}, Status: "failed",
		}); err != nil || !changed {
			t.Fatalf("source update: %v %v", changed, err)
		}
		check(custom, source, "overlay")
		check(0, source, col.Profile)
	})
	t.Run("relationship support", func(t *testing.T) {
		a := ledger.AssertionInput{
			SourceID: assertionEntity(t, db, c.ID, "process"), TargetID: assertionEntity(t, db, c.ID, "process"),
			Certainty: "observed", Review: "unreviewed", Predicate: "started",
			Evidence: []ledger.SupportRef{assertionSource(t, db, c)},
		}
		for i := range 3 {
			if i == 2 {
				a.Evidence = []ledger.SupportRef{assertionSource(t, db, c)}
			}
			a.ID, a.IdempotencyKey = ledger.NewID(), ledger.NewID()
			recordAssertion(t, db, c, a)
		}
		view := read(0)
		var matches int
		for _, e := range view.Edges {
			if e.Source == a.SourceID && e.Target == a.TargetID {
				matches++
				if e.SupportCount != 2 || len(e.AssertionIDs) != 3 || e.Count != nil {
					t.Fatalf("shared source counted twice or assertion lost: %+v", e)
				}
			}
		}
		if matches != 1 {
			t.Fatalf("got %d edges for one relationship", matches)
		}
	})
}
