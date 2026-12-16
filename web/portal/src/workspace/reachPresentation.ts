import type { ReachProposal, ReachRequest, ReachTarget } from "../api";
import type { ToneInfo } from "../tone";

function utcInstant(input: string): { iso: string; micros: bigint } | null {
  const match = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2})(?::(\d{2})(\.\d{1,6})?)?(?:Z|\+00:00)?$/.exec(input.trim());
  if (!match) return null;
  const [, minute, second = "00", fraction = ""] = match;
  const clock = `${minute}:${second}`;
  const date = new Date(`${clock}Z`);
  if (!Number.isFinite(date.getTime()) || date.toISOString().slice(0, 19) !== clock) return null;
  const micros = BigInt(date.getTime()) * 1_000n + BigInt(fraction.slice(1).padEnd(6, "0"));
  if (clock === "0001-01-01T00:00:00" && Number(fraction) === 0) return null; // Go's zero time.
  return { iso: `${clock}${fraction}Z`, micros };
}

/** Display the exact submitted window, including fractional seconds. */
export function reachTimeText(value: string): string {
  const instant = utcInstant(value);
  return instant ? `${instant.iso.slice(0, -1).replace("T", " ")} UTC` : value;
}

/** Validate the visible parts of collection policy. The server uses its own clock and current authority. */
export function validateReachProposal(
  choice: ReachTarget | undefined,
  start: string,
  end: string,
  reason: string,
  now: Date,
): { body: ReachProposal; error?: never } | { body?: never; error: string } {
  if (!choice?.can_request) return { error: "Choose a target and profile you can request." };
  const from = utcInstant(start);
  const to = utcInstant(end);
  if (!from || !to) return { error: "Enter both times in UTC, with up to six fractional digits." };
  if (from.micros >= to.micros) return { error: "The window must end after it starts." };

  const earliest = utcInstant(choice.window_start);
  const latest = utcInstant(choice.window_end);
  const expiry = utcInstant(choice.expires_at);
  if (!earliest || !latest || !expiry || !Number.isFinite(choice.retention_ns) || choice.retention_ns <= 0) {
    return { error: "Ask the kit owner to check the registered collection limits." };
  }
  if (Object.values(choice.limits).some((limit) => !Number.isFinite(limit) || limit <= 0)) {
    return { error: "Ask the kit owner to check the registered collection limits." };
  }
  const clock = BigInt(now.getTime()) * 1_000n;
  if (clock >= expiry.micros) return { error: "This target and profile have expired. Ask the kit owner to renew them." };
  if (from.micros < earliest.micros || to.micros > latest.micros || to.micros > expiry.micros) {
    return { error: "Keep the window within the approved start, end and expiry times." };
  }
  if (from.micros < clock - BigInt(Math.floor(choice.retention_ns / 1_000))) {
    return { error: "The start is outside the source retention period. Choose a later start." };
  }
  if (new TextEncoder().encode(reason).length > 1_000) {
    return { error: "Use 1,000 UTF-8 bytes or fewer so the full reason is saved." };
  }
  return {
    body: {
      target_id: choice.target_id,
      profile_id: choice.profile_id,
      window_start: from.iso,
      window_end: to.iso,
      ...(reason ? { reason } : {}),
    },
  };
}

export type ReachDisplayState = "pending" | "approved" | "running" | "done" | "stopped" | "denied" | "revoked" | "cancelled" | "expired" | "failed" | "unknown";

const STATE: Record<ReachDisplayState, ToneInfo> = {
  pending: { tone: "wait", label: "Pending decision" },
  approved: { tone: "neutral", label: "Approved" },
  running: { tone: "active", label: "Running", pulse: true },
  done: { tone: "ok", label: "Done" },
  stopped: { tone: "wait", label: "Stopped" },
  denied: { tone: "bad", label: "Denied" },
  revoked: { tone: "bad", label: "Revoked" },
  cancelled: { tone: "neutral", label: "Cancelled after restore — request again" },
  expired: { tone: "bad", label: "Expired" },
  failed: { tone: "bad", label: "Failed" },
  unknown: { tone: "neutral", label: "State unavailable" },
};

export function reachState(request: ReachRequest, now: Date): ReachDisplayState {
  if (request.state === "denied" || request.state === "revoked" || request.state === "cancelled") return request.state;
  if (request.outcome === "stopped") return "stopped";
  if (request.outcome === "failed" || request.job_status === "failed") return "failed";
  if (request.outcome || request.job_status === "done") return "done";
  if (request.job_status === "running") return "running";
  const expiry = Date.parse(request.scope.expires_at);
  if (!Number.isFinite(expiry)) return "unknown";
  if (expiry <= now.getTime()) return "expired";
  return request.state === "pending" || request.state === "approved" ? request.state : "unknown";
}

export const reachTone = (state: ReachDisplayState): ToneInfo => STATE[state];
export const reachStateWords = (state: ReachDisplayState): string => reachTone(state).label;

const GAP_WORDS: Record<string, { label: string; next: string }> = {
  empty: { label: "Empty within verified coverage", next: "If you need a different time range, review the approved source window before requesting it." },
  partial: { label: "Partial coverage", next: "Review the covered window and the listed gaps before requesting any missing interval." },
  denied: { label: "Access denied", next: "Ask the source owner to verify that this case has the required collection delegation." },
  unsupported: { label: "Unsupported", next: "Ask the source owner which approved collection profile covers this operation." },
  failed: { label: "Collection failed", next: "Ask the source owner to check the source and collection service before retrying." },
  stopped: { label: "Collection stopped", next: "Review the preserved evidence and request a new decision if you need the rest of the window." },
  unknown_coverage: { label: "Unknown coverage", next: "Ask the source owner to verify coverage before drawing conclusions from this window." },
  "query-failed": { label: "Source read failed", next: "Ask the source owner to check the collection service and the approved operation." },
  truncated: { label: "Source read was cut short", next: "Check the limits and consider requesting a smaller approved window." },
  unavailable: { label: "Source unavailable", next: "Ask the source owner to check availability before requesting another read." },
  retention: { label: "Outside source retention", next: "Ask the source owner which records are still retained or available in approved archives." },
  "verification-failed": { label: "Coverage verification failed", next: "Ask the source owner to check the coverage record before drawing conclusions." },
};

export function gapWords(kind: string): { label: string; next: string } {
  const key = kind === "access-denied" ? "denied" : kind;
  return Object.hasOwn(GAP_WORDS, key) ? GAP_WORDS[key] : GAP_WORDS.unknown_coverage;
}

export function reportedGap(request: ReachRequest): string | null {
  const { coverage, outcome } = request;
  if (outcome === "empty" && coverage?.state !== "verified") return "unknown_coverage";
  if (outcome && outcome !== "complete") return outcome;
  if (request.state === "denied") return "denied";
  if (request.job_status === "failed" && request.state !== "revoked") return "failed";
  if (coverage?.state === "partial") return "partial";
  if (coverage?.state === "unknown" || (request.job_status === "done" && !coverage)) return "unknown_coverage";
  return null;
}

export function coverageLabel(request: ReachRequest): string {
  if (request.state === "revoked" && !request.coverage) return "";
  const gap = reportedGap(request);
  return gap ? gapWords(gap).label : request.coverage?.state === "verified" ? "Verified coverage" : "";
}

export function coverageSummary(request: ReachRequest): string {
  const label = coverageLabel(request);
  const reasons = request.coverage?.gaps.map((entry) => gapWords(entry.reason).label) ?? [];
  return [...new Set([label, ...reasons])].filter(Boolean).join(" · ");
}

export interface ReachPreview {
  id: string;
  revision: number;
  epoch: number;
}

export function previewIsCurrent(preview: ReachPreview, request: ReachRequest | undefined, epoch: number): boolean {
  return request?.id === preview.id && request.revision === preview.revision && preview.epoch === epoch;
}
