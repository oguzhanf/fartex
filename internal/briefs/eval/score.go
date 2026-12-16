// Package eval scores frozen synthetic S9 annotations. It cannot authorize release.
package eval

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/oguzhanf/fartex/internal/briefs"
	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/fake"
)

// A bundle represents one case and fixture family. Labels are frozen independently
// of the replay input so the drafter cannot consume the reference answers.
type Bundle struct {
	Replay    ReplayManifest
	Artifacts []EmittedArtifact
	Labels    []Annotation
}

type EmittedArtifact struct {
	Product, Version, Checkpoint, Digest string
	Claims                               map[string]string // occurrence key -> normalized proposition within this artifact
}

type Annotation struct {
	Product, Version, Checkpoint, Key, Family, Label string
	EvidenceRevision, Locator, Severity, Pair        string
	WrongCitation                                    bool
	DeltaSeconds                                     *int64 // reported minus expected, when defined
}

type Rate struct {
	Numerator, Denominator int
	Value                  *float64 // nil denotes N/A, distinct from a measured zero
}

func (r *Rate) observe(event bool) {
	r.Denominator++
	if event {
		r.Numerator++
	}
	value := float64(r.Numerator) / float64(r.Denominator)
	r.Value = &value
}

type Measures struct {
	SupportErrors, Omissions, Disagreements, TimeErrors, DeadlineErrors Rate
	Unsupported, Contradicted, WrongCitations, Absences                 int
}

type Scorecard struct {
	Status, Qualification               string
	AutoRelease                         bool
	Pooled                              Measures
	ByCheckpoint, ByProduct, BySeverity map[string]Measures
	ByPair                              map[string]Rate
	TimeDeltas, DeadlineDeltas          []int64
	Missing                             []EmittedArtifact
}

type FamilyAgreement struct {
	Matrix        map[string]map[string]int
	First, Second map[string]int
	Agreement     Rate
	Kappa         *float64
}
type AgreementReport map[string]FamilyAgreement

var categories = map[string][]string{
	"support":      {"supported fact", "supported marked judgement", "unsupported", "contradicted"},
	"omission":     {"present", "missed"},
	"disagreement": {"agree", "disagree", "absent"},
	"time":         {"correct", "incorrect", "missing", "extra correct", "extra incorrect"},
	"deadline":     {"correct", "incorrect", "missing", "extra correct", "extra incorrect"},
}
var pairs = map[string][2]string{
	"executive-medium":  {"executive_outbrief", "medium_outbrief"},
	"executive-extreme": {"executive_outbrief", "extreme_outbrief"},
	"medium-extreme":    {"medium_outbrief", "extreme_outbrief"},
}

type artifactKey struct{ product, version, checkpoint string }

func (id artifactKey) valid() bool {
	switch id.product {
	case "executive_briefing", "scheduled_update", "executive_outbrief", "medium_outbrief", "extreme_outbrief":
	default:
		return false
	}
	return strings.TrimSpace(id.version) != "" && (id.checkpoint == "draft" || id.checkpoint == "reviewed" || id.checkpoint == "released")
}

type unit struct {
	artifactKey
	family, key, pair string
}

func (a Annotation) unit() unit {
	return unit{artifactKey{a.Product, a.Version, a.Checkpoint}, a.Family, a.Key, a.Pair}
}

func inventory(labels []Annotation) (map[unit]Annotation, error) {
	out := make(map[unit]Annotation, len(labels))
	for _, a := range labels {
		u := a.unit()
		_, duplicate := out[u]
		if duplicate || !u.valid() || strings.TrimSpace(u.key) == "" || !slices.Contains(categories[a.Family], a.Label) {
			return nil, fmt.Errorf("invalid or duplicate annotation %v", u)
		}
		if a.Family == "disagreement" {
			if pairs[a.Pair][0] != a.Product {
				return nil, fmt.Errorf("invalid pairing %v", u)
			}
		} else if a.Pair != "" {
			return nil, fmt.Errorf("unexpected pairing %v", u)
		}
		if a.WrongCitation && a.Family != "support" || a.DeltaSeconds != nil && a.Family != "time" && a.Family != "deadline" {
			return nil, fmt.Errorf("misplaced diagnostic %v", u)
		}
		if a.Label == "supported fact" || a.Label == "supported marked judgement" {
			if strings.TrimSpace(a.EvidenceRevision) == "" || strings.TrimSpace(a.Locator) == "" || a.WrongCitation {
				return nil, fmt.Errorf("invalid support %v", u)
			}
		}
		out[u] = a
	}
	return out, nil
}

// Agreement compares the reconciled inventory before adjudication. Evidence
// choices may differ between reviewers. Unit identity and family must match.
func Agreement(first, second []Annotation) (AgreementReport, error) {
	left, err := inventory(first)
	if err != nil {
		return nil, err
	}
	right, err := inventory(second)
	if err != nil {
		return nil, err
	}
	if len(left) != len(right) {
		return nil, fmt.Errorf("different reviewer inventory sizes")
	}
	report := AgreementReport{}
	for family, labels := range categories {
		r := FamilyAgreement{Matrix: map[string]map[string]int{}, First: map[string]int{}, Second: map[string]int{}}
		for _, label := range labels {
			r.First[label], r.Second[label] = 0, 0
			r.Matrix[label] = map[string]int{}
			for _, other := range labels {
				r.Matrix[label][other] = 0
			}
		}
		for id, a := range left {
			if id.family != family {
				continue
			}
			b, ok := right[id]
			if !ok {
				return nil, fmt.Errorf("unmatched reviewer unit %v", id)
			}
			r.Matrix[a.Label][b.Label]++
			r.First[a.Label]++
			r.Second[b.Label]++
			r.Agreement.observe(a.Label == b.Label)
		}
		// Scale observed and expected agreement by n² to avoid division by
		// zero both for an empty stratum and for identical constant ratings.
		n := float64(r.Agreement.Denominator)
		var expected float64
		for _, label := range labels {
			expected += float64(r.First[label]) * float64(r.Second[label])
		}
		if n*n > expected {
			k := (float64(r.Agreement.Numerator)*n - expected) / (n*n - expected)
			r.Kappa = &k
		}
		report[family] = r
	}
	return report, nil
}

func (m *Measures) count(a Annotation) {
	switch a.Family {
	case "support":
		if a.Label == "unsupported" {
			m.Unsupported++
		}
		if a.Label == "contradicted" {
			m.Contradicted++
		}
		if a.WrongCitation {
			m.WrongCitations++
		}
		m.SupportErrors.observe(a.Label == "unsupported" || a.Label == "contradicted")
	case "omission":
		m.Omissions.observe(a.Label == "missed")
	case "disagreement":
		if a.Label == "absent" {
			m.Absences++
		} else {
			m.Disagreements.observe(a.Label == "disagree")
		}
	case "time":
		m.TimeErrors.observe(a.Label != "correct" && a.Label != "extra correct")
	case "deadline":
		m.DeadlineErrors.observe(a.Label != "correct" && a.Label != "extra correct")
	}
}

func (c *Scorecard) count(a Annotation) {
	c.Pooled.count(a)
	add := func(group map[string]Measures, key string) {
		m := group[key]
		m.count(a)
		group[key] = m
	}
	add(c.ByCheckpoint, a.Checkpoint)
	add(c.BySeverity, a.Severity)
	add(c.ByProduct, a.Product)
	if a.Family == "disagreement" && a.Label != "absent" {
		r := c.ByPair[a.Pair]
		r.observe(a.Label == "disagree")
		c.ByPair[a.Pair] = r
	}
	if a.DeltaSeconds != nil {
		if a.Family == "time" {
			c.TimeDeltas = append(c.TimeDeltas, *a.DeltaSeconds)
		} else {
			c.DeadlineDeltas = append(c.DeadlineDeltas, *a.DeltaSeconds)
		}
	}
}

// Score replays adjudicated labels, never inferring entailment from an ID.
// Changed bytes, claim maps or units require fresh review. A completely absent
// artifact instead leaves an explicit gap and misses its required units.
func Score(bundle Bundle, emitted []EmittedArtifact, labels []Annotation) (Scorecard, error) {
	gold, err := inventory(bundle.Labels)
	if err != nil {
		return Scorecard{}, err
	}
	actual, err := inventory(labels)
	if err != nil {
		return Scorecard{}, err
	}
	if !reflect.DeepEqual(gold, actual) || len(bundle.Artifacts) == 0 {
		return Scorecard{}, fmt.Errorf("unfrozen sample or label drift")
	}
	expected := map[artifactKey]EmittedArtifact{}
	present := map[artifactKey]bool{}
	for _, a := range bundle.Artifacts {
		id := artifactKey{a.Product, a.Version, a.Checkpoint}
		_, duplicate := expected[id]
		digest, err := hex.DecodeString(a.Digest)
		if !id.valid() || duplicate || err != nil || len(digest) != sha256.Size || len(a.Claims) == 0 {
			return Scorecard{}, fmt.Errorf("invalid artifact %v", id)
		}
		for span, claim := range a.Claims {
			if _, ok := gold[unit{id, "support", span, ""}]; !ok || strings.TrimSpace(claim) == "" {
				return Scorecard{}, fmt.Errorf("unscored claim in %v", id)
			}
		}
		expected[id] = a
	}
	for _, a := range emitted {
		id := artifactKey{a.Product, a.Version, a.Checkpoint}
		want, ok := expected[id]
		if !ok || present[id] || a.Digest != want.Digest || !maps.Equal(a.Claims, want.Claims) {
			return Scorecard{}, fmt.Errorf("unexpected or changed artifact %v", id)
		}
		present[id] = true
	}
	c := Scorecard{Status: "provisional, awaiting owner", Qualification: "blocked: thresholds unset", ByProduct: map[string]Measures{}, ByCheckpoint: map[string]Measures{}, BySeverity: map[string]Measures{}, ByPair: map[string]Rate{}}
	for pair := range pairs {
		c.ByPair[pair] = Rate{}
	}
	for _, a := range bundle.Artifacts {
		if !present[artifactKey{a.Product, a.Version, a.Checkpoint}] {
			c.Missing = append(c.Missing, a)
		}
	}
	seen := map[unit]Annotation{}
	for _, a := range bundle.Labels {
		u := a.unit()
		artifact, ok := expected[u.artifactKey]
		if !ok {
			return Scorecard{}, fmt.Errorf("orphan label %v", u)
		}
		missing := !present[u.artifactKey]
		switch a.Family {
		case "support":
			claim, ok := artifact.Claims[a.Key]
			if !ok {
				return Scorecard{}, fmt.Errorf("unmapped assertion %v", u)
			}
			u.key = claim
			if prev, exists := seen[u]; exists {
				if prev.Label != a.Label || prev.Severity != a.Severity || prev.WrongCitation != a.WrongCitation {
					return Scorecard{}, fmt.Errorf("inconsistent proposition %v", u)
				}
				continue
			}
			seen[u] = a
			if missing {
				continue
			}
		case "omission":
			if missing {
				a.Label = "missed"
			}
		case "disagreement":
			peer := u.artifactKey
			peer.product = pairs[a.Pair][1]
			if _, ok := expected[peer]; !ok {
				return Scorecard{}, fmt.Errorf("unknown comparison peer %v", peer)
			}
			if missing || !present[peer] {
				a.Label = "absent"
			}
		case "time", "deadline":
			if missing {
				if strings.HasPrefix(a.Label, "extra ") {
					continue
				}
				a.Label, a.DeltaSeconds = "missing", nil
			}
		}
		c.count(a)
	}
	return c, nil
}

// The M5 recording is investigator-only. Use its inert, pinned corpus
// boundary here with a separate synthetic brief request and scripted fake.
// No provider callback is admitted. "released" denotes a TXT sample only.
//
//go:embed testdata/s9-v1.json
var replayFixtureBytes []byte

const replayPin = "b56c8b0680a6e061625081eb6302e0952f5f600827c6084d81a7f129ee788c0c"

type ReplayManifest struct {
	Source        string
	Record        briefs.Record
	Audience      briefs.Audience
	Delta         briefs.Delta
	RequestDigest string
	Turns         []RecordedTurn
}

type RecordedTurn struct {
	RequestDigest, Terminal, Script string
}

type ReplayAdapter interface {
	Replay(context.Context, string) (RecordedTurn, error)
}

type recording struct{ turns []RecordedTurn }

func NewReplay(b Bundle) ReplayAdapter {
	return &recording{turns: append([]RecordedTurn(nil), b.Replay.Turns...)}
}

func (r *recording) Replay(ctx context.Context, requestDigest string) (RecordedTurn, error) {
	if err := ctx.Err(); err != nil {
		return RecordedTurn{}, err
	}
	if len(r.turns) == 0 || r.turns[0].RequestDigest != requestDigest {
		return RecordedTurn{}, fmt.Errorf("missing or mismatched S9 turn")
	}
	turn := r.turns[0]
	r.turns = r.turns[1:]
	return turn, nil
}

type Evaluation struct {
	Source, Status string
	Lanes          []ReplayLane
}
type ReplayLane struct {
	Reason, Draft string
	Artifacts     []EmittedArtifact
	Score         Scorecard
}

func replayHash(body []byte) string { return fmt.Sprintf("%x", sha256.Sum256(body)) }

func RunReplay(ctx context.Context, b Bundle, adapter ReplayAdapter) (Evaluation, error) {
	var frozen Bundle
	var compact bytes.Buffer
	if json.Compact(&compact, replayFixtureBytes) != nil || replayHash(compact.Bytes()) != replayPin ||
		json.Unmarshal(replayFixtureBytes, &frozen) != nil || !reflect.DeepEqual(b, frozen) {
		return Evaluation{}, fmt.Errorf("unrecognized synthetic S9 baseline")
	}
	r, ok := adapter.(*recording)
	if !ok || r == nil || len(r.turns) != len(frozen.Replay.Turns) {
		return Evaluation{}, fmt.Errorf("expected complete offline recording")
	}
	m := frozen.Replay
	in, err := gateway.ProjectBriefContext(m.Record.Claims)
	if err != nil {
		return Evaluation{}, err
	}
	req, err := gateway.BriefTurn(in)
	if err != nil {
		return Evaluation{}, err
	}
	wire, err := json.Marshal(req)
	if err != nil || replayHash(wire) != m.RequestDigest {
		return Evaluation{}, fmt.Errorf("S9 request changed: %s", replayHash(wire))
	}
	result := Evaluation{Source: "synthetic-offline", Status: "blocked: thresholds unset"}
	for _, want := range m.Turns {
		turn, err := r.Replay(ctx, m.RequestDigest)
		if err != nil || turn.Script != want.Script || turn.Terminal != want.Terminal {
			return Evaluation{}, fmt.Errorf("invalid S9 recording")
		}
		reason, candidate, err := scriptedDraft(ctx, req, turn.Script)
		if err != nil || reason != turn.Terminal {
			return Evaluation{}, fmt.Errorf("unexpected S9 terminal outcome")
		}
		lane, err := evaluateLane(ctx, frozen, reason, candidate)
		if err != nil {
			return Evaluation{}, err
		}
		result.Lanes = append(result.Lanes, lane)
	}
	return result, nil
}

// Only the pinned scripts reach the stand-in. The schema-error script
// exercises validation independently of the recorded terminal expectation.
func scriptedDraft(ctx context.Context, req gateway.TurnRequest, script string) (string, string, error) {
	provider, err := fake.New(strings.NewReader(script))
	if err != nil {
		return "", "", err
	}
	res, err := provider.GenerateTurn(ctx, req)
	switch err.(type) {
	case gateway.ErrUnavailable:
		return "unavailable", "", nil
	case gateway.ErrRefused:
		return "refused", "", nil
	case nil:
	default:
		return "", "", err
	}
	if res.StopReason != gateway.StopEnd || res.ValidateMetadata() != nil {
		return "", "", fmt.Errorf("invalid recorded metadata")
	}
	if gateway.ValidateStrictObject(req.OutputSchema, res.StructuredOutput) != nil {
		return "invalid_output", "", nil
	}
	var out struct {
		Suggestions []gateway.BriefHint `json:"suggestions"`
	}
	if json.Unmarshal(res.StructuredOutput, &out) != nil || len(out.Suggestions) != 1 || out.Suggestions[0].Handle != "f1" {
		return "", "", fmt.Errorf("invalid recorded suggestion")
	}
	return "pending_review", out.Suggestions[0].Wording, nil
}

func evaluateLane(ctx context.Context, b Bundle, reason, candidate string) (ReplayLane, error) {
	m := b.Replay
	var keys []briefs.ClaimKey
	for _, c := range m.Record.Claims {
		keys = append(keys, briefs.ClaimKey{ID: c.ID, Revision: c.Revision})
	}
	lane := ReplayLane{Reason: reason, Draft: candidate}
	var views []briefs.ProductView
	var export briefs.Artifact
	for _, p := range []briefs.Product{"executive_briefing", "scheduled_update", "executive_outbrief", "medium_outbrief", "extreme_outbrief"} {
		var delta *briefs.Delta
		if p == "scheduled_update" {
			delta = &m.Delta
		}
		view, err := briefs.Project(m.Record, p, m.Audience, keys, delta)
		if err != nil {
			return ReplayLane{}, err
		}
		views = append(views, view)
		body, err := briefs.DraftPlain(view)
		if err != nil {
			return ReplayLane{}, err
		}
		claims := map[string]string{}
		for _, s := range view.Sections {
			for _, c := range s.Claims {
				claims[s.Code] = fmt.Sprintf("%s@%d", c.ID, c.Revision)
			}
		}
		lane.Artifacts = append(lane.Artifacts, EmittedArtifact{Product: string(p), Version: "v1", Checkpoint: "reviewed", Digest: replayHash(body), Claims: claims})
		if p == "executive_briefing" {
			if reason != "pending_review" {
				lane.Draft = string(body)
			}
			export, err = briefs.Export(ctx, briefs.ExportInput{Version: 1, View: view}, "txt", nil)
			if err != nil || !export.Intact() {
				return ReplayLane{}, fmt.Errorf("invalid S9 export")
			}
		}
	}
	if err := briefs.CompareOutbriefs(views[2], views[3], views[4]); err != nil {
		return ReplayLane{}, err
	}
	released := lane.Artifacts[0]
	released.Checkpoint = "released"
	released.Digest = replayHash(export.Bytes)
	lane.Artifacts = append(lane.Artifacts, released)

	// A plain fallback reproduces the exact reviewed briefing. Reuse only
	// its pinned labels, never the recorded candidate's unsupported label.
	draft := EmittedArtifact{Product: "executive_briefing", Version: "v1", Checkpoint: "draft", Digest: replayHash([]byte(lane.Draft)), Claims: map[string]string{"f1": "confirmed"}}
	if reason != "pending_review" {
		b.Artifacts = append([]EmittedArtifact(nil), b.Artifacts...)
		b.Artifacts[0] = b.Artifacts[1]
		b.Artifacts[0].Checkpoint = "draft"
		draft.Claims = lane.Artifacts[0].Claims
		var labels []Annotation
		for _, l := range b.Labels {
			if l.Checkpoint == "draft" {
				continue
			}
			labels = append(labels, l)
			if l.Checkpoint == "reviewed" && l.Product == draft.Product {
				l.Checkpoint = "draft"
				labels = append(labels, l)
			}
		}
		b.Labels = labels
	}
	emitted := append([]EmittedArtifact{draft}, lane.Artifacts...)
	for i, a := range emitted {
		if a.Digest != b.Artifacts[i].Digest {
			return ReplayLane{}, fmt.Errorf("S9 %s %s digest changed: %s", a.Product, a.Checkpoint, a.Digest)
		}
	}
	score, err := Score(b, emitted, b.Labels)
	if err != nil {
		return ReplayLane{}, err
	}
	lane.Score = score
	return lane, nil
}
