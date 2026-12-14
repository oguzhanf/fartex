// Package lakesigma compiles the explicitly supported Sigma subset into
// versioned predicates for the isolated event-lake query worker.
package lakesigma

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"

	"github.com/oguzhanf/fartex/internal/analysis"
)

const (
	maxPackBytes  = 256 << 10
	maxPackRules  = 64
	maxYAMLDepth  = 20
	maxYAMLNodes  = maxPackRules * 256
	maxFieldMap   = 128
	maxCondition  = 512
	maxSelections = 24
	maxSelection  = 16
)

var errPack = errors.New("invalid or unbounded Sigma rule pack")

// RulePack is a reviewed source and its versioned deployment settings.
// Equivalence IDs come from the reviewed manifest, never the rule body.
type RulePack struct {
	YAML                     []byte
	Version, FieldMapVersion string
	SHA256                   string
	CanonicalDetectors       map[string]string
	MatchLimit               int
}

type FieldMap map[string]analysis.RuleField

type Program struct {
	Rules []analysis.RulePlan
	gaps  []RuleReport
}

type RuleReport struct {
	RuleID, State, Reason string
}

type CompileReport struct {
	Loaded, Disabled, Unsupported, Rejected int
	Entries                                 []RuleReport
}

func (r *CompileReport) add(entry RuleReport) {
	r.Entries = append(r.Entries, entry)
	switch entry.State {
	case "loaded":
		r.Loaded++
	case "disabled":
		r.Disabled++
	case "unsupported":
		r.Unsupported++
	default:
		r.Rejected++
	}
}

// Compile reads a bounded YAML stream, preserving an explicit result for every
// structurally valid rule document, even when that rule could not be compiled.
func Compile(pack RulePack, fields FieldMap) (Program, CompileReport, error) {
	if len(pack.YAML) == 0 || len(pack.YAML) > maxPackBytes || !utf8.Valid(pack.YAML) ||
		!analysis.ValidDetectorKey(pack.Version) || !analysis.ValidDetectorKey(pack.FieldMapVersion) ||
		pack.MatchLimit < 0 || pack.MatchLimit > analysis.MaxQueryRows ||
		len(pack.CanonicalDetectors) > maxPackRules || len(fields) == 0 || len(fields) > maxFieldMap {
		return Program{}, CompileReport{}, errPack
	}
	if pack.MatchLimit == 0 {
		pack.MatchLimit = analysis.DefaultQueryRows
	}
	for input, field := range fields {
		if !analysis.ValidDetectorKey(input) || !field.Validate() {
			return Program{}, CompileReport{}, errPack
		}
	}
	for id, canonicalID := range pack.CanonicalDetectors {
		if !analysis.ValidDetectorKey(id) || !analysis.ValidDetectorKey(canonicalID) {
			return Program{}, CompileReport{}, errPack
		}
	}

	d := yaml.NewDecoder(bytes.NewReader(pack.YAML))
	packDigest := digest(pack.YAML)
	if pack.SHA256 != "" && pack.SHA256 != packDigest {
		return Program{}, CompileReport{}, errPack
	}
	var program Program
	var report CompileReport
	seen := make(map[string]bool)
	nodes := 0
	for n := 0; ; n++ {
		var doc yaml.Node
		err := d.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || n >= maxPackRules || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode ||
			!safeYAML(&doc, 0, &nodes) {
			return Program{}, CompileReport{}, errPack
		}
		rule := doc.Content[0]
		id := scalar(member(rule, "id"), "!!str")
		if !analysis.ValidDetectorKey(id) || seen[id] {
			return Program{}, CompileReport{}, errPack
		}
		seen[id] = true
		plan, entry := compileRule(rule, pack, packDigest, id, fields)
		report.add(entry)
		if entry.State == "loaded" {
			program.Rules = append(program.Rules, plan)
		} else {
			program.gaps = append(program.gaps, entry)
		}
	}
	if len(seen) == 0 {
		return Program{}, CompileReport{}, errPack
	}
	for id := range pack.CanonicalDetectors {
		if !seen[id] {
			return Program{}, CompileReport{}, errPack
		}
	}
	return program, report, nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func safeYAML(n *yaml.Node, depth int, nodes *int) bool {
	*nodes = *nodes + 1
	if depth > maxYAMLDepth || *nodes > maxYAMLNodes || n.Anchor != "" || n.Alias != nil ||
		n.Kind == yaml.AliasNode || n.Style&yaml.TaggedStyle != 0 || len(n.Value) > 4096 {
		return false
	}
	if n.Kind == yaml.MappingNode {
		seen := make(map[string]bool, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			key := n.Content[i]
			if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || key.Value == "<<" || seen[key.Value] {
				return false
			}
			seen[key.Value] = true
		}
	}
	for _, child := range n.Content {
		if !safeYAML(child, depth+1, nodes) {
			return false
		}
	}
	return true
}

func member(n *yaml.Node, name string) *yaml.Node {
	if n != nil && n.Kind == yaml.MappingNode {
		for i := 0; i < len(n.Content); i += 2 {
			if n.Content[i].Value == name {
				return n.Content[i+1]
			}
		}
	}
	return nil
}

func scalar(n *yaml.Node, tag string) string {
	if n != nil && n.Kind == yaml.ScalarNode && n.ShortTag() == tag {
		return n.Value
	}
	return ""
}

func compileRule(rule *yaml.Node, pack RulePack, packDigest, id string, fields FieldMap) (analysis.RulePlan, RuleReport) {
	fail := func(state, reason string) (analysis.RulePlan, RuleReport) {
		return analysis.RulePlan{}, RuleReport{RuleID: id, State: state, Reason: reason}
	}
	if member(rule, "correlation") != nil {
		return fail("unsupported", "unsupported_correlation")
	}
	for i := 0; i < len(rule.Content); i += 2 {
		switch rule.Content[i].Value {
		case "id", "title", "author", "status", "description", "references", "level", "tags", "logsource", "detection", "version":
		default:
			return fail("rejected", "unknown_rule_field")
		}
	}
	if scalar(member(rule, "status"), "!!str") == "disabled" {
		return fail("disabled", "rule_disabled")
	}

	// This subset binds a category to the exact normalized source format.
	logsource := member(rule, "logsource")
	format := scalar(member(logsource, "category"), "!!str")
	if format == "" || len(logsource.Content) != 2 {
		return fail("unsupported", "unsupported_logsource")
	}
	condition := member(rule, "detection")
	if member(condition, "timeframe") != nil {
		return fail("unsupported", "unsupported_correlation")
	}
	instructions, reason := compileDetection(condition, fields)
	if reason != "" {
		state := "rejected"
		if strings.HasPrefix(reason, "unsupported_") {
			state = "unsupported"
		}
		return fail(state, reason)
	}
	ruleVersion := pack.Version
	if version := member(rule, "version"); version != nil {
		ruleVersion = scalar(version, "!!str")
	}
	plan := analysis.RulePlan{
		RuleID: id, RuleVersion: ruleVersion, PackDigest: packDigest, Title: scalar(member(rule, "title"), "!!str"),
		Authors: authors(member(rule, "author")), CanonicalDetectorID: pack.CanonicalDetectors[id],
		CompilerVersion: analysis.SigmaCompilerVersion, FieldMapVersion: pack.FieldMapVersion,
		SourceFormat: format, Instructions: instructions, MatchLimit: pack.MatchLimit,
	}
	plan.RuleDigest = plan.CompiledDigest()
	if err := plan.Validate(); err != nil {
		return fail("rejected", "invalid_rule_metadata")
	}
	return plan, RuleReport{RuleID: id, State: "loaded"}
}

func authors(n *yaml.Node) []string {
	if n == nil || n.Kind != yaml.SequenceNode {
		return []string{scalar(n, "!!str")}
	}
	if len(n.Content) > analysis.MaxRuleAuthors {
		return nil
	}
	out := make([]string, 0, len(n.Content))
	for _, author := range n.Content {
		out = append(out, scalar(author, "!!str"))
	}
	return out
}

func compileDetection(n *yaml.Node, fields FieldMap) ([]analysis.RuleInstruction, string) {
	if n == nil || n.Kind != yaml.MappingNode || len(n.Content) > 2*(maxSelections+1) {
		return nil, "invalid_detection"
	}
	selections := make(map[string][]analysis.RuleInstruction)
	for i := 0; i < len(n.Content); i += 2 {
		name := n.Content[i].Value
		if name == "condition" {
			continue
		}
		if !selectionName(name) {
			return nil, "invalid_selection"
		}
		selection, reason := compileSelection(n.Content[i+1], fields)
		if reason != "" {
			return nil, reason
		}
		selections[name] = selection
	}
	condition := scalar(member(n, "condition"), "!!str")
	if len(condition) == 0 || len(condition) > maxCondition {
		return nil, "unsupported_condition"
	}
	tokens := strings.Fields(strings.NewReplacer("(", " ( ", ")", " ) ").Replace(condition))
	p := conditionCompiler{tokens: tokens, selections: selections}
	if !p.expression(0) || len(p.tokens) != 0 || len(p.out) == 0 || len(p.out) > analysis.MaxRuleInstructions {
		return nil, "unsupported_condition"
	}
	return p.out, ""
}

func selectionName(name string) bool {
	if name == "and" || name == "or" || name == "not" || name == "condition" {
		return false
	}
	return len(name) > 0 && len(name) <= 64 && !strings.ContainsFunc(name, func(r rune) bool {
		return !(r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-'))
	})
}

func compileSelection(n *yaml.Node, fields FieldMap) ([]analysis.RuleInstruction, string) {
	groups := []*yaml.Node{n}
	if n.Kind == yaml.SequenceNode {
		groups = n.Content
	}
	if len(groups) == 0 || len(groups) > maxSelection {
		return nil, "invalid_selection"
	}
	var code []analysis.RuleInstruction
	for groupIndex, group := range groups {
		if group.Kind != yaml.MappingNode || len(group.Content) == 0 || len(group.Content) > 2*maxSelection {
			return nil, "unsupported_selection"
		}
		for i := 0; i < len(group.Content); i += 2 {
			term, reason := compileTerm(group.Content[i].Value, group.Content[i+1], fields)
			if reason != "" {
				return nil, reason
			}
			code = append(code, term...)
			if i > 0 {
				code = append(code, analysis.RuleInstruction{Op: analysis.RuleAnd})
			}
			if len(code) > analysis.MaxRuleInstructions {
				return nil, "invalid_selection"
			}
		}
		if groupIndex > 0 {
			code = append(code, analysis.RuleInstruction{Op: analysis.RuleOr})
		}
	}
	return code, ""
}

func compileTerm(key string, n *yaml.Node, fields FieldMap) ([]analysis.RuleInstruction, string) {
	parts := strings.Split(key, "|")
	field, ok := fields[parts[0]]
	if !ok {
		return nil, "unsupported_field"
	}
	test := analysis.RuleInstruction{Op: analysis.RuleEqual, Field: field}
	join := analysis.RuleOr
	for _, modifier := range parts[1:] {
		switch modifier {
		case "re":
			return nil, "unsupported_regex"
		case "contains", "startswith", "endswith", "exists":
			if test.Op != analysis.RuleEqual {
				return nil, "unsupported_modifier"
			}
			test.Op = analysis.RuleOperator(modifier)
		case "all":
			if join == analysis.RuleAnd {
				return nil, "unsupported_modifier"
			}
			join = analysis.RuleAnd
		case "cased":
			if test.Cased {
				return nil, "unsupported_modifier"
			}
			test.Cased = true
		default:
			return nil, "unsupported_modifier"
		}
	}
	values := []*yaml.Node{n}
	if n.Kind == yaml.SequenceNode {
		values = n.Content
	}
	if len(values) == 0 || len(values) > maxSelection ||
		join == analysis.RuleAnd && n.Kind != yaml.SequenceNode ||
		test.Op == analysis.RuleExists && (len(parts) != 2 || n.Kind != yaml.ScalarNode) ||
		field.Type != analysis.RuleString && test.Op != analysis.RuleEqual && test.Op != analysis.RuleExists ||
		field.Type != analysis.RuleString && test.Cased {
		return nil, "unsupported_modifier"
	}
	var code []analysis.RuleInstruction
	for i, value := range values {
		instruction, ok := compileValue(test, value)
		if !ok {
			return nil, "invalid_value"
		}
		code = append(code, instruction)
		if i > 0 {
			code = append(code, analysis.RuleInstruction{Op: join})
		}
	}
	return code, ""
}

func compileValue(test analysis.RuleInstruction, n *yaml.Node) (analysis.RuleInstruction, bool) {
	if n.Kind != yaml.ScalarNode {
		return test, false
	}
	if test.Op == analysis.RuleExists {
		if n.ShortTag() != "!!bool" || n.Value != "true" && n.Value != "false" {
			return test, false
		}
		test.Presence = n.Value == "true"
		return test, true
	}
	if n.ShortTag() == "!!null" {
		if test.Op != analysis.RuleEqual || test.Cased {
			return test, false
		}
		test.Op = analysis.RuleMissing
		return test, true
	}
	if test.Field.Type == analysis.RuleString {
		test.Text = n.Value
		return test, n.ShortTag() == "!!str" && len(n.Value) <= analysis.MaxRuleValueBytes && !strings.ContainsRune(n.Value, 0)
	}
	if n.ShortTag() != "!!int" {
		return test, false
	}
	width := 64
	if test.Field.Type == analysis.RuleInt32 {
		width = 32
	}
	number, err := strconv.ParseInt(n.Value, 10, width)
	test.Number = number
	return test, err == nil && strconv.FormatInt(number, 10) == n.Value
}

type conditionCompiler struct {
	tokens     []string
	selections map[string][]analysis.RuleInstruction
	out        []analysis.RuleInstruction
}

func (p *conditionCompiler) take(token string) bool {
	if len(p.tokens) == 0 || p.tokens[0] != token {
		return false
	}
	p.tokens = p.tokens[1:]
	return true
}

func (p *conditionCompiler) expression(depth int) bool {
	if !p.conjunction(depth) {
		return false
	}
	for p.take("or") {
		if !p.conjunction(depth) {
			return false
		}
		p.out = append(p.out, analysis.RuleInstruction{Op: analysis.RuleOr})
	}
	return true
}

func (p *conditionCompiler) conjunction(depth int) bool {
	if !p.unary(depth) {
		return false
	}
	for p.take("and") {
		if !p.unary(depth) {
			return false
		}
		p.out = append(p.out, analysis.RuleInstruction{Op: analysis.RuleAnd})
	}
	return true
}

func (p *conditionCompiler) unary(depth int) bool {
	if depth > maxYAMLDepth || len(p.tokens) == 0 || len(p.out) >= analysis.MaxRuleInstructions {
		return false
	}
	switch {
	case p.take("not"):
		if !p.unary(depth + 1) {
			return false
		}
		p.out = append(p.out, analysis.RuleInstruction{Op: analysis.RuleNot})
		return true
	case p.take("("):
		return p.expression(depth+1) && p.take(")")
	default:
		selection := p.selections[p.tokens[0]]
		if len(selection) == 0 || len(p.out)+len(selection) > analysis.MaxRuleInstructions {
			return false
		}
		p.tokens = p.tokens[1:]
		p.out = append(p.out, selection...)
		return true
	}
}
