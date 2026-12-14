package analysis

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	EngineChainsaw = "chainsaw"
	EngineSigma    = "sigma"
	EngineYARA     = "yara-x"

	SigmaCompilerVersion = "fartex-sigma/v1"
	SigmaEngineVersion   = "duckdb/v2.0.1"
	MaxRuleInstructions  = 128
	MaxRuleFieldBytes    = 64
	MaxRuleValueBytes    = 512
	MaxRuleAuthors       = 16
	MaxFileMatchOffsets  = 128
)

var ErrInvalidDetection = errors.New("invalid detection provenance or rule plan")

// FileMatchOffset describes a verified, positive-length range in the original
// byte stream (or in the decoded member identified by Ref.Locator).
type FileMatchOffset struct {
	Offset, Length int64
}

type FindingMatch struct {
	RuleID, RuleDigest, RuleVersion, Engine, EngineVersion     string
	ParserVersion, SchemaVersion, MappingVersion, GenerationID string
	CanonicalDetectorID, EventID, PackDigest, SegmentID        string
	CompilerVersion, FieldMapVersion                           string
	Authors                                                    []string
	Ref                                                        RawRef
	FileOffsets                                                []FileMatchOffset
	Time                                                       EventTime
}

// Validate checks the bounded provenance envelope. The ledger independently
// checks the evidence, generation, rule pin and lease against durable state.
func (m FindingMatch) Validate() error {
	id := EventID(m.Ref)
	if id == "" || m.EventID != id && (m.Engine != EngineYARA || m.EventID != "") ||
		!ValidDetectorKey(m.RuleID) || !ValidDetectorKey(m.RuleVersion) ||
		!ValidDetectorKey(m.EngineVersion) || !custodyDigest.MatchString(m.RuleDigest) ||
		!validAuthors(m.Authors) || len(m.FileOffsets) > MaxFileMatchOffsets ||
		m.PackDigest != "" && !custodyDigest.MatchString(m.PackDigest) {
		return ErrInvalidDetection
	}
	for _, key := range [...]string{m.CanonicalDetectorID, m.ParserVersion, m.SchemaVersion,
		m.MappingVersion, m.GenerationID, m.CompilerVersion, m.FieldMapVersion} {
		if key != "" && !ValidDetectorKey(key) {
			return ErrInvalidDetection
		}
	}
	switch m.Engine {
	case EngineSigma:
		if m.ParserVersion == "" || m.SchemaVersion == "" || m.MappingVersion == "" || m.GenerationID == "" ||
			!custodyDigest.MatchString(m.SegmentID) {
			return ErrInvalidDetection
		}
	case EngineChainsaw, EngineYARA:
	default:
		return ErrInvalidDetection
	}
	if m.Engine != EngineYARA && len(m.FileOffsets) != 0 {
		return ErrInvalidDetection
	}
	for _, offset := range m.FileOffsets {
		if offset.Offset < 0 || offset.Length <= 0 || offset.Offset > m.Ref.Size ||
			offset.Length > m.Ref.Size-offset.Offset {
			return ErrInvalidDetection
		}
	}
	return nil
}

func ValidDetectorKey(key string) bool {
	return segmentVersion.MatchString(key)
}

func validAuthors(authors []string) bool {
	if len(authors) == 0 || len(authors) > MaxRuleAuthors {
		return false
	}
	for _, author := range authors {
		if len(author) > 256 || strings.TrimSpace(author) == "" ||
			!utf8.ValidString(author) || strings.ContainsFunc(author, unicode.IsControl) {
			return false
		}
	}
	return true
}

// RuleSourceCoverage describes a rule against one authorized evidence object.
// Matched counts include matches beyond the output cap.
type RuleSourceCoverage struct {
	RuleID, EvidenceID, State, Reason string
	Matched, Emitted, Truncated       uint64
}

type RuleFieldType string

const (
	RuleString RuleFieldType = "string"
	RuleInt32  RuleFieldType = "int32"
	RuleInt64  RuleFieldType = "int64"
)

type RuleField struct {
	Key  string
	Type RuleFieldType
}

func (f RuleField) Validate() bool {
	return len(f.Key) <= MaxRuleFieldBytes && segmentKey.MatchString(f.Key) &&
		(f.Type == RuleString || f.Type == RuleInt32 || f.Type == RuleInt64)
}

type RuleOperator string

const (
	RuleEqual      RuleOperator = "equal"
	RuleStartsWith RuleOperator = "startswith"
	RuleEndsWith   RuleOperator = "endswith"
	RuleContains   RuleOperator = "contains"
	RuleMissing    RuleOperator = "missing"
	RuleExists     RuleOperator = "exists"
	RuleAnd        RuleOperator = "and"
	RuleOr         RuleOperator = "or"
	RuleNot        RuleOperator = "not"
)

// RuleInstruction is one instruction in a bounded postfix boolean program.
// Boolean operators have no operands. Field tests admit only typed literals.
type RuleInstruction struct {
	Op              RuleOperator
	Field           RuleField
	Text            string
	Number          int64
	Cased, Presence bool
}

// RulePlan is the versioned rule contract crossing the query-worker boundary.
// SourceFormat selects the normalized logsource projection. Authors and
// attribution are rule metadata and never influence statement construction.
type RulePlan struct {
	RuleID, RuleDigest, RuleVersion, PackDigest           string
	CompilerVersion, FieldMapVersion, CanonicalDetectorID string
	SourceFormat, Title                                   string
	Authors                                               []string
	Instructions                                          []RuleInstruction
	MatchLimit                                            int
}

// CompiledDigest binds rule attribution to the exact typed program. The
// operational output cap does not change what the rule detects.
func (p RulePlan) CompiledDigest() string {
	p.RuleDigest = ""
	p.MatchLimit = 0
	encoded, _ := json.Marshal(p) // The plan contains only JSON scalar types and slices.
	sum := sha256.Sum256(append([]byte("fartex/analysis/sigma-rule/v1\x00"), encoded...))
	return hex.EncodeToString(sum[:])
}

func (p RulePlan) Validate() error {
	if !ValidDetectorKey(p.RuleID) || !ValidDetectorKey(p.RuleVersion) || !ValidDetectorKey(p.FieldMapVersion) ||
		!ValidDetectorKey(p.SourceFormat) || p.CompilerVersion != SigmaCompilerVersion ||
		!custodyDigest.MatchString(p.RuleDigest) || !custodyDigest.MatchString(p.PackDigest) ||
		p.CanonicalDetectorID != "" && !ValidDetectorKey(p.CanonicalDetectorID) || !validAuthors(p.Authors) ||
		len(p.Title) > MaxRuleValueBytes || strings.TrimSpace(p.Title) == "" || !utf8.ValidString(p.Title) ||
		strings.ContainsFunc(p.Title, unicode.IsControl) ||
		p.MatchLimit < 1 || p.MatchLimit > MaxQueryRows ||
		len(p.Instructions) == 0 || len(p.Instructions) > MaxRuleInstructions {
		return ErrInvalidDetection
	}
	depth := 0
	for _, instruction := range p.Instructions {
		switch instruction.Op {
		case RuleAnd, RuleOr, RuleNot:
			if instruction != (RuleInstruction{Op: instruction.Op}) || depth == 0 {
				return ErrInvalidDetection
			}
			if instruction.Op != RuleNot {
				if depth < 2 {
					return ErrInvalidDetection
				}
				depth--
			}
		default:
			if !instruction.validTest() {
				return ErrInvalidDetection
			}
			depth++
		}
	}
	if depth != 1 || p.RuleDigest != p.CompiledDigest() {
		return ErrInvalidDetection
	}
	return nil
}

func (i RuleInstruction) validTest() bool {
	if !i.Field.Validate() {
		return false
	}
	switch i.Op {
	case RuleExists:
		return i.Text == "" && i.Number == 0 && !i.Cased
	case RuleMissing:
		return i.Text == "" && i.Number == 0 && !i.Cased && !i.Presence
	case RuleEqual, RuleStartsWith, RuleEndsWith, RuleContains:
		if i.Presence {
			return false
		}
		if i.Field.Type == RuleString {
			return i.Number == 0 && len(i.Text) <= MaxRuleValueBytes &&
				utf8.ValidString(i.Text) && !strings.ContainsRune(i.Text, 0)
		}
		return i.Op == RuleEqual && i.Text == "" && !i.Cased &&
			(i.Field.Type != RuleInt32 || int64(int32(i.Number)) == i.Number)
	default:
		return false
	}
}

// RuleStringPattern generates an anchored, safe wildcard pattern. The caller
// supplies one complete character atom and a literal encoder. A JSON string
// remains a series of encoded characters, never a source-supplied expression.
func RuleStringPattern(i RuleInstruction, atom string, encodeLiteral func(string) string) string {
	return "^" + RuleStringFragment(i, atom, encodeLiteral) + "$"
}

// RuleStringFragment scopes wildcard flags to the value so callers can
// surround it with case-sensitive field names and delimiters.
func RuleStringFragment(i RuleInstruction, atom string, encodeLiteral func(string) string) string {
	var p strings.Builder
	p.WriteString("(?s")
	if !i.Cased {
		p.WriteByte('i')
	}
	p.WriteByte(':')
	if i.Op == RuleEndsWith || i.Op == RuleContains {
		p.WriteString(atom + "*")
	}
	value := i.Text
	for len(value) != 0 {
		r, n := utf8.DecodeRuneInString(value)
		value = value[n:]
		switch r {
		case '*':
			p.WriteString(atom + "*")
		case '?':
			p.WriteString(atom)
		default:
			if r == '\\' && len(value) != 0 && strings.ContainsRune("\\*?", rune(value[0])) {
				r, value = rune(value[0]), value[1:]
			}
			p.WriteString(regexp.QuoteMeta(encodeLiteral(string(r))))
		}
	}
	if i.Op == RuleStartsWith || i.Op == RuleContains {
		p.WriteString(atom + "*")
	}
	p.WriteByte(')')
	return p.String()
}

// Matches independently checks a returned normalized row against a validated
// plan. It never executes rule syntax or grants access to another source.
func (p RulePlan) Matches(e Event) bool {
	if p.SourceFormat != e.Ref.Format || p.Validate() != nil {
		return false
	}
	var stack [MaxRuleInstructions]bool
	depth := 0
	for _, i := range p.Instructions {
		value, present := e.Fields[i.Field.Key]
		switch i.Op {
		case RuleNot:
			stack[depth-1] = !stack[depth-1]
		case RuleAnd:
			depth--
			stack[depth-1] = stack[depth-1] && stack[depth]
		case RuleOr:
			depth--
			stack[depth-1] = stack[depth-1] || stack[depth]
		default:
			stack[depth] = i.matchesValue(value, present)
			depth++
		}
	}
	return stack[0]
}

func (i RuleInstruction) matchesValue(value string, present bool) bool {
	switch i.Op {
	case RuleExists:
		return present == i.Presence
	case RuleMissing:
		return !present
	}
	if !present {
		return false
	}
	if i.Field.Type == RuleString {
		pattern := RuleStringPattern(i, ".", func(s string) string { return s })
		ok, _ := regexp.MatchString(pattern, value)
		return ok
	}
	bits := 64
	if i.Field.Type == RuleInt32 {
		bits = 32
	}
	number, err := strconv.ParseInt(value, 10, bits)
	return err == nil && number == i.Number && strconv.FormatInt(number, 10) == value
}
