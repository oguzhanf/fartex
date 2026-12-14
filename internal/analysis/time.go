package analysis

import (
	"math"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata" // Keep named source zones available on all target platforms.
)

// TimeInput holds the native timestamp and independently supplied clock facts.
// Zone is a verified source zone for local claims. Correction is the measured
// source clock offset from UTC, positive when the source clock is ahead.
// Precision and ErrorBound are nonnegative. A nil ErrorBound means unknown
// clock error.
type TimeInput struct {
	Claimed, Zone, Basis   string
	ObservedAt, IngestedAt time.Time
	Correction, Precision  time.Duration
	ErrorBound             *time.Duration
}

// EventTime retains source and receipt metadata. A UTC estimate and the bounds
// around it are optional. Bounds describe a closed uncertainty interval.
type EventTime struct {
	Claimed, Zone, Basis            string
	BestUTC, EarliestUTC, LatestUTC *time.Time
	ObservedAt, IngestedAt          time.Time
	Precision                       time.Duration
}

const wallTimeLayout = "2006-01-02T15:04:05"

// Constrain the shape before time.Parse, which accepts some offsets and
// fractional precisions outside this contract.
var claimedTimePattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])?$`)

// ResolveTime subtracts the measured source offset and applies precision plus
// measured clock error on each side. Unknown or invalid source time retains
// provenance and receipt times.
func ResolveTime(input TimeInput) EventTime {
	result := EventTime{
		Claimed: input.Claimed, Zone: input.Zone, Basis: input.Basis,
		ObservedAt: input.ObservedAt, IngestedAt: input.IngestedAt, Precision: input.Precision,
	}
	if strings.TrimSpace(input.Basis) == "" || input.Precision < 0 || input.Correction == math.MinInt64 {
		return result
	}
	var radius time.Duration
	if input.ErrorBound != nil {
		clockError := *input.ErrorBound
		if clockError < 0 || input.Precision > math.MaxInt64-clockError {
			return result
		}
		radius = input.Precision + clockError
	}
	claimed, ok := parseClaimedTime(input.Claimed, input.Zone)
	if !ok || !validUTCYear(claimed) {
		return result
	}
	best := claimed.Add(-input.Correction)
	if !validUTCYear(best) {
		return result
	}
	result.BestUTC = &best
	if input.ErrorBound != nil {
		earliest, latest := best.Add(-radius), best.Add(radius)
		if validUTCYear(earliest) && validUTCYear(latest) {
			result.EarliestUTC, result.LatestUTC = &earliest, &latest
		}
	}
	return result
}

func parseClaimedTime(claimed, zone string) (time.Time, bool) {
	match := claimedTimePattern.FindStringSubmatch(claimed)
	if match == nil || match[2] == "-00:00" || strings.HasPrefix(claimed, "0000-") {
		return time.Time{}, false
	}
	if match[2] != "" {
		instant, err := time.Parse(time.RFC3339Nano, claimed)
		return instant.UTC(), err == nil
	}
	if zone == "Z" || strings.HasPrefix(zone, "+") || strings.HasPrefix(zone, "-") {
		// Parse a supplied numeric offset with the same strict validation as an
		// offset in the original claim.
		return parseClaimedTime(claimed+zone, "")
	}
	if zone != "UTC" && !strings.Contains(zone, "/") {
		return time.Time{}, false
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.Time{}, false
	}
	wall, err := time.Parse(wallTimeLayout, claimed)
	if err != nil || !validUTCYear(wall) {
		return time.Time{}, false
	}
	return resolveWallTime(wall, loc)
}

func resolveWallTime(wall time.Time, loc *time.Location) (time.Time, bool) {
	// Every IANA UTC offset lies within a day of the wall clock. Enumerate
	// zone rules in that window to detect gaps and folds of any duration.
	end := wall.Add(24 * time.Hour)
	var resolved time.Time
	var found bool
	for cursor := wall.Add(-24 * time.Hour); !cursor.After(end); {
		local := cursor.In(loc)
		_, offset := local.Zone()
		from, until := local.ZoneBounds()
		candidate := wall.Add(-time.Duration(offset) * time.Second)
		if (from.IsZero() || !candidate.Before(from)) && (until.IsZero() || candidate.Before(until)) {
			if found {
				return time.Time{}, false
			}
			resolved, found = candidate, true
		}
		if until.IsZero() || !until.After(cursor) {
			break
		}
		cursor = until
	}
	return resolved, found
}

func validUTCYear(t time.Time) bool {
	year := t.UTC().Year()
	return year >= 1 && year <= 9999
}

// ProvenBefore reports strict temporal precedence from two closed uncertainty
// intervals. Unknown, invalid or touching intervals cannot prove order.
func ProvenBefore(a, b EventTime) bool {
	return hasValidBounds(a) && hasValidBounds(b) && a.LatestUTC.Before(*b.EarliestUTC)
}

func hasValidBounds(t EventTime) bool {
	return t.EarliestUTC != nil && t.LatestUTC != nil &&
		validUTCYear(*t.EarliestUTC) && validUTCYear(*t.LatestUTC) &&
		!t.LatestUTC.Before(*t.EarliestUTC)
}
