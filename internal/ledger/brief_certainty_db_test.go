package ledger_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/briefs"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

// Disable only SQL's refusal in this isolated schema. The adapter must still
// reject the command, rolling back the work, decision and audit writes.
func TestM7ClaimCertaintyIndependentGuard(t *testing.T) {
	f := newBriefFixture(t)
	ctx, id := t.Context(), f.set.CaseID
	mustExec(t, f.Owner, `DO $test$
	DECLARE original text := pg_get_functiondef('brief_claim(uuid,jsonb,timestamptz)'::regprocedure);
	        bypass text := replace(original, $target$RAISE EXCEPTION 'unsupported brief certainty';$target$, 'NULL;');
	BEGIN
	    IF original=bypass THEN RAISE EXCEPTION 'missing guard'; END IF;
	    EXECUTE bypass;
	END
	$test$`)
	c := f.set.Claims[0]
	f.set.Claims[0].Certainty = "confirmed"
	if _, err := f.API.StageBriefCandidates(ctx, f.actor, f.set); !errors.Is(err, ledger.ErrBriefCertainty) {
		t.Fatalf("Go accepted unsupported stage: %v", err)
	}
	f.set.Claims[0] = c
	work, err := f.API.StageBriefCandidates(ctx, f.actor, f.set)
	if err != nil || work != 1 {
		t.Fatal("failed stage changed work", err)
	}
	edit := f.review(c, work, "edit")
	edit.Replacement = &c
	for _, level := range []string{"confirmed", "free_text"} {
		c.Certainty = level
		if _, err := f.API.ReviewBriefClaim(ctx, f.actor, edit); !errors.Is(err, ledger.ErrBriefCertainty) {
			t.Fatalf("Go accepted unsupported edit: %v", err)
		}
	}
	if count(t, f.Owner, "SELECT count(*) FROM brief_decisions") != 0 ||
		count(t, f.Owner, "SELECT count(*) FROM audit_log WHERE action='brief.review'") != 0 ||
		count(t, f.Owner, "SELECT count(*) FROM brief_work WHERE case_id=$1 AND revision=1", id) != 1 {
		t.Fatal("refused edit persisted")
	}
}

func TestM7ClaimCertaintyMatrix(t *testing.T) {
	f := newBriefFixture(t)
	ctx, id := t.Context(), f.set.CaseID
	for _, tc := range []struct {
		kind             string
		review, verified bool
		report, confirm  bool
	}{
		{"third_party_statement", false, false, true, false},
		{"third_party_statement", false, true, true, false},
		{"unknown", false, false, false, false},
		{"deadline", false, false, true, false},
		{"event_awareness", false, false, true, false},
		{"event_submission", false, false, true, false},
		{"observation", false, false, true, false},
		{"observation", false, true, true, true},
		{"evidence", false, false, true, false},
		{"evidence", false, true, true, true},
		{"effect", false, true, true, true},
		{"finding", false, false, true, false},
		{"finding", true, false, true, true},
	} {
		c := f.set.Claims[0]
		c.Support[0].Kind = tc.kind
		mustExec(t, f.Owner, `UPDATE brief_sources SET kind=$1,independently_verified=$2 WHERE claim_id=$3`, tc.kind, tc.verified, c.ID)
		if tc.kind == "deadline" {
			// A deadline reference must resolve to a real clock decision.
			c.Support[0].ID = ledger.NewID()
			mustExec(t, f.Owner, `INSERT INTO brief_clock_choices(case_id,actor_id,choice,profile,lane,estimate)
				VALUES($1,$2,jsonb_build_object('case_id',$1::uuid,'rule','fixture','decision_id','notice'),
				'{"ref":"fixture"}','notice','{"rule":"fixture","decision_id":"notice","state":"pending"}')`, id, f.actor)
			mustExec(t, f.Owner, `INSERT INTO brief_deadlines(case_id,id,actor_id,decision_id,lane,result,recorded_at,revision)
				VALUES($1,$2,$3,'notice','notice','{"trigger_id":""}',$4,1)`, id, c.Support[0].ID, f.actor, f.set.Cutoff)
			mustExec(t, f.Owner, "UPDATE brief_sources SET source_id=$1 WHERE claim_id=$2", c.Support[0].ID, c.ID)
		}
		if tc.review {
			mustExec(t, f.Owner, "UPDATE brief_sources SET reviewed=true WHERE claim_id=$1", c.ID)
		}
		for level, want := range map[string]bool{"uncertain": true, "reported": tc.report, "confirmed": tc.confirm, "judgement": false, "arbitrary": false} {
			c.Certainty = level
			body, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Owner.Exec(ctx, "SELECT brief_claim($1,$2,$3)", id, body, f.set.Cutoff); (err == nil) != want {
				t.Errorf("%+v at %s: %v, want allowed %v", tc, level, err, want)
			}
		}
	}
	if count(t, f.Owner, `SELECT count(*) FROM pg_proc WHERE pronamespace=current_schema()::regnamespace
		AND proname='brief_certainty' AND NOT has_function_privilege('fartex_api',oid,'execute')
		AND NOT has_function_privilege('fartex_briefs',oid,'execute')
		AND EXISTS(SELECT FROM unnest(proconfig) setting WHERE setting LIKE 'search_path=pg_catalog, %, pg_temp')`) != 1 {
		t.Fatal("certainty helper exposed or unpinned")
	}
}

func TestM7ClaimCertaintyEdit(t *testing.T) {
	f := newBriefFixture(t)
	ctx := t.Context()
	c, other := f.set.Claims[0], f.set.Claims[1]
	mustExec(t, f.Owner, "UPDATE brief_sources SET independently_verified=true WHERE claim_id=$1", other.ID)
	work, err := f.API.StageBriefCandidates(ctx, f.actor, f.set)
	if err != nil {
		t.Fatal(err)
	}
	edit := f.review(c, work, "edit")
	c.Certainty = "confirmed"
	edit.Replacement = &c
	for _, location := range []string{"none", "contrary", "other topic"} {
		switch location {
		case "contrary":
			c.Contrary, c.Qualifiers = other.Support, []string{"disputed"}
		case "other topic":
			c.Contrary = nil
			c.Support = append(c.Support, other.Support...)
		}
		b, err := json.Marshal(edit)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.API.Exec(ctx, "SELECT brief_command($1,$2,'review',$3)", f.set.CaseID, f.actor, b); err == nil {
			t.Errorf("direct review accepted unsupported certainty with %s", location)
		}
		if _, err := f.API.ReviewBriefClaim(ctx, f.actor, edit); err == nil {
			t.Errorf("adapter accepted unsupported certainty with %s", location)
		}
	}
	if count(t, f.Owner, "SELECT count(*) FROM brief_decisions") != 0 {
		t.Fatal("failed review changed history")
	}
	mustExec(t, f.Owner, "UPDATE brief_sources SET topic_key=$1 WHERE claim_id=$2", c.TopicKey, other.ID)
	if _, err := f.API.ReviewBriefClaim(ctx, f.actor, edit); err != nil {
		t.Fatalf("same topic verified evidence refused: %v", err)
	}
}

func TestM7ClaimCertaintyMigration(t *testing.T) {
	db := ledgertest.OpenUnmigrated(t)
	ctx := t.Context()
	if _, err := ledger.MigrateTo(ctx, db.Pool, 45); err != nil {
		t.Fatal(err)
	}
	c, actor := seedCase(t, db)
	cutoff := time.Now().UTC().Add(-time.Minute)
	levels := map[string]string{"possible": "uncertain", "observed": "reported", "confirmed": "reported", "reported": "reported", "uncertain": "uncertain", "unmapped": "uncertain"}
	for level := range levels {
		mustExec(t, db, `INSERT INTO brief_sources(case_id,kind,source_id,revision,digest,locator,topic_key,recorded_at,body)
			VALUES($1,'observation',$2,1,$3,'excerpt',$2,$4,$2)`, c.ID, level, hashOf(level), cutoff)
	}
	set, err := db.ProjectBriefCandidates(ctx, actor.ID, briefs.SourceWindow{CaseID: c.ID, Cutoff: cutoff})
	if err != nil || len(set.Claims) != len(levels) {
		t.Fatal("projection", err)
	}
	for i := range set.Claims {
		set.Claims[i].Certainty = set.Claims[i].TopicKey
	}
	// Stage through the historical SQL API, bypassing the current Go guard.
	buf, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, "SELECT brief_command($1,$2,'stage',$3)", c.ID, actor.ID, buf)
	w := int64(1)
	for _, cl := range set.Claims {
		body, err := json.Marshal(briefs.ReviewCommand{CaseID: c.ID, ClaimID: cl.ID, ExpectedWorkRevision: w, ExpectedClaimRevision: 1, Action: "accept", ReasonCode: "checked", CheckedSupport: cl.Support})
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, "SELECT brief_command($1,$2,'review',$3)", c.ID, actor.ID, body)
		w++
	}
	r, err := db.PromoteBriefRecord(ctx, actor.ID, briefs.PromoteCommand{CaseID: c.ID, ExpectedWorkRevision: w})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := ledger.MigrateTo(ctx, db.Pool, 46); err != nil || n != 1 {
		t.Fatalf("upgrade applied %d: %v", n, err)
	}
	for old, want := range levels {
		var level, status string
		var revision int
		if err := db.QueryRow(ctx, `SELECT claim->>'certainty',status,(claim->>'revision')::int FROM brief_claims WHERE claim->>'topic_key'=$1`, old).Scan(&level, &status, &revision); err != nil {
			t.Fatal(err)
		}
		if level != want || old != want && (status != "pending" || revision != 2) || old == want && (status != "accepted" || revision != 1) {
			t.Errorf("%s became %s, %s, revision %d", old, level, status, revision)
		}
	}
	if count(t, db, "SELECT count(*) FROM brief_decisions WHERE claim->>'certainty'=claim->>'topic_key'") != len(levels) ||
		count(t, db, "SELECT count(*) FROM brief_records WHERE record#>>'{key,digest}'=$1", r.Key.Digest) != 1 {
		t.Fatal("migration rewrote immutable history")
	}
	if _, err := db.GetBriefRecord(ctx, actor.ID, r.Key); err == nil {
		t.Fatal("legacy certainty released as current")
	}
}

func TestM7BriefAccessBeforeLock(t *testing.T) {
	f := releaseSetup(t)
	ctx, id := t.Context(), f.set.CaseID
	tx, err := f.Owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT FROM cases WHERE id=$1 FOR UPDATE", id); err != nil {
		t.Fatal(err)
	}
	probe, err := f.API.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Rollback(ctx)
	if _, err := probe.Exec(ctx, "SET LOCAL lock_timeout='300ms'"); err != nil {
		t.Fatal(err)
	}
	var allowed bool
	if err := probe.QueryRow(ctx, "SELECT brief_access($1,$2,'review')", id, f.signer).Scan(&allowed); err != nil || allowed {
		t.Fatalf("unassigned reviewer waited for or obtained the case lock: %v", err)
	}
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.API.AuthorizeBrief(wait, id, f.actor, "review") }()
	for {
		var blocked bool
		if err := tx.QueryRow(wait, `SELECT EXISTS(SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("authorized review omitted case lock: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err := tx.Exec(wait, "UPDATE brief_audiences SET expires_at=clock_timestamp() WHERE case_id=$1", id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(wait); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || wait.Err() != nil {
		t.Fatalf("audience expiry not rechecked under lock: %v", err)
	}
}
