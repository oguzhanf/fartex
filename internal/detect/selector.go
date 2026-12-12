package detect

import (
	"container/heap"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits of what one analysis keeps in memory. They are named so the tests, the
// messages and the documents refer to the same numbers.
const (
	// MaxRetainedBytes is the estimated size of the matches that one analysis may
	// hold in memory before the lowest-priority events are left out.
	MaxRetainedBytes = int64(256) << 20
	// MaxMatchesPerEvent is the most matches (rules) kept for one event. A further
	// match of the same event is counted as left out.
	MaxMatchesPerEvent = 100
)

// severityRank orders the levels of a match: a higher number is kept first.
func severityRank(level string) int {
	switch level {
	case "critical":
		return 4
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	}
	return 0
}

type selKey struct {
	channel string
	record  uint64
}

type selEntry struct {
	key     selKey
	rank    int
	matches []Match
	bytes   int64
	index   int
}

// worse reports whether a ranks below b in the total order that decides what is
// kept: severity (higher is better), then the channel (earlier is better), then
// the record id (lower is better). The order does not depend on arrival order.
func worse(a, b *selEntry) bool {
	if a.rank != b.rank {
		return a.rank < b.rank
	}
	if a.key.channel != b.key.channel {
		return a.key.channel > b.key.channel
	}
	return a.key.record > b.key.record
}

// selHeap is a min-heap: the entry that is worst by the total order is on top.
type selHeap []*selEntry

func (h selHeap) Len() int           { return len(h) }
func (h selHeap) Less(i, j int) bool { return worse(h[i], h[j]) }
func (h selHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}
func (h *selHeap) Push(x any) { e := x.(*selEntry); e.index = len(*h); *h = append(*h, e) }
func (h *selHeap) Pop() any {
	old := *h
	n := len(old)
	e := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	return e
}

// Selector keeps the most important events of an engine's output. Engines such as
// Chainsaw print all their detections in no useful order, so the selector reads
// them all and keeps at most maxEvents distinct events, the most severe first:
// critical and high events are never left out for a medium, low or info event.
// What it keeps does not depend on the order in which the matches arrive (except
// for the matches of an event that was already left out once and then comes
// back at a higher severity). Memory is bounded by maxEvents, by maxBytes (an
// estimate from the sizes of the strings) and by maxPerEvent. Left-out matches
// are only counted, by severity.
type Selector struct {
	maxEvents, maxPerEvent int
	maxBytes               int64
	entries                map[selKey]*selEntry
	heap                   selHeap
	bytes                  int64
	kept                   int
	dropped                map[string]int
	droppedPerEvent        int
}

// NewSelector makes a selector with the given limits. A value of zero or less
// means the default for that limit.
func NewSelector(maxEvents int, maxBytes int64, maxPerEvent int) *Selector {
	if maxEvents <= 0 {
		maxEvents = MaxMatchedEvents
	}
	if maxBytes <= 0 {
		maxBytes = MaxRetainedBytes
	}
	if maxPerEvent <= 0 {
		maxPerEvent = MaxMatchesPerEvent
	}
	return &Selector{maxEvents: maxEvents, maxBytes: maxBytes, maxPerEvent: maxPerEvent,
		entries: map[selKey]*selEntry{}, dropped: map[string]int{}}
}

func sizeOf(m Match) int64 {
	n := int64(256 + len(m.RuleID) + len(m.Title) + len(m.Channel) + len(m.Computer) + len(m.TimeAsClaimed))
	for _, list := range [][]string{m.Authors, m.References, m.Tags} {
		for _, s := range list {
			n += int64(len(s)) + 16
		}
	}
	for k, v := range m.Fields {
		n += int64(len(k)+len(v)) + 48
	}
	return n
}

func (s *Selector) drop(m Match) { s.dropped[levelName(m.Level)]++ }

func levelName(level string) string {
	switch level {
	case "critical", "high", "medium", "low":
		return level
	}
	return "info"
}

func (s *Selector) evictWorst() {
	e := heap.Pop(&s.heap).(*selEntry)
	delete(s.entries, e.key)
	s.bytes -= e.bytes
	s.kept -= len(e.matches)
	for _, m := range e.matches {
		s.drop(m)
	}
}

// Add offers one match.
func (s *Selector) Add(m Match) {
	key := selKey{m.Channel, m.RecordID}
	rank := severityRank(m.Level)
	size := sizeOf(m)
	if e, ok := s.entries[key]; ok {
		if len(e.matches) >= s.maxPerEvent {
			s.droppedPerEvent++
			return
		}
		e.matches = append(e.matches, m)
		e.bytes += size
		s.bytes += size
		s.kept++
		if rank > e.rank {
			e.rank = rank
			heap.Fix(&s.heap, e.index)
		}
	} else {
		e := &selEntry{key: key, rank: rank, matches: []Match{m}, bytes: size}
		if len(s.entries) >= s.maxEvents {
			if !worse(s.heap[0], e) {
				s.drop(m) // the new event ranks no higher than the worst that is kept
				return
			}
			s.evictWorst()
		}
		s.entries[key] = e
		heap.Push(&s.heap, e)
		s.bytes += size
		s.kept++
	}
	for s.bytes > s.maxBytes && len(s.heap) > 0 {
		s.evictWorst()
	}
}

// Kept is the number of matches that are held now.
func (s *Selector) Kept() int { return s.kept }

// Events is the number of distinct events that are held now.
func (s *Selector) Events() int { return len(s.entries) }

// RetainedBytes is the estimated size of what is held.
func (s *Selector) RetainedBytes() int64 { return s.bytes }

// Dropped returns the number of matches that were left out, by severity.
func (s *Selector) Dropped() map[string]int {
	out := make(map[string]int, len(s.dropped))
	for k, v := range s.dropped {
		out[k] = v
	}
	return out
}

// Emit calls emit for every kept match, the most severe events first, then by
// channel and record id, and then releases what it held. It stops at the first
// error of emit.
func (s *Selector) Emit(emit func(Match) error) error {
	list := make([]*selEntry, 0, len(s.entries))
	for _, e := range s.entries {
		list = append(list, e)
	}
	sort.Slice(list, func(i, j int) bool { return worse(list[j], list[i]) })
	s.entries, s.heap, s.bytes, s.kept = map[selKey]*selEntry{}, nil, 0, 0
	for _, e := range list {
		for _, m := range e.matches {
			if err := emit(m); err != nil {
				return err
			}
		}
	}
	return nil
}

// LimitMessage is the plain message of a run that left matches out at the limit.
// kept is the number of matches that were kept; dropped counts the matches that
// were left out, by severity.
func LimitMessage(kept int, dropped map[string]int) string {
	total, important := 0, 0
	for level, n := range dropped {
		total += n
		if level == "critical" || level == "high" {
			important += n
		}
	}
	text := fmt.Sprintf("Analysis kept %d matches and left out %d lower-severity matches at the limit.", kept, total)
	if important > 0 {
		text += fmt.Sprintf(" %d of the left out matches were critical or high.", important)
	}
	return text
}

var logAnsi = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// LogText makes text from the engine or from evidence safe for one line of the
// service log: colour codes are removed, every run of control characters and
// line separators (new line, carriage return, NUL, tab, U+2028, U+2029) becomes
// one space, invalid UTF-8 is replaced, and the result is cut to max bytes.
func LogText(s string, max int) string {
	s = logAnsi.ReplaceAllString(strings.ToValidUTF8(s, "�"), "")
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsControl(r) || r == ' ' || r == ' ' || r == '\u0085' {
			if !space {
				b.WriteByte(' ')
				space = true
			}
			continue
		}
		space = false
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if len(out) > max {
		n := max
		for n > 0 && !utf8.RuneStart(out[n]) {
			n--
		}
		out = out[:n] + "..."
	}
	return out
}

// DroppedPerEvent is the number of matches that were left out because their
// event already held the most matches that one event may keep. It is counted
// apart from Dropped: those matches belong to an event that is kept.
func (s *Selector) DroppedPerEvent() int { return s.droppedPerEvent }

// PerEventMessage is the plain message for matches that one event had in excess.
func PerEventMessage(n int) string {
	return fmt.Sprintf("%d matches were left out because some events matched more than %d rules; the first %d matches of each such event were kept.", n, MaxMatchesPerEvent, MaxMatchesPerEvent)
}
