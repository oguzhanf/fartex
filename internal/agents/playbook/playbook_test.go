package playbook

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/gateway"
)

// Synthetic revision injection is deliberately absent from production.
func newCatalog(caps Limits, releases ...[]byte) (*Catalog, error) {
	c, err := NewCatalog(caps)
	if err != nil {
		return nil, err
	}
	for _, raw := range releases {
		d, err := parse(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		c.reviewed[d.Version] = d.Digest
	}
	return c, nil
}

func triageFixture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("triage.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func amended(t *testing.T, raw []byte, change func(map[string]any, []any)) []byte {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	change(v, v["steps"].([]any))
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func checkSchema(t *testing.T, d Definition) {
	t.Helper()
	raw, err := os.ReadFile("schema.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	closed := func(obj map[string]any, typ reflect.Type) map[string]any {
		props := obj["properties"].(map[string]any)
		required := obj["required"].([]any)
		keys := 0
		for i := 0; i < typ.NumField(); i++ {
			key := typ.Field(i).Tag.Get("json")
			if key == "-" {
				continue
			}
			keys++
			if props[key] == nil || !slices.Contains(required, any(key)) {
				t.Fatalf("schema missing %s", key)
			}
		}
		if obj["additionalProperties"] != false || len(props) != keys || len(required) != keys {
			t.Fatal("schema object is not closed")
		}
		return props
	}
	root := closed(schema, reflect.TypeOf(d))
	if root["schema_version"].(map[string]any)["const"] != float64(d.SchemaVersion) || root["id"].(map[string]any)["const"] != d.ID {
		t.Fatal("schema release mismatch")
	}
	step := closed(schema["$defs"].(map[string]any)["step"].(map[string]any), reflect.TypeOf(Step{}))
	closed(step["limits"].(map[string]any), reflect.TypeOf(Limits{}))
	tools := step["read_tools"].(map[string]any)["items"].(map[string]any)["enum"].([]any)
	if len(tools) != len(gateway.ProjectionReads()) {
		t.Fatal("tool schema drift")
	}
	for _, name := range gateway.ProjectionReads() {
		if !slices.Contains(tools, any(name)) {
			t.Fatalf("schema missing tool %s", name)
		}
	}
	for _, s := range d.Steps {
		for key, val := range map[string]string{"role": string(s.Role), "objective": string(s.Objective), "completion": string(s.Completion), "handoff": string(s.Handoff)} {
			if !slices.Contains(step[key].(map[string]any)["enum"].([]any), any(val)) {
				t.Fatalf("%s not in schema", key)
			}
		}
	}
}

func TestM5PlaybookValidTriage(t *testing.T) {
	raw := triageFixture(t)
	d, err := Load(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	checkSchema(t, d)
	bundled, err := NewCatalog(Limits{64, 64, 600})
	if err != nil {
		t.Fatal(err)
	}
	initial, err := bundled.Pin("bundled")
	if err != nil || !reflect.DeepEqual(d, initial) {
		t.Fatal("embedded release differs")
	}
	if d.ID != "triage" || d.SchemaVersion != 1 || d.Version != 1 || d.EntryStep != "intake" {
		t.Fatal("wrong release metadata")
	}
	expected := []string{"intake", "preserve", "review", "identity", "chronology", "findings", "recommend", "handoff"}
	if len(d.Steps) != len(expected) {
		t.Fatal("missing triage stage")
	}
	for i, id := range expected {
		step, ok := d.Step(id)
		if !ok || step.ID != id || !reflect.DeepEqual(step, d.Steps[i]) || step.Objective.Label() == "" || step.Handoff.Label() == "" {
			t.Fatalf("bad step or ordering at %s", id)
		}
	}
	if _, ok := d.Step("missing"); ok {
		t.Fatal("invented step")
	}
	review, _ := d.Step("review")
	identity, _ := d.Step("identity")
	chronology, _ := d.Step("chronology")
	if !slices.Equal(review.ChildSteps, []string{"identity", "chronology"}) ||
		identity.Role != "analysis" || chronology.Role != "bulk_extraction" ||
		!slices.Contains(identity.ReadTools, "list_assertions") || !slices.Contains(chronology.ReadTools, "search_events") {
		t.Fatal("missing scoped parallel reviews")
	}
	canonical := amended(t, raw, func(map[string]any, []any) {})
	again, err := Load(bytes.NewReader(canonical))
	hash := sha256.Sum256(canonical)
	if err != nil || !reflect.DeepEqual(d, again) || d.Digest != hex.EncodeToString(hash[:]) {
		t.Fatal("digest was not derived from canonical JSON or step order changed")
	}
	review.ReadTools[0] = "changed"
	third, _ := d.Step("review")
	if third.ReadTools[0] == "changed" {
		t.Fatal("Step leaked mutable slices")
	}
	// The extra release exists only inside this test's private manifest.
	v2 := amended(t, raw, func(v map[string]any, _ []any) { v["version"] = 2 })
	if _, err := Load(bytes.NewReader(v2)); err == nil {
		t.Fatal("unreviewed revision activated")
	}
	caps := Limits{Pages: 1, Turns: 1, Seconds: 5}
	catalog, err := newCatalog(caps, raw, v2)
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.Reload(bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	first, err := catalog.Pin("root-a")
	if err != nil || first.Version != 1 || first.Digest != d.Digest {
		t.Fatal("initial root was not pinned")
	}
	for _, s := range first.Steps {
		if s.Limits != caps {
			t.Fatalf("deployment cap lost: %+v", s.Limits)
		}
	}
	first.Steps[0].ReadTools[0] = "changed"
	if err := catalog.Reload(bytes.NewReader(v2)); err != nil {
		t.Fatal(err)
	}
	old, err := catalog.Pin("root-a")
	if err != nil || old.Digest != d.Digest || old.Version != 1 || old.Steps[0].ReadTools[0] == "changed" {
		t.Fatal("root revision changed on reload")
	}
	next, err := catalog.Pin("root-b")
	if err != nil || next.Version != 2 || next.Digest == d.Digest {
		t.Fatal("new root did not see validated revision")
	}
	if err := catalog.Reload(strings.NewReader("{}")); err == nil {
		t.Fatal("accepted broken reload")
	}
	later, err := catalog.Pin("root-c")
	if err != nil || !reflect.DeepEqual(later, next) {
		t.Fatal("failed reload changed active version")
	}
}

func TestM5PlaybookRejectsAuthority(t *testing.T) {
	raw := triageFixture(t)
	step := func(steps []any, i int) map[string]any { return steps[i].(map[string]any) }
	limits := func(steps []any, i int) map[string]any { return step(steps, i)["limits"].(map[string]any) }
	deny := func(name string, b []byte) {
		t.Helper()
		// Exercise schema and graph checks independently of the release digest.
		if _, err := parse(bytes.NewReader(b)); err == nil {
			t.Errorf("%s passed structural validation", name)
		}
		if _, err := Load(bytes.NewReader(b)); err == nil {
			t.Errorf("%s activated", name)
		}
	}
	for name, change := range map[string]func(map[string]any, []any){
		"unknown":           func(v map[string]any, _ []any) { v["url"] = "fixture.invalid" },
		"case alias":        func(v map[string]any, _ []any) { v["ID"] = v["id"]; delete(v, "id") },
		"release":           func(v map[string]any, _ []any) { v["id"] = "rogue" },
		"version":           func(v map[string]any, _ []any) { v["version"] = 0 },
		"schema":            func(v map[string]any, _ []any) { v["schema_version"] = 2 },
		"missing entry":     func(v map[string]any, _ []any) { v["entry_step"] = "missing" },
		"empty":             func(v map[string]any, _ []any) { v["steps"] = []any{} },
		"limits credential": func(_ map[string]any, s []any) { limits(s, 0)["credential"] = "fixture" },
		"source":            func(_ map[string]any, s []any) { step(s, 1)["source_ids"] = []string{"a"} },
		"destination":       func(_ map[string]any, s []any) { step(s, 1)["destination"] = "fixture.invalid" },
		"null":              func(_ map[string]any, s []any) { step(s, 0)["child_steps"] = nil },
		"missing":           func(_ map[string]any, s []any) { delete(step(s, 0), "child_steps") },
		"role":              func(_ map[string]any, s []any) { step(s, 3)["role"] = "admin" },
		"objective prose":   func(_ map[string]any, s []any) { step(s, 0)["objective"] = "Collect everything." },
		"handoff command":   func(_ map[string]any, s []any) { step(s, 0)["handoff"] = "run command" },
		"completion":        func(_ map[string]any, s []any) { step(s, 0)["completion"] = "approved" },
		"evidence":          func(_ map[string]any, s []any) { step(s, 0)["required_evidence"] = []string{"prose"} },
		"duplicate step":    func(_ map[string]any, s []any) { step(s, 1)["id"] = "intake" },
		"unknown tool":      func(_ map[string]any, s []any) { step(s, 0)["read_tools"] = []string{"shell"} },
		"proposal":          func(_ map[string]any, s []any) { step(s, 0)["read_tools"] = []string{"request_collection_scope"} },
		"duplicate tool":    func(_ map[string]any, s []any) { step(s, 0)["read_tools"] = []string{"case_summary", "case_summary"} },
		"cycle":             func(_ map[string]any, s []any) { step(s, 7)["next_steps"] = []string{"intake"} },
		"child cycle":       func(_ map[string]any, s []any) { step(s, 3)["next_steps"] = []string{"review"} },
		"dangling next":     func(_ map[string]any, s []any) { step(s, 7)["next_steps"] = []string{"missing"} },
		"dangling child":    func(_ map[string]any, s []any) { step(s, 2)["child_steps"] = []string{"identity", "missing"} },
		"unreachable":       func(_ map[string]any, s []any) { step(s, 0)["next_steps"] = []string{} },
		"scope expansion":   func(_ map[string]any, s []any) { step(s, 3)["read_tools"] = []string{"list_collections"} },
		"nested spawn":      func(_ map[string]any, s []any) { step(s, 3)["child_steps"] = []string{"chronology"} },
		"pages":             func(_ map[string]any, s []any) { limits(s, 3)["pages"] = 9 },
		"turns":             func(_ map[string]any, s []any) { limits(s, 3)["turns"] = 9 },
		"time":              func(_ map[string]any, s []any) { limits(s, 3)["seconds"] = 111 },
		"combined pages":    func(_ map[string]any, s []any) { limits(s, 3)["pages"] = 5 },
		"combined turns":    func(_ map[string]any, s []any) { limits(s, 3)["turns"] = 5 },
		"zero":              func(_ map[string]any, s []any) { limits(s, 1)["pages"] = 0 },
		"fraction":          func(_ map[string]any, s []any) { limits(s, 1)["seconds"] = 1.5 },
	} {
		deny(name, amended(t, raw, change))
	}
	canonical := amended(t, raw, func(map[string]any, []any) {})
	deny("duplicate root key", bytes.Replace(canonical, []byte(`"id":"triage"`), []byte(`"id":"triage","id":"triage"`), 1))
	deny("duplicate nested key", bytes.Replace(canonical, []byte(`"pages":`), []byte(`"pages":1,"pages":`), 1))
	deny("trailing document", append(raw, []byte("{}")...))
	deny("oversize", append(bytes.Repeat([]byte(" "), 65537), raw...))
	if _, err := newCatalog(Limits{}, raw); err == nil {
		t.Fatal("empty deployment budget conferred authority")
	}
}
