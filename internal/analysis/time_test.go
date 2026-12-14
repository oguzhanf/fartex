package analysis

import (
	"math"
	"testing"
	"time"
)

func TestM3TimeBounds(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 123456789, time.UTC)
	observed := now.Add(time.Hour)
	ingested := now.Add(2 * time.Hour)
	zero := time.Duration(0)
	measuredError := 2 * time.Second
	negativeError := -time.Nanosecond
	t.Run("explicit offsets and measured correction", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			claimed    string
			zone       string
			correction time.Duration
		}{
			{"UTC", "2026-01-10T12:00:00.123456789Z", "", 0},
			{"explicit offset", "2026-01-10T16:00:00.123456789+04:00", "", 0},
			{"verified offset", "2026-01-10T16:00:00.123456789", "+04:00", 0},
			{"positive drift", "2026-01-10T12:00:04.123456789Z", "", 4 * time.Second},
			{"negative drift", "2026-01-10T11:59:56.123456789Z", "", -4 * time.Second},
			{"named zone", "2026-01-10T07:00:00.123456789", "America/New_York", 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				input := TimeInput{
					Claimed: tc.claimed, Zone: tc.zone, Basis: "source",
					ObservedAt: observed, IngestedAt: ingested,
					Correction: tc.correction, Precision: time.Second, ErrorBound: &measuredError,
				}
				got := ResolveTime(input)
				checkEventTimeMetadata(t, input, got)
				assertUTC(t, "best", got.BestUTC, now)
				assertUTC(t, "earliest", got.EarliestUTC, now.Add(-3*time.Second))
				assertUTC(t, "latest", got.LatestUTC, now.Add(3*time.Second))
			})
		}
	})
	t.Run("unverified or impossible source clocks", func(t *testing.T) {
		for _, tc := range []struct{ claimed, zone, basis string }{
			{"2026-11-01T01:30:00", "America/New_York", "source"},
			{"2026-03-08T02:30:00", "America/New_York", "source"},
			{"2026-01-10T12:00:00", "", "source"},
			{"2026-01-10T12:00:00", "Local", "source"},
			{"2026-01-10T12:00:00", "ET", "source"},
			{"2026-01-10T12:00:00Z", "", ""},
			{"2026-01-10T12:00:00Z", "", " "},
			{"2026-01-10T12:00:00-00:00", "", "source"},
			{"2026-01-10T12:00:00+24:00", "", "source"},
			{"2026-01-10T12:00:00+01:60", "", "source"},
			{"2026-01-10T24:00:00Z", "", "source"},
			{"2026-01-10T12:00:60Z", "", "source"},
			{"2026-02-30T12:00:00Z", "", "source"},
			{"2026-01-10T12:00:00.1234567891Z", "", "source"},
			{"0000-01-01T12:00:00Z", "", "source"},
			{"0000-12-31T23:30:00-01:00", "", "source"},
			{"0001-01-01T00:00:00+01:00", "", "source"},
		} {
			input := TimeInput{Claimed: tc.claimed, Zone: tc.zone, Basis: tc.basis, ObservedAt: observed, IngestedAt: ingested, ErrorBound: &zero}
			got := ResolveTime(input)
			checkEventTimeMetadata(t, input, got)
			if got.BestUTC != nil || got.EarliestUTC != nil || got.LatestUTC != nil {
				t.Errorf("resolved unverified or impossible clock %q %q %q: %+v", tc.claimed, tc.zone, tc.basis, got)
			}
		}
	})
	t.Run("invalid precision or error never makes an interval", func(t *testing.T) {
		for _, tc := range []struct {
			correction, precision time.Duration
			bound                 *time.Duration
		}{
			{0, -time.Nanosecond, &zero},
			{0, 0, &negativeError},
			{0, math.MaxInt64, &measuredError},
			{math.MinInt64, 0, &zero},
		} {
			input := TimeInput{Claimed: "2026-01-10T12:00:00Z", Basis: "source", Correction: tc.correction, Precision: tc.precision, ErrorBound: tc.bound}
			if got := ResolveTime(input); got.BestUTC != nil || got.EarliestUTC != nil || got.LatestUTC != nil {
				t.Errorf("invalid clock metadata resolved: %+v", got)
			}
		}
	})
	t.Run("missing error leaves estimate without bounds", func(t *testing.T) {
		input := TimeInput{Claimed: "2026-01-10T12:00:00.123456789Z", Basis: "source", Precision: time.Second}
		got := ResolveTime(input)
		assertUTC(t, "best", got.BestUTC, now)
		if got.EarliestUTC != nil || got.LatestUTC != nil || ProvenBefore(got, EventTime{EarliestUTC: &ingested, LatestUTC: &ingested}) {
			t.Fatal("an unknown error acquired a bound or proved order")
		}
	})
	t.Run("closed intervals and arrival order", func(t *testing.T) {
		input := TimeInput{
			Claimed: "2026-01-10T12:00:00.123456789Z", Basis: "source",
			ObservedAt: ingested, IngestedAt: ingested, Precision: time.Second, ErrorBound: &zero,
		}
		a := ResolveTime(input)
		edge := now.Add(time.Second)
		overlap := edge.Add(-time.Nanosecond)
		separate := edge.Add(time.Nanosecond)
		for _, tc := range []struct {
			name string
			b    EventTime
			want bool
		}{
			{"equal intervals", a, false},
			{"overlap", EventTime{EarliestUTC: &overlap, LatestUTC: &separate}, false},
			{"touching filter edge", EventTime{EarliestUTC: &edge, LatestUTC: &edge}, false},
			{"one nanosecond after filter edge", EventTime{EarliestUTC: &separate, LatestUTC: &separate, ObservedAt: observed, IngestedAt: observed}, true},
			{"inverted interval", EventTime{EarliestUTC: &separate, LatestUTC: &overlap}, false},
			{"missing endpoint", EventTime{EarliestUTC: &separate}, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := ProvenBefore(a, tc.b); got != tc.want {
					t.Errorf("ProvenBefore = %v, want %v", got, tc.want)
				}
				if ProvenBefore(tc.b, a) {
					t.Error("reverse ordering was proven")
				}
			})
		}
	})
}

func checkEventTimeMetadata(t *testing.T, input TimeInput, got EventTime) {
	t.Helper()
	if got.Claimed != input.Claimed || got.Zone != input.Zone || got.Basis != input.Basis ||
		got.ObservedAt != input.ObservedAt || got.IngestedAt != input.IngestedAt || got.Precision != input.Precision {
		t.Fatalf("clock provenance changed: %+v", got)
	}
}

func assertUTC(t *testing.T, name string, got *time.Time, want time.Time) {
	t.Helper()
	if got == nil || !got.Equal(want) || got.Location() != time.UTC {
		t.Errorf("%s UTC = %v, want %v", name, got, want)
	}
}
