/**
 * The state of a run of the investigator. Kept in its own module, apart from `investigations.ts`, so that the tone map
 * (which the first screen needs) does not pull the whole investigator logic into the first chunk.
 */
import type { InvestigationRun } from "./api";

export type RunState = "queued" | "running" | "done" | "limit" | "refused" | "failed" | "cancelled" | "stopped" | "unknown";

const LIMIT_REASONS = new Set(["turn_limit", "input_token_limit", "output_token_limit", "time_limit", "context_limit"]);

/**
 * `stopped` is three different things for an analyst: a limit, a refusal, or their own Cancel. There is no "cancelled"
 * status in the API: a cancel is `stopped` with the reason `operator_stop`. The stop answer can already show it
 * (a run nobody worked on ends at once); a run that is worked on is still active in the answer.
 */
export function runState(r: Pick<InvestigationRun, "status" | "stop_reason">): RunState {
  switch (r.status) {
    case "queued":
      return "queued";
    case "running":
      return "running";
    case "done":
      return "done";
    case "failed":
      return "failed";
    case "stopped":
      if (LIMIT_REASONS.has(r.stop_reason)) return "limit";
      if (r.stop_reason === "refused" || r.stop_reason === "filtered") return "refused";
      if (r.stop_reason === "operator_stop") return "cancelled";
      return "stopped";
    default:
      return "unknown";
  }
}
