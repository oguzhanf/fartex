package briefs

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

type RuleRef struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision,string"`
}

type Rule struct {
	Ref              RuleRef    `json:"ref"`
	Regime           string     `json:"regime"`
	RecipientKind    string     `json:"recipient_kind"`
	TriggerKind      string     `json:"trigger_kind"`
	WindowKind       string     `json:"window_kind"`
	SourceURL        string     `json:"source_url"`
	TZData           []byte     `json:"tz_data,omitempty"`
	Zone             string     `json:"zone"`
	TZRevision       string     `json:"tz_revision"`
	CalendarRevision string     `json:"calendar_revision"`
	CutoffLocal      string     `json:"cutoff_local"`
	CountConvention  string     `json:"count_convention"`
	Amount           int        `json:"amount"`
	Exceptions       []string   `json:"exceptions"`
	EffectiveFrom    time.Time  `json:"effective_from"`
	EffectiveUntil   *time.Time `json:"effective_until"`
}

type Calendar struct {
	Revision    string         `json:"revision"`
	Zone        string         `json:"zone"`
	FirstDate   string         `json:"first_date"`
	LastDate    string         `json:"last_date"`
	ClosedDates []string       `json:"closed_dates"`
	Weekend     []time.Weekday `json:"weekend"`
}

type Trigger struct {
	ConfirmedDue *TimeRange  `json:"confirmed_due,omitempty"`
	ID           string      `json:"id"`
	Kind         string      `json:"kind"`
	SupersedesID string      `json:"supersedes_id"`
	At           TimeRange   `json:"at"`
	RecordedAt   time.Time   `json:"recorded_at"`
	Basis        EvidenceRef `json:"basis"`
}

type DeadlineInput struct {
	CaseID        string  `json:"case_id"`
	DecisionID    string  `json:"decision_id"`
	Applicability string  `json:"applicability"`
	ExceptionCode string  `json:"exception_code"`
	Rule          RuleRef `json:"rule"`
	TriggerID     string  `json:"trigger_id"`
	SupersedesID  string  `json:"supersedes_id"`
}

type Deadline struct {
	Receipt          *Trigger    `json:"receipt,omitempty"`
	ID               string      `json:"id"`
	CaseID           string      `json:"case_id"`
	TriggerID        string      `json:"trigger_id"`
	DecisionID       string      `json:"decision_id"`
	State            string      `json:"state"`
	ReasonCode       string      `json:"reason_code"`
	SupersedesID     string      `json:"supersedes_id"`
	Rule             RuleRef     `json:"rule"`
	Due              TimeRange   `json:"due"`
	DueDate          string      `json:"due_date"`
	LatestDueDate    string      `json:"latest_due_date"`
	CalendarRevision string      `json:"calendar_revision"`
	TZRevision       string      `json:"tz_revision"`
	SourceURL        string      `json:"source_url"`
	Basis            EvidenceRef `json:"basis"`
}

var errClock = errors.New("invalid notification clock")

// ComputeDeadline is a tracking aid. Its only inputs are reviewed configuration
// and recorded events. It has no delivery or scheduling side effects.
func ComputeDeadline(rule Rule, trigger *Trigger, cal Calendar, in DeadlineInput, asOf time.Time) (Deadline, error) {
	d := Deadline{CaseID: in.CaseID, Rule: in.Rule, TriggerID: in.TriggerID, DecisionID: in.DecisionID, SupersedesID: in.SupersedesID, CalendarRevision: rule.CalendarRevision, TZRevision: rule.TZRevision, SourceURL: rule.SourceURL, State: "pending"}
	if rule.Ref != in.Rule || rule.Ref.ID == "" || rule.Ref.Revision < 1 ||
		rule.Regime == "" || rule.RecipientKind == "" || rule.TriggerKind == "" ||
		rule.EffectiveFrom.IsZero() || !strings.HasPrefix(rule.SourceURL, "https://") ||
		asOf.Before(rule.EffectiveFrom) || rule.EffectiveUntil != nil && !asOf.Before(*rule.EffectiveUntil) {
		return Deadline{}, errClock
	}
	if trigger != nil {
		if trigger.ID == "" || trigger.ID != in.TriggerID || trigger.Kind != rule.TriggerKind || trigger.RecordedAt.IsZero() ||
			trigger.RecordedAt.After(asOf) || trigger.Basis.ID == "" || trigger.At.Zone == "" || trigger.At.Precision == "" {
			return Deadline{}, errClock
		}
		d.Basis = trigger.Basis
	}
	if in.DecisionID == "" || in.Applicability == "" || in.Applicability == "pending" {
		d.ReasonCode = "missing_applicability"
		return d, nil
	}
	if in.Applicability != "applies" && in.Applicability != "does_not_apply" {
		return Deadline{}, errClock
	}
	if trigger == nil {
		d.ReasonCode = "missing_trigger"
		return d, nil
	}
	lo, hi := trigger.At.Earliest, trigger.At.Latest
	if lo == nil || hi == nil {
		d.ReasonCode = "incomplete_bounds"
		return d, nil
	}
	if hi.Before(*lo) || lo.Before(rule.EffectiveFrom) || hi.After(trigger.RecordedAt) || lo.Nanosecond()%1000 != 0 || hi.Nanosecond()%1000 != 0 {
		return Deadline{}, errClock
	}
	if in.ExceptionCode != "" {
		if !slices.Contains(rule.Exceptions, in.ExceptionCode) {
			return Deadline{}, errClock
		}
		d.State = "exception"
		d.ReasonCode = in.ExceptionCode
		return d, nil
	}
	if in.Applicability == "does_not_apply" {
		d.State = "does_not_apply"
		return d, nil
	}
	if rule.WindowKind == "confirmed" {
		due := trigger.ConfirmedDue
		if due == nil || due.Earliest == nil || due.Latest == nil {
			d.ReasonCode = "confirmation_required"
			return d, nil
		}
		if due.Zone == "" || due.Precision == "" || due.Latest.Before(*due.Earliest) || due.Earliest.Before(*lo) {
			return Deadline{}, errClock
		}
		if due.Precision == "date" || due.Precision == "day" {
			d.State = "date_only"
			d.DueDate = due.Earliest.Format(time.DateOnly)
			d.LatestDueDate = due.Latest.Format(time.DateOnly)
			d.Due.Zone = due.Zone
			d.Due.Precision = "date"
			return d, nil
		}
		d.State = "estimate"
		d.Due = *due
		return d, nil
	}
	if rule.WindowKind == "manual" {
		d.ReasonCode = "confirmation_required"
		return d, nil
	}
	if (trigger.At.Precision == "date" || trigger.At.Precision == "day") && rule.WindowKind != "business_days" {
		d.ReasonCode = "insufficient_precision"
		return d, nil
	}
	if rule.Amount < 1 || rule.Amount > 10000 {
		return Deadline{}, errClock
	}
	// A non-UTC profile supplies exact TZif bytes so a later host update cannot
	// silently change a replay. A revision is the SHA-256 of those bytes.
	loc := time.UTC
	if rule.Zone != "UTC" {
		if rule.Zone == "" || len(rule.TZData) == 0 {
			d.ReasonCode = "missing_timezone"
			return d, nil
		}
		if len(rule.TZData) > 1<<20 || fmt.Sprintf("%x", sha256.Sum256(rule.TZData)) != rule.TZRevision {
			return Deadline{}, errClock
		}
		var err error
		loc, err = time.LoadLocationFromTZData(rule.Zone, rule.TZData)
		if err != nil {
			return Deadline{}, errClock
		}
	} else if rule.TZRevision != "fixed" {
		return Deadline{}, errClock
	}
	a, b := lo.In(loc), hi.In(loc)
	precision := trigger.At.Precision
	switch rule.WindowKind {
	case "elapsed_hours":
		span := time.Duration(rule.Amount) * time.Hour
		a, b = a.Add(span), b.Add(span)
	case "calendar_months":
		if rule.Amount > 120 {
			return Deadline{}, errClock
		}
		var ok bool
		a, ok = monthEnd(a, rule.Amount)
		if !ok {
			d.ReasonCode = "ambiguous_time"
			return d, nil
		}
		b, ok = monthEnd(b, rule.Amount)
		if !ok || b.Before(a) {
			d.ReasonCode = "ambiguous_time"
			return d, nil
		}
	case "business_days":
		if cal.Revision == "" || cal.Revision != rule.CalendarRevision || cal.Zone != rule.Zone || len(cal.Weekend) == 0 || cal.FirstDate == "" || cal.LastDate == "" {
			d.ReasonCode = "missing_calendar"
			return d, nil
		}
		days, err := businessCalendar(cal)
		if err != nil {
			return Deadline{}, err
		}
		if rule.CountConvention != "next_business_day_is_one" && rule.CountConvention != "include_business_trigger" {
			return Deadline{}, errClock
		}
		d.DueDate = days(a, rule)
		d.LatestDueDate = days(b, rule)
		if d.DueDate == "" || d.LatestDueDate == "" {
			d.DueDate = ""
			d.LatestDueDate = ""
			d.ReasonCode = "calendar_exhausted"
			return d, nil
		}
		if rule.CutoffLocal == "" {
			d.State = "date_only"
			d.ReasonCode = "missing_cutoff"
			d.Due.Zone = rule.Zone
			d.Due.Precision = "date"
			return d, nil
		}
		if _, e := time.Parse("15:04", rule.CutoffLocal); e != nil {
			return Deadline{}, errClock
		}
		var ok bool
		a, ok = localCutoff(d.DueDate, rule.CutoffLocal, loc)
		if !ok {
			d.ReasonCode = "ambiguous_time"
			return d, nil
		}
		b, ok = localCutoff(d.LatestDueDate, rule.CutoffLocal, loc)
		if !ok {
			d.ReasonCode = "ambiguous_time"
			return d, nil
		}
		precision = "minute"
	default:
		return Deadline{}, errClock
	}
	d.State = "estimate"
	d.Due = TimeRange{Earliest: &a, Latest: &b, Zone: rule.Zone, OriginalOffset: a.Format("-07:00"), Precision: precision}
	return d, nil
}

// Reject wall times skipped or repeated at a zone transition. Input folds,
// unlike calculated wall times, already have explicit instant bounds.
func uniqueWall(t time.Time) bool {
	start, end := t.ZoneBounds()
	_, offset := t.Zone()
	for _, edge := range []time.Time{start.Add(-time.Second), end} {
		if edge.Year() < 2 {
			continue
		}
		_, other := edge.In(t.Location()).Zone()
		if offset != other && t.Add(time.Duration(offset-other)*time.Second).Format(time.DateTime) == t.Format(time.DateTime) {
			return false
		}
	}
	return true
}

func localCutoff(day, clock string, loc *time.Location) (time.Time, bool) {
	wall := day + " " + clock
	t, err := time.ParseInLocation("2006-01-02 15:04", wall, loc)
	return t, err == nil && t.Format("2006-01-02 15:04") == wall && uniqueWall(t)
}

func monthEnd(t time.Time, n int) (time.Time, bool) {
	y, m, day := t.Date()
	end := time.Date(y, m+time.Month(n)+1, 0, 0, 0, 0, 0, time.UTC)
	day = min(day, end.Day())
	v := time.Date(end.Year(), end.Month(), day, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
	return v, v.Day() == day && v.Format(time.TimeOnly) == t.Format(time.TimeOnly) && uniqueWall(v)
}

// Count civil dates in UTC after extracting the local start date. There is
// no implicit holiday list or extrapolation beyond the supplied coverage.
func businessCalendar(c Calendar) (func(time.Time, Rule) string, error) {
	closed := map[string]bool{}
	if c.FirstDate > c.LastDate || len(c.ClosedDates) > 10000 || len(c.Weekend) >= 7 {
		return nil, errClock
	}
	for _, w := range c.Weekend {
		if w < 0 || w > 6 {
			return nil, errClock
		}
	}
	for _, day := range append([]string{c.FirstDate, c.LastDate}, c.ClosedDates...) {
		if _, e := time.Parse(time.DateOnly, day); e != nil || day < c.FirstDate || day > c.LastDate {
			return nil, errClock
		}
	}
	for _, day := range c.ClosedDates {
		closed[day] = true
	}
	return func(start time.Time, r Rule) string {
		y, m, d := start.Date()
		t := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		left := r.Amount
		for i := 0; i < 50000; i++ {
			day := t.Format(time.DateOnly)
			if day < c.FirstDate || day > c.LastDate {
				return ""
			}
			if (i > 0 || r.CountConvention == "include_business_trigger") && !closed[day] && !slices.Contains(c.Weekend, t.Weekday()) {
				left--
				if left == 0 {
					return day
				}
			}
			t = t.AddDate(0, 0, 1)
		}
		return ""
	}, nil
}
