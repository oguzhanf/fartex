// Package analysis defines the contracts for derived events and their custody.
package analysis

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	eventIDDomain   = "fartex/analysis/event-id/v1\x00"
	maxLocatorBytes = 4096

	// MaxOCSFBytes bounds the optional derived JSON projection in an Event.
	MaxOCSFBytes = 64 * 1024
)

var custodyDigest = regexp.MustCompile("^[0-9a-f]{64}$")

// RawRef identifies one record within an immutable evidence object.
type RawRef struct {
	CaseID, EvidenceID, SHA256, Format, Locator string
	Size                                        int64
}

// Validate checks the custody reference and canonical locator syntax. A locator
// is record:<channel-or-path>#<ordinal>, offset:<byte>, or
// offset:<member-path>#<byte>. Slash separates relative path components, each
// encoded with url.PathEscape. Ordinals and offsets are unsigned decimal
// without leading zeroes. A member offset is relative to the decoded member.
// Parsers verify the record or member exists within the exact stored object.
func (ref RawRef) Validate() error {
	if strings.TrimSpace(ref.CaseID) == "" || strings.TrimSpace(ref.EvidenceID) == "" ||
		strings.TrimSpace(ref.Format) == "" || ref.Size <= 0 || !custodyDigest.MatchString(ref.SHA256) {
		return errors.New("invalid event custody reference")
	}
	if !validLocator(ref.Locator, ref.Size) {
		return errors.New("invalid event locator")
	}
	return nil
}

func validLocator(locator string, size int64) bool {
	if len(locator) > maxLocatorBytes {
		return false
	}
	kind, location, _ := strings.Cut(locator, ":")
	path, position, hasPath := strings.Cut(location, "#")
	if !hasPath {
		position = path
	}
	number, err := strconv.ParseUint(position, 10, 64)
	if err != nil || strconv.FormatUint(number, 10) != position {
		return false
	}
	if hasPath && !validLocatorPath(path) {
		return false
	}
	switch kind {
	case "record":
		return hasPath
	case "offset":
		return hasPath || number < uint64(size)
	default:
		return false
	}
}

func validLocatorPath(path string) bool {
	first := true
	for component := range strings.SplitSeq(path, "/") {
		raw, err := url.PathUnescape(component)
		if err != nil || !utf8.ValidString(raw) || url.PathEscape(raw) != component ||
			raw == "" || raw == "." || raw == ".." || strings.ContainsAny(raw, "/\\") ||
			strings.ContainsFunc(raw, unicode.IsControl) {
			return false
		}
		if first && isDriveQualified(raw) {
			return false
		}
		first = false
	}
	return true
}

func isDriveQualified(component string) bool {
	if len(component) < 2 || component[1] != ':' {
		return false
	}
	c := component[0]
	return 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z'
}

// EventID returns the lowercase SHA-256 of the domain-separated custody tuple,
// or an empty string if the reference is invalid. The versioned encoding
// prefixes each field with its unsigned varint byte length. Format and
// projection versions can change for the same record.
func EventID(ref RawRef) string {
	if ref.Validate() != nil {
		return ""
	}
	encoded := []byte(eventIDDomain)
	for _, field := range []string{ref.CaseID, ref.EvidenceID, ref.SHA256, ref.Locator} {
		encoded = binary.AppendUvarint(encoded, uint64(len(field)))
		encoded = append(encoded, field...)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

// Event is a versioned projection of one record in custody with an optional
// bounded OCSF object.
type Event struct {
	Ref                                                        RawRef
	ID, SourceID, ParserVersion, SchemaVersion, MappingVersion string
	Time                                                       EventTime
	ClassUID                                                   int32
	Fields                                                     map[string]string
	OCSF                                                       json.RawMessage `json:",omitempty"`
}

// Validate checks the event envelope and optional OCSF object before emission.
// Field eligibility and OCSF schema validation belong to the normalization
// profile that produced the projection.
func (e Event) Validate() error {
	if id := EventID(e.Ref); id == "" || id != e.ID {
		return errors.New("event ID does not match a valid custody reference")
	}
	if e.OCSF == nil {
		return nil
	}
	if len(e.OCSF) > MaxOCSFBytes {
		return errors.New("OCSF projection exceeds the event size limit")
	}
	object := bytes.TrimSpace(e.OCSF)
	if len(object) == 0 || object[0] != '{' || !utf8.Valid(e.OCSF) || !json.Valid(e.OCSF) {
		return errors.New("OCSF projection must contain a valid JSON object")
	}
	return nil
}

// CoverageRange is an inclusive UTC interval with verified source coverage.
type CoverageRange struct {
	FromUTC, ToUTC time.Time
}

// CoverageReason is a stable code identifying a source gap or mapping loss.
type CoverageReason string

const (
	CoverageSourceGap    CoverageReason = "source_gap"
	CoverageUnsupported  CoverageReason = "unsupported"
	CoverageMalformed    CoverageReason = "malformed"
	CoverageLimit        CoverageReason = "limit"
	CoveragePrecision    CoverageReason = "precision_loss"
	CoverageMissingField CoverageReason = "missing_field"
	CoveragePolicy       CoverageReason = "excluded_by_policy"
)

// Coverage accounts for records and source intervals independently. Counts
// identify primary parsing, fallback projection and skipped records. Only
// VerifiedRanges assert coverage. Unknown marks coverage that could not be
// established, including alongside verified ranges.
type Coverage struct {
	Parsed, Fallback, Skipped uint64
	VerifiedRanges            []CoverageRange
	ReasonCodes               []CoverageReason
	Unknown                   bool
	Detection                 []RuleSourceCoverage `json:",omitempty"`
}
