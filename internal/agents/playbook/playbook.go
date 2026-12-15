// Package playbook validates offline release data. It grants no tool, case
// access or provider authority. The ledger remains the final budget fence.
package playbook

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/oguzhanf/fartex/internal/gateway"
)

type Objective string
type Completion string
type Handoff string

type Limits struct {
	Pages   int `json:"pages"`
	Turns   int `json:"turns"`
	Seconds int `json:"seconds"`
}

type Definition struct {
	ID            string `json:"id"`
	SchemaVersion int    `json:"schema_version"`
	Version       int    `json:"version"`
	Digest        string `json:"-"`
	EntryStep     string `json:"entry_step"`
	Steps         []Step `json:"steps"`
}

type Step struct {
	ID               string            `json:"id"`
	Role             gateway.AgentRole `json:"role"`
	Objective        Objective         `json:"objective"`
	ReadTools        []string          `json:"read_tools"`
	ChildSteps       []string          `json:"child_steps"`
	Limits           Limits            `json:"limits"`
	RequiredEvidence []string          `json:"required_evidence"`
	Completion       Completion        `json:"completion"`
	Handoff          Handoff           `json:"handoff"`
	NextSteps        []string          `json:"next_steps"`
}

var objectives = map[Objective]string{
	"assess_visibility":  "Identify visibility gaps",
	"check_preservation": "Check evidence preservation and custody",
	"coordinate_review":  "Compare independent identity and chronology reviews",
	"review_identity":    "Review identity assertions and their support",
	"review_chronology":  "Review event timing and uncertainty",
	"link_findings":      "Link findings to evidence",
	"recommend_response": "Prepare a pending response recommendation",
	"verify_recovery":    "Hand off response and recovery verification",
}
var handoffs = map[Handoff]string{
	"visibility_gap":               "Ask an analyst to review visibility gaps",
	"preservation_gap":             "Ask an analyst to verify preservation",
	"review_blocked":               "Review incomplete investigations",
	"identity_uncertain":           "Review unresolved identities",
	"clock_uncertain":              "Verify source clocks and uncertain intervals",
	"evidence_gap":                 "Review missing evidence links",
	"human_decision":               "Await a human response decision",
	"verify_response_and_recovery": "Ask an analyst to verify response and recovery",
}

func (o Objective) Label() string { return objectives[o] }
func (h Handoff) Label() string   { return handoffs[h] }

func (s Step) clone() Step {
	s.ReadTools = slices.Clone(s.ReadTools)
	s.ChildSteps = slices.Clone(s.ChildSteps)
	s.RequiredEvidence = slices.Clone(s.RequiredEvidence)
	s.NextSteps = slices.Clone(s.NextSteps)
	return s
}

func (d Definition) Step(id string) (Step, bool) {
	for _, s := range d.Steps {
		if s.ID == id {
			return s.clone(), true
		}
	}
	return Step{}, false
}

var invalid = errors.New("invalid or unreviewed playbook")
var identifier = regexp.MustCompile("^[a-z][a-z0-9_]{0,39}$")

// A typed unmarshal alone silently accepts duplicate and case-aliased
// keys. Check the exact object keys before decoding, including limits.
func checkKeys(dec *json.Decoder, depth int) error {
	t, err := dec.Token()
	if err != nil || depth > 5 || t == nil {
		return invalid
	}
	if t != json.Delim('{') && t != json.Delim('[') {
		return nil
	}
	seen := map[string]bool{}
	for dec.More() {
		if t == json.Delim('{') {
			token, err := dec.Token()
			key, ok := token.(string)
			if err != nil || !ok || seen[key] || !identifier.MatchString(key) {
				return invalid
			}
			seen[key] = true
		}
		if err := checkKeys(dec, depth+1); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

const maxBytes = 65536

func parse(r io.Reader) (Definition, error) {
	if r == nil {
		return Definition{}, invalid
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil || len(data) > maxBytes || checkKeys(json.NewDecoder(bytes.NewReader(data)), 0) != nil {
		return Definition{}, invalid
	}
	var d Definition
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&d) != nil || dec.Decode(new(any)) != io.EOF || !d.valid() {
		return Definition{}, invalid
	}
	// The schema has only bounded integers, ASCII codes and ordered
	// arrays. Marshal a map to sort object keys at every nesting level.
	var object map[string]any
	if json.Unmarshal(data, &object) != nil {
		return Definition{}, invalid
	}
	canonical, err := json.Marshal(object)
	if err != nil {
		return Definition{}, invalid
	}
	hash := sha256.Sum256(canonical)
	d.Digest = hex.EncodeToString(hash[:])
	return d, nil
}

// v1 is a fixed, bundled release. A syntactically valid edit or version
// bump never selects a new playbook by itself.
const triageDigest = "73611c38bc3e18bfcff753fe4b54b2b0e56963d4f22332afc945596f98262ca0"

//go:embed triage.v1.json
var triageRelease string

func Load(r io.Reader) (Definition, error) {
	d, err := parse(r)
	if err != nil || d.Digest != triageDigest {
		return Definition{}, invalid
	}
	return d, nil
}

func subset(items, allowed []string) bool {
	for _, item := range items {
		if !slices.Contains(allowed, item) {
			return false
		}
	}
	return true
}

func list(items []string, minItems, maxItems int) bool {
	if items == nil || len(items) < minItems || len(items) > maxItems {
		return false
	}
	for i, id := range items {
		if !identifier.MatchString(id) || slices.Contains(items[:i], id) {
			return false
		}
	}
	return true
}

func (l Limits) positive() bool { return l.Pages > 0 && l.Turns > 0 && l.Seconds > 0 }

func (l Limits) within(cap Limits) bool {
	return l.Pages <= cap.Pages && l.Turns <= cap.Turns && l.Seconds <= cap.Seconds
}

func (s Step) valid() bool {
	// 0028 bounds a root at 64 attempts / 10 minutes and a child at
	// 16 attempts / 5 minutes. v1 additionally caps pages at those counts.
	cap := Limits{64, 64, 600}
	switch s.Role {
	case gateway.AgentRoleLead:
	case gateway.AgentRoleAnalysis, gateway.AgentRoleBulkExtraction:
		if len(s.ChildSteps) > 0 || slices.Contains(s.ReadTools, "list_collection_targets") {
			return false
		}
		cap = Limits{16, 16, 300}
	default:
		return false
	}
	return identifier.MatchString(s.ID) && s.Objective.Label() != "" && s.Handoff.Label() != "" &&
		slices.Contains([]Completion{"gaps_recorded", "custody_checked", "reviews_joined", "identity_reviewed", "chronology_reviewed", "citations_checked", "recommendation_pending", "handoff_ready"}, s.Completion) &&
		s.Limits.positive() && s.Limits.within(cap) &&
		list(s.ChildSteps, 0, 2) && list(s.NextSteps, 0, 8) &&
		list(s.ReadTools, 1, 13) && subset(s.ReadTools, gateway.ProjectionReads()) &&
		list(s.RequiredEvidence, 1, 8) && subset(s.RequiredEvidence, []string{"case", "finding", "occurrence", "evidence", "collection", "event", "entity", "assertion"})
}

func (d Definition) valid() bool {
	if d.SchemaVersion != 1 || d.ID != "triage" || d.Version <= 0 || d.Version > 2147483647 || len(d.Steps) == 0 || len(d.Steps) > 32 {
		return false
	}
	steps := map[string]Step{}
	children := 0
	for _, s := range d.Steps {
		if !s.valid() || steps[s.ID].ID != "" {
			return false
		}
		steps[s.ID] = s
		children += len(s.ChildSteps)
	}
	if children > 2 || steps[d.EntryStep].Role != gateway.AgentRoleLead {
		return false
	}
	// Traverse both edge kinds. Check every incoming edge, even at joins.
	active, done := map[string]bool{}, map[string]bool{}
	var visit func(Step) bool
	visit = func(s Step) bool {
		if active[s.ID] {
			return false
		}
		if done[s.ID] {
			return true
		}
		active[s.ID] = true
		var pages, turns int
		for _, id := range s.ChildSteps {
			pages += steps[id].Limits.Pages
			turns += steps[id].Limits.Turns
		}
		if pages > s.Limits.Pages || turns > s.Limits.Turns {
			return false
		}
		for _, edges := range [][]string{s.ChildSteps, s.NextSteps} {
			for _, id := range edges {
				dst, ok := steps[id]
				child := slices.Contains(s.ChildSteps, id)
				if !ok || child && (dst.Role == gateway.AgentRoleLead || slices.Contains(s.NextSteps, id)) ||
					!child && dst.Role != s.Role || !subset(dst.ReadTools, s.ReadTools) ||
					!dst.Limits.within(s.Limits) || !visit(dst) {
					return false
				}
			}
		}
		delete(active, s.ID)
		done[s.ID] = true
		return true
	}
	return visit(steps[d.EntryStep]) && len(done) == len(steps)
}

// Catalog keeps an immutable release for each offline root. Durable run
// storage belongs to the orchestration ledger. No caller supplies a digest.
type Catalog struct {
	mu       sync.Mutex
	caps     Limits
	reviewed map[int]string
	current  Definition
	roots    map[string]Definition
}

func NewCatalog(caps Limits) (*Catalog, error) {
	if !caps.positive() {
		return nil, invalid
	}
	c := &Catalog{caps: caps, reviewed: map[int]string{1: triageDigest}, roots: make(map[string]Definition)}
	if err := c.Reload(strings.NewReader(triageRelease)); err != nil {
		return nil, err
	}
	return c, nil
}

// Reload clamps per-step ceilings. They are not grants. Parallel children
// still share the remaining root budget and absolute deadline at admission.
func (c *Catalog) Reload(r io.Reader) error {
	d, err := parse(r)
	if err != nil || c.reviewed[d.Version] != d.Digest {
		return invalid
	}
	for i := range d.Steps {
		l := &d.Steps[i].Limits
		l.Pages = min(l.Pages, c.caps.Pages)
		l.Turns = min(l.Turns, c.caps.Turns)
		l.Seconds = min(l.Seconds, c.caps.Seconds)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if d.Version < c.current.Version {
		return invalid
	}
	c.current = d
	return nil
}

func (c *Catalog) Pin(root string) (Definition, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(root) > 128 || strings.TrimSpace(root) == "" || c.current.Version == 0 {
		return Definition{}, invalid
	}
	d, ok := c.roots[root]
	if !ok {
		d = c.current
		c.roots[root] = d
	}
	d.Steps = slices.Clone(d.Steps)
	for i := range d.Steps {
		d.Steps[i] = d.Steps[i].clone()
	}
	return d, nil
}
