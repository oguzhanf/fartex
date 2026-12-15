// Package custodyadapter bridges the checkpoint and archive contracts without
// linking database drivers into the launcher or archive readers into the ledger.
package custodyadapter

import (
	"errors"
	"fmt"
	"slices"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/evidence/caseexport"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// CheckCustodyManifest binds the export provider's signed inventory to the
// authorized checkpoint. Signature, object and key checks remain in Export.
func CheckCustodyManifest(s ledger.CustodySnapshot, m caseexport.Manifest) error {
	mismatch := errors.New("custody manifest does not match the checkpoint")
	c := m.Scope
	if s.PolicyDigest == "" || s.PolicyDigest != c.GrantDigest || m.Migration != fmt.Sprintf("%04d", s.SchemaVersion) ||
		s.Checkpoint == "" || c.Checkpoint != s.Checkpoint || c.Deployment != s.Deployment || c.CaseID != s.CaseID ||
		c.OperatorID != s.OperatorID || c.Watermark != s.Watermark || !c.Cutoff.Equal(s.Cutoff) ||
		c.Holds != s.Holds || c.PendingRecovery != s.PendingRecovery || !slices.Equal(c.Gaps, s.Gaps) {
		return mismatch
	}
	originals := make(map[string]ledger.CustodyOriginal, len(s.Originals))
	for _, o := range s.Originals {
		originals[o.ID] = o
	}
	// M3 segment IDs bind schema and mapping. The immutable generation is
	// the storage version and custody follows the source original.
	segments := make(map[string]analysis.Segment, len(s.Segments))
	remaining := m.ExpectedRows
	for _, seg := range s.Segments {
		o, ok := originals[seg.EvidenceID]
		if !ok || seg.CaseID != s.CaseID || seg.SourceSHA256 != o.SHA256 || seg.SourceSize != o.SizeBytes || seg.Rows <= 0 || seg.Rows > remaining {
			return mismatch
		}
		segments[seg.ID] = seg
		remaining -= seg.Rows
	}
	if remaining != 0 || len(segments) != len(s.Segments) {
		return mismatch
	}
	briefs := make(map[string]ledger.CustodyBrief, len(s.Briefs))
	for _, b := range s.Briefs {
		briefs[b.ID] = b
	}
	if len(originals) != len(s.Originals) || len(briefs) != len(s.Briefs) || len(m.Briefs) != len(briefs) {
		return mismatch
	}
	declared := make(map[string]string, len(m.Briefs))
	for _, r := range m.Briefs {
		if b, ok := briefs[r.ID]; !ok || b != ledger.CustodyBrief(r) {
			return mismatch
		}
		declared[r.ID] = r.ByteDigest
		delete(briefs, r.ID)
	}
	seenOriginal := make(map[string]bool, len(s.Originals))
	for _, e := range m.Entries {
		if e.CaseID != s.CaseID {
			return mismatch
		}
		switch e.Kind {
		case "original":
			o, ok := originals[e.ID]
			if !ok || seenOriginal[e.ID] || o.Version != e.StorageVersion || o.SHA256 != e.SHA256 || o.SizeBytes != e.SizeBytes || o.CustodyHash != e.CustodyHash {
				return mismatch
			}
			seenOriginal[e.ID] = true
		case "segment":
			seg, ok := segments[e.ID]
			if !ok || seg.SHA256 != e.SHA256 || seg.Bytes != e.SizeBytes || seg.GenerationID != e.StorageVersion || originals[seg.EvidenceID].CustodyHash != e.CustodyHash {
				return mismatch
			}
			delete(segments, e.ID)
		case "brief":
			if digest, ok := declared[e.ID]; !ok || digest != e.SHA256 {
				return mismatch
			}
			delete(declared, e.ID)
		}
	}
	if len(originals) != len(seenOriginal) || len(segments) != 0 || len(declared) != 0 {
		return mismatch
	}
	return nil
}
