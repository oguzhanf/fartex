package ledger_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func assertionEntity(t *testing.T, db *ledger.DB, caseID, kind string) string {
	t.Helper()
	id := ledger.NewID()
	mustExec(t, db, `INSERT INTO entities(id,case_id,kind,key,display) VALUES ($1,$2,$3,$4,'node')`, id, caseID, kind, id)
	return "entity:" + id
}

func assertionSource(t *testing.T, db *ledger.DB, c ledger.Case) ledger.SupportRef {
	t.Helper()
	e, _, err := db.AddEvidence(context.Background(), c.ID, meta("log"), hashOf(ledger.NewID()), 100)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `INSERT INTO analysis_sources(case_id,evidence_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, c.ID, e.ID)
	mustExec(t, db, `INSERT INTO analysis_readers(case_id,evidence_id,actor_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, c.ID, e.ID, c.CreatedBy)
	return ledger.SupportRef{Kind: "evidence", ObjectID: e.ID, EvidenceID: e.ID, Locator: "sha256:" + e.SHA256}
}

func assertionFixture(t *testing.T, db *ledger.DB) (ledger.Case, ledger.AssertionInput) {
	t.Helper()
	c, _ := seedCase(t, db)
	return c, ledger.AssertionInput{
		ID: ledger.NewID(), IdempotencyKey: ledger.NewID(), Predicate: "started",
		SourceID: assertionEntity(t, db, c.ID, "process"), TargetID: assertionEntity(t, db, c.ID, "process"),
		Certainty: "observed", Review: "unreviewed", Evidence: []ledger.SupportRef{assertionSource(t, db, c)},
	}
}

func recordAssertion(t *testing.T, db *ledger.DB, c ledger.Case, a ledger.AssertionInput) ledger.GraphRevision {
	t.Helper()
	rev, err := db.RecordAssertions(context.Background(), c.ID, c.CreatedBy, []ledger.AssertionInput{a})
	if err != nil || rev <= 0 {
		t.Fatalf("record assertion = %d, %v", rev, err)
	}
	return rev
}

func TestM4AssertionLineage(t *testing.T) {
	ctx := context.Background()
	r := ledgertest.OpenRoles(t)
	c, a := assertionFixture(t, r.Owner)
	other := assertionSource(t, r.Owner, c)
	a.Evidence = append(a.Evidence, a.Evidence[0], other)
	bound := 3 * time.Second
	a.EventTime = analysis.ResolveTime(analysis.TimeInput{Claimed: "2026-01-02T03:04:05+04:00", Basis: "source", ErrorBound: &bound, ObservedAt: t0, IngestedAt: t0})
	a.Certainty = "inferred"
	a.Reason = &ledger.Reasoning{RuleID: "rule", Version: "rev-7", Explanation: "Both records link the same process."}
	first := recordAssertion(t, r.API, c, a)
	if retry := recordAssertion(t, r.API, c, a); retry != first {
		t.Fatal("retry allocated a revision")
	}
	got, err := r.API.ReadAssertion(ctx, c.ID, c.CreatedBy, a.ID, first)
	if err != nil || len(got.Evidence) != 2 || got.SupportCount != 2 || got.Evidence[0] == got.Evidence[1] ||
		!reflect.DeepEqual(got.EventTime, a.EventTime) || !reflect.DeepEqual(got.Reason, a.Reason) ||
		got.RecordedAt.IsZero() || got.ActorID != c.CreatedBy || got.Revision != first {
		t.Fatalf("lineage = %+v, %v", got, err)
	}
	a.Expected, a.Review, a.IdempotencyKey = first, "accepted", ledger.NewID()
	promoted := a
	promoted.Certainty = "observed"
	if _, err := r.API.RecordAssertions(ctx, c.ID, c.CreatedBy, []ledger.AssertionInput{promoted}); err == nil {
		t.Fatal("review promoted inference to observation")
	}
	accepted := recordAssertion(t, r.API, c, a)
	got, err = r.API.ReadAssertion(ctx, c.ID, c.CreatedBy, a.ID, accepted)
	if err != nil || got.Certainty != "inferred" || got.Review != "accepted" {
		t.Fatalf("accepted inference = %+v, %v", got, err)
	}
	possible := a
	possible.ID, possible.IdempotencyKey, possible.Expected = ledger.NewID(), ledger.NewID(), 0
	possible.Review, possible.Certainty, possible.Evidence = "unreviewed", "possible", nil
	possible.Reason = &ledger.Reasoning{RuleID: "rule", Version: "rev-8", Explanation: "Check the common parent process.", Premises: []ledger.SupportRef{other}}
	later := 2 * time.Hour
	possible.EventTime = analysis.ResolveTime(analysis.TimeInput{Claimed: "2026-01-04T03:04:05+04:00", Basis: "source", ErrorBound: &later})
	p := recordAssertion(t, r.API, c, possible)
	resolved, err := r.API.ReadAssertion(ctx, c.ID, c.CreatedBy, possible.ID, p)
	if err != nil || resolved.SupportCount != 1 || resolved.Certainty != "possible" ||
		!analysis.ProvenBefore(got.EventTime, resolved.EventTime) || !reflect.DeepEqual(resolved.Reason, possible.Reason) {
		t.Fatalf("resolved premise or clock bounds lost: %+v, %v", resolved, err)
	}
	for _, certainty := range []ledger.Certainty{"observed", "inferred", "possible"} {
		b := a
		b.ID, b.IdempotencyKey, b.Expected, b.Certainty, b.Evidence = ledger.NewID(), ledger.NewID(), 0, certainty, nil
		for _, reason := range []*ledger.Reasoning{nil, a.Reason, {
			RuleID: "r", Version: "v", Explanation: "Missing citation", Premises: []ledger.SupportRef{{Kind: "occurrence", ObjectID: "999", EvidenceID: other.EvidenceID, Locator: "Security:1"}},
		}} {
			b.Reason = reason
			if _, err := r.API.RecordAssertions(ctx, c.ID, c.CreatedBy, []ledger.AssertionInput{b}); err == nil {
				t.Fatalf("ungrounded %s accepted", certainty)
			}
		}
	}
	mustExec(t, r.Owner, `DELETE FROM analysis_readers WHERE evidence_id=$1`, other.EvidenceID)
	if _, err := r.API.ReadAssertion(ctx, c.ID, c.CreatedBy, a.ID, first); err == nil {
		t.Fatal("historical citation survived grant withdrawal")
	}
}

func TestM4AssertionPredicate(t *testing.T) {
	ctx := context.Background()
	db := ledgertest.Open(t)
	c, a := assertionFixture(t, db)
	rev := recordAssertion(t, db, c, a)
	for _, predicate := range []string{"", "  ", "invented", "runs_as", "connects_to", "is_member_of", "supports"} {
		b := a
		b.ID, b.IdempotencyKey, b.Predicate = ledger.NewID(), ledger.NewID(), predicate
		if _, err := db.RecordAssertions(ctx, c.ID, c.CreatedBy, []ledger.AssertionInput{b}); err == nil {
			t.Errorf("accepted %q between processes", predicate)
		}
		_, err := db.Exec(ctx, `INSERT INTO graph_assertions(case_id,revision,actor_id,assertion_id,idempotency_key,predicate,body)
			SELECT case_id,revision,actor_id,$3,$4,$5,body || jsonb_build_object('ID',$3::text,'IdempotencyKey',$4::text,'Predicate',$5::text)
			FROM graph_assertions WHERE case_id=$1 AND revision=$2`, c.ID, rev, b.ID, b.IdempotencyKey, predicate)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "23514" {
			t.Errorf("direct insert %q expected check violation, got %v", predicate, err)
		}
	}
	for _, p := range [][3]string{{"runs_as", "process", "account"}, {"is_member_of", "account", "account"}, {"connects_to", "process", "address"}} {
		a.ID, a.IdempotencyKey, a.Predicate = ledger.NewID(), ledger.NewID(), p[0]
		a.SourceID, a.TargetID = assertionEntity(t, db, c.ID, p[1]), assertionEntity(t, db, c.ID, p[2])
		recordAssertion(t, db, c, a)
	}
}

func TestM4AssertionRemovedEndpoint(t *testing.T) {
	ctx := context.Background()
	r := ledgertest.OpenRoles(t)
	c, a := assertionFixture(t, r.Owner)
	first := recordAssertion(t, r.API, c, a)
	mustExec(t, r.Owner, `SELECT graph_capture($1,$2,clock_timestamp(),
		jsonb_build_object('RemoveNodeIDs',jsonb_build_array($3::text)))`, c.ID, c.CreatedBy, a.TargetID)
	if _, err := r.API.ReadAssertion(ctx, c.ID, c.CreatedBy, a.ID, 0); !errors.Is(err, ledger.ErrNotFound) {
		t.Fatalf("removed endpoint still available: %v", err)
	}
	correction := a
	correction.IdempotencyKey, correction.Expected, correction.Review = ledger.NewID(), first, "accepted"
	fresh := a
	fresh.ID, fresh.IdempotencyKey = ledger.NewID(), ledger.NewID()
	for _, input := range []ledger.AssertionInput{correction, fresh} {
		if _, err := r.API.RecordAssertions(ctx, c.ID, c.CreatedBy, []ledger.AssertionInput{input}); err == nil {
			t.Fatal("assertion accepted after endpoint removal")
		}
	}
	head, err := r.API.GraphAt(ctx, c.ID, c.CreatedBy, 0)
	if err != nil || head.Revision != first+1 || len(head.Assertions) != 0 {
		t.Fatalf("failed assertion changed graph: %+v, %v", head, err)
	}
	if _, err := r.API.ReadAssertion(ctx, c.ID, c.CreatedBy, a.ID, first); err != nil {
		t.Fatalf("lost original assertion: %v", err)
	}
}

func TestM4AssertionAtomicUpgrade(t *testing.T) {
	ctx := context.Background()
	db := ledgertest.Open(t)
	c, a := assertionFixture(t, db)
	first := recordAssertion(t, db, c, a)
	b := a
	b.ID, b.IdempotencyKey, b.SourceID, b.TargetID = ledger.NewID(), ledger.NewID(), a.TargetID, a.SourceID
	second := recordAssertion(t, db, c, b)
	if got, err := db.ReadAssertion(ctx, c.ID, c.CreatedBy, a.ID, second); err != nil || got.Revision != first {
		t.Fatalf("opposite assertion displaced original: %+v, %v", got, err)
	}
	a.Expected, a.Review = first, "disputed"
	results := make(chan error, 2)
	for range 2 {
		go func(change ledger.AssertionInput) {
			change.IdempotencyKey = ledger.NewID()
			_, err := db.RecordAssertions(ctx, c.ID, c.CreatedBy, []ledger.AssertionInput{change})
			results <- err
		}(a)
	}
	if x, y := <-results, <-results; (x == nil) == (y == nil) {
		t.Fatalf("expected one stale correction, got %v and %v", x, y)
	}
	other, err := db.CreateCase(ctx, c.CreatedBy, "operator", "Other")
	if err != nil {
		t.Fatal(err)
	}
	foreign := assertionSource(t, db, other)
	actor := ledger.NewID()
	mustExec(t, db, `INSERT INTO operators(id,name) VALUES ($1,'other')`, actor)
	state := func() [3]int {
		return [3]int{
			count(t, db, `SELECT count(*) FROM graph_revisions WHERE case_id=$1`, c.ID),
			count(t, db, `SELECT count(*) FROM graph_assertions WHERE case_id=$1`, c.ID),
			count(t, db, `SELECT count(*) FROM case_events WHERE case_id=$1 AND type='graph.changed'`, c.ID),
		}
	}
	before := state()
	b.ID, b.IdempotencyKey = ledger.NewID(), ledger.NewID()
	for _, bad := range []string{"endpoint", "evidence", "locator", "actor", "stale"} {
		in, who := b, c.CreatedBy
		in.ID, in.IdempotencyKey = ledger.NewID(), ledger.NewID()
		switch bad {
		case "endpoint":
			in.TargetID = assertionEntity(t, db, other.ID, "process")
		case "evidence":
			in.Evidence = []ledger.SupportRef{foreign}
		case "locator":
			in.Evidence = []ledger.SupportRef{b.Evidence[0]}
			in.Evidence[0].Locator = foreign.Locator
		case "actor":
			who = actor
		case "stale":
			in = a
			in.IdempotencyKey = ledger.NewID()
		}
		if _, err := db.RecordAssertions(ctx, c.ID, who, []ledger.AssertionInput{b, in}); err == nil || state() != before {
			t.Fatalf("%s accepted or leaked partial state", bad)
		}
	}
	for _, scope := range [][2]string{{other.ID, c.CreatedBy}, {c.ID, actor}, {c.ID, c.CreatedBy}} {
		rev := first
		if scope[0] == c.ID && scope[1] == c.CreatedBy {
			rev += 1000
		}
		if _, err := db.ReadAssertion(ctx, scope[0], scope[1], a.ID, rev); err == nil {
			t.Fatal("out-of-scope read")
		}
	}
	t.Run("legacy", func(t *testing.T) {
		old := ledgertest.OpenUnmigrated(t)
		if _, err := ledger.MigrateTo(ctx, old.Pool, 24); err != nil {
			t.Fatal(err)
		}
		op, cid, e, run, f := ledger.NewID(), ledger.NewID(), ledger.NewID(), ledger.NewID(), ledger.NewID()
		mustExec(t, old, `INSERT INTO operators(id,name) VALUES ($1,'legacy')`, op)
		mustExec(t, old, `INSERT INTO cases(id,ref,title,created_by) VALUES ($1,'C-0001','Legacy',$2)`, cid, op)
		mustExec(t, old, `INSERT INTO evidence(id,case_id,sha256,size_bytes,kind,original_name,source,stored_at,added_by,custody_format)
			VALUES ($1,$2,$3,12,'file','old.evtx','{}','x/y','legacy',2)`, e, cid, hashOf("legacy"))
		mustExec(t, old, `INSERT INTO detection_runs(id,case_id,evidence_id,engine,engine_version,ruleset_version,status)
			VALUES ($1,$2,$3,'chainsaw','2','r1','done')`, run, cid, e)
		mustExec(t, old, `INSERT INTO findings(id,case_id,ref,kind,title,summary,source,created_by,rule_id,run_id,evidence_id)
			VALUES ($1,$2,'F-0001','rule_match','Old','s','{}','detect','r',$3,$4)`, f, cid, run, e)
		mustExec(t, old, `INSERT INTO finding_occurrences(finding_id,case_id,evidence_id,channel,event_id,record_id,fields)
			VALUES ($1,$2,$3,'Security',4688,5,'{}')`, f, cid, e)
		src, dst := assertionEntity(t, old, cid, "process"), assertionEntity(t, old, cid, "process")
		edge := ledger.NewID()
		mustExec(t, old, `INSERT INTO edges(id,case_id,src_entity_id,dst_entity_id,kind,count)
			VALUES ($1,$2,$3,$4,'started',1),($5,$2,$4,$3,'started',1)`, edge, cid, src[len("entity:"):], dst[len("entity:"):], ledger.NewID())
		mustExec(t, old, `INSERT INTO edge_sources(edge_id,evidence_id,channel,record_id) VALUES ($1,$2,'Security',5)`, edge, e)
		aggregate, third := ledger.NewID(), assertionEntity(t, old, cid, "process")
		mustExec(t, old, `INSERT INTO edges(id,case_id,src_entity_id,dst_entity_id,kind,count)
			VALUES ($1,$2,$3,$4,'started',2)`, aggregate, cid, src[len("entity:"):], third[len("entity:"):])
		mustExec(t, old, `INSERT INTO edge_sources(edge_id,evidence_id,channel,record_id)
			VALUES ($1,$2,'Security',6),($1,$2,'Security',7)`, aggregate, e)
		if _, err := ledger.Migrate(ctx, old.Pool); err != nil {
			t.Fatal(err)
		}
		base, err := old.GraphAt(ctx, cid, op, 1)
		if err != nil || len(base.Assertions) != 1 || base.Assertions[0].ID != "legacy:"+edge ||
			len(base.Assertions[0].Evidence) != 1 || base.Assertions[0].Evidence[0].Locator != "Security:5" ||
			len(base.Coverage) != 3 {
			t.Fatalf("legacy source or gap = %+v, %v", base, err)
		}
		var retained, missing, detected bool
		for _, gap := range base.Coverage {
			if gap.SourceID == "detection:"+run && gap.State == "done" {
				detected = true
			}
			if gap.SourceID == "legacy" && gap.State == "gap" {
				missing = true
			}
			if gap.SourceID == "legacy:"+aggregate && gap.State == "gap" && len(gap.Evidence) == 2 &&
				gap.Evidence[0].Locator == "Security:6" && gap.Evidence[1].Locator == "Security:7" {
				retained = true
			}
		}
		if !retained || !missing || !detected {
			t.Fatalf("legacy coverage lost citations, gap or detection status: %+v", base.Coverage)
		}
		var oid string
		if err := old.QueryRow(ctx, `SELECT id::text FROM finding_occurrences WHERE finding_id=$1`, f).Scan(&oid); err != nil {
			t.Fatal(err)
		}
		multi := base.Assertions[0].AssertionInput
		multi.ID, multi.IdempotencyKey = ledger.NewID(), ledger.NewID()
		multi.Evidence = append(multi.Evidence, ledger.SupportRef{Kind: "occurrence", ObjectID: oid, EvidenceID: e, Locator: "Security:5"})
		at := recordAssertion(t, old, ledger.Case{ID: cid, CreatedBy: op}, multi)
		citations, err := old.ReadAssertion(ctx, cid, op, multi.ID, at)
		if err != nil || len(citations.Evidence) != 2 || citations.SupportCount != 1 {
			t.Fatalf("shared source count or audit citations = %+v, %v", citations, err)
		}
		multi.ID, multi.IdempotencyKey = ledger.NewID(), ledger.NewID()
		multi.Evidence[1].EvidenceID = strings.ReplaceAll(e, "-", "")
		if _, err := old.RecordAssertions(ctx, cid, op, []ledger.AssertionInput{multi}); err == nil {
			t.Fatal("alternate UUID spelling counted the same source twice")
		}
		// The legacy match key names the run and rule. It cannot establish
		// which host-specific finding owns an unsampled record.
		wrong := ledger.NewID()
		mustExec(t, old, `INSERT INTO findings(id,case_id,ref,kind,title,summary,source,created_by,rule_id,run_id,evidence_id,host_entity_id)
			VALUES ($1,$2,'F-0002','rule_match','Other host','s','{}','detect','r',$3,$4,$5)`, wrong, cid, run, e,
			strings.TrimPrefix(assertionEntity(t, old, cid, "host"), "entity:"))
		mustExec(t, old, `INSERT INTO detection_match_keys(run_id,rule_id,channel,record_id) VALUES ($1,'r','Security',5)`, run)
		multi.Evidence = []ledger.SupportRef{{Kind: "match", ObjectID: wrong, EvidenceID: e, Locator: "Security:5"}}
		if _, err := old.RecordAssertions(ctx, cid, op, []ledger.AssertionInput{multi}); err == nil {
			t.Fatal("match key incorrectly cited a host-specific finding")
		}
		multi.Evidence[0].ObjectID = run + ":r"
		recordAssertion(t, old, ledger.Case{ID: cid, CreatedBy: op}, multi)
		if count(t, old, `SELECT count(*) FROM findings JOIN finding_occurrences o ON o.finding_id=findings.id WHERE findings.id=$1 AND o.record_id=5`, f) != 1 {
			t.Fatal("upgrade lost finding or occurrence")
		}
		recordAssertion(t, old, ledger.Case{ID: cid, CreatedBy: op}, ledger.AssertionInput{
			ID: ledger.NewID(), IdempotencyKey: ledger.NewID(), Predicate: "started", Certainty: "observed", Review: "unreviewed",
			SourceID: assertionEntity(t, old, cid, "process"), TargetID: assertionEntity(t, old, cid, "process"),
			Evidence: []ledger.SupportRef{{Kind: "evidence", ObjectID: e, EvidenceID: e, Locator: "sha256:" + hashOf("legacy")}},
		})
		if count(t, old, `SELECT count(*) FROM graph_revisions WHERE case_id=$1 AND checkpoint AND revision=1`, cid) != 1 {
			t.Fatal("missing legacy checkpoint")
		}
	})
}
