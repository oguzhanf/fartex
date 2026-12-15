package launcher

import (
	"errors"
	"regexp"
	"strings"
	"time"
)

// At is elapsed time on one monotonic clock. The wizard reports its cumulative
// question count once, including prompts repeated during retries.
type ReadyObservation struct {
	Stage                    string
	At                       time.Duration
	Questions                int
	API, Screen              string
	Healthy, Fresh, Rendered bool
}

// ReadyBudget describes one Kit trial. API is a non-secret identity, not a URL
// carrying credentials. Installer preparation falls within the observed span.
type ReadyBudget struct {
	Lane, Profile, ReleaseDigest                        string
	OS, Arch, OSVersion, Runtime, VM, Browser           string
	API, Screen, ImagesDigest                           string
	CleanHost, ServicesStopped, PreStaged, EgressDenied bool
	Preparation                                         time.Duration
	InstallerPrepared                                   bool
	Retries                                             int
	Dependencies                                        []string
}

type ReadyReceipt struct {
	Environment                       ReadyBudget
	Questions                         int
	Durations                         map[string]time.Duration
	Acquisition, CommandToOpen, Total time.Duration
	Health, Browser                   ReadyObservation
}

var readyDigest = regexp.MustCompile("^sha256:[0-9a-f]{64}$")

func EvaluateReadiness(observations []ReadyObservation, b ReadyBudget) (ReadyReceipt, error) {
	var zero ReadyReceipt
	if b.Profile != "kit" || !readyDigest.MatchString(b.ReleaseDigest) || !b.ServicesStopped || b.Preparation < 0 || b.Retries < 0 ||
		(b.Screen != "sign-in" && b.Screen != "landing") || b.PreStaged && !b.EgressDenied {
		return zero, errors.New("invalid Kit trial")
	}
	for _, v := range []string{b.OS, b.Arch, b.OSVersion, b.Runtime, b.VM, b.Browser, b.API} {
		if strings.TrimSpace(v) == "" {
			return zero, errors.New("missing trial environment")
		}
	}
	var limit time.Duration
	switch b.Lane {
	case "cold":
		if !b.CleanHost || b.ImagesDigest != "" {
			return zero, errors.New("cold trial requires clean host")
		}
		limit = 15 * time.Minute
	case "warm":
		if b.ImagesDigest != b.ReleaseDigest {
			return zero, errors.New("wrong cached images")
		}
		limit = 2 * time.Minute
	default:
		return zero, errors.New("unknown trial lane")
	}
	stages := [...]string{"download", "command", "wizard", "migrated", "healthy", "browser"}
	if len(observations) != len(stages) {
		return zero, errors.New("incomplete readiness trace")
	}
	durations := make(map[string]time.Duration)
	previous := observations[0].At
	for i, o := range observations {
		if o.Stage != stages[i] || o.At < 0 || o.At < previous || o.Questions < 0 || o.Questions > 5 || o.Stage != "wizard" && o.Questions != 0 {
			return zero, errors.New("invalid stage order, clock or question count")
		}
		durations[o.Stage] = o.At - previous
		previous = o.At
	}
	health, browser := observations[4], observations[5]
	if !health.Healthy || health.API != b.API || !browser.Fresh || !browser.Rendered || browser.API != b.API || browser.Screen != b.Screen {
		return zero, errors.New("missing healthy API or rendered browser evidence")
	}
	total := browser.At - observations[0].At
	if total > limit || total == 0 || b.InstallerPrepared && b.Preparation > total {
		return zero, errors.New("invalid or over-budget readiness span")
	}
	return ReadyReceipt{Environment: b, Questions: observations[2].Questions, Durations: durations, Acquisition: durations["command"], CommandToOpen: browser.At - observations[1].At, Total: total, Health: health, Browser: browser}, nil
}
