package analysis

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	segmentKey     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	segmentVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)
)

// MaxLakeSegments bounds the manifest list for one generation.
const MaxLakeSegments int64 = 1024

// Segment describes derived rows from one evidence object and grant revision.
// FirstLocator and LastLocator are the minimum and maximum canonical locators.
// EarliestUTC and LatestUTC bound the rows with known uncertainty intervals.
type Segment struct {
	ID, CaseID, EvidenceID, GenerationID, ScopeRevision string
	SHA256, StorageKey, SchemaVersion, MappingVersion   string
	SourceSHA256, SourceFormat, ParserVersion           string
	FirstLocator, LastLocator                           string
	Rows, Bytes, Ordinal, SourceSize, UnknownBounds     int64
	EarliestUTC, LatestUTC                              *time.Time
}

// ExpectedID identifies an ordinal within a scoped generation independently of
// the worker attempt and the encoded bytes. Verify its inputs before use.
func (s Segment) ExpectedID() string {
	fields := []string{"fartex/lake-segment/v1", s.CaseID, s.EvidenceID, s.GenerationID, s.ScopeRevision,
		s.SourceSHA256, strconv.FormatInt(s.SourceSize, 10), s.SourceFormat, s.ParserVersion,
		s.SchemaVersion, s.MappingVersion, strconv.FormatInt(s.Ordinal, 10)}
	digest := sha256.Sum256([]byte(strings.Join(fields, "\x1f")))
	return hex.EncodeToString(digest[:])
}

// ValidateIdentity accepts the immutable build identity before rows are written.
func (s Segment) ValidateIdentity() error {
	for _, key := range []string{s.CaseID, s.EvidenceID, s.GenerationID, s.ScopeRevision, s.SchemaVersion, s.MappingVersion} {
		if !segmentKey.MatchString(key) {
			return errors.New("invalid segment identity or version")
		}
	}
	if !custodyDigest.MatchString(s.SourceSHA256) || s.SourceSize <= 0 || s.Ordinal < 0 || s.Ordinal >= MaxLakeSegments ||
		!segmentVersion.MatchString(s.SourceFormat) || !segmentVersion.MatchString(s.ParserVersion) {
		return errors.New("invalid segment source or ordinal")
	}
	return nil
}

// Validate checks a sealed manifest before any storage key is resolved.
func (s Segment) Validate() error {
	if err := s.ValidateIdentity(); err != nil {
		return err
	}
	if s.ID != s.ExpectedID() || !custodyDigest.MatchString(s.SHA256) || s.StorageKey != s.ID+"-"+s.SHA256+".parquet" ||
		s.Rows <= 0 || s.Bytes <= 0 || s.UnknownBounds < 0 || s.UnknownBounds > s.Rows {
		return errors.New("invalid segment manifest")
	}
	if !validLocator(s.FirstLocator, s.SourceSize) || !validLocator(s.LastLocator, s.SourceSize) ||
		CompareLocators(s.FirstLocator, s.LastLocator) > 0 {
		return errors.New("invalid segment source locator range")
	}
	if s.UnknownBounds == s.Rows {
		if s.EarliestUTC != nil || s.LatestUTC != nil {
			return errors.New("unknown segment clock contains bounds")
		}
	} else if s.EarliestUTC == nil || s.LatestUTC == nil || !validUTCYear(*s.EarliestUTC) ||
		!validUTCYear(*s.LatestUTC) || s.LatestUTC.Before(*s.EarliestUTC) {
		return errors.New("invalid segment clock bounds")
	}
	return nil
}

// CompareLocators compares canonical locators by kind and path, then by
// numeric ordinal or offset. It describes source position, never event time.
func CompareLocators(a, b string) int {
	baseA, positionA := splitLocatorPosition(a)
	baseB, positionB := splitLocatorPosition(b)
	if order := strings.Compare(baseA, baseB); order != 0 {
		return order
	}
	if len(positionA) != len(positionB) {
		return len(positionA) - len(positionB)
	}
	return strings.Compare(positionA, positionB)
}

func splitLocatorPosition(locator string) (base, position string) {
	if before, after, ok := strings.Cut(locator, "#"); ok {
		return before, after
	}
	base, position, _ = strings.Cut(locator, ":")
	return base, position
}
