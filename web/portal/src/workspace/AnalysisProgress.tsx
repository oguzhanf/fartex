import type { AnalysisError, AnalysisProgressView, Coverage } from "../analysisApi";
import { StatusPill } from "../StatusPill";
import { formatDuration } from "../time";
import type { ToneInfo } from "../tone";
import { utcText } from "./eventChronology";
import { waitingToRetry } from "./useEventSearch";

const REASONS = new Map([
  ["storage_pressure", "Storage pressure"], ["resource_limit", "Processing resource limit reached"],
  ["source_unavailable", "Source unavailable"], ["worker_lost", "Worker connection lost"],
  ["attempts_exhausted", "Retry attempts exhausted"], ["processing_failed", "Processing failed"],
  ["unsupported", "Unsupported source"], ["queue_capacity", "Queue capacity reached"],
  ["scope_changed", "Access scope changed"], ["no_coverage", "Coverage pending"],
  ["coverage_gap", "Coverage gap"], ["coverage_limit", "Coverage limit reached"],
  ["progress_unavailable", "Queue progress unavailable"],
  ["limit", "Processing limit reached · Counts may be incomplete"],
  ["source_gap", "Source coverage gap"], ["malformed", "Malformed records"],
  ["precision_loss", "Clock precision loss"], ["missing_field", "Fields missing"],
  ["excluded_by_policy", "Policy exclusions"], ["native_fields_omitted", "Native fields omitted"],
  ["segment_refused", "Segment unavailable"],
]);

export function coverageTone(state: string | null | undefined, unknown = false): ToneInfo {
  switch (state) {
    case "pending": return { tone: "wait", label: "Coverage pending" };
    case "partial": return { tone: "wait", label: "Partial coverage" };
    case "unavailable": return { tone: "bad", label: "Coverage unavailable" };
    case "complete": return unknown ? { tone: "wait", label: "Coverage unknown" } : { tone: "ok", label: "Coverage complete" };
    default: return { tone: "wait", label: "Coverage unknown" };
  }
}

export function analysisErrorText(error: AnalysisError, now: Date): string {
  if (error.status === 401) return "Your session ended. Sign in again.";
  if (error.status === 403) return "Analysis access denied.";
  if (error.status === 404) return "Analysis data is unavailable or access has changed.";
  if (error.code === "stale_cursor") return "The event cursor expired. Restart the search from the first page.";
  if (error.code === "coverage_unknown") return "Coverage is incomplete. The record’s availability is unknown.";
  if (error.status === 400) return "Check the event ID or filters. Use RFC 3339 times with an explicit offset and a range of at most 31 days.";
  if (error.status === 422) return "The results exceed the analysis limit. Narrow the filters.";
  const delay = error.retryAt === null ? 0 : Math.ceil((error.retryAt - now.getTime()) / 1000);
  if (error.status === 429 || error.status === 503) {
    const state = error.status === 429 ? "Analysis request rate limited." : "Analysis temporarily unavailable.";
    return delay > 0 ? `${state} Retry in ${formatDuration(delay)}.` : `${state} Try again.`;
  }
  return "Could not load analysis data. Try again.";
}

export function AnalysisProgress({ progress, error, onRetry, now }: {
  progress: AnalysisProgressView | null; error?: AnalysisError | null; onRetry?: () => void; now: Date;
}) {
  const oldestAt = progress?.oldest_pending_at ?? null;
  const oldest = utcText(oldestAt);
  const covered = utcText(progress?.last_covered_at ?? null);
  const seconds = oldest && oldestAt ? (now.getTime() - Date.parse(oldestAt)) / 1000 : null;
  const reason = progress?.reason ? REASONS.get(progress.reason) : null;
  return (
    <div className="analysis-strip analysis-progress" role="status" aria-label="Analysis processing and queue">
      {progress && <>
        <StatusPill info={coverageTone(progress.state)} compact />
        <span className="mono">{progress.pending} pending</span>
        <span className="mono" data-tone={progress.deferred > 0 ? "wait" : undefined}>{progress.deferred} deferred</span>
        <span className="mono" data-tone={progress.active > 0 ? "active" : undefined}>{progress.active} active</span>
        <span className="mono" data-tone={progress.failed > 0 ? "bad" : undefined}>{progress.failed} failed</span>
        <span className="mono">{progress.covered} covered</span>
        <span className="analysis-lag">Queue lag <span className="mono">{seconds === null ? "unavailable" : formatDuration(seconds)}</span>
          {oldest && <> · Oldest pending <span className="mono">{oldest}</span></>}
        </span>
        <span>Last covered <span className="mono">{covered ?? "unavailable"}</span></span>
        {reason && <span>{reason}</span>}
      </>}
      {!progress && !error && <span>Loading queue state and processing lag…</span>}
      {error && <>
        {progress && <StatusPill info={{ tone: "wait", label: "Queue state stale" }} compact />}
        <span>{analysisErrorText(error, now)}</span>
        <button type="button" className="btn small" onClick={onRetry} disabled={waitingToRetry(error, now.getTime())}>
          Retry queue status
        </button>
      </>}
    </div>
  );
}

export function CoverageStatus({ coverage, count, total, more, empty = false, capped = false }: {
  coverage: Coverage; count: number; total: number; more: boolean; empty?: boolean; capped?: boolean;
}) {
  const reasons = Array.from(new Set(coverage.reason_codes.map((code) => REASONS.get(code)).filter(Boolean)));
  return (
    <div className="analysis-strip" role="status" aria-label="Event result coverage">
      <StatusPill info={coverageTone(coverage.state, coverage.unknown)} compact />
      {coverage.unknown && coverage.state !== "complete" && <span>Unknown coverage remains</span>}
      <span className="mono">
        {count} of {total} events loaded
        {empty ? (coverage.state === "complete" && !coverage.unknown ? " · No matching events" : " · Empty result unconfirmed")
          : capped ? " · Results truncated at the portal limit" : more ? " · More available" : ""}
      </span>
      <span className="mono">{coverage.parsed} parsed · {coverage.fallback} fallback · {coverage.skipped} skipped</span>
      {coverage.verified_ranges_total > 0 && <span className="mono">{coverage.verified_ranges.length} of {coverage.verified_ranges_total} verified ranges returned</span>}
      {coverage.reason_codes_total > 0 && <span className="mono">{coverage.reason_codes.length} of {coverage.reason_codes_total} reason codes returned</span>}
      {coverage.truncated && <span data-tone="wait">Coverage details truncated</span>}
      {reasons.length > 0 && <span>{reasons.join(" · ")}</span>}
    </div>
  );
}
