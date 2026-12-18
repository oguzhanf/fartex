package ledger_test

import (
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
)

func TestM6AuditGraphVersionsIgnoreContainment(t *testing.T) {
	w := seedAgentWorld(t)
	ctx := t.Context()
	id := w.caseA.ID
	queued, _, err := w.roles.API.StartInvestigation(ctx, id, "operator")
	if err != nil {
		t.Fatal(err)
	}
	appendEvent := func(kind string) {
		t.Helper()
		mustExec(t, w.roles.Owner, `INSERT INTO case_events(case_id,type,payload) VALUES($1,$2,'{}')`, id, kind)
	}
	version := func() int64 {
		t.Helper()
		v, _, err := w.roles.API.GraphVersion(ctx, id)
		if err != nil || v == 0 {
			t.Fatalf("graph version %d: %v", v, err)
		}
		return v
	}
	before := version()
	appendEvent("containment.updated")
	if got := version(); got != before {
		t.Errorf("graph ETag advanced on a restricted event: %d -> %d", before, got)
	}
	doc, err := w.roles.API.Graph(ctx, id, 100)
	if err != nil || doc.Version != before {
		t.Errorf("graph body version %d, expected %d: %v", doc.Version, before, err)
	}
	run := claimRun(t, w, id)
	if run.ID != queued.ID || *run.GraphVersionRead != before {
		t.Errorf("initial agent version %d, expected %d", *run.GraphVersionRead, before)
	}
	ctx = ledger.WithLegacyRun(ctx, run.ID)
	before = version()
	appendEvent("containment.access_changed")
	appendEvent("containment.future")
	changed, v, err := w.roles.Agents.AgentCaseChanged(ctx, id, before)
	if err != nil || changed || v != before {
		t.Errorf("restricted event changed agent projection: %t, %d -> %d, %v", changed, before, v, err)
	}
	if n := count(t, w.roles.Agents, "SELECT count(*) FROM legacy_events($1) WHERE id > $2", run.ID, before); n != 0 {
		t.Errorf("agent saw %d restricted event IDs", n)
	}
	appendEvent("finding.created")
	changed, v, err = w.roles.Agents.AgentCaseChanged(ctx, id, before)
	if err != nil || !changed || v <= before || v != version() {
		t.Fatalf("ordinary event failed to advance versions: %t, %d -> %d, %v", changed, before, v, err)
	}
}
