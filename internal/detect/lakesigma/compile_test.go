package lakesigma

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/oguzhanf/fartex/internal/analysis"
)

const fixtureRules = `
title: Fixture equality
id: equality
author: fartex contributors
logsource: {category: audit}
detection:
  selected: {Message: "MaRkEr"}
  condition: selected
---
title: Fixture wildcard escaping
id: wildcard
author: fartex contributors
logsource: {category: audit}
detection:
  selected:
    Message|cased: 'a\*b?\\*'
  condition: selected
---
title: Fixture absent and null values
id: null-value
author: fartex contributors
logsource: {category: audit}
detection:
  selected: {Message: null}
  condition: selected
---
title: Fixture case modifier
id: cased
author: fartex contributors
logsource: {category: audit}
detection:
  selected: {Message|cased: "MaRkEr"}
  condition: selected
---
title: Fixture signed numeric widths
id: width
author: fartex contributors
logsource: {category: audit}
detection:
  selected: {Long: 9223372036854775807}
  excluded: {Short: 2147483647}
  condition: selected and not excluded
---
title: Fixture boolean precedence and modifiers
id: boolean
author: fartex contributors
logsource: {category: audit}
detection:
  prefixes: {Message|startswith: ["b", "a*"]}
  suffix: {Message|endswith: "END"}
  parts: {Message|contains|all: ["b", "end"]}
  excluded: {Message|cased: "BEGIN END"}
  condition: (prefixes and suffix) and parts and not excluded
---
title: Fixture bound SQL-looking literal
id: opaque
author: fartex contributors
logsource: {category: audit}
detection:
  selected: {Message|cased: "x'); SELECT 999; --"}
  condition: selected
---
title: Fixture field existence
id: exists
author: fartex contributors
logsource: {category: audit}
detection:
  selected: {Message|exists: true}
  condition: selected
---
title: Fixture regex rejection
id: regex
author: fartex contributors
logsource: {category: audit}
detection:
  selected: {Message|re: "^hi"}
  condition: selected
---
title: Fixture correlation rejection
id: correlation
author: fartex contributors
correlation: {type: event_count, rules: [equality], timespan: 1m}
---
title: Fixture rejected integer width
id: out-of-range
author: fartex contributors
logsource: {category: audit}
detection:
  selected: {Short: 2147483648}
  condition: selected
`

func fixtureFields() FieldMap {
	return FieldMap{
		"Message": {Key: "message", Type: analysis.RuleString},
		"Long":    {Key: "native_long", Type: analysis.RuleInt64},
		"Short":   {Key: "native_short", Type: analysis.RuleInt32},
	}
}

func fixturePack() RulePack {
	return RulePack{YAML: []byte(fixtureRules), Version: "fixture-v1", FieldMapVersion: "fixture-map-v1",
		CanonicalDetectors: map[string]string{"equality": "fixture-marker"}, MatchLimit: 200}
}

func TestM3SigmaSemantics(t *testing.T) {
	t.Run("compiler reports", checkCompileReport)
	t.Run("typed plan digest", checkTypedPlanDigest)
	t.Run("predicate oracle", checkPredicateOracle)
	t.Run("unsafe pack structure", checkUnsafePacks)
	t.Run("qualification pack pin", checkQualificationPack)
	t.Run("DuckDB IPC", checkNativeSigma)
}

func checkTypedPlanDigest(t *testing.T) {
	pack := fixturePack()
	program, _, err := Compile(pack, fixtureFields())
	if err != nil {
		t.Fatal(err)
	}
	original := program.Rules[0]
	pack.MatchLimit = 1
	limited, _, err := Compile(pack, fixtureFields())
	if err != nil {
		t.Fatal(err)
	}
	if original.RuleDigest != limited.Rules[0].RuleDigest || original.Validate() != nil {
		t.Fatal("runtime output cap changed compiled rule identity")
	}
	if len(original.Instructions) != 1 || original.Instructions[0].Text == "different control" {
		t.Fatal("typed plan tamper fixture is invalid")
	}
	original.Instructions = slices.Clone(original.Instructions)
	original.Instructions[0].Text = "different control"
	if original.Validate() == nil {
		t.Fatal("typed predicate changed without invalidating the rule digest")
	}
}

func checkQualificationPack(t *testing.T) {
	root := filepath.Join("..", "..", "..", "deploy", "analysis")
	payload, err := os.ReadFile(filepath.Join(root, "rule-packs.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Packs []struct {
			Version, Licence string
			Synthetic        bool
			Sources          []struct {
				Engine, Path, SHA256 string
				FieldMapVersion      string `json:"field_map_version"`
				Fields               FieldMap
			}
		}
	}
	if err := json.Unmarshal(payload, &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Packs) != 1 || !manifest.Packs[0].Synthetic || manifest.Packs[0].Licence != "Apache-2.0" {
		t.Fatal("qualification requires only the first-party synthetic pack")
	}
	pack := manifest.Packs[0]
	for _, source := range pack.Sources {
		if source.Engine != analysis.EngineSigma {
			continue
		}
		if source.Path != "qualification-rules/sigma.yml" || len(source.SHA256) != 64 {
			t.Fatal("invalid synthetic Sigma source pin")
		}
		rules, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(source.Path)))
		if err != nil {
			t.Fatal(err)
		}
		config := RulePack{YAML: rules, Version: pack.Version, FieldMapVersion: source.FieldMapVersion, SHA256: source.SHA256}
		program, report, err := Compile(config, source.Fields)
		if err != nil || report.Loaded != 1 || len(program.Rules) != 1 || program.Rules[0].RuleID != "fartex_m3_sigma_marker" {
			t.Fatalf("invalid first-party Sigma rule: %+v, %v", report, err)
		}
		config.YAML = append(config.YAML, '\n')
		if _, _, err := Compile(config, source.Fields); err == nil {
			t.Error("changed pinned rule source was accepted")
		}
		return
	}
	t.Fatal("Sigma source is absent from the qualification manifest")
}

func checkCompileReport(t *testing.T) {
	program, report, err := Compile(fixturePack(), fixtureFields())
	if err != nil {
		t.Fatal(err)
	}
	if len(program.Rules) != 8 || report.Loaded != 8 || report.Unsupported != 2 || report.Rejected != 1 || report.Disabled != 0 {
		t.Fatalf("wrong rule accounting: %+v", report)
	}
	want := map[string]string{"regex": "unsupported_regex", "correlation": "unsupported_correlation", "out-of-range": "invalid_value"}
	for _, entry := range report.Entries {
		if reason, ok := want[entry.RuleID]; ok {
			if entry.Reason != reason {
				t.Errorf("rule %q reason = %q, want %q", entry.RuleID, entry.Reason, reason)
			}
			delete(want, entry.RuleID)
		}
	}
	if len(want) != 0 {
		t.Fatalf("rules without a report: %v", want)
	}
	if len(program.Rules) == 0 {
		t.Fatal("no compiled rules")
	}
	rule := program.Rules[0]
	if rule.RuleID != "equality" || rule.RuleVersion != "fixture-v1" || rule.FieldMapVersion != "fixture-map-v1" ||
		rule.SourceFormat != "audit" || rule.CanonicalDetectorID != "fixture-marker" ||
		!slices.Equal(rule.Authors, []string{"fartex contributors"}) || len(rule.RuleDigest) != 64 || len(rule.PackDigest) != 64 {
		t.Fatalf("bad compiled rule attribution: %+v", rule)
	}
}

type oracleRow struct {
	fields map[string]string
	want   []string
}

func fixtureOracle() []oracleRow {
	return []oracleRow{
		{map[string]string{"message": "marker"}, []string{"equality", "exists"}},
		{map[string]string{"message": "MaRkEr"}, []string{"cased", "equality", "exists"}},
		{map[string]string{"message": "a*bZ\\tail"}, []string{"exists", "wildcard"}},
		{map[string]string{"message": "abZ\\tail"}, []string{"exists"}},
		{map[string]string{"message": "a*b\\tail"}, []string{"exists"}},
		{map[string]string{"message": "A*bZ\\tail"}, []string{"exists"}},
		{nil, []string{"null-value"}},
		{map[string]string{"other": "message"}, []string{"null-value"}},
		{map[string]string{"Message": "marker"}, []string{"null-value"}},
		{map[string]string{"message": "other", "note": `x,"message":"marker"`}, []string{"exists"}},
		{map[string]string{"message": "a*b\"\\tail"}, []string{"exists", "wildcard"}},
		{map[string]string{"message": "a*b\n\\tail"}, []string{"exists", "wildcard"}},
		{map[string]string{"message": "a*b<\\tail"}, []string{"exists", "wildcard"}},
		{map[string]string{"message": "b", "note": "end"}, []string{"exists"}},
		{map[string]string{"message": "null"}, []string{"exists"}},
		{map[string]string{"message": ""}, []string{"exists"}},
		{map[string]string{"message": "begin END"}, []string{"boolean", "exists"}},
		{map[string]string{"message": "BEGIN END"}, []string{"exists"}},
		{map[string]string{"message": "bean"}, []string{"exists"}},
		{map[string]string{"message": "about b End"}, []string{"boolean", "exists"}},
		{map[string]string{"native_long": "9223372036854775807", "native_short": "2147483648"}, []string{"null-value", "width"}},
		{map[string]string{"native_long": "9223372036854775808"}, []string{"null-value"}},
		{map[string]string{"native_long": "9223372036854775807", "native_short": "2147483647"}, []string{"null-value"}},
		{map[string]string{"native_long": "+9223372036854775807"}, []string{"null-value"}},
		{map[string]string{"message": "x'); SELECT 999; --"}, []string{"exists", "opaque"}},
		{map[string]string{"message": "a*bé\\tail"}, []string{"exists", "wildcard"}},
	}
}

func checkPredicateOracle(t *testing.T) {
	program, _, err := Compile(fixturePack(), fixtureFields())
	if err != nil {
		t.Fatal(err)
	}
	for i, row := range fixtureOracle() {
		var got []string
		for _, rule := range program.Rules {
			event := analysis.Event{Fields: row.fields, Ref: analysis.RawRef{Format: "audit"}}
			if rule.Matches(event) {
				got = append(got, rule.RuleID)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, row.want) {
			t.Errorf("fixture row %d rule IDs = %q, want %q", i, got, row.want)
		}
	}
}

func checkUnsafePacks(t *testing.T) {
	tests := map[string]string{
		"duplicate keys":   `{id: test, id: repeated}`,
		"alias and anchor": `{id: &r test, title: *r}`,
		"merge key":        `{<<: {id: test}}`,
	}
	for name, yaml := range tests {
		t.Run(name, func(t *testing.T) {
			pack := fixturePack()
			pack.CanonicalDetectors = nil
			pack.YAML = []byte(yaml)
			if _, _, err := Compile(pack, fixtureFields()); err == nil {
				t.Fatal("unsafe YAML document was accepted")
			}
		})
	}

	for name, syntax := range map[string]string{
		"unknown field mapping": "{Other: value}",
		"unknown modifier":      "{Message|escape: value}",
		"unbounded condition":   "{Message: value}",
	} {
		t.Run(name, func(t *testing.T) {
			pack := fixturePack()
			pack.CanonicalDetectors = nil
			condition := "chosen"
			if name == "unbounded condition" {
				condition = "1 of them"
			}
			pack.YAML = []byte("title: Control\nid: test\nauthor: fartex contributors\nlogsource: {category: audit}\n" +
				"detection:\n  chosen: " + syntax + "\n  condition: '" + condition + "'\n")
			program, report, err := Compile(pack, fixtureFields())
			if err != nil || len(program.Rules) != 0 || len(report.Entries) != 1 || report.Entries[0].Reason == "" {
				t.Fatalf("invalid rule did not receive a per-rule report: %+v, %v", report, err)
			}
		})
	}
}
