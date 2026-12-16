package eval

import (
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
)

// Hand-labeled calibration examples, independent of the recorded replay sample.
func calibration() Bundle {
	var b Bundle
	for _, p := range []string{"executive_outbrief", "medium_outbrief", "extreme_outbrief"} {
		b.Artifacts = append(b.Artifacts, EmittedArtifact{Product: p, Version: "v1", Checkpoint: "reviewed", Digest: strings.Repeat("a", 64), Claims: map[string]string{"title": "scope", "body": "scope"}})
		for _, span := range []string{"title", "body"} {
			b.Labels = append(b.Labels, Annotation{Product: p, Version: "v1", Checkpoint: "reviewed", Key: span, Family: "support", Label: "supported fact", EvidenceRevision: "r1", Locator: "line1", Severity: "critical"})
		}
	}
	b.Artifacts[0].Claims["estimate"] = "judgement"
	b.Artifacts[0].Claims["unmarked"] = "unmarked-judgement"
	b.Artifacts[0].Claims["outcome"] = "confirmed-vs-attempted"
	add := func(i int, family, key, label, pair string) *Annotation {
		b.Labels = append(b.Labels, Annotation{Product: b.Artifacts[i].Product, Version: "v1", Checkpoint: "reviewed", Family: family, Key: key, Label: label, Pair: pair, EvidenceRevision: "r1", Locator: "line2", Severity: "material"})
		return &b.Labels[len(b.Labels)-1]
	}
	add(0, "support", "estimate", "supported marked judgement", "")
	add(0, "support", "unmarked", "unsupported", "").WrongCitation = true
	add(0, "support", "outcome", "contradicted", "")
	add(0, "omission", "scope", "present", "")
	add(1, "omission", "qualifier", "missed", "")
	add(2, "omission", "delta", "missed", "")
	add(0, "disagreement", "scope", "disagree", "executive-medium")
	add(0, "disagreement", "scope", "agree", "executive-extreme")
	add(1, "disagreement", "scope", "disagree", "medium-extreme")
	add(1, "disagreement", "delta", "absent", "medium-extreme")
	early, late := int64(-3600), int64(900)
	add(0, "time", "offset", "incorrect", "").DeltaSeconds = &early
	add(0, "time", "window", "missing", "")
	add(0, "time", "order", "extra incorrect", "")
	add(0, "time", "cutoff", "correct", "")
	add(0, "deadline", "due", "incorrect", "").DeltaSeconds = &late
	add(0, "deadline", "follow-up", "missing", "")
	add(0, "deadline", "initial", "extra correct", "")
	return b
}

func TestM7EvalMeasuresAndAgreement(t *testing.T) {
	b := calibration()
	card, err := Score(b, b.Artifacts, b.Labels)
	if err != nil {
		t.Fatal(err)
	}
	check := func(r Rate, n, d int) {
		t.Helper()
		if r.Numerator != n || r.Denominator != d || (d == 0 && r.Value != nil) || (d != 0 && (r.Value == nil || *r.Value != float64(n)/float64(d))) {
			t.Fatalf("got %+v, want %d/%d", r, n, d)
		}
	}
	m := card.Pooled
	if card.Status != "provisional, awaiting owner" || card.Qualification != "blocked: thresholds unset" || card.AutoRelease {
		t.Fatal("unsafe qualification state")
	}
	check(m.SupportErrors, 2, 6)
	check(m.Omissions, 2, 3)
	check(m.Disagreements, 2, 3)
	check(m.TimeErrors, 3, 4)
	check(m.DeadlineErrors, 2, 3)
	if m.Unsupported != 1 || m.Contradicted != 1 || m.WrongCitations != 1 || m.Absences != 1 || len(card.ByPair) != 3 {
		t.Fatalf("lost diagnostics %+v", card)
	}
	check(card.ByPair["executive-medium"], 1, 1)
	check(card.ByPair["executive-extreme"], 0, 1)
	check(card.ByPair["medium-extreme"], 1, 1)
	check(card.BySeverity["critical"].SupportErrors, 0, 3)
	check(card.ByProduct["executive_outbrief"].SupportErrors, 2, 4)
	check(card.ByProduct["medium_outbrief"].TimeErrors, 0, 0)
	check(card.ByCheckpoint["reviewed"].TimeErrors, 3, 4)
	if !slices.Equal(card.TimeDeltas, []int64{-3600}) || !slices.Equal(card.DeadlineDeltas, []int64{900}) {
		t.Fatal("lost signed error")
	}
	t.Run("missing product", func(t *testing.T) {
		c, err := Score(b, b.Artifacts[1:], b.Labels)
		if err != nil || len(c.Missing) != 1 {
			t.Fatal(c.Missing, err)
		}
		check(c.Pooled.Omissions, 3, 3)
		check(c.Pooled.SupportErrors, 0, 2)
		check(c.Pooled.Disagreements, 1, 1)
		check(c.Pooled.TimeErrors, 3, 3)
		check(c.Pooled.DeadlineErrors, 2, 2)
	})
	t.Run("fixed inventory", func(t *testing.T) {
		first := slices.Clone(b.Labels[:4])
		first[2].Label = "unsupported"
		first[3].Label = "unsupported"
		second := slices.Clone(first)
		second[2].Label = "supported fact"
		slices.Reverse(second)
		report, err := Agreement(first, second)
		if err != nil {
			t.Fatal(err)
		}
		s := report["support"]
		check(s.Agreement, 3, 4)
		if s.Kappa == nil || math.Abs(*s.Kappa-0.5) > 1e-12 || s.Matrix["unsupported"]["supported fact"] != 1 || s.First["unsupported"] != 2 || s.Second["unsupported"] != 1 {
			t.Fatal(s)
		}
		check(report["deadline"].Agreement, 0, 0)
		if report["deadline"].Kappa != nil {
			t.Fatal("empty kappa")
		}
		same, err := Agreement(b.Labels, b.Labels)
		if err != nil || len(same) != 5 {
			t.Fatal(err, same)
		}
		for family, r := range same {
			if r.Kappa == nil || *r.Kappa != 1 {
				t.Fatal(family, r)
			}
		}
		constant, err := Agreement(first[:2], first[:2])
		if err != nil || constant["support"].Kappa != nil {
			t.Fatal(err, constant)
		}
		mismatched := slices.Clone(second)
		mismatched[0].Key = "unreconciled"
		for _, bad := range [][]Annotation{second[:3], append(slices.Clone(second), second[0]), append(slices.Clone(second[:3]), second[0]), mismatched} {
			if _, err := Agreement(first, bad); err == nil {
				t.Fatal("accepted inventory mismatch")
			}
		}
	})
	for name, mutate := range map[string]func(*Bundle){
		"invalid digest": func(b *Bundle) { b.Artifacts[0].Digest = "not-frozen" },
		"short digest":   func(b *Bundle) { b.Artifacts[0].Digest = "abcd" },
		"empty claim":    func(b *Bundle) { b.Artifacts[0].Claims["title"] = " " },
		"empty artifact": func(b *Bundle) {
			b.Artifacts = append(b.Artifacts, EmittedArtifact{Product: "scheduled_update", Version: "v1", Checkpoint: "draft", Digest: strings.Repeat("a", 64)})
		},
		"unknown product":    func(b *Bundle) { b.Artifacts[0].Product = "external" },
		"duplicate artifact": func(b *Bundle) { b.Artifacts = append(b.Artifacts, b.Artifacts[0]) },
		"unlabeled span":     func(b *Bundle) { b.Artifacts[0].Claims["new"] = "new" },
		"unknown span":       func(b *Bundle) { b.Labels[0].Key = "elsewhere" },
		"empty key":          func(b *Bundle) { b.Labels[0].Key = "" },
		"wrong checkpoint":   func(b *Bundle) { b.Labels[0].Checkpoint = "released" },
		"duplicate label":    func(b *Bundle) { b.Labels = append(b.Labels, b.Labels[0]) },
		"unknown family":     func(b *Bundle) { b.Labels[0].Family = "other" },
		"wrong category":     func(b *Bundle) { b.Labels[0].Label = "missed" },
		"unknown pair":       func(b *Bundle) { b.Labels[12].Pair = "medium-medium" },
		"orphan peer": func(b *Bundle) {
			b.Artifacts = b.Artifacts[:2]
			b.Labels = slices.DeleteFunc(b.Labels, func(a Annotation) bool { return a.Product == "extreme_outbrief" })
		},
		"orphan unit":           func(b *Bundle) { b.Labels[9].Version = "v2" },
		"misplaced pair":        func(b *Bundle) { b.Labels[9].Pair = "executive-medium" },
		"misplaced citation":    func(b *Bundle) { b.Labels[9].WrongCitation = true },
		"misplaced delta":       func(b *Bundle) { b.Labels[9].DeltaSeconds = new(int64) },
		"contradictory support": func(b *Bundle) { b.Labels[6].WrongCitation = true },
		"empty version":         func(b *Bundle) { b.Labels[9].Version = " " },
		"missing revision":      func(b *Bundle) { b.Labels[0].EvidenceRevision = "" },
		"missing locator":       func(b *Bundle) { b.Labels[0].Locator = "" },
		"conflicting duplicate": func(b *Bundle) { b.Labels[0].Label = "unsupported" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := calibration()
			mutate(&bad)
			if _, err := Score(bad, bad.Artifacts, bad.Labels); err == nil {
				t.Fatal("accepted malformed fixture")
			}
		})
	}
	for name, mutate := range map[string]func([]EmittedArtifact, []Annotation){
		"artifact bytes":   func(a []EmittedArtifact, _ []Annotation) { a[0].Digest = strings.Repeat("b", 64) },
		"claim map":        func(a []EmittedArtifact, _ []Annotation) { a[0].Claims["body"] = "changed" },
		"stale version":    func(a []EmittedArtifact, _ []Annotation) { a[0].Version = "v2" },
		"swapped verdict":  func(_ []EmittedArtifact, l []Annotation) { l[7].Label = "contradicted" },
		"swapped evidence": func(_ []EmittedArtifact, l []Annotation) { l[0].EvidenceRevision = "r2" },
	} {
		t.Run(name, func(t *testing.T) {
			a := slices.Clone(b.Artifacts)
			a[0].Claims = maps.Clone(a[0].Claims)
			l := slices.Clone(b.Labels)
			mutate(a, l)
			if _, err := Score(b, a, l); err == nil {
				t.Fatal("accepted drift")
			}
		})
	}
	if _, err := Score(b, b.Artifacts, b.Labels[1:]); err == nil {
		t.Fatal("accepted partial labels")
	}
	if _, err := Score(b, append(slices.Clone(b.Artifacts), b.Artifacts[0]), b.Labels); err == nil {
		t.Fatal("accepted duplicate output")
	}
	if _, err := Score(Bundle{}, nil, nil); err == nil {
		t.Fatal("accepted empty sample")
	}
	reordered := slices.Clone(b.Labels)
	slices.Reverse(reordered)
	if _, err := Score(b, b.Artifacts, reordered); err != nil {
		t.Fatal(err)
	}
	t.Run("missing comparison peer", func(t *testing.T) {
		c, err := Score(b, b.Artifacts[:2], b.Labels)
		if err != nil || c.Pooled.Absences != 3 {
			t.Fatal(err, c.Pooled)
		}
		check(c.ByPair["executive-extreme"], 0, 0)
	})
	t.Run("isolated rejection guards", func(t *testing.T) {
		duplicate := b
		duplicate.Artifacts = append(slices.Clone(b.Artifacts), b.Artifacts[0])
		if _, err := Score(duplicate, b.Artifacts, b.Labels); err == nil {
			t.Fatal("duplicate manifest entry")
		}
		malformed := calibration()
		malformed.Artifacts[0].Digest += "zz"
		if _, err := Score(malformed, malformed.Artifacts, malformed.Labels); err == nil {
			t.Fatal("trailing invalid digest bytes")
		}
		extra := b.Labels[0]
		extra.Key = "absent-span"
		unmapped := append(slices.Clone(b.Labels), extra)
		if _, err := Agreement(b.Labels, unmapped); err == nil {
			t.Fatal("surplus reviewer unit")
		}
		orphan := b
		orphan.Labels = unmapped
		if _, err := Score(orphan, b.Artifacts, orphan.Labels); err == nil {
			t.Fatal("unmapped assertion")
		}
		for _, mutate := range []func(*Annotation){
			func(a *Annotation) { a.Key = " " },
			func(a *Annotation) { a.Product = "other" },
			func(a *Annotation) { a.Checkpoint = "other" },
			func(a *Annotation) { a.Version = " " },
			func(a *Annotation) { a.Family = "other" },
		} {
			bad := []Annotation{extra}
			mutate(&bad[0])
			if _, err := Agreement(bad, bad); err == nil {
				t.Fatal("invalid reviewer unit")
			}
		}
	})
}
