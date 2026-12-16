package ledger_test

import (
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestM4IdentityUpgrade(t *testing.T) {
	ctx := t.Context()
	db := ledgertest.OpenUnmigrated(t)
	if _, err := ledger.MigrateTo(ctx, db.Pool, 25); err != nil {
		t.Fatal(err)
	}
	fixtureAppendFunctions(t, db)
	c, op := seedCase(t, db)
	e := assertionSource(t, db, c).EvidenceID
	run, f, host := ledger.NewID(), ledger.NewID(), ledger.NewID()
	mustExec(t, db, `INSERT INTO entities(id,case_id,kind,key,display,attrs)
		VALUES ($1,$2,'host','web','web.first.example','null'::jsonb)`, host, c.ID)
	mustExec(t, db, `INSERT INTO detection_runs(id,case_id,evidence_id,engine,engine_version,ruleset_version,status)
		VALUES ($1,$2,$3,'chainsaw','2','r1','done')`, run, c.ID, e)
	mustExec(t, db, `INSERT INTO findings(id,case_id,ref,kind,title,summary,source,created_by,rule_id,run_id,evidence_id,host_entity_id,occurrence_count)
		VALUES ($1,$2,'F-0001','rule_match','Web','legacy','{}','detect','r',$3,$4,$5,6)`, f, c.ID, run, e, host)
	mustExec(t, db, `INSERT INTO finding_entities(finding_id,entity_id,role) VALUES ($1,$2,'host')`, f, host)
	// Four retained records and two beyond the sample. Neither a missing
	// computer nor a different first label can inherit the aggregate display.
	mustExec(t, db, `INSERT INTO finding_occurrences(finding_id,case_id,evidence_id,channel,event_id,record_id,fields) VALUES
		($1,$2,$3,'Security',4688,1,'{"Computer":"web.first.example"}'),
		($1,$2,$3,'Security',4688,2,'{"Computer":"WEB.second.example."}'),
		($1,$2,$3,'Security',4688,3,'{}'),
		($1,$2,$3,'Security',4688,4,'{"Computer":"other.second.example"}')`, f, c.ID, e)
	mustExec(t, db, `SELECT graph_capture($1,'fixture',clock_timestamp(),'{}')`, c.ID)
	before, err := db.GraphAt(ctx, c.ID, op.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := ledger.MigrateTo(ctx, db.Pool, 26); err != nil || n != 1 {
		t.Fatalf("identity migration applied %d times: %v", n, err)
	}
	if n, err := ledger.MigrateTo(ctx, db.Pool, 26); err != nil || n != 0 {
		t.Fatalf("identity migration retry applied %d times: %v", n, err)
	}
	if count(t, db, `SELECT count(*) FROM entities WHERE id=$1 AND attrs @>
		'{"legacy_ambiguous":true,"legacy_display":"web.first.example","legacy_attrs":null}'::jsonb`, host) != 1 {
		t.Fatal("legacy host with JSON null attributes lost its ambiguity marker or original attributes")
	}
	if count(t, db, `SELECT count(*) FROM findings WHERE id=$1 AND host_entity_id=$2 AND occurrence_count=6`, f, host) != 1 ||
		count(t, db, `SELECT count(*) FROM finding_occurrences WHERE finding_id=$1`, f) != 4 ||
		count(t, db, `SELECT count(*) FROM finding_entities WHERE finding_id=$1 AND entity_id=$2 AND role='host'`, f, host) != 1 {
		t.Fatal("identity upgrade changed original findings, links or occurrences")
	}
	if count(t, db, `SELECT count(DISTINCT l.entity_id) FROM identity_lineage l JOIN entities e ON e.id=l.entity_id
		JOIN finding_occurrences o ON o.id=l.occurrence_id
		WHERE l.case_id=$1 AND l.legacy_id=$2 AND l.finding_id=$3 AND l.evidence_id=$4
		AND l.locator='Security:'||o.record_id AND lower(rtrim(e.display,'.'))=lower(rtrim(o.fields->>'Computer','.'))
		AND o.record_id IN (1,2)`, c.ID, host, f, e) != 2 ||
		count(t, db, `SELECT sum(occurrence_count) FROM identity_lineage WHERE finding_id=$1 AND entity_id IS NULL`, f) != 4 ||
		count(t, db, `SELECT sum(occurrence_count) FROM identity_lineage WHERE finding_id=$1`, f) != 6 ||
		count(t, db, `SELECT count(*) FROM identity_claims WHERE case_id=$1`, c.ID) != 2 {
		t.Fatal("identity split did not reconcile exact sources and unavailable records")
	}
	after, err := db.GraphAt(ctx, c.ID, op.ID, 0)
	if err != nil || after.Revision != before.Revision+1 || len(after.Assertions) != len(before.Assertions) {
		t.Fatalf("expected one cutover with no invented assertions: %+v, %v", after, err)
	}
	var hosts, ambiguous int
	for _, node := range after.Nodes {
		if node.EntityKind == "host" {
			hosts++
			if node.ID == "entity:"+host && strings.Contains(strings.ToLower(node.Label), "legacy ambiguous") {
				ambiguous++
			}
		}
	}
	if hosts != 3 || ambiguous != 1 {
		t.Fatalf("expected two recovered hosts and one legacy ambiguous host: %+v", after.Nodes)
	}
	mustExec(t, db, `DELETE FROM analysis_readers WHERE actor_id=$1 AND evidence_id=$2`, op.ID, e)
	hidden, err := db.GraphAt(ctx, c.ID, op.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range hidden.Nodes {
		if node.EntityKind == "host" {
			t.Fatal("recovered host visible after evidence revocation")
		}
	}
}
