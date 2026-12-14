// Package m3exit checks protected qualification inputs against defender observations.
package m3exit

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"regexp"
	"slices"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
)

var uuid = regexp.MustCompile("^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$")

type Receipt struct {
	Mode, Case, Origin, TruthSHA256, Scope, Approval, Kind string
	IsolationAt, Expires                                   time.Time
}

// Verify authenticates the exact receipt bytes with a separately provisioned
// owner key. A synthetic controller has no authority over the other modes.
func Verify(mode, id, origin string, digest [32]byte, data, sig []byte, key ed25519.PublicKey, now time.Time) error {
	var r Receipt
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&r) != nil || d.Decode(new(any)) != io.EOF || !uuid.MatchString(id) || r.Case != id || r.Mode != mode ||
		origin == "" || r.Origin != origin || r.TruthSHA256 != hex.EncodeToString(digest[:]) ||
		r.Scope != "isolated-defender" || r.Kind != "stimulus" || r.IsolationAt.After(now) ||
		now.Sub(r.IsolationAt) > 30*time.Minute || !r.Expires.After(now) || r.Expires.Sub(r.IsolationAt) > time.Hour {
		return errors.New("invalid scope or isolation receipt")
	}
	switch mode {
	case "synthetic":
		if r.Approval == "fixture" {
			return nil
		}
	case "live", "replay":
		if ((mode == "live" && r.Approval == "S1") || (mode == "replay" && r.Approval == "recorded")) &&
			len(key) == ed25519.PublicKeySize && ed25519.Verify(key, data, sig) {
			return nil
		}
	}
	return errors.New("unauthorized qualification mode")
}

type Truth struct {
	Mode, Case string
	Required   []string
	Sources    []Source
	Detections []json.RawMessage
}
type Source struct {
	Source, Evidence, Hash, Format, Gap string
	Size                                int64
	Parsed, Fallback, Skipped           int
	Rows                                []Row
}
type Row struct {
	ID, Source             string
	Ref                    analysis.RawRef
	Best, First, Last      *time.Time
	Unknown, AfterPrevious bool
}
type Observation struct {
	Parsed, Fallback, Skipped int
	Reasons                   []string
	Lake, Search, Timeline    []Row
}

func (r Row) clock() analysis.EventTime {
	return analysis.EventTime{EarliestUTC: r.First, LatestUTC: r.Last}
}

func Reconcile(t Truth, o Observation) error {
	if !uuid.MatchString(t.Case) || len(t.Required) == 0 || len(t.Required) != len(t.Sources) {
		return errors.New("required sensor count")
	}
	expected := map[string]Row{}
	seen := map[string]bool{}
	parsed, fallback, skipped := 0, 0, 0
	for _, s := range t.Sources {
		if s.Source == "" || seen[s.Evidence] || !uuid.MatchString(s.Evidence) || !slices.Contains(t.Required, s.Source) ||
			s.Parsed < 0 || s.Fallback < 0 || s.Skipped < 0 || s.Parsed > len(s.Rows) || s.Fallback != len(s.Rows)-s.Parsed ||
			(len(s.Rows) == 0 && s.Skipped == 0) || (s.Skipped > 0 && (s.Gap == "" || !slices.Contains(o.Reasons, s.Gap))) {
			return errors.New("unaccounted source")
		}
		seen[s.Evidence] = true
		parsed += s.Parsed
		fallback += s.Fallback
		skipped += s.Skipped
		for _, r := range s.Rows {
			ref := r.Ref
			if r.Source != s.Source || ref.CaseID != t.Case || ref.EvidenceID != s.Evidence || ref.SHA256 != s.Hash || ref.Size != s.Size || ref.Format != s.Format ||
				r.ID == "" || r.ID != analysis.EventID(ref) || expected[r.ID].ID != "" || r.AfterPrevious {
				return errors.New("invalid ground truth reference")
			}
			if r.Unknown {
				if r.First != nil || r.Last != nil {
					return errors.New("ambiguous bounds")
				}
			} else if r.First == nil || r.Last == nil || r.Best == nil || r.Best.Before(*r.First) || r.Best.After(*r.Last) {
				return errors.New("invalid clock")
			}
			expected[r.ID] = r
		}
	}
	for _, id := range t.Required {
		n := 0
		for _, s := range t.Sources {
			if s.Source == id {
				n++
			}
		}
		if n != 1 {
			return errors.New("missing or repeated sensor")
		}
	}
	if parsed != o.Parsed || fallback != o.Fallback || skipped != o.Skipped {
		return errors.New("parser totals")
	}
	for name, rows := range map[string][]Row{"lake": o.Lake, "search": o.Search, "timeline": o.Timeline} {
		if len(rows) != len(expected) {
			return errors.New(name + " count")
		}
		visited := map[string]bool{}
		for i, r := range rows {
			want, ok := expected[r.ID]
			if !ok || r.Unknown != want.Unknown {
				return errors.New(name + " identity or bounds")
			}
			if name == "timeline" && i > 0 {
				p := rows[i-1]
				if p.Unknown && !r.Unknown || p.Unknown && r.Unknown && p.ID >= r.ID {
					return errors.New("chronology order")
				}
				if !p.Unknown && !r.Unknown {
					if p.Best.After(*want.Best) || p.Best.Equal(*want.Best) && p.ID >= r.ID {
						return errors.New("chronology order")
					}
					want.AfterPrevious = analysis.ProvenBefore(p.clock(), want.clock())
				}
			}
			if visited[r.ID] || !reflect.DeepEqual(r, want) {
				return errors.New(name + " identity or clock")
			}
			visited[r.ID] = true
		}
	}
	return nil
}
