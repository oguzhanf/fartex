package lakequery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/oguzhanf/fartex/internal/analysis"
)

// CheckDetectionSnapshot applies the same live authority used by normal
// lookups, including programs that have only disabled or unsupported rules.
func (c *Client) CheckDetectionSnapshot(ctx context.Context, snap analysis.Snapshot) error {
	if c == nil || c.Broker == nil || c.Broker.Authority == nil {
		return ErrUnavailable
	}
	return c.Broker.checkAuthority(ctx, snap, false)
}

// Evaluate scans one typed rule across an authorized snapshot. Match counts
// are computed at the worker in a separate bounded aggregate result, so the
// analyst can distinguish zero matches from hits omitted by the output cap.
func (c *Client) Evaluate(ctx context.Context, snap analysis.Snapshot, plan analysis.RulePlan,
	emit func(analysis.FindingMatch) error) (analysis.Coverage, error) {
	if plan.Validate() != nil || emit == nil {
		return analysis.Coverage{}, ErrQuery
	}
	if err := c.CheckDetectionSnapshot(ctx, snap); err != nil {
		return analysis.Coverage{Unknown: true}, err
	}
	b := c.Broker
	if b.Engine == nil {
		return analysis.Coverage{Unknown: true}, ErrUnavailable
	}

	limits := b.Limits.bounded()
	ctx, cancel := context.WithTimeout(ctx, limits.Timeout)
	defer cancel()
	q := analysis.Query{IncludeUnknown: true, EqualField: "source_format", EqualValue: plan.SourceFormat,
		Limit: min(limits.MaxRows, plan.MatchLimit)}
	req := EngineRequest{CaseID: snap.CaseID, Query: q, MaxResponseBytes: limits.MaxResponseBytes, Rule: &plan}
	result := b.runScan(ctx, snap, req, limits, false)
	if err := b.checkAuthority(ctx, snap, false); err != nil {
		return analysis.Coverage{Unknown: true}, err
	}
	coverage := snap.Coverage
	coverage.ReasonCodes = slices.Clone(coverage.ReasonCodes)
	coverage.Unknown = coverage.Unknown || snap.Incomplete
	coverage.Detection = ruleCoverageEntries(snap, plan)
	if result.err != nil {
		return failedRuleCoverage(coverage, "scan_failed"), result.err
	}
	if result.rule == nil {
		return recordRuleCounts(coverage, nil, nil, nil), nil
	}

	planned := make(map[string]uint64)
	for _, row := range result.events {
		planned[row.Ref.EvidenceID]++
	}
	emitted := make(map[string]uint64)
	for _, e := range result.events {
		if err := b.checkAuthority(ctx, snap, false); err != nil {
			return analysis.Coverage{Unknown: true}, err
		}
		segmentID := result.rule.Segments[e.ID]
		segmentIndex := slices.IndexFunc(snap.Segments, func(s analysis.Segment) bool { return s.ID == segmentID })
		if segmentIndex < 0 {
			return failedRuleCoverage(coverage, "segment_refused"), ErrSegment
		}
		match := analysis.FindingMatch{
			RuleID: plan.RuleID, RuleDigest: plan.RuleDigest, RuleVersion: plan.RuleVersion,
			Engine: analysis.EngineSigma, EngineVersion: analysis.SigmaEngineVersion,
			ParserVersion: e.ParserVersion, SchemaVersion: e.SchemaVersion, MappingVersion: e.MappingVersion,
			GenerationID: snap.Segments[segmentIndex].GenerationID, SegmentID: snap.Segments[segmentIndex].ID,
			Authors:             slices.Clone(plan.Authors),
			CanonicalDetectorID: plan.CanonicalDetectorID, PackDigest: plan.PackDigest,
			CompilerVersion: plan.CompilerVersion, FieldMapVersion: plan.FieldMapVersion,
			EventID: e.ID, Ref: e.Ref, Time: e.Time,
		}
		if err := match.Validate(); err != nil {
			return failedRuleCoverage(coverage, "invalid_match"), ErrSegment
		}
		if err := emit(match); err != nil {
			if authorityErr := b.checkAuthority(ctx, snap, false); authorityErr != nil {
				return analysis.Coverage{Unknown: true}, authorityErr
			}
			coverage = recordRuleCounts(coverage, result.rule.Counts, planned, emitted)
			return failedRuleCoverage(coverage, "emit_failed"), err
		}
		emitted[e.Ref.EvidenceID]++
	}
	if err := b.checkAuthority(ctx, snap, false); err != nil {
		return analysis.Coverage{Unknown: true}, err
	}
	return recordRuleCounts(coverage, result.rule.Counts, planned, emitted), nil
}

// Source coverage is scoped to immutable evidence objects. Unknown status is
// retained on active generations with missing or incomplete normalization.
func ruleCoverageEntries(snap analysis.Snapshot, plan analysis.RulePlan) []analysis.RuleSourceCoverage {
	entries := make(map[string]analysis.RuleSourceCoverage)
	for _, g := range snap.Generations {
		entries[g.EvidenceID] = analysis.RuleSourceCoverage{
			RuleID: plan.RuleID, EvidenceID: g.EvidenceID, State: "partial", Reason: "source_coverage_unknown",
		}
	}
	for _, seg := range snap.Segments {
		state, reason := "complete", ""
		if seg.SourceFormat != plan.SourceFormat {
			if previous, exists := entries[seg.EvidenceID]; exists && previous.State == "complete" {
				continue
			}
			state, reason = "excluded", "source_not_applicable"
		}
		entries[seg.EvidenceID] = analysis.RuleSourceCoverage{
			RuleID: plan.RuleID, EvidenceID: seg.EvidenceID, State: state, Reason: reason,
		}
	}
	for _, g := range snap.Generations {
		entry := entries[g.EvidenceID]
		if entry.State == "complete" && (g.Coverage.Unknown || g.Coverage.Skipped > 0) {
			entry.State, entry.Reason = "partial", "source_coverage_unknown"
			entries[g.EvidenceID] = entry
		}
	}
	out := make([]analysis.RuleSourceCoverage, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry)
	}
	slices.SortFunc(out, func(a, b analysis.RuleSourceCoverage) int { return strings.Compare(a.EvidenceID, b.EvidenceID) })
	return out
}

func recordRuleCounts(c analysis.Coverage, matched, planned, emitted map[string]uint64) analysis.Coverage {
	for i := range c.Detection {
		entry := &c.Detection[i]
		entry.Matched, entry.Emitted = matched[entry.EvidenceID], emitted[entry.EvidenceID]
		entry.Truncated = entry.Matched - planned[entry.EvidenceID]
		if entry.Truncated > 0 {
			entry.State, entry.Reason = "partial", "match_limit"
			c.Unknown = true
			if !slices.Contains(c.ReasonCodes, analysis.CoverageLimit) {
				c.ReasonCodes = append(c.ReasonCodes, analysis.CoverageLimit)
			}
		}
		c.Unknown = c.Unknown || entry.State == "partial"
	}
	return c
}

func failedRuleCoverage(c analysis.Coverage, reason string) analysis.Coverage {
	c.Unknown = true
	if !slices.Contains(c.ReasonCodes, analysis.CoverageSourceGap) {
		c.ReasonCodes = append(c.ReasonCodes, analysis.CoverageSourceGap)
	}
	for i := range c.Detection {
		entry := &c.Detection[i]
		if entry.State == "excluded" {
			continue
		}
		entry.State, entry.Reason = "failed", reason
		if entry.Emitted > 0 {
			entry.State = "partial"
		}
	}
	return c
}

func validateRuleRequest(req EngineRequest) error {
	if req.Rule == nil {
		return nil
	}
	q := req.Query
	if req.Rule.Validate() != nil || q.EqualField != "source_format" || q.EqualValue != req.Rule.SourceFormat ||
		!q.IncludeUnknown || q.Contains != "" || q.From != nil || q.To != nil ||
		q.Limit > req.Rule.MatchLimit || req.After != (EventKey{}) {
		return ErrQuery
	}
	return nil
}

type ruleScanResult struct {
	Counts   map[string]uint64
	Segments map[string]string
}

func validRuleResult(rows []analysis.Event, segments []analysis.Segment, req EngineRequest) bool {
	if req.Rule == nil {
		return req.ruleResult == nil
	}
	if req.ruleResult == nil || len(req.ruleResult.Segments) != len(rows) {
		return false
	}
	limits := make(map[string]uint64)
	byID := make(map[string]analysis.Segment, len(segments))
	for _, s := range segments {
		if s.SourceFormat == req.Rule.SourceFormat {
			byID[s.ID] = s
			next := limits[s.EvidenceID] + uint64(s.Rows)
			if next < limits[s.EvidenceID] {
				return false
			}
			limits[s.EvidenceID] = next
		}
	}
	var total uint64
	for evidence, n := range req.ruleResult.Counts {
		if n == 0 || n > limits[evidence] || total+n < total {
			return false
		}
		total += n
	}
	if uint64(len(rows)) != min(total, uint64(req.Query.Limit)) {
		return false
	}
	seen := make(map[string]uint64)
	for _, row := range rows {
		seen[row.Ref.EvidenceID]++
		segment, ok := byID[req.ruleResult.Segments[row.ID]]
		if !ok || !matchesSegment(row, segment) || seen[row.Ref.EvidenceID] > req.ruleResult.Counts[row.Ref.EvidenceID] || !req.Rule.Matches(row) {
			return false
		}
	}
	return true
}

// The audited worker excludes the DuckDB JSON extension. Parquet emits a
// canonical flat object of string values. These fixed RE2 token expressions
// keep escaped JSON text, empty values, and actual null tokens distinguished.
const ruleJSONChar = `(?:[^"\\]|\\(?:u[0-9a-fA-F]{4}|["\\/bfnrt]))`

const ruleSourceSQL = `
	FROM read_parquet(string_split($1::VARCHAR, chr(10)), filename = true, hive_partitioning = false)
	WHERE case_id = $2::VARCHAR AND source_format = $3::VARCHAR AND `

const ruleOrderSQL = `
	ORDER BY CASE WHEN earliest_utc IS NOT NULL AND latest_utc IS NOT NULL THEN best_utc END ASC NULLS LAST,
		CASE WHEN earliest_utc IS NOT NULL AND latest_utc IS NOT NULL THEN best_utc_submicro_ns END ASC NULLS LAST,
		event_id
	LIMIT `

type ruleBinder struct {
	args []any
}

func (b *ruleBinder) bind(value any) string {
	b.args = append(b.args, value)
	return fmt.Sprintf("$%d", len(b.args))
}

func jsonStringInterior(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded[1 : len(encoded)-1])
}

func (b *ruleBinder) predicate(plan analysis.RulePlan) string {
	stack := make([]string, 0, len(plan.Instructions))
	for _, instr := range plan.Instructions {
		switch instr.Op {
		case analysis.RuleNot:
			stack[len(stack)-1] = "(NOT " + stack[len(stack)-1] + ")"
		case analysis.RuleAnd, analysis.RuleOr:
			op := " AND "
			if instr.Op == analysis.RuleOr {
				op = " OR "
			}
			l, r := stack[len(stack)-2], stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			stack[len(stack)-1] = "(" + l + op + r + ")"
		default:
			stack = append(stack, b.test(instr))
		}
	}
	return stack[0]
}

func (b *ruleBinder) test(i analysis.RuleInstruction) string {
	key := `(?:^\{|,)"` + regexp.QuoteMeta(jsonStringInterior(i.Field.Key)) + `":`
	if i.Field.Type == analysis.RuleString && i.Op != analysis.RuleExists && i.Op != analysis.RuleMissing {
		// Match a complete member in one pass. Only the value can fold case,
		// and wildcard atoms consume entire JSON escapes without crossing keys.
		value := analysis.RuleStringFragment(i, ruleJSONChar, jsonStringInterior)
		pattern := key + `"` + value + `"(?:,|\}$)`
		return "regexp_matches(fields_json, " + b.bind(pattern) + "::VARCHAR)"
	}
	token := key + `("` + ruleJSONChar + `*"|null)(?:,|\}$)`
	field := "regexp_extract(fields_json, " + b.bind(token) + "::VARCHAR, 1)"
	switch i.Op {
	case analysis.RuleMissing:
		return "(" + field + " IN ('', 'null'))"
	case analysis.RuleExists:
		comparison := " = ''"
		if i.Presence {
			comparison = " <> ''"
		}
		return "(" + field + comparison + ")"
	}
	width := "BIGINT"
	if i.Field.Type == analysis.RuleInt32 {
		width = "INTEGER"
	}
	integer := "regexp_extract(" + field + `, '^"(0|-?[1-9][0-9]*)"$', 1)`
	return "(coalesce(TRY_CAST(" + integer + " AS " + width + ") = " + b.bind(i.Number) + "::BIGINT, false))"
}

func ruleRows(ctx context.Context, conn *sql.Conn, req EngineRequest, list string) (*sql.Rows, error) {
	if validateRuleRequest(req) != nil || req.ruleResult == nil {
		return nil, ErrQuery
	}
	binder := ruleBinder{args: []any{list, req.CaseID, req.Rule.SourceFormat}}
	where := ruleSourceSQL + binder.predicate(*req.Rule)
	counts := make(map[string]uint64)
	countRows, err := conn.QueryContext(ctx, "SELECT evidence_id, count(*)"+where+" GROUP BY evidence_id", binder.args...)
	if err != nil {
		return nil, ErrUnavailable
	}
	for countRows.Next() {
		var evidence string
		var count uint64
		if countRows.Scan(&evidence, &count) != nil || len(counts) >= analysis.MaxQuerySegments || len(evidence) > 64 {
			countRows.Close()
			return nil, ErrSegment
		}
		counts[evidence] = count
	}
	if err := errors.Join(countRows.Err(), countRows.Close()); err != nil {
		return nil, ErrUnavailable
	}
	req.ruleResult.Counts = counts
	statement := selectEventSQL + where + ruleOrderSQL + binder.bind(int64(req.Query.Limit)) + "::BIGINT"
	rows, err := conn.QueryContext(ctx, statement, binder.args...)
	if err != nil {
		return nil, ErrUnavailable
	}
	return rows, nil
}
