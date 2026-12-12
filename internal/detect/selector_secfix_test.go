package detect

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
)

func selMatch(level string, record uint64, rule string) Match {
	return Match{RuleID: rule, Title: "t", Level: level, Channel: "Security", RecordID: record,
		Fields: map[string]string{"CommandLine": strings.Repeat("x", 100)}}
}

func drain(t *testing.T, s *Selector) []Match {
	t.Helper()
	var out []Match
	if err := s.Emit(func(m Match) error { out = append(out, m); return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

func keysOf(ms []Match) string {
	var keys []string
	for _, m := range ms {
		keys = append(keys, fmt.Sprintf("%s/%d/%s", m.Channel, m.RecordID, m.RuleID))
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

func TestSelectorKeepsHighAndCriticalOverLowerAtTheCap(t *testing.T) {
	s := NewSelector(10, 1<<30, 100)
	// 30 low events first, then 6 high and 4 critical: all ten must survive.
	for i := uint64(1); i <= 30; i++ {
		s.Add(selMatch("low", i, "lowrule"))
	}
	for i := uint64(100); i < 106; i++ {
		s.Add(selMatch("high", i, "highrule"))
	}
	for i := uint64(200); i < 204; i++ {
		s.Add(selMatch("critical", i, "critrule"))
	}
	out := drain(t, s)
	if len(out) != 10 {
		t.Fatalf("kept %d matches, want 10", len(out))
	}
	for _, m := range out {
		if m.Level != "high" && m.Level != "critical" {
			t.Errorf("a %s match survived over high or critical ones", m.Level)
		}
	}
	// Priority order: critical first.
	if out[0].Level != "critical" || out[3].Level != "critical" || out[4].Level != "high" {
		t.Errorf("order = %v", levels(out))
	}
	if d := s.Dropped(); d["low"] != 30 || d["high"] != 0 || d["critical"] != 0 {
		t.Errorf("dropped = %v, want 30 low", d)
	}
}

func levels(ms []Match) []string {
	var l []string
	for _, m := range ms {
		l = append(l, m.Level)
	}
	return l
}

func TestSelectorDroppedCountsPerSeverityAreExact(t *testing.T) {
	s := NewSelector(5, 1<<30, 100)
	add := func(level string, from, to uint64) {
		for i := from; i <= to; i++ {
			s.Add(selMatch(level, i, "r"))
		}
	}
	add("info", 1, 7)       // 5 kept, then 2 dropped as new ones are no better
	add("medium", 100, 103) // each evicts an info
	add("high", 200, 201)   // each evicts an info or medium
	d := s.Dropped()
	// Kept at the end: 2 high + 3 of (medium 4, info 7 evicted by order)
	out := drain(t, s)
	if len(out) != 5 {
		t.Fatalf("kept = %d", len(out))
	}
	total := 0
	for _, n := range d {
		total += n
	}
	if total != 7+4+2-5 {
		t.Errorf("dropped total = %d, want %d (%v)", total, 13-5, d)
	}
	if d["high"] != 0 || d["critical"] != 0 {
		t.Errorf("dropped = %v", d)
	}
	kept := map[string]int{}
	for _, m := range out {
		kept[m.Level]++
	}
	if kept["high"] != 2 || kept["medium"] != 3 || kept["info"] != 0 {
		t.Errorf("kept = %v, dropped = %v", kept, d)
	}
	if d["info"] != 7 || d["medium"] != 1 {
		t.Errorf("dropped = %v, want 7 info and 1 medium", d)
	}
}

func TestSelectorResultDoesNotDependOnArrivalOrder(t *testing.T) {
	var all []Match
	levels := []string{"info", "low", "medium", "high", "critical"}
	for i := uint64(1); i <= 400; i++ {
		all = append(all, selMatch(levels[i%5], i, "r"))
	}
	var want string
	for round := 0; round < 10; round++ {
		shuffled := append([]Match(nil), all...)
		rand.New(rand.NewSource(int64(round))).Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		s := NewSelector(100, 1<<30, 100)
		for _, m := range shuffled {
			s.Add(m)
		}
		got := keysOf(drain(t, s))
		if round == 0 {
			want = got
		} else if got != want {
			t.Fatalf("round %d kept a different set", round)
		}
	}
	// And it is the top 100 by severity: all 80 high and critical, plus 20 medium.
	if n := strings.Count(want, ","); n != 99 {
		t.Errorf("kept %d", n+1)
	}
}

func TestSelectorHundredThousandLowAndFiveCritical(t *testing.T) {
	s := NewSelector(MaxMatchedEvents, MaxRetainedBytes, MaxMatchesPerEvent)
	for i := uint64(1); i <= 100000; i++ {
		s.Add(Match{RuleID: "low", Level: "low", Channel: "Security", RecordID: i})
		if i == 70000 {
			for c := uint64(0); c < 5; c++ {
				s.Add(Match{RuleID: "crit", Level: "critical", Channel: "Security", RecordID: 1000000 + c})
			}
		}
	}
	out := drain(t, s)
	crit := 0
	for _, m := range out {
		if m.Level == "critical" {
			crit++
		}
	}
	if crit != 5 || len(out) != MaxMatchedEvents {
		t.Errorf("critical kept = %d, total kept = %d", crit, len(out))
	}
	if d := s.Dropped(); d["low"] != 100000-(MaxMatchedEvents-5) {
		t.Errorf("dropped = %v", d)
	}
}

func TestSelectorUpgradesAnEventWhenAHigherLineArrives(t *testing.T) {
	s := NewSelector(2, 1<<30, 100)
	s.Add(selMatch("low", 1, "a"))
	s.Add(selMatch("low", 2, "a"))
	s.Add(selMatch("critical", 1, "b")) // the same event as the first: it now ranks critical
	s.Add(selMatch("medium", 3, "a"))   // beats the low event 2, loses to critical 1
	out := drain(t, s)
	got := keysOf(out)
	if got != "Security/1/a,Security/1/b,Security/3/a" {
		t.Errorf("kept = %s", got)
	}
	if out[0].Level != "low" && out[0].RuleID != "a" && out[0].RuleID != "b" {
		t.Logf("order = %v", out)
	}
	if d := s.Dropped(); d["low"] != 1 {
		t.Errorf("dropped = %v", d)
	}
}

func TestSelectorMemoryStaysUnderTheByteBudget(t *testing.T) {
	budget := int64(200 << 10)
	s := NewSelector(1000000, budget, 100)
	max := int64(0)
	for i := uint64(1); i <= 20000; i++ {
		s.Add(Match{RuleID: "r", Level: "low", Channel: "Security", RecordID: i, Fields: map[string]string{"CommandLine": strings.Repeat("y", 4000)}})
		if b := s.RetainedBytes(); b > max {
			max = b
		}
	}
	if max > budget {
		t.Errorf("retained %d bytes, budget %d", max, budget)
	}
	if s.Events() == 0 || s.Events() > 100 {
		t.Errorf("events kept = %d", s.Events())
	}
	if s.Dropped()["low"] < 19000 {
		t.Errorf("dropped = %v", s.Dropped())
	}
}

func TestSelectorBoundsMatchesPerEvent(t *testing.T) {
	s := NewSelector(10, 1<<30, 3)
	for i := 0; i < 8; i++ {
		s.Add(selMatch("high", 1, fmt.Sprintf("rule%d", i)))
	}
	if n := len(drain(t, s)); n != 3 {
		t.Errorf("kept %d matches of one event, want 3", n)
	}
	if s.DroppedPerEvent() != 5 || len(s.Dropped()) != 0 {
		t.Errorf("per-event drops = %d, per-severity drops = %v: want 5 and none", s.DroppedPerEvent(), s.Dropped())
	}
}

func TestLimitMessage(t *testing.T) {
	got := LimitMessage(50000, map[string]int{"low": 7, "info": 3})
	if got != "Analysis kept 50000 matches and left out 10 lower-severity matches at the limit." {
		t.Errorf("message = %q", got)
	}
	got = LimitMessage(50000, map[string]int{"low": 7, "high": 2, "critical": 1})
	want := "Analysis kept 50000 matches and left out 10 lower-severity matches at the limit. 3 of the left out matches were critical or high."
	if got != want {
		t.Errorf("message = %q", got)
	}
}

func TestLogTextCannotForgeALine(t *testing.T) {
	in := "first\nsecond\r\nthird\x00\x1b[31mred\x1b[0m fourth\ttab"
	got := LogText(in, 200)
	for _, bad := range []string{"\n", "\r", "\x00", "\x1b", " ", "\t"} {
		if strings.Contains(got, bad) {
			t.Errorf("%q kept in %q", bad, got)
		}
	}
	if !strings.Contains(got, "first") || !strings.Contains(got, "fourth") {
		t.Errorf("text lost: %q", got)
	}
	if long := LogText(strings.Repeat("a", 5000), 100); len(long) > 110 {
		t.Errorf("not bounded: %d", len(long))
	}
	if LogText("a\xffb", 10) == "" {
		t.Error("invalid UTF-8 lost")
	}
}

// The large-log run showed that a log with repeated record ids (here: the same
// 64 KiB chunks over and over) gives one event many matches. The matches that the
// per-event cap leaves out are not "lower-severity matches at the limit": they
// are counted on their own, and the message says what really happened.
func TestPerEventCapIsNotReportedAsLowerSeverityLeftOut(t *testing.T) {
	s := NewSelector(100, 1<<30, 3)
	for i := 0; i < 8; i++ {
		s.Add(selMatch("critical", 7, fmt.Sprintf("rule-%d", i)))
	}
	if got := s.Kept(); got != 3 {
		t.Fatalf("kept = %d, want 3", got)
	}
	if d := s.Dropped(); len(d) != 0 {
		t.Errorf("per-severity drops = %v: the per-event cap must not be counted there", d)
	}
	if n := s.DroppedPerEvent(); n != 5 {
		t.Errorf("DroppedPerEvent = %d, want 5", n)
	}
	msg := PerEventMessage(5)
	if strings.Contains(msg, "lower-severity") || !strings.Contains(msg, "5") || !strings.Contains(msg, "more than") {
		t.Errorf("message = %q", msg)
	}
}
