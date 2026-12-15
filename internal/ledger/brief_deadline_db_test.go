package ledger_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/briefs"
	"github.com/oguzhanf/fartex/internal/ledger"
)

func TestM7DeadlineSnapshotAfter257Revisions(t *testing.T) {
	f := releaseSetup(t)
	ctx, c := ledger.WithBriefAuthorization(t.Context()), f.set.CaseID
	// Keep both reviewed claims intact and the same awareness evidence live.
	mustExec(t, f.Owner, "UPDATE brief_sources SET kind='event_awareness', restricted=false WHERE source_id='hidden'")
	basis := f.set.Claims[0].Support[0]
	basis.Kind, basis.ID, basis.Digest = "event_awareness", "hidden", hashOf("hidden")
	at := f.set.Cutoff.Add(-time.Hour)
	event, err := f.API.RecordBriefTrigger(ctx, c, f.actor, briefs.Trigger{Kind: "awareness", Basis: basis,
		At: briefs.TimeRange{Earliest: &at, Latest: &at, Zone: "UTC", Precision: "second"}})
	if err != nil {
		t.Fatal(err)
	}
	rule := briefs.Rule{Ref: briefs.RuleRef{ID: "fixture", Revision: 1}, Regime: "fixture", RecipientKind: "authority", TriggerKind: "awareness", WindowKind: "elapsed_hours", Amount: 72, Zone: "UTC", TZRevision: "fixed", SourceURL: "https://example.invalid", EffectiveFrom: at.Add(-24 * time.Hour)}
	save := func(lane, decision, prior string) string {
		t.Helper()
		in := briefs.DeadlineInput{CaseID: c, DecisionID: decision, Rule: rule.Ref, Applicability: "applies", TriggerID: event.ID, SupersedesID: prior}
		estimate, err := briefs.ComputeDeadline(rule, &event, briefs.Calendar{}, in, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, f.Owner, "INSERT INTO brief_clock_choices(case_id,actor_id,choice,profile,lane,estimate) VALUES($1,$2,$3,$4,$5,$6)", c, f.actor, in, rule, lane, estimate)
		d, err := f.API.SetBriefDeadline(ctx, f.actor, in)
		if err != nil || d.ID == "" || d.SupersedesID != prior {
			t.Fatal(decision, err)
		}
		return d.ID
	}
	var latest string
	for i := 1; i <= 257; i++ {
		latest = save("notice", fmt.Sprintf("revision%d", i), latest)
	}
	if count(t, f.Owner, "SELECT count(*) FROM brief_deadlines WHERE case_id=$1 AND lane='notice'", c) != 257 {
		t.Fatal("deadline history lost")
	}
	rows, err := f.API.ListBriefDeadlines(ctx, c, f.actor)
	if err != nil || len(rows) != 1 || rows[0].ID != latest {
		t.Fatalf("want only the latest deadline after 257 revisions, got %d rows: %v", len(rows), err)
	}
	for i := range 256 {
		lane := fmt.Sprintf("lane%d", i)
		save(lane, lane, "")
	}
	rows, err = f.API.ListBriefDeadlines(ctx, c, f.actor)
	if err != nil || len(rows) != 256 {
		t.Fatalf("want 256 current deadlines across 257 lanes, got %d: %v", len(rows), err)
	}
	s, err := f.lane.BriefSnapshot(ctx, c, f.actor)
	if err != nil || !s.CanReview || len(s.Products) == 0 {
		t.Fatal("unrelated products unavailable", err)
	}
}

func TestM7DeadlineCorrectionsAndAccess(t *testing.T) {
	f := newBriefFixture(t)
	ctx := t.Context()
	c := f.set.CaseID
	at := f.set.Cutoff.Add(-time.Hour)
	event := briefs.Trigger{Kind: "awareness", At: briefs.TimeRange{Earliest: &at, Latest: &at, Zone: "UTC", OriginalOffset: "+00:00", Precision: "second"}, Basis: f.set.Claims[0].Support[0]}
	event.Basis.Kind = "event_awareness"
	mustExec(t, f.Owner, "UPDATE brief_sources SET kind='event_awareness' WHERE source_id IN ('alpha','foreign')")
	record := func(e briefs.Trigger) briefs.Trigger {
		t.Helper()
		r, err := f.API.RecordBriefTrigger(ctx, c, f.actor, e)
		if err != nil || r.ID == "" || !r.RecordedAt.After(*e.At.Latest) {
			t.Fatalf("recorded awareness missing: %v", err)
		}
		return r
	}
	first := record(event)
	for _, id := range []string{"beta", "foreign"} {
		bad := event
		bad.Basis.ID = id
		bad.Basis.Digest = hashOf(id)
		if id == "beta" {
			bad.Basis.Kind = "observation"
		}
		if _, e := f.API.RecordBriefTrigger(ctx, c, f.actor, bad); e == nil {
			t.Fatal("unrelated or foreign evidence admitted", id)
		}
	}
	rule := briefs.Rule{Ref: briefs.RuleRef{ID: "fixture", Revision: 1}, Regime: "fixture", RecipientKind: "authority", TriggerKind: "awareness", WindowKind: "elapsed_hours", Amount: 72, Zone: "UTC", TZRevision: "fixed", SourceURL: "https://example.invalid", EffectiveFrom: at.Add(-24 * time.Hour)}
	in := briefs.DeadlineInput{CaseID: c, DecisionID: "fixture1", Rule: rule.Ref, Applicability: "applies", TriggerID: first.ID}
	chosen := first
	var receipt *string
	authorize := func() {
		t.Helper()
		d, e := briefs.ComputeDeadline(rule, &chosen, briefs.Calendar{}, in, time.Now())
		if e != nil {
			d = briefs.Deadline{CaseID: c, DecisionID: in.DecisionID, TriggerID: in.TriggerID, State: "pending", Rule: in.Rule}
		}
		mustExec(t, f.Owner, "INSERT INTO brief_clock_choices(case_id,actor_id,choice,profile,lane,estimate,receipt_id) VALUES($1,$2,$3,$4,'notice',$5,$6)", c, f.actor, in, rule, d, receipt)
	}
	authorize()
	set := func() briefs.Deadline {
		t.Helper()
		d, e := f.API.SetBriefDeadline(ctx, f.actor, in)
		if e != nil || d.ID == "" || d.Due.Earliest == nil || d.State == "fulfilled" {
			t.Fatalf("missing estimate or unrecorded submission: %v", e)
		}
		return d
	}
	deny := func(bad briefs.DeadlineInput) {
		t.Helper()
		if _, e := f.API.SetBriefDeadline(ctx, f.actor, bad); e == nil {
			t.Fatal("invalid choice admitted", bad)
		}
	}
	alt := event
	altTime := at.Add(time.Minute)
	alt.At.Earliest = &altTime
	alt.At.Latest = &altTime
	ambiguous := record(alt)
	wrong := in
	wrong.TriggerID = ""
	deny(wrong)
	wrong.TriggerID = ambiguous.ID
	deny(wrong)
	wrong = in
	wrong.Rule.ID = "alternate_branch"
	deny(wrong)
	if _, err := f.API.Exec(ctx, "SELECT brief_clock($1,$2,'save',$3)", c, f.actor, map[string]any{"choice": in, "estimate": map[string]string{"state": "fulfilled"}}); err == nil {
		t.Fatal("forged clock accepted")
	}
	bad := in
	bad.Rule.Revision++
	deny(bad)
	bad = in
	bad.ExceptionCode = "filed"
	deny(bad)
	old := set()
	project := func() briefs.CandidateSet {
		t.Helper()
		p, e := f.API.ProjectBriefCandidates(ctx, f.actor, briefs.SourceWindow{CaseID: c, Cutoff: time.Now().UTC().Truncate(time.Microsecond)})
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	source := func(p briefs.CandidateSet, id string) bool {
		for _, x := range p.Claims {
			if x.Support[0].Kind == "deadline" && x.Support[0].ID == id {
				return true
			}
		}
		return false
	}
	p := project()
	if !source(p, old.ID) {
		t.Fatal("clock revision missing from candidates")
	}
	earlier := at.Add(-time.Hour)
	event.At.Earliest = &earlier
	event.At.Latest = &earlier
	event.SupersedesID = first.ID
	next := record(event)
	chosen = next
	if _, e := f.API.StageBriefCandidates(ctx, f.actor, p); e == nil {
		t.Fatal("old clock still reviewable")
	}
	in.TriggerID = next.ID
	deny(in)
	in.SupersedesID = old.ID
	in.DecisionID = "fixture2"
	authorize()
	revised := set()
	if revised.SupersedesID != old.ID || !revised.Due.Earliest.Equal(old.Due.Earliest.Add(-time.Hour)) {
		t.Fatal("earlier correction lost")
	}
	list := func() []briefs.Deadline {
		t.Helper()
		rows, e := f.API.ListBriefDeadlines(ctx, c, f.actor)
		if e != nil {
			t.Fatal(e)
		}
		return rows
	}
	if rows := list(); len(rows) != 1 || rows[0].ID != revised.ID || !rows[0].Due.Earliest.Equal(*revised.Due.Earliest) {
		t.Fatal("corrected deadline missing from current list")
	}
	if !source(project(), revised.ID) {
		t.Fatal("corrected revision not projected")
	}
	mustExec(t, f.Owner, "UPDATE brief_sources SET kind='event_submission' WHERE source_id='beta'")
	submission := event
	submission.Kind = "submission"
	submission.SupersedesID = ""
	submission.Basis = f.set.Claims[1].Support[0]
	submission.Basis.Kind = "event_submission"
	proof := record(submission)
	receipt = &proof.ID
	in.SupersedesID = revised.ID
	in.DecisionID = "receipt"
	authorize()
	fulfilled, e := f.API.SetBriefDeadline(ctx, f.actor, in)
	if e != nil || fulfilled.Receipt == nil || fulfilled.State != "fulfilled" || fulfilled.Receipt.Basis != proof.Basis {
		t.Fatal("submission receipt missing", e)
	}
	mustExec(t, f.Owner, "UPDATE brief_sources SET restricted=true WHERE source_id='beta'")
	if source(project(), fulfilled.ID) || len(list()) != 0 {
		t.Fatal("restricted receipt or superseded deadline exposed")
	}
	mustExec(t, f.Owner, "UPDATE brief_sources SET restricted=false WHERE source_id='beta'")
	in.SupersedesID = fulfilled.ID
	receipt = nil
	in.Applicability = "pending"
	in.DecisionID = "pending"
	authorize()
	pending, e := f.API.SetBriefDeadline(ctx, f.actor, in)
	if e != nil || pending.State != "pending" || pending.Basis != next.Basis || pending.Due.Earliest != nil {
		t.Fatal("pending choice lost", e)
	}
	in.SupersedesID = pending.ID
	in.Applicability = "applies"
	rule.Ref.Revision++
	rule.EffectiveFrom = at
	in.Rule = rule.Ref
	in.DecisionID = "future"
	authorize()
	deny(in)
	mustExec(t, f.Owner, "UPDATE brief_sources SET readable=false WHERE source_id='alpha'")
	if source(project(), pending.ID) || len(list()) != 0 {
		t.Fatal("withdrawn basis exposed")
	}
	if count(t, f.Owner, `SELECT count(*) FROM pg_proc WHERE pronamespace=current_schema()::regnamespace AND proname IN ('brief_clock','brief_base_ref')
 AND EXISTS (SELECT FROM unnest(proconfig) setting WHERE setting LIKE 'search_path=pg_catalog, %, pg_temp')
 AND NOT EXISTS (SELECT FROM aclexplode(coalesce(proacl,acldefault('f',proowner))) acl WHERE acl.grantee=0 AND acl.privilege_type='EXECUTE')
 AND has_function_privilege('fartex_api',oid,'execute')=(proname='brief_clock')`) != 2 {
		t.Fatal("clock function privileges")
	}
	if _, e := f.API.Exec(ctx, "INSERT INTO brief_deadlines DEFAULT VALUES"); !isBriefPermission(e) {
		t.Fatal("direct runtime write", e)
	}
}
