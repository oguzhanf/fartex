package ledger_test

import (
	"errors"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/briefs"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

type briefFixture struct {
	*ledgertest.Roles
	actor string
	set   briefs.CandidateSet
}

func newBriefFixture(t *testing.T) briefFixture {
	t.Helper()
	r := ledgertest.OpenRoles(t)
	c, op := seedCase(t, r.Owner)
	other, err := r.Owner.CreateCase(t.Context(), op.ID, op.Name, "Other")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	for _, id := range []string{"alpha", "beta", "hidden", "foreign", "dispatch"} {
		cid := c.ID
		if id == "foreign" {
			cid = other.ID
		}
		mustExec(t, r.Owner, `INSERT INTO brief_sources(case_id,kind,source_id,revision,digest,locator,topic_key,recorded_at,body,restricted)
    VALUES($1,$2,$3,1,$4,'excerpt',$3,$5,$3,$6)`, cid, map[bool]string{true: "effect", false: "observation"}[id == "dispatch"], id, hashOf(id), at, id == "hidden")
	}
	set, err := r.API.ProjectBriefCandidates(t.Context(), op.ID, briefs.SourceWindow{CaseID: c.ID, Cutoff: at})
	if err != nil || len(set.Claims) != 2 {
		t.Fatalf("readable projection = %d, %v", len(set.Claims), err)
	}
	return briefFixture{r, op.ID, set}
}

func (f briefFixture) review(c briefs.Claim, work int64, action string) briefs.ReviewCommand {
	return briefs.ReviewCommand{CaseID: f.set.CaseID, ClaimID: c.ID, ExpectedWorkRevision: work, ExpectedClaimRevision: c.Revision, Action: action, ReasonCode: "checked", CheckedSupport: append(append([]briefs.EvidenceRef{}, c.Support...), c.Contrary...)}
}

func TestM7RecordRejectsUnverifiedSupport(t *testing.T) {
	f := newBriefFixture(t)
	ctx := t.Context()
	a, b := f.set.Claims[0], f.set.Claims[1]
	for _, id := range []string{"missing", "foreign", "hidden", "dispatch", "stale", "invalid", "absent", "judgement", "locator"} {
		bad := a
		ref := a.Support[0]
		switch id {
		case "stale":
			ref.Revision++
		case "invalid":
			ref.Digest = hashOf("bad")
		case "locator":
			ref.Locator = "raw"
		case "judgement":
			bad.Certainty = "judgement"
		default:
			ref.ID = id
			ref.Digest = hashOf(id)
			if id == "dispatch" {
				ref.Kind = "effect"
			}
		}
		bad.Support = []briefs.EvidenceRef{ref}
		if id == "absent" {
			bad.Support = nil
		}
		in := f.set
		in.Claims = []briefs.Claim{bad}
		if _, err := f.API.StageBriefCandidates(ctx, f.actor, in); !errors.Is(err, ledger.ErrNotFound) {
			t.Fatalf("unsafe %s admitted or disclosed: %v", id, err)
		}
	}
	if count(t, f.Owner, `SELECT count(*) FROM pg_proc WHERE pronamespace=current_schema()::regnamespace
		AND proname IN ('brief_command','brief_claim','brief_ref')
		AND EXISTS(SELECT FROM unnest(proconfig) setting WHERE setting LIKE 'search_path=pg_catalog, %, pg_temp')
		AND NOT EXISTS (SELECT FROM aclexplode(coalesce(proacl,acldefault('f',proowner))) acl WHERE acl.grantee=0 AND acl.privilege_type='EXECUTE')
		AND has_function_privilege('fartex_api',oid,'execute')=(proname='brief_command')`) != 3 {
		t.Fatal("unsafe function privileges or search path")
	}
	for _, db := range []*ledger.DB{f.API, f.Collector, f.Detect, f.Agents} {
		if _, err := db.Exec(ctx, "INSERT INTO brief_claims(status) VALUES('accepted')"); !isBriefPermission(err) {
			t.Fatalf("unguarded claim insert: %v", err)
		}
		if _, err := db.Exec(ctx, "INSERT INTO brief_records DEFAULT VALUES"); err == nil || !isBriefPermission(err) {
			t.Fatalf("unguarded runtime insert: %v", err)
		}
	}
	f.set.Claims = []briefs.Claim{a}
	w, err := f.API.StageBriefCandidates(ctx, f.actor, f.set)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"missing", "foreign", "hidden", "invalid"} {
		replacement := a
		extra := b.Support[0]
		if id == "invalid" {
			extra.Digest = hashOf("bad")
		} else {
			extra.ID = id
			extra.Digest = hashOf(id)
		}
		replacement.Support = []briefs.EvidenceRef{a.Support[0], extra}
		edit := f.review(a, w, "edit")
		edit.Replacement = &replacement
		if _, err := f.API.ReviewBriefClaim(ctx, f.actor, edit); !errors.Is(err, ledger.ErrNotFound) {
			t.Fatalf("unsafe replacement %s: %v", id, err)
		}
	}
	promote := briefs.PromoteCommand{CaseID: f.set.CaseID, ExpectedWorkRevision: w}
	if _, err := f.API.PromoteBriefRecord(ctx, f.actor, promote); err == nil {
		t.Fatal("candidate promoted")
	}
	cmd := f.review(a, w, "accept")
	cmd.CheckedSupport = append(cmd.CheckedSupport, b.Support...)
	if _, err := f.API.ReviewBriefClaim(ctx, f.actor, cmd); err == nil {
		t.Fatal("unrelated additional support accepted")
	}
	w, err = f.API.ReviewBriefClaim(ctx, f.actor, f.review(a, w, "accept"))
	if err != nil {
		t.Fatal(err)
	}
	promote.ExpectedWorkRevision = w
	mustExec(t, f.Owner, "UPDATE brief_sources SET withdrawn=true WHERE source_id=$1", a.Support[0].ID)
	if _, err := f.API.PromoteBriefRecord(ctx, f.actor, promote); err == nil {
		t.Fatal("withdrawn support promoted")
	}
}

func isBriefPermission(err error) bool {
	var e interface{ SQLState() string }
	return errors.As(err, &e) && e.SQLState() == "42501"
}

func TestM7RecordReviewAndPromotion(t *testing.T) {
	t.Run("topic conflict", briefTopicConflict)
	t.Run("omitted alternative", briefOmittedAlternative)
	f := newBriefFixture(t)
	ctx := t.Context()
	a, b := f.set.Claims[0], f.set.Claims[1]
	zone, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatal(err)
	}
	first := f.set.Cutoff.Add(-time.Hour + 999*time.Nanosecond).In(zone)
	offset := first.Format("-07:00")
	a.When = &briefs.TimeRange{Earliest: &first, Latest: &f.set.Cutoff, Zone: "Pacific/Auckland", OriginalOffset: offset, Precision: "minute"}
	a.Qualifiers = []string{"estimated"}
	f.set.Claims[0] = a
	w, err := f.API.StageBriefCandidates(ctx, f.actor, f.set)
	if err != nil {
		t.Fatal(err)
	}
	w, err = f.API.ReviewBriefClaim(ctx, f.actor, f.review(a, w, "accept"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := f.review(a, w, "edit")
	a.Text = "Updated estimate"
	a.Support = []briefs.EvidenceRef{b.Support[0], a.Support[0]}
	cmd.Replacement = &a
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := f.API.ReviewBriefClaim(ctx, f.actor, cmd); results <- err }()
	}
	if (<-results == nil) == (<-results == nil) {
		t.Fatal("expected one concurrent edit winner")
	}
	w++
	a.Revision++
	w, err = f.API.ReviewBriefClaim(ctx, f.actor, f.review(b, w, "reject"))
	if err != nil {
		t.Fatal(err)
	}
	p := briefs.PromoteCommand{CaseID: f.set.CaseID, ExpectedWorkRevision: w}
	if _, err := f.API.PromoteBriefRecord(ctx, f.actor, p); err == nil {
		t.Fatal("pending edit retained prior acceptance")
	}
	if count(t, f.Owner, "SELECT count(*) FROM brief_decisions WHERE action='reject'") != 1 {
		t.Fatal("missing rejection")
	}
	a.Support[0], a.Support[1] = a.Support[1], a.Support[0]
	j, err := f.API.RecordBriefJudgement(ctx, f.actor, briefs.JudgementInput{CaseID: f.set.CaseID, ClaimID: a.ID, ClaimRevision: a.Revision, ExpectedWorkRevision: w, Certainty: "judgement", Rationale: "Analyst interpretation", Support: a.Support})
	if err != nil {
		t.Fatal(err)
	}
	w++
	a.Revision++
	a.Certainty = "judgement"
	a.JudgementID = j.ID
	a.Support = append(a.Support, j)
	p.ExpectedWorkRevision, err = f.API.ReviewBriefClaim(ctx, f.actor, f.review(a, w, "accept"))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := f.API.PromoteBriefRecord(ctx, f.actor, p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.API.GetBriefRecord(ctx, f.actor, rec.Key)
	if err != nil || len(got.Claims) != 1 || got.Claims[0].Text != a.Text || got.Claims[0].JudgementID != j.ID || got.Claims[0].When == nil || len(got.Key.Digest) != 64 {
		t.Fatalf("bad frozen record: %+v %v", got, err)
	}
	when := got.Claims[0].When
	if when.Earliest == nil || *when.Earliest != first.UTC().Truncate(time.Microsecond) || when.Latest == nil || *when.Latest != f.set.Cutoff || when.Zone != "Pacific/Auckland" || when.OriginalOffset != offset {
		t.Fatalf("claim instants or offset provenance changed: %+v", when)
	}
	if count(t, f.Owner, "SELECT count(*) FROM brief_judgements WHERE id=$1 AND actor_id=$2 AND rationale='Analyst interpretation'", j.ID, f.actor) != 1 {
		t.Fatal("missing judgement provenance")
	}
	if _, err := f.API.PromoteBriefRecord(ctx, f.actor, p); err == nil {
		t.Fatal("stale promotion succeeded")
	}
	mustExec(t, f.Owner, "UPDATE brief_sources SET readable=false WHERE source_id=$1", a.Support[0].ID)
	if _, err := f.API.GetBriefRecord(ctx, f.actor, rec.Key); !errors.Is(err, ledger.ErrNotFound) {
		t.Fatal("revoked record readable")
	}
}

func briefOmittedAlternative(t *testing.T) {
	f := newBriefFixture(t)
	ctx := t.Context()
	mustExec(t, f.Owner, "UPDATE brief_sources SET topic_key='shared' WHERE source_id IN ('alpha','beta')")
	set, err := f.API.ProjectBriefCandidates(ctx, f.actor, briefs.SourceWindow{CaseID: f.set.CaseID, Cutoff: f.set.Cutoff})
	if err != nil {
		t.Fatal(err)
	}
	set.Claims = set.Claims[:1]
	w, err := f.API.StageBriefCandidates(ctx, f.actor, set)
	if err != nil {
		t.Fatal(err)
	}
	w, err = f.API.ReviewBriefClaim(ctx, f.actor, f.review(set.Claims[0], w, "accept"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.API.PromoteBriefRecord(ctx, f.actor, briefs.PromoteCommand{CaseID: set.CaseID, ExpectedWorkRevision: w}); err == nil {
		t.Fatal("unstaged visible alternative omitted")
	}
}

func briefTopicConflict(t *testing.T) {
	f := newBriefFixture(t)
	ctx := t.Context()
	mustExec(t, f.Owner, "UPDATE brief_sources SET topic_key='shared' WHERE source_id IN ('alpha','beta')")
	set, err := f.API.ProjectBriefCandidates(ctx, f.actor, briefs.SourceWindow{CaseID: f.set.CaseID, Cutoff: f.set.Cutoff})
	if err != nil {
		t.Fatal(err)
	}
	// The second candidate shares a secondary source with the first.
	primary := set.Claims[1].Support
	set.Claims[1].Support = append(primary, set.Claims[0].Support...)
	w, err := f.API.StageBriefCandidates(ctx, f.actor, set)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range set.Claims {
		w, err = f.API.ReviewBriefClaim(ctx, f.actor, f.review(c, w, "accept"))
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.API.PromoteBriefRecord(ctx, f.actor, briefs.PromoteCommand{CaseID: set.CaseID, ExpectedWorkRevision: w}); err == nil {
		t.Fatal("incompatible claims published separately")
	}
	a, b := set.Claims[0], set.Claims[1]
	w, err = f.API.ReviewBriefClaim(ctx, f.actor, f.review(b, w, "reject"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.API.PromoteBriefRecord(ctx, f.actor, briefs.PromoteCommand{CaseID: set.CaseID, ExpectedWorkRevision: w}); err == nil {
		t.Fatal("unlinked conflict omitted")
	}
	edit := f.review(a, w, "edit")
	a.Contrary = primary
	edit.Replacement = &a
	if _, err := f.API.ReviewBriefClaim(ctx, f.actor, edit); err == nil {
		t.Fatal("unqualified conflict admitted")
	}
	a.Qualifiers = []string{"Conflicting observations, both alternatives remain possible"}
	a.Text = "Either alpha or beta"
	a.Contrary = a.Support
	w, err = f.API.ReviewBriefClaim(ctx, f.actor, edit)
	if err != nil {
		t.Fatal(err)
	}
	a.Revision++
	w, err = f.API.ReviewBriefClaim(ctx, f.actor, f.review(a, w, "accept"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.API.PromoteBriefRecord(ctx, f.actor, briefs.PromoteCommand{CaseID: set.CaseID, ExpectedWorkRevision: w}); err == nil {
		t.Fatal("secondary reference concealed the primary alternative")
	}
	a.Contrary = primary
	edit = f.review(a, w, "edit")
	edit.Replacement = &a
	w, err = f.API.ReviewBriefClaim(ctx, f.actor, edit)
	if err != nil {
		t.Fatal(err)
	}
	a.Revision++
	w, err = f.API.ReviewBriefClaim(ctx, f.actor, f.review(a, w, "accept"))
	if err != nil {
		t.Fatal(err)
	}
	w, err = f.API.ReviewBriefClaim(ctx, f.actor, f.review(b, w, "reject"))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := f.API.PromoteBriefRecord(ctx, f.actor, briefs.PromoteCommand{CaseID: set.CaseID, ExpectedWorkRevision: w})
	if err != nil || len(rec.Claims) != 1 || len(rec.Claims[0].Contrary) != 1 || len(rec.Claims[0].Qualifiers) != 1 {
		t.Fatalf("qualified alternatives lost: %v", err)
	}
}
