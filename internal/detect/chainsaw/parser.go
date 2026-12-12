// Package chainsaw is the detect.Engine that runs Chainsaw. It runs the
// unmodified binary as a subprocess with an argument list and reads its JSON
// Lines output. The output contract is recorded in
// docs/decisions/M1c-chainsaw-contract.md.
package chainsaw

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/detect"
	"github.com/oguzhanf/fartex/internal/detect/normalize"
)

// MaxRuleTextBytes bounds the text of a rule (title, author, reference, tag) and
// the name of a computer or a channel.
const MaxRuleTextBytes = 512

const maxListItems = 50

// rawLine is one line of `chainsaw hunt --jsonl`. An individual detection has
// "document"; an aggregate (a count rule) has "documents".
type rawLine struct {
	Group      string   `json:"group"`
	Kind       string   `json:"kind"`
	Document   *rawDoc  `json:"document"`
	Documents  []rawDoc `json:"documents"`
	Name       string   `json:"name"`
	Timestamp  string   `json:"timestamp"`
	Authors    []string `json:"authors"`
	Level      string   `json:"level"`
	ID         string   `json:"id"`
	References []string `json:"references"`
	Tags       []string `json:"tags"`
}

type rawDoc struct {
	Kind string `json:"kind"`
	Data *struct {
		Event map[string]any `json:"Event"`
	} `json:"data"`
}

// ParseLine reads one line of engine output. An individual detection gives one
// Match; an aggregate gives one Match for each event that made the rule match.
// An error means the line cannot be used.
func ParseLine(line []byte) ([]detect.Match, error) {
	var raw rawLine
	// Numbers are read as text (json.Number): a record id of 2^64-1 or a number in
	// a field stays exact, and the code decides what fits.
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		return nil, errors.New("the line is not valid JSON")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the line is not valid JSON")
	}
	var docs []rawDoc
	switch raw.Kind {
	case "individual":
		if raw.Document == nil {
			return nil, errors.New("an individual detection has no document")
		}
		docs = []rawDoc{*raw.Document}
	case "aggregate":
		docs = raw.Documents
	default:
		return nil, fmt.Errorf("unknown detection kind")
	}
	if len(docs) == 0 {
		return nil, errors.New("the detection has no document")
	}
	title := bounded(raw.Name)
	ruleID := bounded(raw.ID)
	if ruleID == "" {
		// A rule without an id gets one that is the same every time for the same name.
		sum := sha256.Sum256([]byte(raw.Name))
		ruleID = "unnamed:" + hex.EncodeToString(sum[:6])
	}
	authors, references, tags := boundedList(raw.Authors), boundedList(raw.References), boundedList(raw.Tags)
	var ruleTime time.Time
	if raw.Timestamp != "" {
		if t, err := time.Parse(time.RFC3339Nano, raw.Timestamp); err == nil && plausible(t) {
			ruleTime = t.UTC()
		}
	}
	out := make([]detect.Match, 0, len(docs))
	for _, doc := range docs {
		match, err := eventOf(doc)
		if err != nil {
			return nil, err
		}
		match.RuleID, match.Title, match.Level = ruleID, title, detect.SeverityOf(raw.Level)
		match.Authors, match.References, match.Tags = authors, references, tags
		match.Aggregate = raw.Kind == "aggregate"
		// The time of the rule stands in only for an event that has no time. An
		// event time that was claimed and not believed is not hidden by it.
		if match.Time.IsZero() && match.TimeAsClaimed == "" {
			match.Time = ruleTime
		}
		out = append(out, match)
	}
	return out, nil
}

func eventOf(doc rawDoc) (detect.Match, error) {
	var m detect.Match
	if doc.Data == nil || doc.Data.Event == nil {
		return m, errors.New("the detection has no event")
	}
	event := doc.Data.Event
	system, _ := event["System"].(map[string]any)
	if system == nil {
		return m, errors.New("the event has no System section")
	}
	id, ok := integer(system["EventID"])
	if !ok || id > maxEventID {
		return m, errors.New("the event has no usable EventID")
	}
	record, ok := integer(system["EventRecordID"])
	if !ok {
		return m, errors.New("the event has no record id")
	}
	channel, _ := system["Channel"].(string)
	if channel == "" {
		return m, errors.New("the event has no channel")
	}
	computer, _ := system["Computer"].(string)
	m.EventID, m.RecordID = int(id), record
	m.Channel, m.Computer = bounded(channel), bounded(computer)
	if attrs, ok := system["TimeCreated_attributes"].(map[string]any); ok {
		if text, ok := attrs["SystemTime"].(string); ok {
			if t, err := time.Parse(time.RFC3339Nano, text); err == nil && plausible(t) {
				m.Time = t.UTC()
			} else {
				m.TimeAsClaimed = claimed(text)
			}
		}
	}
	data := map[string]any{}
	if user, ok := event["UserData"].(map[string]any); ok {
		flatten(data, user, 2)
	}
	if ed, ok := event["EventData"].(map[string]any); ok {
		for k, v := range ed {
			data[k] = v
		}
	}
	m.Fields = normalize.SelectFields(data)
	return m, nil
}

// flatten copies the fields of UserData. Its fields sit one level below a
// wrapper element such as EventXML.
func flatten(dst, src map[string]any, depth int) {
	for k, v := range src {
		if child, ok := v.(map[string]any); ok && depth > 0 {
			flatten(dst, child, depth-1)
			continue
		}
		if _, exists := dst[k]; !exists {
			dst[k] = v
		}
	}
}

// maxEventID is the largest event id: Windows event ids are 16 bit (the qualifiers
// are separate), and the ledger column is a 32 bit integer.
const maxEventID = 65535

// The range of event times that is believed. A time outside it is dropped and the
// text is kept as claimed (a log can carry any time: a cleared clock, a forged one).
var earliestEventTime = time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC)

const latestEventSlack = 48 * time.Hour

// timeNow is the clock. A test sets it.
var timeNow = time.Now

func plausible(t time.Time) bool {
	return !t.Before(earliestEventTime) && !t.After(timeNow().Add(latestEventSlack))
}

// claimed is the time text as the log wrote it, bounded and with control
// characters replaced.
func claimed(text string) string {
	text = normalize.Clean(text, 64)
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '�'
		}
		return r
	}, text)
}

// integer reads a whole number from 0 to 2^64-1 that the engine wrote as a
// number, as text, or as an object with "#text" (an element that has attributes).
// Anything else (a sign, a fraction, an exponent, a hexadecimal form, a number
// that does not fit) is refused.
func integer(v any) (uint64, bool) {
	switch value := v.(type) {
	case json.Number:
		return digits(value.String())
	case string:
		return digits(strings.TrimSpace(value))
	case map[string]any:
		return integer(value["#text"])
	}
	return 0, false
}

func digits(s string) (uint64, bool) {
	if s == "" || len(s) > 20 {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

func bounded(s string) string { return normalize.Clean(s, MaxRuleTextBytes) }

func boundedList(list []string) []string {
	if len(list) > maxListItems {
		list = list[:maxListItems]
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		out = append(out, bounded(item))
	}
	return out
}
