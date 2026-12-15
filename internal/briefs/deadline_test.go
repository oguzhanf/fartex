package briefs

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime"
	"testing"
	"time"
)

func TestM7DeadlineBranchesAndCalendar(t *testing.T) {
	stamp := func(s string) *time.Time {
		v, e := time.Parse(time.RFC3339, s)
		if e != nil {
			t.Fatal(e)
		}
		return &v
	}
	asOf := *stamp("2025-12-15T00:00:00Z")
	rule := Rule{Ref: RuleRef{"fixture", 1}, Regime: "fixture", RecipientKind: "authority", TriggerKind: "awareness", WindowKind: "elapsed_hours", Amount: 24, Zone: "America/New_York", TZRevision: "fixture", SourceURL: "https://example.invalid", EffectiveFrom: *stamp("2024-01-01T00:00:00Z"), Exceptions: []string{"exception"}}
	z, e := zip.OpenReader(runtime.GOROOT() + "/lib/time/zoneinfo.zip")
	if e != nil {
		t.Fatal(e)
	}
	defer z.Close()
	f, e := z.Open(rule.Zone)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	rule.TZData, e = io.ReadAll(f)
	if e != nil {
		t.Fatal(e)
	}
	rule.TZRevision = fmt.Sprintf("%x", sha256.Sum256(rule.TZData))
	tr := &Trigger{ID: "one", Kind: "awareness", RecordedAt: asOf, At: TimeRange{Earliest: stamp("2025-11-02T01:30:00-04:00"), Latest: stamp("2025-11-02T01:30:00-05:00"), Zone: rule.Zone, OriginalOffset: "-04:00", Precision: "minute"}, Basis: EvidenceRef{ID: "source"}}
	in := DeadlineInput{Rule: rule.Ref, DecisionID: "fixture", TriggerID: tr.ID, Applicability: "applies"}
	cal := Calendar{}
	compute := func() *Deadline {
		t.Helper()
		d, e := ComputeDeadline(rule, tr, cal, in, asOf)
		if e != nil {
			t.Fatal(e)
		}
		return &d
	}
	d := compute()
	if d.Due.Earliest == nil || d.Due.Latest == nil || !d.Due.Earliest.Equal(*stamp("2025-11-03T05:30:00Z")) || !d.Due.Latest.Equal(*stamp("2025-11-03T06:30:00Z")) {
		t.Fatal("elapsed fold bounds lost")
	}
	in.Applicability = ""
	if compute().State != "pending" {
		t.Fatal("missing applicability resolved")
	}
	in.Applicability = "applies"
	in.ExceptionCode = "exception"
	if d = compute(); d.State != "exception" || d.Basis != tr.Basis || d.DecisionID != in.DecisionID || d.ReasonCode != "exception" {
		t.Fatal("unattributed exception")
	}
	in.ExceptionCode = ""
	in.DecisionID = ""
	if compute().State != "pending" {
		t.Fatal("missing authority resolved")
	}
	in.DecisionID = "fixture"
	rule.WindowKind = "business_days"
	rule.Amount = 4
	rule.CalendarRevision = "cal"
	rule.CountConvention = "next_business_day_is_one"
	if d = compute(); d.State != "pending" || d.ReasonCode != "missing_calendar" {
		t.Fatal("missing calendar resolved")
	}
	cal = Calendar{Revision: "cal", Zone: rule.Zone, FirstDate: "2025-11-01", LastDate: "2025-11-30", ClosedDates: []string{"2025-11-04"}, Weekend: []time.Weekday{time.Saturday, time.Sunday}}
	if d = compute(); d.DueDate != "2025-11-07" || d.Due.Earliest != nil || d.Due.Latest != nil || d.State != "date_only" {
		t.Fatal("nonbusiness start, holiday or cutoff wrong")
	}
	tr.At.Latest = stamp("2025-11-05T12:00:00-05:00")
	if d = compute(); d.LatestDueDate != "2025-11-11" {
		t.Fatal("business range collapsed")
	}
	cal.LastDate = "2025-11-07"
	if d = compute(); d.ReasonCode != "calendar_exhausted" || d.DueDate != "" || d.LatestDueDate != "" {
		t.Fatal("partial calendar leaked a bound")
	}
	cal.LastDate = "2025-11-30"
	tr.At.Latest = stamp("2025-11-02T01:30:00-05:00")
	rule.CutoffLocal = "17:00"
	if d = compute(); d.Due.Earliest == nil || !d.Due.Earliest.Equal(*stamp("2025-11-07T22:00:00Z")) {
		t.Fatal("local cutoff wrong")
	}
	cal.LastDate = "2025-11-06"
	if d = compute(); d.ReasonCode != "calendar_exhausted" || d.Due.Earliest != nil {
		t.Fatal("calendar extrapolated")
	}
	rule.WindowKind = "calendar_months"
	rule.Amount = 1
	rule.TriggerKind = "submission"
	rule.CutoffLocal = ""
	rule.CalendarRevision = ""
	for _, kind := range []string{"draft", "awareness"} {
		tr.Kind = kind
		if _, e := ComputeDeadline(rule, tr, cal, in, asOf); e == nil {
			t.Fatal("unrelated event used")
		}
	}
	tr.Kind = "submission"
	tr.At.Earliest = stamp("2025-01-31T13:00:00-05:00")
	tr.At.Latest = tr.At.Earliest
	tr.At.OriginalOffset = "-05:00"
	if d = compute(); d.Due.Earliest == nil || !d.Due.Earliest.Equal(*stamp("2025-02-28T18:00:00Z")) {
		t.Fatal("calendar month rollover")
	}
	tr.At.Precision = "date"
	if d = compute(); d.Due.Earliest != nil || d.State != "pending" {
		t.Fatal("date-only evidence gained precision")
	}
	rule.TriggerKind = "authority_request"
	tr.Kind = rule.TriggerKind
	rule.WindowKind = "confirmed"
	if compute().State != "pending" {
		t.Fatal("unconfirmed request resolved")
	}
	confirmed := stamp("2025-02-10T09:00:00Z")
	tr.ConfirmedDue = &TimeRange{Earliest: confirmed, Latest: confirmed, Zone: "UTC", Precision: "minute"}
	if d = compute(); d.Due.Earliest == nil || !d.Due.Earliest.Equal(*confirmed) {
		t.Fatal("confirmed request lost")
	}
	tr = nil
	in.TriggerID = ""
	if compute().State != "pending" {
		t.Fatal("missing trigger resolved")
	}
}
func TestM7DeadlineStarterData(t *testing.T) {
	read := func(name string, target any) {
		t.Helper()
		f, e := os.Open("../../deploy/briefs/notification-" + name + ".json")
		if e != nil {
			t.Fatal(e)
		}
		defer f.Close()
		dec := json.NewDecoder(f)
		dec.DisallowUnknownFields()
		if err := dec.Decode(target); err != nil {
			t.Fatal(err)
		}
	}
	var profiles struct {
		Status  string
		Enabled *bool
		Rules   []Rule
	}
	var calendars struct {
		Status    string
		Enabled   *bool
		Calendars []Calendar
	}
	read("profiles", &profiles)
	read("calendars", &calendars)
	if profiles.Status != "provisional, awaiting owner" || profiles.Enabled == nil || *profiles.Enabled || calendars.Status != profiles.Status || calendars.Enabled == nil || *calendars.Enabled || len(calendars.Calendars) != 0 {
		t.Fatal("starter activation or invented calendar")
	}
	seen := map[string]bool{}
	for _, r := range profiles.Rules {
		if seen[r.Ref.ID] || r.Ref.Revision < 1 || r.SourceURL == "" || !r.EffectiveFrom.IsZero() {
			t.Fatal("invalid or active starter rule")
		}
		seen[r.Ref.ID] = true
	}
	for _, id := range []string{"gdpr_notice", "nis2_early", "nis2_notice", "nis2_trust_notice", "nis2_final", "nis2_progress", "nis2_after_handling", "nis2_requested", "sec_determination", "sec_filing", "sec_delay", "sec_amendment"} {
		if !seen[id] {
			t.Fatal("missing starter", id)
		}
	}
}
