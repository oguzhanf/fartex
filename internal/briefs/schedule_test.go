package briefs

import (
	"strings"
	"testing"
	"time"
)

func TestM7ScheduleDeltaAndBaseline(t *testing.T) {
	r, a, keys := projectionFixture()
	next := r.Cutoff.Add(time.Hour)
	visible := keys[4:6]
	first, err := DiffUpdate(nil, r, visible, nil, next)
	if err != nil || first.PreviousReleaseID != "" || len(first.Entries) != 2 {
		t.Fatal("first", err)
	}
	prior := projected(t, r, "scheduled_update", a, visible, &first)
	if !strings.Contains(string(plainDraft(t, prior)), "No prior issue.") {
		t.Fatal("first label")
	}
	baseline := &IssuedBaseline{ID: "issue", View: prior}
	stable, err := DiffUpdate(baseline, r, visible, nil, next)
	if err != nil || len(stable.Entries) != 0 || stable.PreviousReleaseID != "issue" || !strings.Contains(string(plainDraft(t, projected(t, r, "scheduled_update", a, visible, &stable))), "No material change.") {
		t.Fatal("stable", err)
	}
	if _, err = DiffUpdate(&IssuedBaseline{View: prior}, r, visible, nil, next); err == nil {
		t.Fatal("unissued")
	}
	r.Claims[4].Revision++
	r.Claims[4].Text = "New reviewed status"
	changed := ClaimKey{r.Claims[4].ID, r.Claims[4].Revision}
	reason := keys[2]
	safe := []ClaimKey{changed, reason}
	if _, err = DiffUpdate(baseline, r, safe, nil, next); err == nil {
		t.Fatal("unsupported withdrawal")
	}
	reasons := map[string]ClaimKey{keys[5].ID: reason}
	d, err := DiffUpdate(baseline, r, safe, reasons, next)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, e := range d.Entries {
		if e.Before != nil {
			kinds[e.Kind] = e.Before.ID
		} else {
			kinds[e.Kind] = e.After.ID
		}
	}
	if kinds["changed"] != changed.ID || kinds["withdrawn"] != keys[5].ID || kinds["added"] != reason.ID {
		t.Fatal(kinds)
	}
	reasons[changed.ID] = reason
	d, err = DiffUpdate(baseline, r, safe, reasons, next)
	if err != nil {
		t.Fatal(err)
	}
	v := projected(t, r, "scheduled_update", a, safe, &d)
	text := string(plainDraft(t, v))
	if !strings.Contains(text, "corrected "+changed.ID) || !strings.Contains(text, "withdrawn — reason "+reason.ID) || !strings.Contains(text, "Reviewed decision") || strings.Contains(text, "id-blockers") || strings.Contains(text, "blockers@") || strings.Contains(text, "Reviewed blockers") {
		t.Fatal("unsafe delta")
	}
	reasons[changed.ID] = keys[5]
	if _, err = DiffUpdate(baseline, r, safe, reasons, next); err == nil {
		t.Fatal("hidden correction reason")
	}
}
