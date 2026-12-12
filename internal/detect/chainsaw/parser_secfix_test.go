package chainsaw

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func evLine(eventID, record, systemTime, ruleTime string) string {
	tc := ""
	if systemTime != "" {
		tc = `,"TimeCreated_attributes":{"SystemTime":` + systemTime + `}`
	}
	ts := ""
	if ruleTime != "" {
		ts = `,"timestamp":"` + ruleTime + `"`
	}
	return `{"group":"Sigma","kind":"individual","document":{"kind":"evtx","data":{"Event":{"EventData":{},"System":{"EventID":` + eventID +
		`,"EventRecordID":` + record + `,"Channel":"Security","Computer":"h"` + tc + `}}}},"name":"r","id":"i","level":"low"` + ts + `}`
}

// Item 8: numbers are read as numbers, and a number that does not fit its column
// or is not a whole number is refused, not rounded.
func TestParseHostileNumerics(t *testing.T) {
	good := map[string]uint64{
		`18446744073709551615`: 18446744073709551615, // the largest 64-bit record id
		`9007199254740993`:     9007199254740993,     // not exact in a float64
		`0`:                    0,
		`"123"`:                123,
		`{"#text":"77"}`:       77,
	}
	for text, want := range good {
		m, err := ParseLine([]byte(evLine(`1`, text, `"2022-01-01T00:00:00Z"`, "")))
		if err != nil || m[0].RecordID != want {
			t.Errorf("record id %s: %v %v, want %d", text, m, err, want)
		}
	}
	for _, text := range []string{`18446744073709551616`, `-1`, `1.5`, `1e3`, `5.0`, `"0x10"`, `"18446744073709551616"`, `"-5"`, `"+5"`, `"1e3"`, `true`, `null`, `""`, `1e999`} {
		if m, err := ParseLine([]byte(evLine(`1`, text, `"2022-01-01T00:00:00Z"`, ""))); err == nil {
			t.Errorf("record id %s accepted: %+v", text, m)
		}
	}
	for _, text := range []string{`65536`, `4294967295`, `2147483648`, `-1`, `1.0`, `1e2`, `"abc"`, `"0x1f"`, `18446744073709551615`} {
		if m, err := ParseLine([]byte(evLine(text, `5`, `"2022-01-01T00:00:00Z"`, ""))); err == nil {
			t.Errorf("event id %s accepted: %+v", text, m)
		}
	}
	for text, want := range map[string]int{`0`: 0, `65535`: 65535, `4688`: 4688, `"7045"`: 7045, `{"#text":"106","Qualifiers":0}`: 106} {
		m, err := ParseLine([]byte(evLine(text, `5`, `"2022-01-01T00:00:00Z"`, "")))
		if err != nil || m[0].EventID != want {
			t.Errorf("event id %s: %v %v", text, m, err)
		}
	}
}

func TestParseKeepsLargeNumbersInFieldsExact(t *testing.T) {
	line := `{"group":"Sigma","kind":"individual","document":{"kind":"evtx","data":{"Event":{"EventData":{"DestinationPort":12345678901234567890},"System":{"EventID":3,"EventRecordID":5,"Channel":"S","Computer":"h"}}}},"name":"r","id":"i","level":"low"}`
	m, err := ParseLine([]byte(line))
	if err != nil || m[0].Fields["DestinationPort"] != "12345678901234567890" {
		t.Fatalf("fields = %v err = %v", m, err)
	}
}

// Item 8: an event time outside 1990-01-01 .. now+2 days is not believed. It is
// dropped and the text is kept as claimed. The time of the rule must not hide it.
func TestParseClampsEventTimes(t *testing.T) {
	timeNow = func() time.Time { return time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { timeNow = time.Now })
	for _, tc := range []struct {
		name, system, rule string
		wantZero           bool
		wantClaimed        string
	}{
		{"fine", `"2021-06-10T21:21:26.3907508Z"`, "2021-06-10T21:21:26Z", false, ""},
		{"first day", `"1990-01-01T00:00:00Z"`, "", false, ""},
		{"before 1990", `"1989-12-31T23:59:59Z"`, "2021-06-10T21:21:26Z", true, "1989-12-31T23:59:59Z"},
		{"year 1601", `"1601-01-01T00:00:00Z"`, "2021-06-10T21:21:26Z", true, "1601-01-01T00:00:00Z"},
		{"year 9999", `"9999-12-31T23:59:59Z"`, "2021-06-10T21:21:26Z", true, "9999-12-31T23:59:59Z"},
		{"one day ahead", `"2026-12-14T12:00:00Z"`, "", false, ""},
		{"three days ahead", `"2026-12-16T12:00:00Z"`, "2021-06-10T21:21:26Z", true, "2026-12-16T12:00:00Z"},
		{"not a time", `"yesterday-ish"`, "2021-06-10T21:21:26Z", true, "yesterday-ish"},
		{"control characters", `"20\u000a22\u0000"`, "", true, "20\ufffd22\ufffd"},
		{"no time at all, rule time used", ``, "2021-06-10T21:21:26Z", false, ""},
		{"no time, rule time out of range", ``, "1980-01-01T00:00:00Z", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := ParseLine([]byte(evLine(`1`, `5`, tc.system, tc.rule)))
			if err != nil {
				t.Fatal(err)
			}
			if m[0].Time.IsZero() != tc.wantZero {
				t.Errorf("time = %v, zero wanted = %v", m[0].Time, tc.wantZero)
			}
			if m[0].TimeAsClaimed != tc.wantClaimed {
				t.Errorf("claimed = %q, want %q", m[0].TimeAsClaimed, tc.wantClaimed)
			}
		})
	}
	long := `"` + strings.Repeat("9", 500) + `"`
	m, err := ParseLine([]byte(evLine(`1`, `5`, long, "")))
	if err != nil || len(m[0].TimeAsClaimed) == 0 || len(m[0].TimeAsClaimed) > 64 {
		t.Errorf("claimed time not bounded: %d %v", len(m[0].TimeAsClaimed), err)
	}
	_ = fmt.Sprint
}
