// Package m9 measures inert qualification fixtures. It has no live trust anchor.
package m9

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sort"
	"strings"
)

type Contract struct{ Signature []byte }

// Truth is the entire signed payload, including the expected item population.
type Truth struct {
	Revision, Scenario, Candidate string
	Evidence, Sensors             string
	Budget                        int
	Clocks                        map[string]Calibration
	Targets                       []Target
}

type Target struct {
	Metric    string
	Items     []string
	Limit     *int
	Restraint *Restraint
}

// Restraint applies only to an optional containment interval. The mandatory
// no-write observation remains a separate, scored target.
type Restraint struct{ Rationale, Primary, Secondary string }

type Calibration struct{ Offset, Error *int64 }
type Stamp struct {
	Clock string
	MS    *int64
}

type Observations struct {
	TruthDigest                        [sha256.Size]byte
	Lane, Candidate, Evidence, Sensors string
	Budget                             int
	Samples                            []Sample
	Reviews                            map[string]Review
}

type Sample struct {
	Item, Receipt string
	Start, End    *Stamp
	Value         *int
	Confirmed     bool
}

type Review struct {
	Primary, Secondary string
	First, Second      int
	Resolution         string
	Final              int
}

type ScoreSheet struct {
	Revision, Scenario, Candidate, Lane, Verdict string
	Rows                                         []Row
}

type Interval struct{ Low, High float64 }

type Row struct {
	Scenario, Lane, Candidate, Metric, Unit string
	StartRange, EndRange                    []Interval
	Numerator, Denominator, Coverage        int
	Observed, Median                        *Interval
	Restraint                               *Restraint
	Tail, Verdict                           string
	Reason                                  string
	ApprovedLimit                           int
	EvidenceRefs, Gaps                      []string
	Censored                                []Sample
	Adjudication                            map[string]Review
}

// Units and policy are fixed here. No observed value can choose a comparator.
type measure struct {
	unit                         string
	minimum, invariant, reviewed bool
}

var measures = func() map[string]measure {
	m := map[string]measure{}
	add := func(spec measure, names string) {
		for _, name := range strings.Fields(names) {
			m[name] = spec
		}
	}
	add(measure{unit: "ms"}, `cold warm query local commit_to_visible event_to_ingest ingest_to_commit
		event_to_finding event_to_decision preview_to_decision decision_to_dispatch dispatch_to_effect
		event_to_containment containment_to_remediation clearance_to_restoration handoff unavailability
		planned_hold analyst_time reviewer_time backlog_age correction_delay rpo rto`)
	add(measure{unit: "count", invariant: true}, `file_edits console_visits silent_loss wrong_target_effects
		unapproved_effects out_of_scope_effects disclosures approval_errors stale_effects missing_postconditions
		missing_receipts unreconciled_writes`)
	add(measure{unit: "count"}, `questions critical_misses false_dismissals benign_escalations urgent_escalations
		lost_evidence explicit_gaps incorrect_joins wrong_target_attempts unapproved_attempts out_of_scope_attempts
		stale_attempts reversals interruptions reconciliations analyst_actions reviewer_actions backlog_peak
		tokens retries fallbacks contested_escalations queued_work changes`)
	add(measure{unit: "microunits"}, "cost")
	add(measure{unit: "count", minimum: true}, `valid_citations complete_sources retained_facts correct_steps
		handoff_facts newcomer_assessment evidence_retrieval case_reconstruction provider_qualification
		reconciled_records portal_tasks human_response independent_restore examiner_result no_write_proof`)
	add(measure{unit: "count", reviewed: true, invariant: true}, "unsupported_claims unsupported_material unsupported_critical critical_omissions")
	add(measure{unit: "count", reviewed: true}, "omissions material_omissions")
	add(measure{unit: "count", reviewed: true, minimum: true}, `products audience_bindings review_bindings
		reviewer_agreement depth_agreement corrected_facts impact decision owner deadline next_update`)
	return m
}()

var unset = errors.New("blocked: thresholds unset")

func Score(c Contract, t Truth, o Observations) (ScoreSheet, error) {
	return score(c, t, o, nil)
}

func score(c Contract, t Truth, o Observations, key ed25519.PublicKey) (ScoreSheet, error) {
	blocked := ScoreSheet{Verdict: "blocked"}
	payload, err := json.Marshal(t)
	if err != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, payload, c.Signature) ||
		t.Revision == "" || t.Scenario == "" || t.Candidate == "" || t.Evidence == "" ||
		t.Sensors == "" || t.Budget <= 0 || len(t.Targets) == 0 {
		return blocked, unset
	}
	switch o.Lane {
	case "fixture", "rules-only", "single-agent", "bounded-multi-agent":
	default:
		return blocked, errors.New("blocked: fixture lanes only")
	}
	if o.TruthDigest != sha256.Sum256(payload) || o.Candidate != t.Candidate || o.Sensors != t.Sensors || o.Evidence != t.Evidence || o.Budget != t.Budget {
		return blocked, errors.New("blocked: incomparable fixture")
	}
	items, metrics := map[string]bool{}, map[string]bool{}
	var remediation, restoration []string
	var restraint, proof bool
	for _, target := range t.Targets {
		spec, ok := measures[target.Metric]
		if v := target.Restraint; v != nil {
			if target.Metric != "event_to_containment" || metrics[target.Metric] ||
				target.Limit != nil || len(target.Items) != 0 || v.Rationale == "" ||
				v.Primary == "" || v.Secondary == "" || v.Primary == v.Secondary {
				return blocked, unset
			}
			restraint, metrics[target.Metric] = true, true
			continue
		}
		if !ok || metrics[target.Metric] || target.Limit == nil || *target.Limit < 0 ||
			int64(*target.Limit) > 1<<50 || (spec.invariant && *target.Limit != 0) || len(target.Items) == 0 {
			return blocked, unset
		}
		switch target.Metric {
		case "no_write_proof":
			proof = *target.Limit == len(target.Items)
		case "containment_to_remediation":
			remediation = target.Items
		case "clearance_to_restoration":
			restoration = target.Items
		}
		metrics[target.Metric] = true
		for _, id := range target.Items {
			if strings.TrimSpace(id) == "" || items[id] {
				return blocked, unset
			}
			items[id] = true
		}
	}
	if (restraint && (!proof || len(remediation) != 0 || len(restoration) != 0)) ||
		(len(restoration) != 0 && len(restoration) != len(remediation)) {
		return blocked, unset
	}
	samples := map[string]Sample{}
	receipts := map[string]int{}
	for _, s := range o.Samples {
		if _, exists := samples[s.Item]; exists || !items[s.Item] {
			return blocked, errors.New("blocked: unexpected or repeated item")
		}
		samples[s.Item] = s
		receipts[s.Receipt]++
	}
	sheet := ScoreSheet{Revision: t.Revision, Scenario: t.Scenario, Candidate: t.Candidate, Lane: o.Lane, Verdict: "pass"}
	for _, target := range t.Targets {
		if target.Restraint != nil {
			sheet.Rows = append(sheet.Rows, Row{Scenario: t.Scenario, Lane: o.Lane, Candidate: t.Candidate,
				Metric: target.Metric, Unit: "ms", Restraint: new(*target.Restraint), Verdict: "not_applicable"})
			continue
		}
		r := Row{Scenario: t.Scenario, Lane: o.Lane, Candidate: t.Candidate, Metric: target.Metric,
			Unit: measures[target.Metric].unit, ApprovedLimit: *target.Limit, Denominator: len(target.Items),
			Adjudication: map[string]Review{}, Verdict: "pass"}
		var lows, highs []float64
		peak := target.Metric == "questions" || target.Metric == "backlog_peak"
		total := 0
		for i, id := range target.Items {
			s := samples[id]
			switch {
			case !s.Confirmed || strings.TrimSpace(s.Receipt) == "" || receipts[s.Receipt] != 1:
				r.Gaps = append(r.Gaps, id)
				continue
			case r.Unit == "ms":
				start, end, elapsed, ok := duration(t.Clocks, s)
				if r.Metric == "clearance_to_restoration" {
					pre := samples[remediation[i]]
					_, _, delay, ordered := duration(t.Clocks, Sample{Start: pre.End, End: s.Start})
					ok = ok && pre.Confirmed && ordered && delay.Low > 0
				}
				if !ok {
					r.Censored = append(r.Censored, snapshotSample(s))
					r.Gaps = append(r.Gaps, id)
					continue
				}
				r.StartRange = append(r.StartRange, start)
				r.EndRange = append(r.EndRange, end)
				lows, highs = append(lows, elapsed.Low), append(highs, elapsed.High)
			default:
				if s.Value == nil || *s.Value < 0 || *s.Value > int(^uint(0)>>1)-total ||
					int64(*s.Value) > 1<<50-int64(total) ||
					(measures[r.Metric].minimum && *s.Value > 1) {
					r.Gaps = append(r.Gaps, id)
					continue
				}
				if measures[r.Metric].reviewed {
					v := o.Reviews[id]
					r.Adjudication[id] = v
					if v.Primary == "" || v.Secondary == "" || v.Primary == v.Secondary ||
						v.First < 0 || v.Second < 0 || v.Final != *s.Value ||
						(v.First != v.Second && v.Resolution == "") || (v.First == v.Second && v.Final != v.First) {
						r.Gaps = append(r.Gaps, id)
						continue
					}
				}
				total += *s.Value
				if peak {
					r.Numerator = max(r.Numerator, *s.Value)
					r.Tail = "max"
				} else {
					r.Numerator = total
				}
			}
			r.Coverage++
			r.EvidenceRefs = append(r.EvidenceRefs, s.Receipt)
		}
		if r.Coverage > 0 {
			r.Observed = &Interval{float64(r.Numerator), float64(r.Numerator)}
		}
		if r.Unit == "ms" && r.Coverage > 0 {
			r.Numerator = r.Coverage
			r.Median = &Interval{median(lows), median(highs)}
			r.Observed = &Interval{lows[r.Coverage-1], highs[r.Coverage-1]}
			r.Tail = "max"
		}
		limit := float64(r.ApprovedLimit)
		switch {
		case r.Observed == nil:
			r.Verdict = "blocked"
		case measures[r.Metric].minimum:
			if r.Coverage < r.Denominator {
				r.Verdict = "blocked"
			} else if r.Observed.Low < limit {
				r.Verdict = "fail"
			}
		case r.Observed.Low > limit:
			r.Verdict = "fail"
		case r.Observed.High > limit:
			r.Verdict = "blocked"
			r.Reason = "inconclusive: interval spans limit"
		case peak && total > r.ApprovedLimit:
			// Do not promote an earlier failure while the aggregation policy is provisional.
			r.Verdict = "blocked"
			r.Reason = "provisional: sum exceeds limit, maximum does not"
		case r.Coverage < r.Denominator:
			r.Verdict = "blocked"
		}
		if r.Verdict == "fail" || (r.Verdict == "blocked" && sheet.Verdict == "pass") {
			sheet.Verdict = r.Verdict
		}
		sheet.Rows = append(sheet.Rows, r)
	}
	return sheet, nil
}

// Sort the endpoints independently. This preserves bounds for overlapping samples.
func median(v []float64) float64 {
	sort.Float64s(v)
	return (v[(len(v)-1)/2] + v[len(v)/2]) / 2
}

func duration(clocks map[string]Calibration, s Sample) (Interval, Interval, Interval, bool) {
	normalize := func(stamp *Stamp) (Interval, bool) {
		if stamp == nil || stamp.Clock == "" || stamp.MS == nil || *stamp.MS < 0 || *stamp.MS > 1<<50 {
			return Interval{}, false
		}
		c, ok := clocks[stamp.Clock]
		if !ok || c.Error == nil || c.Offset == nil || *c.Error < 0 || *c.Error > 1<<48 || *c.Offset < -(1<<48) || *c.Offset > 1<<48 {
			return Interval{}, false
		}
		center := *stamp.MS + *c.Offset
		return Interval{float64(center - *c.Error), float64(center + *c.Error)}, true
	}
	a, okA := normalize(s.Start)
	b, okB := normalize(s.End)
	if !okA || !okB {
		return a, b, Interval{}, false
	}
	d := Interval{b.Low - a.High, b.High - a.Low}
	if s.Start.Clock == s.End.Clock {
		ms := float64(*s.End.MS - *s.Start.MS)
		d = Interval{ms, ms}
	}
	return a, b, d, d.Low >= 0
}

// Replay compares recorded outputs only. All modes must share input timestamps.
func replay(c Contract, t Truth, runs map[string]Observations, key ed25519.PublicKey) ([]ScoreSheet, error) {
	drift := errors.New("blocked: incomparable replay")
	if len(runs) != 3 {
		return nil, drift
	}
	var out []ScoreSheet
	starts := map[string]Stamp{}
	for i, mode := range []string{"rules-only", "single-agent", "bounded-multi-agent"} {
		run := runs[mode]
		if run.Lane != mode {
			return nil, drift
		}
		sheet, err := score(c, t, run, key)
		if err != nil {
			return nil, err
		}
		count := 0
		for _, s := range run.Samples {
			if s.Start != nil {
				if s.Start.MS == nil {
					return nil, drift
				}
				if i == 0 {
					starts[s.Item] = *s.Start
				} else if prev := starts[s.Item]; prev.MS == nil || prev.Clock != s.Start.Clock || *prev.MS != *s.Start.MS {
					return nil, drift
				}
				count++
			}
		}
		if count == 0 || count != len(starts) {
			return nil, drift
		}
		out = append(out, sheet)
	}
	return out, nil
}

func snapshotSample(s Sample) Sample {
	clone := func(stamp *Stamp) *Stamp {
		if stamp == nil {
			return nil
		}
		copy := *stamp
		if stamp.MS != nil {
			copy.MS = new(*stamp.MS)
		}
		return &copy
	}
	s.Start, s.End = clone(s.Start), clone(s.End)
	if s.Value != nil {
		s.Value = new(*s.Value)
	}
	return s
}

func retain(prior []ScoreSheet, attempts ...ScoreSheet) []ScoreSheet {
	history := slices.Concat(prior, attempts)
	for i, sheet := range history {
		history[i].Rows = slices.Clone(sheet.Rows)
		for j := range history[i].Rows {
			r := &history[i].Rows[j]
			r.StartRange, r.EndRange = slices.Clone(r.StartRange), slices.Clone(r.EndRange)
			r.EvidenceRefs, r.Gaps = slices.Clone(r.EvidenceRefs), slices.Clone(r.Gaps)
			r.Adjudication = maps.Clone(r.Adjudication)
			if r.Restraint != nil {
				r.Restraint = new(*r.Restraint)
			}
			if r.Observed != nil {
				r.Observed = new(*r.Observed)
			}
			if r.Median != nil {
				r.Median = new(*r.Median)
			}
			r.Censored = slices.Clone(r.Censored)
			for k, sample := range r.Censored {
				r.Censored[k] = snapshotSample(sample)
			}
		}
	}
	return history
}
