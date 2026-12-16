package launcher

import (
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/oguzhanf/fartex/internal/evidence/caseexport"
)

// Synthetic read-only rehearsal, provisional, awaiting owner. These inputs
// model observations. They cannot grant approval or change any resource.
type teardownFixture struct {
	current            caseexport.Scope
	export             caseexport.ExportReceipt
	restore            caseexport.RestoreReceipt
	external, verified bool
	inventory          []teardownAsset
	remove             []string
	archiveID          string
}

// Owner and immutable version come from the fixture inventory. A copied
// deployment label confers no ownership.
type teardownAsset struct{ id, owner, version, label string }

type teardownFixturePlan struct {
	retained map[string]teardownAsset
	remove   []string
}

func planFixtureTeardown(f teardownFixture) (teardownFixturePlan, error) {
	var empty teardownFixturePlan
	c, r := f.current, f.restore
	for _, value := range []string{c.Deployment, c.CaseID, c.Checkpoint, c.OperatorID, c.ReviewerID,
		c.ReleaseManifestDigest, c.GrantDigest, f.export.ManifestDigest, r.Target} {
		if value == "" || strings.TrimSpace(value) != value {
			return empty, errors.New("missing fixture custody binding")
		}
	}
	if c.Holds || c.PendingRecovery || c.Cutoff.IsZero() || c.Watermark <= 0 ||
		c.OperatorID == c.ReviewerID || r.Target == c.Deployment ||
		!f.external || !f.verified || !f.export.Retain ||
		!reflect.DeepEqual(c, f.export.Scope) || !reflect.DeepEqual(f.export, r.ExportReceipt) ||
		r.Files <= 0 || r.Rows <= 0 || r.QueryMatches <= 0 || r.Audits <= 0 {
		return empty, errors.New("fixture custody or recovery unresolved")
	}

	retained := make(map[string]teardownAsset, len(f.inventory))
	for _, asset := range f.inventory {
		if _, exists := retained[asset.id]; exists || strings.TrimSpace(asset.id) == "" ||
			strings.TrimSpace(asset.owner) == "" || strings.TrimSpace(asset.version) == "" {
			return empty, errors.New("ambiguous fixture inventory")
		}
		retained[asset.id] = asset
	}
	if archive, ok := retained[f.archiveID]; !ok || archive.owner == c.Deployment {
		return empty, errors.New("missing independent fixture archive")
	}
	for _, id := range f.remove {
		if asset, ok := retained[id]; !ok || asset.owner != c.Deployment {
			return empty, errors.New("unconfirmed fixture ownership")
		}
		delete(retained, id)
	}
	return teardownFixturePlan{retained, slices.Clone(f.remove)}, nil
}

type teardownSurvey struct {
	assets                []teardownAsset
	complete, independent bool
	recovered             bool // custody archive still retrievable and decryptable
	clear                 bool // fresh hold and recovery checks passed
}

// Reconcile from scratch after interruption. Report only scoped IDs, and
// only once every retained and foreign asset has matched exactly once.
func (p teardownFixturePlan) readback(s teardownSurvey) ([]string, error) {
	if !s.complete || !s.independent || !s.recovered || !s.clear ||
		len(p.retained) == 0 || len(s.assets) != len(p.retained) {
		return nil, errors.New("incomplete fixture readback")
	}
	seen := make(map[string]bool, len(s.assets))
	for _, asset := range s.assets {
		if expected, ok := p.retained[asset.id]; !ok || seen[asset.id] || expected != asset {
			return nil, errors.New("unexpected fixture inventory change")
		}
		seen[asset.id] = true
	}
	return slices.Clone(p.remove), nil
}
