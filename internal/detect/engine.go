// Package detect analyses event logs that entered a case. An Engine finds the
// events that detection rules match; the worker writes what it finds to the
// ledger as findings, entities and edges.
package detect

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Limits of one analysis. They are named so the tests, the messages and the
// documentation refer to the same numbers.
const (
	// MaxMatchedEvents is the most matched events that are read from one file. The
	// count is of distinct events: one event that matches three rules counts once.
	MaxMatchedEvents = 50000
	// EngineTimeout is how long the engine may run on one file.
	EngineTimeout = 15 * time.Minute
	// EngineMemoryBytes is the most memory the engine may use for one file.
	EngineMemoryBytes = int64(2) << 30
	// MaxEvidenceBytes is the largest file that is analysed. The file is copied to
	// memory-backed scratch space, so the scratch size and the container memory
	// limit in deploy/compose/kit.yaml are set from this number.
	MaxEvidenceBytes = int64(1) << 30
	// MaxLineBytes is the longest line of engine output that is read. A longer line
	// is skipped and counted, and the run ends partial.
	MaxLineBytes = 16 << 20
)

// Plain messages of a run that ended partial because of a limit of the ledger.
// Findings are kept in every case.
const MessageFindingLimit = "Analysis stopped at the limit of 5,000 findings. Findings were kept."

// MessageGraphLimit says that no more entities or edges were made at a limit.
func MessageGraphLimit(n int) string {
	return "Analysis stopped at the limit of " + groupThousands(n) + " graph items. Findings were kept."
}

func groupThousands(n int) string {
	s := strconv.Itoa(n)
	var out []byte
	for i := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, s[i])
	}
	return string(out)
}

// Match is one detection: one rule that matched one event. Everything in it is
// text from evidence or from a rule, already bounded.
type Match struct {
	RuleID     string
	Title      string
	Level      string // info, low, medium, high, critical
	Authors    []string
	References []string
	Tags       []string
	Channel    string
	EventID    int
	RecordID   uint64
	Time       time.Time
	// TimeAsClaimed is the time text of the event when the time is outside the range
	// that is believed (Time is then the zero time).
	TimeAsClaimed string
	Computer      string
	// Fields are the allow-listed fields of the event.
	Fields map[string]string
	// Aggregate is true when the rule is a count rule and this event is one of
	// the events that made it match.
	Aggregate bool
}

// Stats says what an analysis did.
type Stats struct {
	// Detections is the number of engine output lines that were read.
	Detections int `json:"detections"`
	// MatchedEvents is the number of distinct events that matched.
	MatchedEvents int `json:"matched_events"`
	// Skipped is the number of lines that could not be read (invalid, or too long).
	Skipped int `json:"skipped"`
	// Limited is true when matches were left out at MaxMatchedEvents (the lowest severity first).
	Limited bool `json:"limited"`
	// Kept is the number of matches that were kept and given to emit. DroppedBySeverity
	// counts the matches that were left out at the limit, by severity.
	Kept              int            `json:"kept"`
	DroppedBySeverity map[string]int `json:"dropped_by_severity,omitempty"`
	// DroppedPerEvent is the number of matches left out because one event matched
	// more rules than MaxMatchesPerEvent. They are not in DroppedBySeverity.
	DroppedPerEvent int `json:"dropped_per_event,omitempty"`
	// Partial holds plain messages for the analyst: reasons why the analysis is not
	// complete although the engine ended well (a part of the log skipped, no
	// summary line). The worker ends the run as partial when there is one.
	Partial []string `json:"partial,omitempty"`
	// BadChunks is the number of parts of the log that were left out.
	BadChunks int `json:"bad_chunks,omitempty"`
	// RulesLoaded and RulesNotLoaded are what the engine reported.
	RulesLoaded    int `json:"rules_loaded"`
	RulesNotLoaded int `json:"rules_not_loaded"`
	// Chunks is the number of parts of the log that the engine was given.
	Chunks int `json:"chunks"`
	// DurationMS is how long the engine ran.
	DurationMS int64 `json:"duration_ms"`
	// EngineLog is the engine's own text on stderr, without colour codes and
	// capped. It is for the service log only and never for an analyst.
	EngineLog string `json:"-"`
}

// Engine finds events that detection rules match. A second engine can be added
// without a change to its callers.
type Engine interface {
	// Name is the short name of the engine, for example "chainsaw".
	Name() string
	// Version is the version the engine reports.
	Version(ctx context.Context) (string, error)
	// Analyse reads the event log at path and calls emit for each match. The path
	// is a file that fartex chose; it is never an original file name. An error
	// that is a *UserError holds a plain message for the analyst.
	Analyse(ctx context.Context, path string, emit func(Match) error) (Stats, error)
}

// UserError is a failure whose message is safe and plain enough to show to an
// analyst. Nothing from evidence or from the engine's own text is in it.
type UserError struct {
	Message string
	Cause   error
}

func (e *UserError) Error() string {
	if e.Cause != nil {
		return e.Message + ": " + e.Cause.Error()
	}
	return e.Message
}

func (e *UserError) Unwrap() error { return e.Cause }

// AsUserError returns the *UserError in err's chain.
func AsUserError(err error) (*UserError, bool) {
	var u *UserError
	if errors.As(err, &u) {
		return u, true
	}
	return nil, false
}

var (
	techniquePattern = regexp.MustCompile(`^t\d{4}(\.\d{3})?$`)
	softwareOrGroup  = regexp.MustCompile(`^[sg]\d{4}$`)
)

// SplitTags reads the attack.* tags of a rule. attack.t1059.001 is a technique
// (T1059.001); attack.persistence is a tactic; software and group ids are
// ignored; tags of other families are ignored.
func SplitTags(tags []string) (tactics, techniques []string) {
	seenTactic, seenTechnique := map[string]bool{}, map[string]bool{}
	for _, tag := range tags {
		name, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(tag)), "attack.")
		if !ok || name == "" {
			continue
		}
		switch {
		case techniquePattern.MatchString(name):
			id := strings.ToUpper(name)
			if !seenTechnique[id] {
				seenTechnique[id] = true
				techniques = append(techniques, id)
			}
		case softwareOrGroup.MatchString(name):
		default:
			if !seenTactic[name] {
				seenTactic[name] = true
				tactics = append(tactics, name)
			}
		}
	}
	return tactics, techniques
}

// SeverityOf maps a rule level to the severity of a finding. Sigma writes
// "informational"; the ledger writes "info".
func SeverityOf(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "low":
		return "low"
	case "medium":
		return "medium"
	case "high":
		return "high"
	case "critical":
		return "critical"
	}
	return "info"
}
