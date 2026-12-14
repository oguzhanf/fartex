package lakesigma

import (
	"context"
	"slices"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/lakequery"
)

type Engine struct{ Client *lakequery.Client }

// Evaluate reports rule coverage over the authorized source objects. Output
// caps and unsupported rules produce explicit partial coverage.
func (e *Engine) Evaluate(ctx context.Context, snap analysis.Snapshot, program Program,
	emit func(analysis.FindingMatch) error) (analysis.Coverage, error) {
	if emit == nil || len(program.Rules)+len(program.gaps) == 0 ||
		len(program.Rules)+len(program.gaps) > maxPackRules {
		return analysis.Coverage{}, analysis.ErrInvalidDetection
	}
	seen := make(map[string]bool)
	for _, rule := range program.Rules {
		if rule.Validate() != nil || seen[rule.RuleID] {
			return analysis.Coverage{}, analysis.ErrInvalidDetection
		}
		seen[rule.RuleID] = true
	}

	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if e == nil {
		return analysis.Coverage{Unknown: true}, lakequery.ErrUnavailable
	}
	if err := e.Client.CheckDetectionSnapshot(ctx, snap); err != nil {
		return analysis.Coverage{Unknown: true}, err
	}
	if len(snap.Segments) > analysis.MaxQuerySegments || len(snap.Generations) > analysis.MaxQuerySegments {
		return analysis.Coverage{Unknown: true}, lakequery.ErrLimit
	}

	coverage := snap.Coverage
	coverage.ReasonCodes = slices.Clone(coverage.ReasonCodes)
	coverage.Detection = nil
	coverage.Unknown = coverage.Unknown || snap.Incomplete
	sources := sourceEvidence(snap)
	for _, entry := range program.gaps {
		state := entry.State
		addRuleGap(&coverage, entry.RuleID, state, entry.Reason, sources)
		if state != "disabled" {
			coverage.Unknown = true
			addReason(&coverage, analysis.CoverageUnsupported)
		}
	}

	for i, rule := range program.Rules {
		result, err := e.Client.Evaluate(ctx, snap, rule, emit)
		coverage.Detection = append(coverage.Detection, result.Detection...)
		coverage.Unknown = coverage.Unknown || result.Unknown
		for _, reason := range result.ReasonCodes {
			addReason(&coverage, reason)
		}
		if err == nil {
			continue
		}
		// If authority changed, discard receipts carrying source identities.
		if authorityErr := e.Client.CheckDetectionSnapshot(ctx, snap); authorityErr != nil {
			return analysis.Coverage{Unknown: true}, authorityErr
		}
		if len(result.Detection) == 0 {
			addRuleGap(&coverage, rule.RuleID, "failed", "scan_failed", sources)
		}
		for _, unrun := range program.Rules[i+1:] {
			addRuleGap(&coverage, unrun.RuleID, "failed", "not_run", sources)
		}
		coverage.Unknown = true
		addReason(&coverage, analysis.CoverageSourceGap)
		return coverage, err
	}
	if err := e.Client.CheckDetectionSnapshot(ctx, snap); err != nil {
		return analysis.Coverage{Unknown: true}, err
	}
	return coverage, nil
}

func addReason(c *analysis.Coverage, reason analysis.CoverageReason) {
	if !slices.Contains(c.ReasonCodes, reason) {
		c.ReasonCodes = append(c.ReasonCodes, reason)
	}
}

func addRuleGap(c *analysis.Coverage, rule, state, reason string, sources []string) {
	if len(sources) == 0 {
		sources = []string{""}
	}
	for _, id := range sources {
		c.Detection = append(c.Detection, analysis.RuleSourceCoverage{
			RuleID: rule, EvidenceID: id, State: state, Reason: reason,
		})
	}
}

func sourceEvidence(snap analysis.Snapshot) []string {
	seen := make(map[string]bool)
	for _, generation := range snap.Generations {
		seen[generation.EvidenceID] = true
	}
	for _, segment := range snap.Segments {
		seen[segment.EvidenceID] = true
	}
	sources := make([]string, 0, len(seen))
	for id := range seen {
		sources = append(sources, id)
	}
	slices.Sort(sources)
	return sources
}
